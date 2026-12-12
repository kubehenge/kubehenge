package ui

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// A default certificate cert-manager does not issue is a warning with its reason and the docs.
func TestHealthSaysTheDefaultCertificateIsNotIssued(t *testing.T) {
	t.Parallel()
	c := &clusterv1.Cluster{Name: "web", Status: clusterv1.ClusterStatus{Conditions: []metav1.Condition{{
		Type: provisioner.IngressCertificateNotReadyCondition, Status: metav1.ConditionTrue, Reason: provisioner.IngressCertificateNotIssued, Message: "rate limited",
	}}}}
	var a attention
	watchAttention(c, &a)
	if len(a) != 1 || a[0].Severity != severityWarning || a[0].What != "Certificate not issued" || a[0].Message != "rate limited" ||
		!strings.HasSuffix(a[0].Docs, "#the-default-certificate-is-not-issued") {
		t.Errorf("%+v", a)
	}
}
