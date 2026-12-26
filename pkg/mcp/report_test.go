package mcp

import (
	"net/url"
	"os"
	"strings"
	"testing"
)

func TestReportCarriesNoFreeText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in                                     Problem
		what, kubehenge, proxmox, distribution string
	}{
		{
			Problem{Code: "switch_off", Kubehenge: "0.8.0", Proxmox: "9.2.1", Action: "add_nodes", Distribution: "rke2"},
			"Code: switch_off\nAction: add_nodes", "0.8.0", "9.2.1", "RKE2",
		},
		{
			Problem{Code: "host db1 refused", Kubehenge: "dev", Proxmox: "root@pam", Action: "drop web", Distribution: "my-cluster"},
			"Code: unknown\nAction: unknown", "dev", "unknown", "not about a workload cluster",
		},
	} {
		got := tc.in.Report()
		u, err := url.Parse(got.URL)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		for field, want := range map[string]string{
			"template": "bug.yml", "what": tc.what, "kubehenge": tc.kubehenge,
			"proxmox": tc.proxmox, "distribution": tc.distribution,
		} {
			if q.Get(field) != want {
				t.Errorf("%s = %q, want %q", field, q.Get(field), want)
			}
		}
		if len(q) != 5 || !strings.Contains(got.Hint, "They check it and file it") {
			t.Errorf("report = %+v", got)
		}
	}
}

func TestReportSendsSecurityFaultsPrivately(t *testing.T) {
	t.Parallel()
	policy, err := os.ReadFile("../../.github/SECURITY.md")
	if err != nil {
		t.Fatal(err)
	}
	if got := (&Problem{}).Report().SecurityURL; !strings.Contains(string(policy), got) {
		t.Errorf("SECURITY.md does not name %s", got)
	}
}
