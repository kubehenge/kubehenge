package ui

import (
	"testing"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

func TestViewBracketsAnIPv6Endpoint(t *testing.T) {
	t.Parallel()
	for host, want := range map[string]string{"10.0.0.5": "10.0.0.5:6443", "2001:db8::10": "[2001:db8::10]:6443"} {
		c := &clusterv1.Cluster{}
		c.Spec.ControlPlaneEndpoint = clusterv1.APIEndpoint{Host: host, Port: 6443}
		if got := viewOfCluster(c).Endpoint; got != want {
			t.Errorf("%s: shown as %s, want %s", host, got, want)
		}
	}
}
