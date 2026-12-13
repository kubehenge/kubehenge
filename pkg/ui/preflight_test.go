package ui

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

const preflightSettings = `{"settings":{"nodes":["pve1"],"imageDatastore":"local","vmDatastore":"local-lvm","bridge":"vmbr0",
"nodeAddresses":["10.0.0.11/24"],"apiAddress":"10.0.0.10","gateway":"10.0.0.1","dnsServers":["10.0.0.1"],
"workloadDatastores":["local-lvm"],"workloadBridges":["vmbr0"],"bootstrapDatastore":"local"}}`

var preflightApply = strings.TrimSuffix(preflightSettings, "}") + `,"passphrase":"correct horse battery staple"}`

func preflightHarness(t *testing.T) (*harness, *browser) {
	t.Helper()
	h := newHarness(t)
	h.server.Appliance = &appliance.Appliance{Dir: t.TempDir(), ProxmoxURL: "https://10.0.0.50:8006", Log: slog.New(slog.DiscardHandler)}
	h.server.Probe = func(context.Context, []netip.Addr) map[netip.Addr]bool { return nil }
	b := h.browser()
	b.signIn("admin@pve")
	return h, b
}

func checkFindings(t *testing.T, b *browser) appliance.Findings {
	t.Helper()
	return checkSettings(t, b, preflightSettings)
}

func checkSettings(t *testing.T, b *browser, settings string) appliance.Findings {
	t.Helper()
	rec := b.do("POST", "/api/setup/check", settings)
	expect(t, rec, http.StatusOK)
	var f appliance.Findings
	if err := json.Unmarshal(rec.Body.Bytes(), &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestSetupCheckPassesAHealthyHost(t *testing.T) {
	t.Parallel()
	_, b := preflightHarness(t)
	f := checkFindings(t, b)
	if len(f.Errors) != 0 || len(f.PodRanges) != 1 {
		t.Errorf("findings = %+v", f)
	}
}

func TestSetupCheckWarnsOfAnInternalMirrorTheProxyIsAsked(t *testing.T) {
	t.Parallel()
	_, b := preflightHarness(t)
	settings := strings.Replace(preflightSettings, `"nodes":`, `"proxy":{"url":"http://proxy.example.org:3128"},"releaseMirror":{"url":"https://10.7.7.7/releases"},"nodes":`, 1)
	f := checkSettings(t, b, settings)
	if !slices.ContainsFunc(f.Warnings, func(w string) bool { return strings.Contains(w, "10.7.7.7") }) {
		t.Errorf("warnings = %v", f.Warnings)
	}
}

func TestSetupCheckNeedsTheSetupPrivileges(t *testing.T) {
	t.Parallel()
	h, _ := preflightHarness(t)
	b := h.browser()
	b.signIn("viewer@pve")
	expect(t, b.do("POST", "/api/setup/check", preflightSettings), http.StatusForbidden)
}

func TestSetupRefusesWhatProxmoxVEWouldFailAndStartsNothing(t *testing.T) {
	t.Parallel()
	h, b := preflightHarness(t)
	h.accounts.storages = []pve.Storage{
		{Storage: "local-lvm", Node: "pve1", Content: []string{"images"}, Active: true, Avail: 100 << 30},
		{Storage: "local", Node: "pve1", Content: []string{"iso", "vztmpl"}, Active: true, Avail: 100 << 30},
	}
	h.accounts.names = pve.Names{Pools: map[string]bool{"kubehenge": true}}
	h.server.Probe = func(context.Context, []netip.Addr) map[netip.Addr]bool {
		return map[netip.Addr]bool{netip.MustParseAddr("10.0.0.11"): true}
	}
	f := checkFindings(t, b)
	joined := strings.Join(f.Errors, "\n")
	for _, want := range []string{
		"Storage local on node pve1 lacks the import content type. Add it under Datacenter, Storage, Edit, Content.",
		"Pool kubehenge exists in Proxmox VE already",
		"Address 10.0.0.11 already answers",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("the check lacks %q in:\n%s", want, joined)
		}
	}
	rec := b.do("POST", "/api/setup", preflightApply)
	expect(t, rec, http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), "lacks the import content type") {
		t.Errorf("the refusal = %s", rec.Body.String())
	}
	if h.server.Appliance.Current() != nil {
		t.Error("a run started although the pre-flight failed")
	}
}

// A management cluster that runs here is never advised away.
func TestSetupSaysAManagementClusterRunsInsteadOfAdvisingItsRemoval(t *testing.T) {
	t.Parallel()
	h, b := preflightHarness(t)
	h.accounts.names = pve.Names{Pools: map[string]bool{"kubehenge-management": true}, Roles: map[string]bool{"kubehenge-audit": true}}
	h.accounts.managementRuns = true
	joined := strings.Join(checkFindings(t, b).Errors, "\n")
	if !strings.Contains(joined, "A Kubehenge management cluster already runs here. Do not remove it") || strings.Contains(joined, "Remove it under") {
		t.Errorf("the check says:\n%s", joined)
	}
}

func TestSetupWarningsDoNotStopTheRun(t *testing.T) {
	t.Parallel()
	h, b := preflightHarness(t)
	h.accounts.storages = []pve.Storage{
		{Storage: "local-lvm", Node: "pve1", Type: "lvmthin", Content: []string{"images"}, Active: true, Avail: 5 << 30},
		{Storage: "local", Node: "pve1", Type: "dir", Content: []string{"iso", "import"}, Active: true, Avail: 100 << 30},
	}
	f := checkFindings(t, b)
	if len(f.Errors) != 0 || !strings.Contains(strings.Join(f.Warnings, "\n"), "Writes fail once it fills") {
		t.Fatalf("findings = %+v, want the thin storage as a warning only", f)
	}
	// A passphrase that does not open the required one is refused by the run itself, after the
	// pre-flight passed, which shows the warning did not stop it and starts nothing.
	requireStatePassphrase(t, h.server.Appliance)
	rec := b.do("POST", "/api/setup", strings.Replace(preflightApply, "correct horse battery staple", "short", 1))
	expect(t, rec, http.StatusUnprocessableEntity)
	if strings.Contains(rec.Body.String(), "of disks.") || !strings.Contains(rec.Body.String(), "assphrase") {
		t.Errorf("the refusal = %s, want the passphrase's", rec.Body.String())
	}
}

func TestSetupCheckRefusesAFullNextIDBand(t *testing.T) {
	t.Parallel()
	h, b := preflightHarness(t)
	h.accounts.nextID = pve.NextID{Lower: 500, Upper: 502}
	h.accounts.vmids = []int{500, 501}
	f := checkFindings(t, b)
	mentions(t, f.Errors, "VM IDs 500 to 501", "0 IDs free", "Widen next-id under Datacenter, Options")
	rec := b.do("POST", "/api/setup", preflightApply)
	expect(t, rec, http.StatusUnprocessableEntity)
	if h.server.Appliance.Current() != nil {
		t.Error("a run started although the VM ID band is full")
	}
}

func TestSetupCheckFallsBackWhenNextIDIsForbidden(t *testing.T) {
	t.Parallel()
	h, b := preflightHarness(t)
	h.accounts.nextIDForbidden = true
	h.accounts.vmids = []int{10000}
	if f := checkFindings(t, b); len(f.Errors) != 0 {
		t.Errorf("findings = %+v, want the default range to pass", f)
	}
}

func mentions(t *testing.T, messages []string, parts ...string) {
	t.Helper()
	for _, m := range messages {
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(m, p)
		}
		if ok {
			return
		}
	}
	t.Errorf("no message holds all of %q in %q", parts, messages)
}

// An IPv6 management cluster is checked against its bridge's IPv6 network and the hosts answering
// on IPv6, as an IPv4 one is.
func TestSetupCheckOfAnIPv6Bridge(t *testing.T) {
	t.Parallel()
	h, b := preflightHarness(t)
	h.accounts.bridgeList = dualStackBridges()
	taken := netip.MustParseAddr("2001:db8:0:2::12")
	h.server.Probe = (&answeringOn{hosts: map[netip.Addr]bool{taken: true}}).probe
	// IPv6-only management nodes reach Proxmox VE at its IPv6 address.
	h.server.Appliance.ProxmoxURL = "https://[2001:db8:0:1::5]:8006"
	// The management VMs take a network of their own on the bridge, beside the node's 2001:db8:0:1::/64.
	settings := `{"settings":{"nodes":["pve1"],"imageDatastore":"local","vmDatastore":"local-lvm","bridge":"vmbr0",
"ipFamilies":["IPv6"],"nodeAddresses":[],"nodeAddressesIPv6":["2001:db8:0:2::11/64","2001:db8:0:2::12/64","2001:db8:0:2::13/64"],
"apiAddress":"2001:db8:0:2::10","gatewayIPv6":"2001:db8:0:2::1","dnsServers":["2001:db8:0:2::53"],
"podSubnets":["2001:db8::/63"],"workloadDatastores":["local-lvm"],"workloadBridges":["vmbr0"],"bootstrapDatastore":"local"}}`
	f := checkSettings(t, b, settings)
	mentions(t, f.Errors, "Address 2001:db8:0:2::12 already answers")
	if len(f.Errors) != 1 {
		t.Errorf("errors = %q, want the one address that answers", f.Errors)
	}
	mentions(t, f.Warnings, "The pod range 2001:db8::/63 overlaps the network 2001:db8:0:1::/64 on bridge vmbr0 of node pve1")
	mentions(t, f.Warnings, "the address 2001:db8:0:1::5 of node pve1")
	if !slices.Equal(f.PodRanges, []string{"2001:db8::/63"}) || !slices.Equal(f.ServiceRanges, []string{"fd5e:4b1c:9a21::/112"}) {
		t.Errorf("ranges = %v and %v", f.PodRanges, f.ServiceRanges)
	}
	// An IPv4 cluster on the same dual-stack bridge passes.
	h.server.Appliance.ProxmoxURL = "https://10.0.0.50:8006"
	if f := checkFindings(t, b); len(f.Errors) != 0 {
		t.Errorf("an IPv4 cluster on a dual-stack bridge: %q", f.Errors)
	}
}

func TestSetupCheckReportsSettingsThatAreWrong(t *testing.T) {
	t.Parallel()
	_, b := preflightHarness(t)
	rec := b.do("POST", "/api/setup/check", strings.Replace(preflightSettings, `"gateway":"10.0.0.1"`, `"gateway":"nope"`, 1))
	expect(t, rec, http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), "Gateway: an IPv4 address") {
		t.Errorf("answer = %s", rec.Body.String())
	}
}
