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
	if !failed || !strings.Contains(text, "management cluster does not answer") || !strings.Contains(text, "get_appliance") {
		t.Errorf("list_clusters: %s", text)
	}
	status, _, err := mcpEndpoint{a.server}.Read(t.Context(), &g, http.MethodGet, "/api/talos/releases", nil)
	if err != nil || status != http.StatusOK {
		t.Errorf("a read of the appliance's own: %d, %v", status, err)
	}
}
