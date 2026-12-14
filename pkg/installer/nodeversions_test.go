package installer

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckNodeVersionsRefusesAnOlderNodeByName(t *testing.T) {
	t.Parallel()
	x := &fakeExec{}
	x.on("pvesh get /nodes ", `[{"node":"pve1","status":"online"},{"node":"pve2","status":"online"}]`)
	x.on("pvesh get /nodes/pve1/version", `{"version":"9.0.3"}`)
	x.on("pvesh get /nodes/pve2/version", `{"version":"8.4.1"}`)
	err := (&Node{Exec: x}).CheckNodeVersions(t.Context())
	var userErr *UserError
	if !errors.As(err, &userErr) || !strings.Contains(userErr.Cause, "node pve2 runs Proxmox VE 8.4.1") || !strings.Contains(userErr.Fix, "Upgrade that node") {
		t.Errorf("error = %v, want one naming pve2 and its version", err)
	}
}

func TestCheckNodeVersionsSkipsAnOfflineNode(t *testing.T) {
	t.Parallel()
	x := &fakeExec{}
	x.on("pvesh get /nodes ", `[{"node":"pve1","status":"online"},{"node":"pve2","status":"offline"}]`)
	x.on("pvesh get /nodes/pve1/version", `{"version":"9.0.3"}`)
	x.on("pvesh get /nodes/pve2/version", `{"version":"8.4.1"}`)
	if err := (&Node{Exec: x}).CheckNodeVersions(t.Context()); err != nil {
		t.Errorf("error = %v, want none", err)
	}
	if n := x.count("pvesh get /nodes/pve2/version"); n != 0 {
		t.Errorf("the offline node's version was asked for %d times", n)
	}
}
