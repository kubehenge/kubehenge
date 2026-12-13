package provisioner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luthermonson/go-proxmox"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestProxmoxReachRecordsTheNodesThatDoNotAnswerForwardedCalls(t *testing.T) {
	t.Parallel()
	_, p := newForwardingPVE(t, map[string]string{"pve1": "ok", "pve2": "596"})
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).Build()
	if _, err := p.OnlineNodes(t.Context()); err != nil {
		t.Fatal(err)
	}
	r := &ProxmoxReach{Reader: kube, Client: kube, Namespace: "kubehenge-system", Proxmox: p.Client, Interval: time.Minute, Unreachable: p.Unreachable}
	if err := r.publish(t.Context()); err != nil {
		t.Fatal(err)
	}
	cm := &corev1.ConfigMap{}
	if err := kube.Get(t.Context(), client.ObjectKey{Namespace: "kubehenge-system", Name: ProxmoxReachName}, cm); err != nil {
		t.Fatal(err)
	}
	got, err := ParseReachability(cm)
	if err != nil || len(got.Unreachable) != 1 || got.Unreachable[0].Node != "pve2" || !strings.HasPrefix(got.Unreachable[0].Reason, "HTTP 596") {
		t.Errorf("recorded %+v, %v; want pve2 with its 596", got, err)
	}
}

func TestProxmoxReachRecordsAClusterWithoutQuorum(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		status string
		want   bool
	}{
		"no quorum":   {`[{"type":"cluster","name":"lab","quorate":0},{"type":"node","name":"pve1","local":1}]`, true},
		"quorate":     {`[{"type":"cluster","name":"lab","quorate":1}]`, false},
		"single host": {`[{"type":"node","name":"pve1","local":1}]`, false},
		"unreadable":  {"", false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api2/json/version":
					_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"version": "9.0.3"}})
				case r.URL.Path == "/api2/json/cluster/status" && tc.status != "":
					_, _ = w.Write([]byte(`{"data":` + tc.status + `}`))
				default:
					http.Error(w, "no", http.StatusInternalServerError)
				}
			}))
			t.Cleanup(srv.Close)
			scheme := runtime.NewScheme()
			if err := corev1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			kube := fake.NewClientBuilder().WithScheme(scheme).Build()
			r := &ProxmoxReach{Reader: kube, Client: kube, Namespace: "kubehenge-system", Proxmox: proxmox.NewClient(srv.URL + "/api2/json"), Interval: time.Minute}
			if err := r.publish(t.Context()); err != nil {
				t.Fatal(err)
			}
			cm := &corev1.ConfigMap{}
			if err := kube.Get(t.Context(), client.ObjectKey{Namespace: "kubehenge-system", Name: ProxmoxReachName}, cm); err != nil {
				t.Fatal(err)
			}
			got, err := ParseReachability(cm)
			if err != nil || got.NoQuorum != tc.want {
				t.Errorf("recorded %+v, %v; want NoQuorum %v", got, err, tc.want)
			}
		})
	}
}

func TestProxmoxReachRecordsWhetherProxmoxVEAnswers(t *testing.T) {
	t.Parallel()
	var down atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() || r.URL.Path != "/api2/json/version" {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"version": "9.0.3"}}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).Build()
	noon := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	r := &ProxmoxReach{Reader: kube, Client: kube, Namespace: "kubehenge-system", Proxmox: proxmox.NewClient(srv.URL + "/api2/json"), Interval: time.Minute, Now: func() time.Time { return noon }}
	ctx := context.Background()
	recorded := func() Reachability {
		t.Helper()
		cm := &corev1.ConfigMap{}
		if err := kube.Get(ctx, client.ObjectKey{Namespace: "kubehenge-system", Name: ProxmoxReachName}, cm); err != nil {
			t.Fatal(err)
		}
		got, err := ParseReachability(cm)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	if err := r.publish(ctx); err != nil {
		t.Fatal(err)
	}
	if got := recorded(); !got.OK || got.Error != "" || !got.Checked.Equal(noon) {
		t.Fatalf("answering API recorded as %+v", got)
	}

	down.Store(true)
	if err := r.publish(ctx); err != nil {
		t.Fatal(err)
	}
	if got := recorded(); got.OK || got.Error == "" {
		t.Fatalf("failing API recorded as %+v, want the error", got)
	}
	// A name nothing resolves is the case the check exists for.
	srv.Close()
	if err := r.publish(ctx); err != nil {
		t.Fatal(err)
	}
	if got := recorded(); got.OK || !strings.Contains(got.Error, "/api2/json/version") {
		t.Fatalf("unreachable API recorded as %+v, want the error naming the address", got)
	}
}
