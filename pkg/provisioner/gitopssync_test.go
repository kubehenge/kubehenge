package provisioner

import (
	"testing"
	"time"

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
