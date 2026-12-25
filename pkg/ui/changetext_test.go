package ui

import (
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func TestChangeTextNamesOldAndNewValues(t *testing.T) {
	t.Parallel()
	with := func(name, value, maximum string) *clusterv1.Cluster {
		c := cluster("default", "one")
		c.Spec.Topology.Variables = []clusterv1.ClusterVariable{{Name: name, Value: apiextensionsv1.JSON{Raw: []byte(value)}}}
		c.Spec.Topology.Workers.MachineDeployments[0].Metadata.Annotations = map[string]string{
			provisioner.AutoscalerMinAnnotation: "1", provisioner.AutoscalerMaxAnnotation: maximum,
		}
		return c
	}
	paused := cluster("default", "one")
	paused.Spec.Paused = new(true)
	for _, test := range []struct {
		setting       string
		before, after *clusterv1.Cluster
		want          string
	}{
		{
			"backups", with("backups", `{"enabled":false}`, "3"), with("backups", `{"enabled":true,"target":"store"}`, "3"),
			"backups off to on and target none to store",
		},
		{
			"registry", with("registry", `{"password":"old"}`, "3"), with("registry", `{"password":"new"}`, "3"),
			"registry password changed",
		},
		{
			"proxy", with("proxy", `{}`, "3"), with("proxy", `{"url":"http://me:pw@proxy.example.org"}`, "3"),
			"proxy url changed",
		},
		{"autoscaling", with("x", `1`, "3"), with("x", `1`, "5"), "autoscaling workers 1-3 to 1-5"},
		{"paused", cluster("default", "one"), paused, "paused off to on"},
	} {
		if got := changeText(&changed{before: test.before, c: test.after}, test.setting); got != test.want {
			t.Errorf("%s = %q, want %q", test.setting, got, test.want)
		}
	}
}
