package ui

import "github.com/kubehenge/kubehenge/pkg/pve"

// vmRunning is Proxmox VE's status of a VM that is on.
const vmRunning = "running"

// usageView is what VMs use of what they have. CPU and Cores count cores, the rest bytes.
type usageView struct {
	CPU       float64 `json:"cpu"`
	Cores     float64 `json:"cores"`
	Memory    int64   `json:"memory"`
	MaxMemory int64   `json:"maxMemory"`
	Disk      int64   `json:"disk"`
}

// usageOf sums the VMs, a stopped one with what it has and no use. It is nil, for unknown, without a
// VM or while one's node does not report.
func usageOf(vms []pve.Member) *usageView {
	var sum usageView
	counted := false
	for i := range vms {
		m := &vms[i]
		if m.Template == 1 {
			continue
		}
		if m.Status == pve.StatusUnknown {
			return nil
		}
		counted = true
		sum.Cores += m.Cores
		sum.MaxMemory += m.MaxMem
		sum.Disk += m.MaxDisk
		if m.Status == vmRunning {
			sum.CPU += m.CPU * m.Cores
			sum.Memory += m.Memory
		}
	}
	if !counted {
		return nil
	}
	return &sum
}
