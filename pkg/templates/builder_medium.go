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

const noNetwork = "network:\n  config: disabled\n"

func (r *Recipe) drives() string {
	if r.Medium != nil {
		return bakeDevice + "," + mediumDevice
	}
	return bakeDevice + ",net0"
}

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

func mediumName(vm *proxmox.VirtualMachine) string { return fmt.Sprintf(mediumFormat, vm.VMID) }

func attachMedium(ctx context.Context, node *proxmox.Node, vm *proxmox.VirtualMachine, isoStorage string, recipe *Recipe) error {
	if recipe.Medium == nil {
		return nil
	}
	storage := node.StorageRef(isoStorage)
	name := mediumName(vm)
	task, err := uploadISO(storage, recipe.mediumISO, name)
	if err = waitTask(ctx, task, err, transferTimeout); err != nil {
		return fmt.Errorf("uploading the medium: %w", err)
	}
	task, err = vm.Config(ctx, proxmox.VirtualMachineOption{Name: mediumDevice, Value: storage.Name + ":iso/" + name + ",media=cdrom"})
	if err = waitTask(ctx, task, err, configTimeout); err != nil {
		return fmt.Errorf("attaching the medium: %w", err)
	}
	return nil
}

func (b *Builder) removeMedium(ctx context.Context, node *proxmox.Node, vm *proxmox.VirtualMachine, isoStorage string) {
	if err := deleteVolume(ctx, node.StorageRef(isoStorage), isoStorage+":iso/"+mediumName(vm)); err != nil {
		b.logf("could not remove the medium: %v", err)
	}
}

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
