package ui

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/oauth"
	"github.com/kubehenge/kubehenge/pkg/seal"
)

const (
	demoConsentID       = "DEMOCONSENTREQUEST234567AB"
	demoConsentName     = "Planning notebook"
	demoConsentRedirect = "http://127.0.0.1:33418/callback"
	demoReadOnlyCluster = "platform"
	demoColleague       = "dana@pve"

	demoUsedAgo     = 4 * time.Minute
	demoKeyAge      = 20 * demoDay
	demoKeyLife     = 60 * demoDay
	demoBrowserAge  = 6 * demoDay
	demoBrowserLife = 66 * demoDay
	demoOtherAge    = 12 * demoDay
	demoOtherLife   = 87 * demoDay
	demoEndingAge   = 87 * demoDay
	demoEndingLife  = 90 * demoDay
	demoKeysMode    = 0o700
)

const (
	demoExpiredAgo  = 30 * time.Hour
	demoDoneAgo     = 5 * time.Hour
	demoFailedAgo   = 4 * time.Hour
	demoRefusedAgo  = 3 * time.Hour
	demoUnknownAgo  = 2 * time.Hour
	demoSettingsAgo = 40 * time.Minute
	demoSecretAgo   = 25 * time.Minute
	demoDeleteAgo   = 12 * time.Minute
	demoUpgradeAgo  = 5 * time.Minute
)

type demoGrant struct {
	person, name, client string
	made                 assist.Made
	switches             map[string]assist.State
	age, life            time.Duration
}

type demoRequest struct {
	grant, action, reason string
	args                  assist.Args
	preview               preview
	secret                bool
	ago                   time.Duration
	end                   assist.RequestState
	outcome, note         string
}

func (s *Server) fillDemoAssistants(ctx context.Context, dir string) error {
	err := s.openDemoAssistants(ctx, dir)
	if err == nil {
		err = s.fillDemoGrantsAndRequests(ctx)
	}
	if err == nil {
		cluster := &clusterv1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: demoNamespace, Name: demoReadOnlyCluster}}
		err = annotate(ctx, s.Kube, cluster, map[string]any{assist.ReadOnlyAnnotation: "true"})
	}
	if err != nil {
		return fmt.Errorf("the demo's assistants: %w", err)
	}
	return nil
}

func (s *Server) openDemoAssistants(ctx context.Context, dir string) error {
	keys := filepath.Join(dir, "keys")
	if err := os.MkdirAll(keys, demoKeysMode); err != nil {
		return err //nolint:wrapcheck // the caller says what failed
	}
	counter := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: s.ClassNamespace, Name: assistantsConfigMap}}
	if err := s.Kube.Create(ctx, counter); err != nil {
		return err //nolint:wrapcheck // the caller says what failed
	}
	store, err := assist.NewStore(dir, keys, grantCounter{s})
	if err != nil {
		return err //nolint:wrapcheck // the caller says what failed
	}
	key := make([]byte, seal.KeySize)
	_, _ = rand.Read(key) // crypto/rand.Read never fails
	server, err := oauth.New(oauth.Config{Public: s.PublicAddress, Key: key, Store: oauthGrants{s}, Now: s.now, Address: clientAddress})
	if err != nil {
		return err //nolint:wrapcheck // the caller says what failed
	}
	server.Hold(demoConsentID, demoConsentName, demoConsentRedirect)
	s.grants, s.oauth = store, server
	return nil
}

func (s *Server) fillDemoGrantsAndRequests(ctx context.Context) error {
	defer s.grants.SetClock(s.now)
	grants, err := s.fillDemoGrants(ctx, s.grants)
	if err != nil {
		return err
	}
	return s.fillDemoRequests(ctx, s.grants, grants)
}

func (s *Server) demoClock(store *assist.Store, ago time.Duration) time.Time {
	at := s.now().Add(-ago)
	store.SetClock(func() time.Time { return at })
	return at
}

func demoSwitches(c assist.Choice) map[string]assist.State {
	switches := map[string]assist.State{}
	for i := range assist.Actions {
		if a := &assist.Actions[i]; a.Switch {
			switches[a.Name] = c.States[a.Category]
		}
	}
	return switches
}

func (s *Server) fillDemoGrants(ctx context.Context, store *assist.Store) (map[string]string, error) {
	askFirst, routine := demoSwitches(assist.Choices[1]), demoSwitches(assist.Choices[2])
	custom := maps.Clone(askFirst)
	custom["get_kubeconfig"], custom["get_boot_log"] = assist.On, assist.On
	ids := map[string]string{}
	for _, g := range []demoGrant{
		{person: demoUser, name: demoOpsGrant, made: assist.ByKey, switches: askFirst, age: demoKeyAge, life: demoKeyLife},
		{person: demoUser, name: demoDeskGrant, client: demoDeskGrant, made: assist.ByOAuth, switches: custom, age: demoBrowserAge, life: demoBrowserLife},
		{person: demoColleague, name: demoColleagueGrant, made: assist.ByKey, switches: routine, age: demoOtherAge, life: demoOtherLife},
		{person: demoUser, name: "Upgrade helper", made: assist.ByKey, switches: routine, age: demoEndingAge, life: demoEndingLife},
	} {
		added := s.demoClock(store, g.age)
		grant, key, err := store.Add(ctx, &assist.NewGrant{
			Person: g.person, Name: g.name, Made: g.made, Client: g.client,
			PVEToken: g.person + "!" + assistantTokenPrefix + "demo=demo",
			Switches: g.switches, Ends: added.Add(g.life),
		})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", g.name, err)
		}
		ids[g.name] = grant.ID
		switch {
		case g.made == assist.ByOAuth:
			// A grant made in the browser that holds no token is ended as unused.
			err = store.SaveTokens(ctx, grant.ID, json.RawMessage("{}"))
		case g.name == demoOpsGrant:
			s.demoClock(store, demoUsedAgo)
			_, err = store.Authenticate(ctx, key)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", g.name, err)
		}
	}
	return ids, nil
}

func (s *Server) fillDemoRequests(ctx context.Context, store *assist.Store, grants map[string]string) error {
	requests := demoRequests()
	for i := range requests {
		r := &requests[i]
		if err := s.fillDemoRequest(ctx, store, grants[r.grant], r); err != nil {
			return fmt.Errorf("%s: %w", r.action, err)
		}
	}
	return nil
}

func (s *Server) fillDemoRequest(ctx context.Context, store *assist.Store, grant string, r *demoRequest) error {
	if r.preview.Read == nil {
		s.demoClock(store, r.ago)
		_, err := s.AskChange(ctx, grant, r.action, &r.args, r.reason)
		return err
	}
	args, err := r.args.Canonical()
	if err != nil {
		return err //nolint:wrapcheck // the caller names the action
	}
	digest, shown, err := r.preview.digest()
	if err != nil {
		return err
	}
	var clusters []string
	if r.args.Cluster != "" {
		clusters = []string{clusterKey(r.args.Namespace, r.args.Cluster)}
	}
	s.demoClock(store, r.ago)
	q, _, err := store.Submit(ctx, &assist.Request{
		Grant: grant, Action: r.action, Args: args, Reason: r.reason, Clusters: clusters,
		Preview: shown, Digest: digest, NeedsSecret: r.secret, State: assist.Waiting,
	})
	switch {
	case err != nil:
	case r.end == assist.Refused:
		_, err = store.Close(ctx, q.ID, r.end, demoUser, r.note)
	case r.end != "":
		if _, err = store.Claim(ctx, q.ID, demoUser, r.note); err == nil {
			_, err = store.Finish(ctx, q.ID, r.end, r.outcome)
		}
	}
	return err //nolint:wrapcheck // the caller names the action
}
