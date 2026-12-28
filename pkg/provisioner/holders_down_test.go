package provisioner

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestRemoveDoesTheRestWhileAHoldersNodeIsDownOrGone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		members []string
		want    string
	}{
		"down": {[]string{"pve1", "pve2"}, "reading holder VM 100 on node pve2, start the node or abandon the deletion"},
		"gone": {[]string{"pve1"}, "mv /etc/pve/nodes/pve2/qemu-server/100.conf /etc/pve/nodes/<node>/qemu-server/"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFakeHolders(webNames)
			delete(f.vms, 4242)
			f.holder(100, "pve2", 1, webNames)
			f.holder(101, "pve1", 1, webNames)
			f.offline["pve2"], f.members = true, tc.members
			p := holdersProxmox(t, f)

			_, err := p.Remove(context.Background(), webNames, Credentials{}, nil, false)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v, want %q", err, tc.want)
			}
			if len(f.deleted) != 1 || !strings.HasPrefix(f.deleted[0], "101 ") {
				t.Errorf("deleted %v, want the holder on the live node", f.deleted)
			}
		})
	}
}

func TestEmptyHoldersGoWhileAnotherCannotBeRead(t *testing.T) {
	t.Parallel()
	f := newFakeHolders(webNames)
	f.holder(100, "pve2", 0, webNames)
	f.holder(101, "pve1", 0, webNames)
	f.offline["pve2"] = true
	p := holdersProxmox(t, f)

	all, err := p.RemoveEmptyVolumeHolders(context.Background(), webNames)
	if err != nil || all || len(f.deleted) != 1 || !strings.HasPrefix(f.deleted[0], "101 ") {
		t.Errorf("all %v, err %v, deleted %v, want 101 gone and another look later", all, err, f.deleted)
	}
}

func TestATaggedVMThatCannotBeReadIsNeitherRenamedNorDestroyed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFakeHolders(webNames)
	f.holder(100, "pve1", 1, webNames)
	f.vms[100].name = "my-vm"
	f.unreadable = map[int]bool{100: true}
	p := holdersProxmox(t, f)

	if err := p.EnsureVolumeHolders(ctx, webNames, nil); err != nil {
		t.Fatal(err)
	}
	if err := p.removeVolumeHolders(ctx, webNames, nil); err != nil {
		t.Fatal(err)
	}
	if f.vms[100] == nil || f.vms[100].name != "my-vm" || !slices.Equal(f.deleted, nil) {
		t.Errorf("VM 100: %v, deleted %v, want it left alone", f.vms[100], f.deleted)
	}
}
