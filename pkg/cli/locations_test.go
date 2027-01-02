package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/luthermonson/go-proxmox"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

func TestAnUnusableExtraTokenSwitchesOffOnlyItsFunction(t *testing.T) {
	t.Parallel()
	a := provisioner.LocationAccess{Location: &provisioner.Location{ID: "berlin"}}
	a.Location.Spec.HA, a.Location.Spec.EtcdRestore = true, true
	connect := func(token string) (*proxmox.Client, error) { return pve.Connect(a.Config(token)) }
	r := &provisioner.HAReconciler{}
	setHA(r, a, connect)
	if r.HA != nil || !strings.Contains(r.Off, "location-berlin.ha") {
		t.Errorf("HA %v, off %q", r.HA, r.Off)
	}
	_, err := guestsOf(a, connect, nil).Running(context.Background(), 101)
	if err == nil || !strings.Contains(err.Error(), "location-berlin.restore") {
		t.Errorf("restore: %v", err)
	}
}
