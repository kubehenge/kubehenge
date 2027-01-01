package cli

import (
	"strings"
	"testing"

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
	for _, c := range []struct {
		edit func(*provisioner.Plugin) (string, error)
		held string
		try  string
	}{
		{rollBackPlugin, "1.0.1", ""},
		{unholdPlugin, "", ""},
		{holdPlugin(""), "1.0.1", ""},
		{holdPlugin("1.0.0"), "1.0.0", ""},
		{retryPlugin, "1.0.0", "1.0.2"},
	} {
		said, err := c.edit(p)
		if err != nil || said == "" || p.Spec.Version != c.held || p.Metadata.Annotations[provisioner.PluginTryAnnotation] != c.try {
			t.Fatalf("%q, %v: spec %q, annotations %v", said, err, p.Spec.Version, p.Metadata.Annotations)
		}
	}
	p.Status = provisioner.PluginStatus{Version: "1.0.1", Previous: "1.0.0"}
	if _, err := rollBackPlugin(p); err != nil || p.Spec.Version != "1.0.0" {
		t.Errorf("rolling back a finished rollout: %q, %v", p.Spec.Version, err)
	}
	p.Status = provisioner.PluginStatus{}
	for _, edit := range []func(*provisioner.Plugin) (string, error){rollBackPlugin, retryPlugin, updatePlugin, holdPlugin("")} {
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
	said, err := retryPlugin(p)
	if err != nil || !strings.Contains(said, "1.0.2 replaced it") {
		t.Errorf("said %q, %v", said, err)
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
