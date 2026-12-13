package provisioner

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// The default certificate that cert-manager has not made ready for 10 minutes is a condition of
// the Cluster with cert-manager's message, and a ready one takes it off.
func TestDefaultCertificateNotIssuedIsAConditionAfterTenMinutes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	const said = "Issuing certificate as Secret does not exist: the DNS token has no edit rights"
	for _, tc := range []struct {
		name    string
		status  string
		age     time.Duration
		want    bool
		waiting bool
	}{
		{"11 minutes", "False", 11 * time.Minute, true, false},
		{"5 minutes", "False", 5 * time.Minute, false, true},
		{"ready", "True", time.Hour, false, false},
	} {
		c := certificatesCluster(`{"enabled": true, "issuer": "ca", "domain": "lab.example.org"}`)
		r, kube := newReconciler(t, &fakeCloud{}, c)
		r.Now = func() time.Time { return now }
		workload := newCertWorkload(t)
		workload.installed = true
		r.Remotes = &Remotes{byCluster: map[string]remote{remoteKey(c): {client: workload, until: now.Add(time.Hour)}}}
		certs, err := CertificatesOf(c)
		if err != nil {
			t.Fatal(err)
		}
		cert := &unstructured.Unstructured{Object: map[string]any{
			apiVersionKey: certManagerAPI, "kind": certificateKind,
			"metadata": map[string]any{"name": ingressIssuer, "namespace": metav1.NamespaceSystem},
			"status": map[string]any{"conditions": []any{map[string]any{
				"type": "Ready", "status": tc.status, "message": said, "lastTransitionTime": now.Add(-tc.age).Format(time.RFC3339),
			}}},
		}}
		if err = workload.Create(ctx, cert); err != nil {
			t.Fatal(err)
		}
		waiting, err := r.reconcileCertificates(ctx, c, &certs)
		if err != nil || waiting != tc.waiting {
			t.Fatalf("%s: waiting %v, %v", tc.name, waiting, err)
		}
		if err = kube.Get(ctx, client.ObjectKeyFromObject(c), c); err != nil {
			t.Fatal(err)
		}
		got := meta.FindStatusCondition(c.Status.Conditions, IngressCertificateNotReadyCondition)
		if tc.want && (got == nil || got.Status != metav1.ConditionTrue || got.Message != said) {
			t.Errorf("%s: condition %+v", tc.name, got)
		}
		if !tc.want && got != nil {
			t.Errorf("%s: condition %+v", tc.name, got)
		}
		if tc.want {
			cert.Object["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
			if err = workload.Update(ctx, cert); err != nil {
				t.Fatal(err)
			}
			if _, err = r.reconcileCertificates(ctx, c, &certs); err != nil {
				t.Fatal(err)
			}
			if err = kube.Get(ctx, client.ObjectKeyFromObject(c), c); err != nil {
				t.Fatal(err)
			}
			if meta.FindStatusCondition(c.Status.Conditions, IngressCertificateNotReadyCondition) != nil {
				t.Errorf("%s: condition stays once ready", tc.name)
			}
		}
	}
}
