package templates

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/luthermonson/go-proxmox"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

const (
	BootLogFile     = "/var/log/kubehenge/boot.log"
	BootLogMark     = "--- kubehenge boot log: "
	CloudInitOutput = "/var/log/cloud-init-output.log"
	BootLogRead     = 2 << 20
)

const bootLogUnit = "kubehenge-boot-log.timer"

func (b *Builder) checkBootLog(ctx context.Context, vm *proxmox.VirtualMachine) error {
	const largest = 999999999
	if vm.VMID > largest {
		return fmt.Errorf("VM ID %d is outside Proxmox VE's range", vm.VMID)
	}
	id := int64(vm.VMID)
	log, _, err := pve.GuestFileRead(ctx, b.Client, vm.Node, id, BootLogFile, BootLogRead)
	if err != nil {
		return fmt.Errorf("the node's boot log: %w", err)
	}
	if !strings.Contains(log, BootLogMark+"journal of cloud-init\n") {
		return errors.New("the node's boot log holds no journal of cloud-init")
	}
	if _, _, err := pve.GuestFileRead(ctx, b.Client, vm.Node, id, CloudInitOutput, 1); err != nil {
		return fmt.Errorf("cloud-init's output: %w", err)
	}
	b.logf("VM %d hands out its boot log and cloud-init's output through the guest agent", vm.VMID)
	return nil
}
