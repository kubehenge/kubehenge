package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/luthermonson/go-proxmox"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

const outputTail = 1500

type Guests interface {
	Run(ctx context.Context, vmid int64, script string, timeout time.Duration) (string, error)
	Running(ctx context.Context, vmid int64) (bool, error)
}

type NoGuests struct{ Why error }

var _ Guests = NoGuests{}

func (g NoGuests) Run(context.Context, int64, string, time.Duration) (string, error) {
	return "", g.Why
}

func (g NoGuests) Running(context.Context, int64) (bool, error) { return false, g.Why }

type ProxmoxGuests struct {
	Client *proxmox.Client
}

var _ Guests = &ProxmoxGuests{}

func (g *ProxmoxGuests) Running(ctx context.Context, vmid int64) (bool, error) {
	_, running, err := g.locate(ctx, vmid)
	return running, err
}

func (g *ProxmoxGuests) Run(ctx context.Context, vmid int64, script string, timeout time.Duration) (string, error) {
	node, _, err := g.locate(ctx, vmid)
	if err != nil {
		return "", err
	}
	vm, err := g.Client.NodeRef(node).VirtualMachine(ctx, int(vmid))
	if err != nil {
		return "", fmt.Errorf("reading VM %d: %w", vmid, err)
	}
	status, err := pve.GuestExec(ctx, g.Client, vm, []string{"/bin/bash", "-s"}, script, timeout)
	if err != nil {
		return "", fmt.Errorf("VM %d: %w", vmid, err)
	}
	out := status.Output()
	if failure := status.Failure(); failure != "" {
		return out, fmt.Errorf("VM %d: %s: %s", vmid, failure, tail(out, outputTail))
	}
	return out, nil
}

type JobGuests struct {
	Jobs    TokenRunner
	Proxmox *proxmox.Client
}

var _ Guests = &JobGuests{}

type GuestRequest struct {
	VMID    int64         `json:"vmid"`
	Script  string        `json:"script"`
	Timeout time.Duration `json:"timeout"`
}

func (g *JobGuests) Running(ctx context.Context, vmid int64) (bool, error) {
	return (&ProxmoxGuests{Client: g.Proxmox}).Running(ctx, vmid)
}

func (g *JobGuests) Run(ctx context.Context, vmid int64, script string, timeout time.Duration) (string, error) {
	return g.Jobs.Run(ctx, GuestRequest{VMID: vmid, Script: script, Timeout: timeout}, timeout) //nolint:wrapcheck // as ProxmoxGuests gives it, naming the VM
}

func ServeGuestRequest(ctx context.Context, restore *proxmox.Client, raw []byte) (string, error) {
	if out, ok, err := servePermissions(ctx, restore, raw); ok {
		return out, err
	}
	var req GuestRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return "", fmt.Errorf("the request: %w", err)
	}
	if req.VMID <= 0 || req.Timeout <= 0 || req.Timeout > guestStepTimeout {
		return "", fmt.Errorf("the request: VM %d for %s", req.VMID, req.Timeout)
	}
	return (&ProxmoxGuests{Client: restore}).Run(ctx, req.VMID, req.Script, req.Timeout)
}

func (g *ProxmoxGuests) locate(ctx context.Context, vmid int64) (string, bool, error) {
	return locateVM(ctx, g.Client, vmid, pve.ListVMsUncached)
}

type GuestFiles interface {
	ReadFile(ctx context.Context, vmid int64, file string, limit int) (string, bool, error)
	Running(ctx context.Context, vmid int64) (bool, error)
}

type ProxmoxGuestFiles struct {
	Client *proxmox.Client
}

var _ GuestFiles = &ProxmoxGuestFiles{}

func (g *ProxmoxGuestFiles) Running(ctx context.Context, vmid int64) (bool, error) {
	_, running, err := locateVM(ctx, g.Client, vmid, pve.ListVMs)
	return running, err
}

func (g *ProxmoxGuestFiles) ReadFile(ctx context.Context, vmid int64, file string, limit int) (string, bool, error) {
	node, _, err := locateVM(ctx, g.Client, vmid, pve.ListVMs)
	if err != nil {
		return "", false, err
	}
	content, truncated, err := pve.GuestFileRead(ctx, g.Client, node, vmid, file, limit)
	if err != nil {
		return "", false, fmt.Errorf("VM %d: %w", vmid, err)
	}
	return content, truncated, nil
}

func locateVM(ctx context.Context, c *proxmox.Client, vmid int64, list func(context.Context, pve.Reader, any) error) (string, bool, error) {
	var vms []struct {
		VMID   int64  `json:"vmid"`
		Node   string `json:"node"`
		Status string `json:"status"`
	}
	if err := list(ctx, c, &vms); err != nil {
		return "", false, fmt.Errorf("listing the VMs: %w", err)
	}
	for _, vm := range vms {
		if vm.VMID == vmid {
			return vm.Node, vm.Status == guestRunning, nil
		}
	}
	return "", false, fmt.Errorf("VM %d %w", vmid, ErrVMNotListed)
}

var ErrVMNotListed = errors.New("is not there, or not one this token may see")

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "..." + s[len(s)-n:]
}
