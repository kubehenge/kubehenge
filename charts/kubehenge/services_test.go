package kubehenge_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func unmarkedVariables(t *testing.T) map[string]any {
	t.Helper()
	return map[string]any{"cni": "flannel", "network": jsonValue(t, dualNet), "builtin": map[string]any{"cluster": map[string]any{"name": "services"}}}
}

func servicesVariables(t *testing.T) map[string]any {
	t.Helper()
	variables := unmarkedVariables(t)
	variables["servicesHost"] = map[string]any{"registry": map[string]any{"enabled": true}}
	return variables
}

// A patch that reads the mark stays off without it, so an unmarked cluster renders as if there were none.
func TestAClusterWithoutTheServicesMarkIsLeftAsItWas(t *testing.T) {
	t.Parallel()
	for _, file := range everyClass {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			for _, p := range renderClass(t, file).patches {
				text, err := json.Marshal(p)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(text), ".servicesHost") && capiTemplate(t, p.EnabledIf, unmarkedVariables(t)) == "true" {
					t.Errorf("patch %s is on without the mark", p.Name)
				}
			}
		})
	}
}

func TestAServicesClusterOnK3sServesNodePortsOnTheNodeNetworks(t *testing.T) {
	t.Parallel()
	class := renderClass(t, "k3s.yaml")
	const want = "nodeport-addresses=10.0.0.1/24,2001:db8::1/64"
	for _, kind := range []string{"KThreesControlPlaneTemplate", "KThreesConfigTemplate"} {
		if got := fmt.Sprint(class.patched(t, kind, servicesVariables(t))); !strings.Contains(got, want) {
			t.Errorf("%s is without %s: %s", kind, want, got)
		}
		if got := fmt.Sprint(class.patched(t, kind, unmarkedVariables(t))); strings.Contains(got, "nodeport-addresses") {
			t.Errorf("%s of an unmarked cluster sets nodeport-addresses: %s", kind, got)
		}
	}
}

func TestAServicesClusterOnTalosServesNodePortsOnTheNodeNetworks(t *testing.T) {
	t.Parallel()
	class := renderTalosClass(t)
	variables := servicesVariables(t)
	variables["controlPlaneMachine"] = map[string]any{"memoryMiB": 4096}
	i := slices.IndexFunc(class.patches, func(p classPatch) bool { return p.Name == "talos-services-node-ports" })
	if i < 0 {
		t.Fatal("the class has no patch for the node ports")
	}
	got := capiTemplate(t, class.patches[i].Definitions[0].JSONPatches[0].ValueFrom.Template, variables)
	for _, want := range []string{"KubeProxyConfig", "nodePortAddresses", "10.0.0.1/24", "2001:db8::1/64"} {
		if !strings.Contains(got, want) {
			t.Errorf("the patch is without %s: %s", want, got)
		}
	}
}
