package provisioner

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// A repository the engine has failed to sync for 10 minutes is a condition of the Cluster with the
// engine's message, and a synced one takes it off.
func TestGitOpsNotSyncedIsAConditionAfterTenMinutes(t *testing.T) {
	t.Parallel()
	const said = "authentication required: wrong deploy key"
	for _, engine := range []string{argoCD, flux} {
		for _, tc := range []struct {
			name    string
			ready   string
			age     time.Duration
			want    bool
			waiting bool
		}{
			{"11 minutes", "False", 11 * time.Minute, true, false},
			{"5 minutes", "False", 5 * time.Minute, false, true},
			{"synced", "True", time.Hour, false, false},
		} {
			h := newGitOpsHarness(t, `{"enabled":true,"engine":"`+engine+`","auth":"deployKey",`+testKnownHosts+`,"repository":`+testRepository+`}`)
			now := time.Now().UTC().Truncate(time.Second)
			h.r.Now = func() time.Time { return now }
			h.workload.install()
			since := now.Add(-tc.age).Format(time.RFC3339)
			h.run()
			putSyncObjects(h.workload, engine, tc.ready, said, since)
			result := h.run()
			if waiting := result.RequeueAfter == waitInterval; waiting != tc.waiting {
				t.Errorf("%s %s: requeue %v", engine, tc.name, result)
			}
			current := &clusterv1.Cluster{}
			if err := h.kube.Get(t.Context(), client.ObjectKeyFromObject(h.c), current); err != nil {
				t.Fatal(err)
			}
			got := meta.FindStatusCondition(current.Status.Conditions, GitOpsNotSyncedCondition)
			if tc.want && (got == nil || got.Status != metav1.ConditionTrue || got.Message != said) {
				t.Errorf("%s %s: condition %+v", engine, tc.name, got)
			}
			if !tc.want && got != nil {
				t.Errorf("%s %s: condition %+v", engine, tc.name, got)
			}
		}
	}
}

// Without keys given, the host's are read on first use and held. A changed one is named with both
// fingerprints and taken only when the user says so.
func TestAnSSHHostKeyIsReadOnFirstUseAndHeld(t *testing.T) {
	t.Parallel()
	host := newSSHHost(t)
	h := newGitOpsHarness(t, `{"enabled":true,"engine":"flux","auth":"deployKey","repository":{"url":"ssh://git@`+host.address+`/a/b.git"}}`)
	h.workload.install()
	h.run()
	held := h.keys().Data[knownHostsKey]
	first := HostKeyFingerprints(held)
	if len(first) != 1 || first[0] != host.fingerprint() {
		t.Fatalf("held %s", held)
	}

	old := host.fingerprint()
	host.change()
	putSyncObjects(h.workload, flux, "False", "knownhosts: key mismatch", time.Now().UTC().Format(time.RFC3339))
	h.run()
	current := &clusterv1.Cluster{}
	if err := h.kube.Get(t.Context(), client.ObjectKeyFromObject(h.c), current); err != nil {
		t.Fatal(err)
	}
	got := meta.FindStatusCondition(current.Status.Conditions, GitOpsNotSyncedCondition)
	if got == nil || !strings.Contains(got.Message, strings.Fields(old)[1]) || !strings.Contains(got.Message, strings.Fields(host.fingerprint())[1]) {
		t.Fatalf("condition %+v", got)
	}
	if !bytes.Equal(h.keys().Data[knownHostsKey], held) {
		t.Fatal("a changed key is taken unasked")
	}

	offered := HostKeyFingerprints(h.keys().Data[newKnownHostsKey])
	for what, shown := range map[string][]string{"nothing": nil, "another key": {old}} {
		if err := TrustHostKey(t.Context(), h.kube, "team-a", "web", shown); !errors.Is(err, ErrHostKeyOffer) {
			t.Errorf("trusting %s: %v", what, err)
		}
	}
	if !bytes.Equal(h.keys().Data[knownHostsKey], held) {
		t.Fatal("a key not shown is taken")
	}
	if err := TrustHostKey(t.Context(), h.kube, "team-a", "web", offered); err != nil {
		t.Fatal(err)
	}
	h.run()
	if now := HostKeyFingerprints(h.keys().Data[knownHostsKey]); len(now) != 1 || now[0] != host.fingerprint() {
		t.Errorf("after taking the new key: %v", now)
	}
}

// sshHost is a server on loopback with one Ed25519 host key, which change replaces.
type sshHost struct {
	t       *testing.T
	address string
	signer  atomic.Pointer[ssh.Signer]
	// conns counts the connections. The one numbered drop is closed unanswered.
	conns, drop atomic.Int32
}

func newSSHHost(t *testing.T) *sshHost {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	h := &sshHost{t: t, address: listener.Addr().String()}
	h.change()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			number := h.conns.Add(1)
			go func() {
				defer func() { _ = conn.Close() }()
				if number == h.drop.Load() {
					return
				}
				config := &ssh.ServerConfig{NoClientAuth: true}
				config.AddHostKey(*h.signer.Load())
				if sc, _, _, serveErr := ssh.NewServerConn(conn, config); serveErr == nil {
					_ = sc.Close()
				}
			}()
		}
	}()
	return h
}

func (h *sshHost) change() {
	h.t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		h.t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		h.t.Fatal(err)
	}
	h.signer.Store(&signer)
}

func (h *sshHost) fingerprint() string {
	key := (*h.signer.Load()).PublicKey()
	return key.Type() + " " + ssh.FingerprintSHA256(key)
}

func putSyncObjects(w *gitOpsWorkload, engine, ready, message, since string) {
	obj := func(gvkKind, group, ns, name string, conds []any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			apiVersionKey: group, "kind": gvkKind,
			"metadata": map[string]any{"name": name, "namespace": ns},
			"status":   map[string]any{"conditions": conds},
		}}
	}
	if engine == argoCD {
		var conds []any
		if ready == "False" {
			conds = []any{map[string]any{"type": "ComparisonError", "message": message, "lastTransitionTime": since}}
		}
		w.put(obj("Application", "argoproj.io/v1alpha1", argoCDNamespace, bootstrapApplication, conds))
		return
	}
	w.put(obj("GitRepository", "source.toolkit.fluxcd.io/v1", fluxNamespace, fluxSyncName,
		[]any{map[string]any{"type": "Ready", "status": ready, "message": message, "lastTransitionTime": since}}))
	w.put(obj("Kustomization", "kustomize.toolkit.fluxcd.io/v1", fluxNamespace, fluxSyncName,
		[]any{map[string]any{"type": "Ready", "status": "True", "lastTransitionTime": since}}))
}
