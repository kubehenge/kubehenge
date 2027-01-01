package ui

import (
	"fmt"
	"net/http"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

const (
	workloadFrom  = 100000
	workloadBlock = 1000
	workloadTries = 900
)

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
