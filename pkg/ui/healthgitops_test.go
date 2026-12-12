package ui

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// A repository the GitOps engine does not sync is a warning with the engine's message and the docs.
func TestHealthSaysTheRepositoryIsNotSynced(t *testing.T) {
	t.Parallel()
	c := &clusterv1.Cluster{Name: "web", Status: clusterv1.ClusterStatus{Conditions: []metav1.Condition{{
		Type: provisioner.GitOpsNotSyncedCondition, Status: metav1.ConditionTrue, Reason: provisioner.GitOpsSyncFailing, Message: "unknown revision",
	}}}}
	var a attention
	watchAttention(c, &a)
	if len(a) != 1 || a[0].Severity != severityWarning || a[0].What != "Repository not synced" || a[0].Message != "unknown revision" ||
		!strings.HasSuffix(a[0].Docs, "#gitops") {
		t.Errorf("%+v", a)
	}
}
