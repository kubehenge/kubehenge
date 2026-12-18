package templates

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/luthermonson/go-proxmox"
)

// noNetwork is the seed's network-config of a VM with no network device, which has cloud-init leave
// the network alone rather than look for a device to ask DHCP on.
const noNetwork = "network:\n  config: disabled\n"

// drives are the devices of the bake's VM besides the template's disk, which the bake removes at its
// end: the seed's, and the medium's or the network's.
func (r *Recipe) drives() string {
	if r.Medium != nil {
		return bakeDevice + "," + mediumDevice
	}
	return bakeDevice + ",net0"
}

// makeMedium downloads and checks what the recipe's medium holds and packs it into an image on the
// builder's disk. The returned function removes it again, and a failed build removes it itself.
func (b *Builder) makeMedium(ctx context.Context, recipe *Recipe) (func(), error) {
	if recipe == nil || recipe.Medium == nil {
		return func() {}, nil
	}
	dir, err := os.MkdirTemp("", mediumTempPrefix+"*")
	if err != nil {
		return nil, fmt.Errorf("making the medium's folder: %w", err)
	}
	done := func() { _ = os.RemoveAll(dir) }
	iso := filepath.Join(dir, "medium.iso")
	b.logf("making the medium the VM installs from")
	build := b.Sources.BuildMedium
	if b.buildMedium != nil {
		build = b.buildMedium
	}
	if err = build(withLog(ctx, b.logf), recipe.Medium, iso); err != nil {
		done()
		return nil, fmt.Errorf("making the medium: %w", err)
	}
	recipe.mediumISO = iso
	return done, nil
}

// mediumName is the medium's image in the ISO storage, named after the VM it belongs to.
func mediumName(vm *proxmox.VirtualMachine) string { return fmt.Sprintf(mediumFormat, vm.VMID) }

// attachMedium uploads the medium and attaches it to vm as a CD-ROM.
func attachMedium(ctx context.Context, node *proxmox.Node, vm *proxmox.VirtualMachine, isoStorage string, recipe *Recipe) error {
	if recipe.Medium == nil {
		return nil
	}
	storage := node.StorageRef(isoStorage)
	name := mediumName(vm)
	// No checksum, as with the seed (attachSeed).
	task, err := storage.UploadWithName("iso", recipe.mediumISO, name)
	if err = waitTask(ctx, task, err, transferTimeout); err != nil {
		return fmt.Errorf("uploading the medium: %w", err)
	}
	task, err = vm.Config(ctx, proxmox.VirtualMachineOption{Name: mediumDevice, Value: storage.Name + ":iso/" + name + ",media=cdrom"})
	if err = waitTask(ctx, task, err, configTimeout); err != nil {
		return fmt.Errorf("attaching the medium: %w", err)
	}
	return nil
}

// removeMedium deletes the VM's medium from its storage, if it has one.
func (b *Builder) removeMedium(ctx context.Context, node *proxmox.Node, vm *proxmox.VirtualMachine, isoStorage string) {
	if err := deleteVolume(ctx, node.StorageRef(isoStorage), isoStorage+":iso/"+mediumName(vm)); err != nil {
		b.logf("could not remove the medium: %v", err)
	}
}

// sweepMedia removes the folders of media that a runner which died left on its disk, those older
// than olderThan: a build that is still under way is younger.
func sweepMedia(olderThan time.Duration, now time.Time) {
	found, err := filepath.Glob(filepath.Join(os.TempDir(), mediumTempPrefix+"*"))
	if err != nil {
		return
	}
	for _, f := range found {
		if info, err := os.Stat(f); err == nil && info.IsDir() && now.Sub(info.ModTime()) >= olderThan && strings.HasPrefix(filepath.Base(f), mediumTempPrefix) {
			_ = os.RemoveAll(f)
		}
	}
}

// importImage downloads the image into the import storage. The returned function removes it again:
// the template owns a copy of the disk, so the download is only needed while creating it.
func (b *Builder) importImage(ctx context.Context, node *proxmox.Node, image Resolved) (string, func(), error) {
	importStorage := node.StorageRef(b.ImportStorage)
	if err := importStorage.Ping(ctx); err != nil {
		return "", nil, fmt.Errorf("reading storage %s: %w", b.ImportStorage, err)
	}
	volume := fmt.Sprintf("%s:import/%s", b.ImportStorage, image.FileName)
	if err := b.download(ctx, importStorage, image, volume); err != nil {
		return "", nil, err
	}
	return volume, func() {
		if derr := deleteVolume(context.WithoutCancel(ctx), importStorage, volume); derr != nil {
			b.logf("could not remove %s: %v", volume, derr)
		}
	}, nil
}
