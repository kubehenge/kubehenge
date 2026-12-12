package ui

import (
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func TestWorkloadConnectionFollowsAChangedServer(t *testing.T) {
	t.Parallel()
	one := cluster("default", "one")
	secret := issuerSecret(time.Date(2026, 10, 13, 10, 0, 0, 0, time.UTC))
	h := newHarness(t, one, secret)
	var servers []string
	h.server.ConnectWorkload = func(server string, _ []byte, _ string) (*Workload, error) {
		servers = append(servers, server)
		return &Workload{}, nil
	}
	reach := func() {
		t.Helper()
		if _, _, err := h.server.reach(t.Context(), h.kube, one, provisioner.IdentityHeadlampIssuer); err != nil {
			t.Fatal(err)
		}
	}
	reach()
	reach()
	secret.Data[provisioner.IdentityServerKey] = []byte("https://10.0.0.21:6443")
	if err := h.kube.Update(t.Context(), secret, client.FieldOwner("test")); err != nil {
		t.Fatal(err)
	}
	reach()
	if len(servers) != 2 || servers[1] != "https://10.0.0.21:6443" {
		t.Errorf("connected to %v, want the new server once the endpoint changed under the same token", servers)
	}
}
