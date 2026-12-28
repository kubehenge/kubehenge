//go:build integration

package provisioner

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/test/integration"
)

// TestIntegrationStoredValuesLetLaterWritesThrough holds that a value the API server already holds,
// which today's rules refuse, does not refuse a later write of something else.
func TestIntegrationStoredValuesLetLaterWritesThrough(t *testing.T) { //nolint:paralleltest // starts an API server and ends every child process of the binary after it
	c := startDeletionAPI(t)
	ctx := context.Background()
	integration.ApplyClassTemplates(t, c, classNamespace, "kubehenge-k3s", templatesKey)
	integration.WaitReconciled(t, c, classNamespace, "kubehenge-k3s")

	// What an earlier release stored is written while nothing checks it.
	var configurations admissionregistrationv1.ValidatingWebhookConfigurationList
	if err := c.List(ctx, &configurations); err != nil {
		t.Fatal(err)
	}
	restore := map[string][]admissionregistrationv1.ValidatingWebhook{}
	for i := range configurations.Items {
		w := &configurations.Items[i]
		if w.Name != ValidatingWebhookName {
			continue
		}
		restore[w.Name] = w.Webhooks
		w.Webhooks = slices.DeleteFunc(slices.Clone(w.Webhooks), func(h admissionregistrationv1.ValidatingWebhook) bool {
			return slices.ContainsFunc(h.Rules, func(r admissionregistrationv1.RuleWithOperations) bool {
				return slices.Contains(r.Resources, "clusters")
			})
		})
		if err := c.Update(ctx, w); err != nil {
			t.Fatal(err)
		}
	}
	if len(restore) == 0 {
		t.Fatal("no webhook configuration of the chart's")
	}
	const repository = `"repository":{"url":"https://g.example.org/a"}`
	stored := []struct {
		name string
		net  int
		vars map[string]string
	}{
		{"domain", 1, map[string]string{certificatesVariable: `{"enabled":true,"issuer":"ca","domain":"büro.lan"}`}},
		{"secret", 2, map[string]string{gitopsVariable: `{"enabled":true,"auth":"existingSecret","existingSecret":"kubehenge-repository",` + repository + `}`}},
	}
	probe := clusterOf("kubehenge-k3s", "probe", 9, stored[0].vars)
	checked := func(want bool) {
		t.Helper()
		err := wait.PollUntilContextTimeout(ctx, 100*time.Millisecond, 30*time.Second, true, func(ctx context.Context) (bool, error) {
			err := c.Create(ctx, probe.DeepCopy(), client.DryRunAll)
			return (err != nil) == want, nil
		})
		if err != nil {
			t.Fatalf("waiting for the webhook to be %t: %v", want, err)
		}
	}
	checked(false)
	for _, s := range stored {
		if err := c.Create(ctx, clusterOf("kubehenge-k3s", s.name, s.net, s.vars)); err != nil {
			t.Fatalf("storing %s: %v", s.name, err)
		}
	}
	var current admissionregistrationv1.ValidatingWebhookConfiguration
	if err := c.Get(ctx, client.ObjectKey{Name: ValidatingWebhookName}, &current); err != nil {
		t.Fatal(err)
	}
	current.Webhooks = restore[ValidatingWebhookName]
	if err := c.Update(ctx, &current); err != nil {
		t.Fatal(err)
	}
	checked(true)

	// Only the spec's changes and the listed annotations reach the webhook, so this one is stored as
	// written.
	annotated := clusterOf("kubehenge-k3s", "snapshots", 3, nil)
	annotated.Annotations = map[string]string{}
	if err := c.Create(ctx, annotated); err != nil {
		t.Fatal(err)
	}
	if err := c.Patch(ctx, annotated, client.RawPatch(types.MergePatchType,
		[]byte(`{"metadata":{"annotations":{"`+DeleteEtcdSnapshotsAnnotation+`":"false"}}}`))); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"domain", "secret", "snapshots"} {
		cluster := clusterOf("kubehenge-k3s", name, 1, nil)
		cluster.ObjectMeta = metav1.ObjectMeta{Namespace: cluster.Namespace, Name: name}
		err := c.Patch(ctx, cluster, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"topology":{"controlPlane":{"replicas":3}}}}`)))
		if err != nil {
			t.Errorf("a later write to %s: %v", name, err)
		}
	}
	// A stored Secret name hides no fault that comes beside it.
	admins := clusterOf("kubehenge-k3s", "secret", 1, map[string]string{
		gitopsVariable: `{"enabled":true,"admins":["ops"],"auth":"existingSecret","existingSecret":"kubehenge-repository",` + repository + `}`,
	})
	raw, err := json.Marshal(map[string]any{"spec": map[string]any{"topology": map[string]any{"variables": admins.Spec.Topology.Variables}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Patch(ctx, admins, client.RawPatch(types.MergePatchType, raw)); err == nil || !strings.Contains(err.Error(), "need an OIDC provider") {
		t.Errorf("administrators without a provider: %v, want them refused", err)
	}
	// A value that comes now is still refused.
	err = c.Patch(ctx, clusterOf("kubehenge-k3s", "domain", 1, nil), client.RawPatch(types.MergePatchType,
		[]byte(`{"metadata":{"annotations":{"`+DeleteEtcdSnapshotsAnnotation+`":"no"}},"spec":{"topology":{"controlPlane":{"replicas":5}}}}`)))
	if err == nil || !strings.Contains(err.Error(), DeleteEtcdSnapshotsAnnotation) {
		t.Errorf("a new value of the annotation: %v, want it refused", err)
	}
}
