package appliance

import (
	"context"
	"errors"
	"fmt"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

const (
	DefaultVMIDStart = 10000
	DefaultVMIDEnd   = 99999
	minVMIDsPerNode  = 10
	bandHalves       = 2
)

// VMIDRange has Start inclusive and End exclusive, as the provider draws rand.Intn(End-Start)+Start.
type VMIDRange struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

func ChooseVMIDRange(next pve.NextID, nodes int) VMIDRange {
	if next.Lower == 0 && next.Upper == 0 {
		return VMIDRange{DefaultVMIDStart, DefaultVMIDEnd}
	}
	lower, upper := next.Lower, next.Upper
	if lower == 0 {
		lower = pve.DefaultNextIDLower
	}
	if upper == 0 {
		upper = pve.DefaultNextIDUpper
	}
	if upper <= lower {
		return VMIDRange{DefaultVMIDStart, DefaultVMIDEnd}
	}
	half := lower + (upper-lower)/bandHalves
	if upper-half < minVMIDsPerNode*nodes {
		return VMIDRange{lower, upper}
	}
	return VMIDRange{half, upper}
}

func (r VMIDRange) Free(used map[int]bool) int {
	free := r.End - r.Start
	for id := range used {
		if id >= r.Start && id < r.End {
			free--
		}
	}
	return free
}

func (a *Appliance) vmIDRange(ctx context.Context, t *pve.Ticket, s *Settings) (VMIDRange, error) {
	nodes := s.NodeCount()
	if a.NextID == nil {
		return ChooseVMIDRange(pve.NextID{}, nodes), nil
	}
	next, err := a.NextID(ctx, t)
	if err != nil && !errors.Is(err, pve.ErrForbidden) {
		return VMIDRange{}, fmt.Errorf("reading the VM ID range under Datacenter, Options: %w", err)
	}
	return ChooseVMIDRange(next, nodes), nil
}
