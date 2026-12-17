package kubehenge_test

import (
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

type refreshRule struct {
	Resources     []string `json:"resources"`
	ResourceNames []string `json:"resourceNames"`
}

type refreshMeta struct {
	Name string `json:"name"`
}

type refreshObject struct {
	Kind     string        `json:"kind"`
	Metadata refreshMeta   `json:"metadata"`
	Rules    []refreshRule `json:"rules"`
}

// The controller refreshes the two webhook configurations by the names the chart gives them, and
// is allowed to read and patch just those.
func TestControllerRefreshesTheChartsWebhookConfigurations(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"ValidatingWebhookConfiguration": provisioner.ValidatingWebhookName,
		"MutatingWebhookConfiguration":   provisioner.MutatingWebhookName,
	}
	for _, doc := range controllerDocuments(t) {
		var o refreshObject
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			t.Fatal(err)
		}
		if name, ok := want[o.Kind]; ok {
			if o.Metadata.Name != name {
				t.Errorf("%s is named %q, the controller refreshes %q", o.Kind, o.Metadata.Name, name)
			}
			delete(want, o.Kind)
		}
		for _, r := range o.Rules {
			if len(r.Resources) == 1 && r.Resources[0] == "validatingwebhookconfigurations" {
				if len(r.ResourceNames) != 1 || r.ResourceNames[0] != provisioner.ValidatingWebhookName {
					t.Errorf("validatingwebhookconfigurations rule names %v", r.ResourceNames)
				}
			}
			if len(r.Resources) == 1 && r.Resources[0] == "mutatingwebhookconfigurations" {
				if len(r.ResourceNames) != 1 || r.ResourceNames[0] != provisioner.MutatingWebhookName {
					t.Errorf("mutatingwebhookconfigurations rule names %v", r.ResourceNames)
				}
			}
		}
	}
	for kind := range want {
		t.Errorf("the chart has no %s", kind)
	}
}
