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

func TestScrubbedKeepsWhatAMaintainerNeeds(t *testing.T) {
	t.Parallel()
	got := scrubbed(`Cluster web failed on Kubehenge v0.7.0, Talos v1.11.2.
webhook "validation.cluster.cluster.x-k8s.io" denied it: failed to list *v1beta1.Machine
Post "https://192.0.2.10:8006/api2/json/nodes/pve1/qemu?x=1": dial tcp 192.0.2.10:8006: no route to host
image registry.k8s.io/pause:3.10@sha256:0f1e, lookup pve1.corp.example on 192.0.2.1:53, admin@pve`, []string{"web", "pve1"})
	want := `Cluster <name> failed on Kubehenge v0.7.0, Talos v1.11.2.
webhook "validation.cluster.cluster.x-k8s.io" denied it: failed to list *v1beta1.Machine
Post "<address>/api2/json/nodes/<name>/qemu": dial tcp <address>:8006: no route to host
image registry.k8s.io/pause:3.10@sha256:0f1e, lookup <address> on <address>:53, <name>`
	if got != want {
		t.Errorf("scrubbed = %q", got)
	}
}

func TestLongReportKeepsItsStartAndLastLines(t *testing.T) {
	t.Parallel()
	text := "Kubehenge v0.7.0: cluster creation failed\n" + strings.Repeat("I1227 waiting for the machine\n", 1000) + "E1227 storage does not exist"
	got := (&Problem{Kind: "bug", Text: text}).Report()
	if len(got.URL) >= maxLink || !strings.HasPrefix(got.Text, "Kubehenge v0.7.0: cluster creation failed\n") ||
		!strings.HasSuffix(got.Text, "\nE1227 storage does not exist") || strings.Count(got.Text, linesLeftOut) != 1 {
		t.Errorf("%d %s", len(got.URL), got.Text)
	}
}
