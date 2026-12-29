package appliance

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

// A release a killed run left mid-install or mid-upgrade is cleared, and everything else stays.
func TestApplyClearsReleasesAKilledRunLeft(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	record := func(name, release, status string) *corev1.Secret {
		return &corev1.Secret{Name: name, Namespace: "ns", Labels: map[string]string{"owner": "helm", "name": release, "status": status}}
	}
	kube := fake.NewClientset(
		record("new.v1", "new", "pending-install"),
		record("old.v1", "old", "deployed"),
		record("old.v2", "old", "pending-upgrade"),
		record("other.v1", "other", "pending-install"),
	)
	a.ManagementClient = func([]byte) (kubernetes.Interface, error) { return kube, nil }
	release := func(name string, actions ...string) map[string]any {
		return map[string]any{"type": "helm_release", "change": map[string]any{
			"actions": actions, "after": map[string]any{"name": name, "namespace": "ns"},
		}}
	}
	for file, content := range map[string]any{
		"plan.json": map[string]any{"resource_changes": []any{release("new", "create"), release("old", "update")}},
		"pulled-state.json": map[string]any{"resources": []any{map[string]any{
			"type": "talos_cluster_kubeconfig", "instances": []any{map[string]any{"attributes": map[string]any{"kubeconfig_raw": "admin"}}},
		}}},
	} {
		raw, err := json.Marshal(content)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(a.Dir, file), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if j := applyWith(t, a, "pve1"); j.State != StateSucceeded {
		t.Fatalf("apply: %+v", j)
	}
	left, err := kube.CoreV1().Secrets("ns").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(left.Items))
	for i := range left.Items {
		names = append(names, left.Items[i].Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"old.v1", "other.v1"}) {
		t.Fatalf("records left %v", names)
	}
}
