package ui

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/oauth"
	"github.com/kubehenge/kubehenge/pkg/seal"
)

const (
	// assistantsConfigMap, made by the chart, keeps the grants' counter and the ban on "allowed".
	assistantsConfigMap = "kubehenge-assistants"
	counterKey          = "counter"
	forbidAllowedKey    = "forbidAllowed"
	assistantTimeout    = 30 * time.Second
	tidyEvery           = time.Minute
)

func (s *Server) assistantsState(ctx context.Context) (client.Client, *corev1.ConfigMap, error) {
	kube := s.currentKube()
	if kube == nil {
		return nil, nil, errors.New("the management cluster is not set up yet")
	}
	cm := &corev1.ConfigMap{}
	if err := kube.Get(ctx, client.ObjectKey{Namespace: s.ClassNamespace, Name: assistantsConfigMap}, cm); err != nil {
		return nil, nil, fmt.Errorf("reading ConfigMap %s: %w", assistantsConfigMap, err)
	}
	return kube, cm, nil
}

// unreadState says why the ConfigMap of the grants could not be read.
func unreadState(err error) conflict {
	if apierrors.IsNotFound(err) {
		return "Upgrade the management cluster"
	}
	return "The management cluster does not answer. Try again"
}

// noAllowed is nil where "allowed" may be used, and otherwise why not: an administrator's ban, or
// what keeps the ban from being read, which counts as banned.
func (s *Server) noAllowed(ctx context.Context) error {
	_, cm, err := s.assistantsState(ctx)
	if err != nil {
		s.Log.WarnContext(ctx, "assistants: reading the ban on allowed", "error", err)
		return unreadState(err)
	}
	if value, set := cm.Data[forbidAllowedKey]; set && value != "false" {
		return errAllowedForbidden
	}
	return nil
}

func (s *Server) forbidAllowed(ctx context.Context, forbid bool) error {
	kube, cm, err := s.assistantsState(ctx)
	if err != nil {
		return err
	}
	if cm.Data == nil {
		cm.Data = map[string]string{}
	}
	cm.Data[forbidAllowedKey] = strconv.FormatBool(forbid)
	if err := kube.Update(ctx, cm); err != nil {
		return fmt.Errorf("updating ConfigMap %s: %w", assistantsConfigMap, err)
	}
	return nil
}

// grantCounter keeps the grants' counter in the management cluster.
type grantCounter struct{ s *Server }

func keptCounter(cm *corev1.ConfigMap) (uint64, error) {
	raw := cm.Data[counterKey]
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("reading ConfigMap %s: %w", assistantsConfigMap, err)
	}
	return n, nil
}

// Kept is the counter last kept, zero when none was.
func (g grantCounter) Kept(ctx context.Context) (uint64, error) {
	_, cm, err := g.s.assistantsState(ctx)
	if err != nil {
		return 0, err
	}
	return keptCounter(cm)
}

// Keep writes n unless the kept counter is higher. The update carries the read's resourceVersion.
func (g grantCounter) Keep(ctx context.Context, n uint64) error {
	kube, cm, err := g.s.assistantsState(ctx)
	if err != nil {
		return err
	}
	kept, err := keptCounter(cm)
	if err != nil {
		return err
	}
	if n < kept {
		return fmt.Errorf("the kept counter %d is higher than %d", kept, n)
	}
	if cm.Data == nil {
		cm.Data = map[string]string{}
	}
	cm.Data[counterKey] = strconv.FormatUint(n, 10)
	if err := kube.Update(ctx, cm); err != nil {
		return fmt.Errorf("updating ConfigMap %s: %w", assistantsConfigMap, err)
	}
	return nil
}

// openAssistants sets up the grants and the OAuth server, whose keys a backup of the appliance holds.
func (s *Server) openAssistants() {
	if s.Appliance == nil || s.Appliance.Dir == "" {
		return
	}
	store, err := assist.NewStore(s.Appliance.Dir, grantCounter{s})
	if err != nil {
		s.Log.Error("assistants are off", "error", err)
		return
	}
	store.SetClock(s.now)
	s.grants = store
	key, err := oauthKey(filepath.Join(s.Appliance.Dir, "oauth.key"))
	if err == nil {
		s.oauth, err = oauth.New(&oauth.Config{
			Public: s.PublicAddress, Key: key, Store: oauthGrants{s}, Now: s.now, Address: clientAddress, Covers: s.covers,
			Fingerprint: s.fingerprint,
		})
	}
	if err != nil {
		s.Log.Error("assistants cannot sign in with OAuth", "error", err)
	}
}

// covers reports whether the served certificate names host.
func (s *Server) covers(host string) bool {
	served := s.servedCertificate()
	return served != nil && served.pair.Leaf.VerifyHostname(host) == nil
}

// fingerprint is the SHA-256 of the certificate being served. A trusted proxy shows its own, and so
// does whatever ends TLS in front of an interface that serves plain HTTP.
func (s *Server) fingerprint(r *http.Request) ([]byte, bool) {
	_, proxied := r.Context().Value(clientAddressKey{}).(string)
	var sum []byte
	if served := s.servedCertificate(); served != nil {
		h := sha256.Sum256(served.pair.Leaf.Raw)
		sum = h[:]
	}
	return sum, proxied || r.TLS == nil
}

// pinned is the served certificate's fingerprint for a client to hold, and nothing behind a proxy,
// which shows its own certificate.
func (s *Server) pinned(r *http.Request) string {
	served := s.servedCertificate()
	if _, proxied := s.fingerprint(r); proxied || served == nil {
		return ""
	}
	return appliance.Fingerprint(served.pair.Leaf)
}

// oauthKey reads the key in path, made anew when there is none.
func oauthKey(path string) ([]byte, error) {
	key, err := os.ReadFile(filepath.Clean(path))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("reading the OAuth key: %w", err)
	}
	if len(key) == seal.KeySize {
		return key, nil
	}
	key = make([]byte, seal.KeySize)
	_, _ = rand.Read(key) // crypto/rand.Read never fails
	if err := appliance.WriteFileAtomic(path, key); err != nil {
		return nil, fmt.Errorf("keeping the OAuth key: %w", err)
	}
	return key, nil
}

// tidyAssistants ends the grants whose codes ran out unused, at start and every minute.
func (s *Server) tidyAssistants(ctx context.Context) {
	if s.oauth == nil {
		return
	}
	t := time.NewTicker(tidyEvery)
	defer t.Stop()
	for {
		bounded, cancel := context.WithTimeout(ctx, assistantTimeout)
		s.oauth.Tidy(bounded)
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
