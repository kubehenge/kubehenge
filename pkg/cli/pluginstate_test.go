package cli

import (
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func TestPluginHoldRollBackAndRetry(t *testing.T) {
	t.Parallel()
	p := &provisioner.Plugin{}
	p.Metadata.Name = "kubehenge.headlamp"
	p.Status = provisioner.PluginStatus{
		Version: "1.0.1", Previous: "1.0.0", Candidate: "1.0.2", Step: provisioner.PluginStepHeld,
		Held: []provisioner.PluginHold{{Version: "1.0.2", Cluster: "default/a", Release: "headlamp", Reason: "x"}},
	}
	kube := fake.NewClientBuilder().Build()
	for _, c := range []struct {
		edit provisioner.PluginEdit
		held string
		try  string
	}{
		{provisioner.RollBackPlugin, "1.0.1", ""},
		{provisioner.UnholdPlugin, "", ""},
		{provisioner.HoldPlugin(t.Context(), kube, ""), "1.0.1", ""},
		{provisioner.HoldPlugin(t.Context(), kube, "1.0.0"), "1.0.0", ""},
		{provisioner.UnholdPlugin, "", ""},
		{provisioner.RetryPlugin, "", "1.0.2"},
	} {
		said, err := c.edit(p)
		if err != nil || said == "" || p.Spec.Version != c.held || p.Metadata.Annotations[provisioner.PluginTryAnnotation] != c.try {
			t.Fatalf("%q, %v: spec %q, annotations %v", said, err, p.Spec.Version, p.Metadata.Annotations)
		}
	}
	p.Status = provisioner.PluginStatus{Version: "1.0.1", Previous: "1.0.0"}
	if _, err := provisioner.RollBackPlugin(p); err != nil || p.Spec.Version != "1.0.0" {
		t.Errorf("rolling back a finished rollout: %q, %v", p.Spec.Version, err)
	}
	p.Status = provisioner.PluginStatus{}
	for _, edit := range []provisioner.PluginEdit{provisioner.RollBackPlugin, provisioner.RetryPlugin, provisioner.UpdatePlugin, provisioner.HoldPlugin(t.Context(), kube, "")} {
		if said, err := edit(p); err == nil {
			t.Errorf("a plugin with nothing to act on: %s", said)
		}
	}
}

func TestPluginRetryOfAReplacedVersionSaysSo(t *testing.T) {
	t.Parallel()
	p := &provisioner.Plugin{}
	p.Metadata.Name = "kubehenge.headlamp"
	p.Status = provisioner.PluginStatus{
		Version: "1.0.0", Candidate: "1.0.2", Step: provisioner.PluginStepFirst,
		Held: []provisioner.PluginHold{{Version: "1.0.1", Cluster: "default/a", Release: "headlamp", Reason: "x"}},
	}
	said, err := provisioner.RetryPlugin(p)
	if err != nil || !strings.Contains(said, "1.0.2 replaced it") {
		t.Errorf("said %q, %v", said, err)
	}
}

func TestPluginRetryTakesTheNewestStoppedVersion(t *testing.T) {
	t.Parallel()
	p := &provisioner.Plugin{}
	p.Metadata.Name = "kubehenge.headlamp"
	p.Status = provisioner.PluginStatus{
		Version: "1.0.0",
		Held: []provisioner.PluginHold{
			{Version: "1.10.0", Cluster: "default/a", Release: "headlamp", Reason: "x"},
			{Version: "1.9.0", Cluster: "default/a", Release: "headlamp", Reason: "x"},
		},
	}
	if _, err := provisioner.RetryPlugin(p); err != nil || p.Metadata.Annotations[provisioner.PluginTryAnnotation] != "1.10.0" {
		t.Errorf("annotations %v, %v", p.Metadata.Annotations, err)
	}
}

func TestPluginListShowsTheStep(t *testing.T) {
	t.Parallel()
	p := &provisioner.Plugin{}
	p.Metadata.Name = "kubehenge.headlamp"
	p.Status = provisioner.PluginStatus{Version: "1.0.0", Candidate: "1.0.1", Step: provisioner.PluginStepFirst, FirstCluster: "default/a"}
	var out strings.Builder
	if err := listPlugins(&out, []*provisioner.Plugin{p}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "trying 1.0.1 on default/a") {
		t.Errorf("list: %s", out.String())
	}
}
