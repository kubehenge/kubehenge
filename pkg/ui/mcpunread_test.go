package ui

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

func TestAnUnreadClusterIsNamedAndTheApplianceStillReads(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Approval, "silence_alerts")
	g, key := a.keyed(t)
	session := mcpSession(t, mcpServer(t, a.harness), key)
	kube, ok := a.server.currentKube().(client.WithWatch)
	if !ok {
		t.Fatal("the fake client does not watch")
	}
	a.server.setKube(interceptor.NewClient(kube, interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return errors.New("no answer")
		},
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errors.New("no answer")
		},
	}))
	text, failed := toolText(t, session, "list_clusters", map[string]any{})
	if !failed || !strings.Contains(text, "management cluster does not answer") || !strings.Contains(text, "get_appliance") || strings.Contains(text, "list_templates") {
		t.Errorf("list_clusters: %s", text)
	}
	status, _, err := mcpEndpoint{a.server}.Read(t.Context(), &g, http.MethodGet, "/api/talos/releases", nil)
	if err != nil || status != http.StatusOK {
		t.Errorf("a read of the appliance's own: %d, %v", status, err)
	}
	// Proxmox VE's own refusal is not blamed on the cluster.
	a.server.Accounts = refusingNodes{a.accounts}
	status, raw, err := mcpEndpoint{a.server}.Read(t.Context(), &g, http.MethodGet, "/api/proxmox/nodes", nil)
	if err != nil || status != http.StatusBadGateway || !strings.Contains(string(raw), "Proxmox VE refused") {
		t.Errorf("Proxmox VE's refusal: %d %s, %v", status, raw, err)
	}
	// A cluster that never answers holds a read of the appliance's own only so long.
	a.server.setKube(interceptor.NewClient(kube, interceptor.Funcs{
		List: func(ctx context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) error {
			<-ctx.Done()
			return ctx.Err()
		},
	}))
	bounded, cancel := context.WithTimeout(t.Context(), 2*kubeAnswers)
	defer cancel()
	status, _, err = mcpEndpoint{a.server}.Read(bounded, &g, http.MethodGet, "/api/talos/releases", nil)
	if err != nil || status != http.StatusOK || bounded.Err() != nil {
		t.Errorf("a read while the cluster hangs: %d, %v", status, err)
	}
}

type refusingNodes struct{ *fakeAccounts }

func (refusingNodes) Nodes(context.Context, *pve.Ticket) ([]pve.Node, error) {
	return nil, &pve.APIError{Method: "GET", Path: "/nodes", Status: "500 no quorum"}
}
