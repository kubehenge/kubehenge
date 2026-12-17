package kubehenge_test

import "testing"

func TestKubeadmControlPlaneRollsBeforeCertificatesExpire(t *testing.T) {
	t.Parallel()
	class := renderClass(t, "kubeadm.yaml")
	spec := field(t, class.patched(t, "KubeadmControlPlaneTemplate", variablesOf(t, `{}`)), "spec", "template", "spec", "rollout", "before")
	if got := asMap(t, spec)["certificatesExpiryDays"]; got != float64(60) && got != int64(60) {
		t.Errorf("certificatesExpiryDays = %v (%T), want 60", got, got)
	}
}
