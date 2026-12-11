package kubehenge_test

import (
	"strings"
	"testing"
)

// dnsServersAnnotation carries the cluster's DNS servers on a machine template, since capmox
// renders them into a node's network configuration only as it creates the VM.
const dnsServersAnnotation = "kubehenge.dev/dns-servers"

// A change of network.dnsServers changes the machine template, as an MTU does, so that it replaces
// the nodes of every distribution.
func TestDNSServersRollTheNodes(t *testing.T) {
	t.Parallel()
	for _, file := range everyClass {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			class := renderClass(t, file)
			annotation := func(servers string) any {
				vars := variablesOf(t, `{"builtin": {"cluster": {"name": "dev", "namespace": "n", "network": {"pods": ["10.244.0.0/16"]}}},
					"controlPlaneEndpoint": "10.0.0.5", "network": {"bridge": "vmbr0", "dnsServers": `+servers+`}}`)
				return asMap(t, field(t, class.patched(t, "ProxmoxMachineTemplate", vars), "spec", "template", "metadata", "annotations"))[dnsServersAnnotation]
			}
			one, two := annotation(`["10.0.0.1"]`), annotation(`["10.0.0.1", "2001:db8::1"]`)
			if one != `["10.0.0.1"]` || two != `["10.0.0.1","2001:db8::1"]` {
				t.Errorf("annotations = %v and %v", one, two)
			}
		})
	}
}

// With a name prefix, Talos takes its host name from the VM's metadata, which carries the prefixed
// name as on the other distributions, and no template pins it to the infrastructure's name.
func TestTalosHostNameFollowsTheNamePrefix(t *testing.T) {
	t.Parallel()
	class := renderClass(t, "talos.yaml")
	vars := variablesOf(t, `{"builtin": {"cluster": {"name": "dev", "namespace": "n", "network": {"pods": ["10.244.0.0/16"]}}},
		"controlPlaneEndpoint": "10.0.0.5", "nodeNamePrefix": "kh-dev", "network": `+ipv4Net+`}`)
	got := asMap(t, field(t, class.patched(t, "ProxmoxMachineTemplate", vars), "spec", "template", "metadata", "annotations"))[namePrefixAnnotation]
	if got != "kh-dev" {
		t.Errorf("prefix = %v, want kh-dev", got)
	}
	for _, kind := range []string{"TalosConfigTemplate", "TalosControlPlaneTemplate"} {
		tpl, ok := class.templates[kind]
		if !ok {
			t.Fatalf("no %s in %v", kind, class.templates)
		}
		if text := asJSON(t, tpl); strings.Contains(text, "InfrastructureName") || strings.Contains(text, "MachineName") {
			t.Errorf("%s pins the host name: %s", kind, text)
		}
	}
}
