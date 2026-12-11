package kubehenge_test

import (
	"strings"
	"testing"
)

// The controller reads the Proxmox VE CA and its token once, so the hash the module passes in is
// on its pod and nothing else is.
func TestControllerPodCarriesTheProxmoxTrustHash(t *testing.T) {
	t.Parallel()
	const annotation = "kubehenge.dev/proxmox-trust"
	with := helmTemplateWith(t, "templates/controller.yaml", map[string]any{"proxmox": map[string]any{"trustHash": "0123abcd"}})
	if !strings.Contains(with, annotation+": \"0123abcd\"") {
		t.Errorf("the controller's pod lacks the trust hash:\n%s", with)
	}
	without := helmTemplateWith(t, "templates/controller.yaml", map[string]any{})
	if strings.Contains(without, annotation) {
		t.Error("the controller's pod carries a trust hash nobody passed")
	}
}
