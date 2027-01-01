package ui

import "github.com/kubehenge/kubehenge/pkg/pve"

const vmRunning = "running"

type usageView struct {
	CPU       float64 `json:"cpu"`
	Cores     float64 `json:"cores"`
	Memory    int64   `json:"memory"`
	MaxMemory int64   `json:"maxMemory"`
	Disk      int64   `json:"disk"`
}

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
