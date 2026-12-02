package ui

import (
	"fmt"
	"net/http"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

const (
	// The suggested range for the clusters' VMs and templates is a block of workloadBlock IDs, the
	// first from workloadFrom up that no VM holds and the management VMs' range does not touch.
	workloadFrom  = 100000
	workloadBlock = 1000
	workloadTries = 900
)

// vmIDRangeSuggestion suggests the VM ID range for new clusters: a block of IDs that Proxmox VE
// holds no VM in, outside the range the management VMs' IDs are drawn from. It is advice, so where
// the IDs cannot be read or no block is free, there is none.
func (s *Server) vmIDRangeSuggestion(w http.ResponseWriter, r *http.Request, u user) {
	if s.Appliance == nil {
		writeError(w, http.StatusNotFound, "this interface does not manage its management cluster")
		return
	}
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	inv := &appliance.Inventory{}
	if err := s.readVMIDs(r.Context(), u, inv); err != nil {
		writeJSON(w, http.StatusOK, struct{}{})
		return
	}
	mgmt := appliance.ChooseVMIDRange(inv.NextID, 1)
	for i := range workloadTries {
		start := workloadFrom + i*workloadBlock
		end := start + workloadBlock - 1
		block := appliance.VMIDRange{Start: start, End: end + 1}
		if start < mgmt.End && end >= mgmt.Start || block.Free(inv.UsedVMIDs) < workloadBlock {
			continue
		}
		writeJSON(w, http.StatusOK, map[string]string{"range": fmt.Sprintf("%d-%d", start, end)})
		return
	}
	writeJSON(w, http.StatusOK, struct{}{})
}
