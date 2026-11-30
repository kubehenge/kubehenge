package cli

import (
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/templates"
	"github.com/spf13/cobra"
)

func TestTemplateCommandsReadTheVMIDRangeFlagBeforeConnecting(t *testing.T) {
	t.Parallel()
	b := &builderFlags{}
	cmd := &cobra.Command{}
	b.add(cmd)
	if cmd.Flags().Lookup("vm-id-range") == nil {
		t.Fatal("the builder has no --vm-id-range flag")
	}
	if err := cmd.Flags().Set("vm-id-range", "2000-1000"); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Flags().Set("node", "pve1"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.connect(cmd, nil); err == nil || !strings.Contains(err.Error(), "--vm-id-range") {
		t.Errorf("connecting with an inverted range: %v", err)
	}
}

func TestTemplateBuildsTakeTheVMIDRangeOfTheirFlag(t *testing.T) {
	t.Parallel()
	b := &builderFlags{vmIDRange: "10000-10999"}
	if err := b.idRange(); err != nil || b.builder.FirstVMID != 10000 || b.builder.LastVMID != 10999 {
		t.Errorf("the range was read as %d-%d, %v", b.builder.FirstVMID, b.builder.LastVMID, err)
	}
	none := &builderFlags{}
	if err := none.idRange(); err != nil || none.builder.LastVMID != 0 {
		t.Errorf("without the flag the builder has %d-%d, %v", none.builder.FirstVMID, none.builder.LastVMID, err)
	}
	for _, bad := range []string{"2000-1000", "99-1000", "10000", "a-b"} {
		if err := (&builderFlags{vmIDRange: bad}).idRange(); err == nil || !strings.Contains(err.Error(), "--vm-id-range") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestNetworkFlagsAreRefusedForBuildsWithoutANetwork(t *testing.T) {
	t.Parallel()
	talos := templates.Talos
	for _, tc := range []struct {
		d       templates.Distribution
		refused bool
	}{{templates.RKE2, true}, {templates.Kubeadm, true}, {talos, false}} {
		for _, flag := range []string{"bridge", "vlan", "build-address", "build-gateway", "build-dns"} {
			b := &builderFlags{}
			cmd := &cobra.Command{}
			b.add(cmd)
			value := "1"
			if err := cmd.Flags().Set(flag, value); err != nil {
				t.Fatal(err)
			}
			err := b.refuseNetwork(cmd, tc.d, templates.NodeOS{})
			if tc.refused != (err != nil) || (err != nil && !strings.Contains(err.Error(), "--"+flag)) {
				t.Errorf("%s with --%s: %v", tc.d, flag, err)
			}
		}
	}
	b := &builderFlags{}
	cmd := &cobra.Command{}
	b.add(cmd)
	if err := b.refuseNetwork(cmd, templates.RKE2, templates.NodeOS{}); err != nil {
		t.Errorf("without a network flag: %v", err)
	}
}
