package kubehenge_test

import (
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

type policyRule struct {
	Resources     []string `json:"resources"`
	ResourceNames []string `json:"resourceNames"`
	Verbs         []string `json:"verbs"`
}

type policyMeta struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

type policyRole struct {
	Kind  string       `json:"kind"`
	Rules []policyRule `json:"rules"`
	Meta  policyMeta   `json:"metadata"`
}

// The controller's cache lists and watches the admission policy's ConfigMap in the autoscaler
// namespace, and a cache that is forbidden to never syncs, which has the controller exit.
func TestControllerMayWatchTheAutoscalerPolicy(t *testing.T) {
	t.Parallel()
	for doc := range strings.SplitSeq(helmTemplate(t, "templates/autoscaler.yaml"), "\n---") {
		var r policyRole
		if err := yaml.Unmarshal([]byte(doc), &r); err != nil {
			t.Fatal(err)
		}
		if r.Kind != "Role" || r.Meta.Name != "kubehenge-controller" {
			continue
		}
		for _, rule := range r.Rules {
			if slices.Contains(rule.Resources, "configmaps") && slices.Equal(rule.ResourceNames, []string{provisioner.AutoscalerPolicy}) &&
				slices.Contains(rule.Verbs, "list") && slices.Contains(rule.Verbs, "watch") {
				return
			}
		}
		t.Fatalf("the controller's role in %s cannot list and watch the ConfigMap %s", r.Meta.Namespace, provisioner.AutoscalerPolicy)
	}
	t.Fatal("the chart has no controller role in the autoscaler namespace")
}
