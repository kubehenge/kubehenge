package installer

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestInstallRecordsTheContainersNetwork(t *testing.T) {
	t.Parallel()
	h := newHarness(t, opts{})
	h.exec.on("pct config 100", "hostname: kubehenge\nnet1: name=eth1,bridge=vmbr0,ip=dhcp\nnet0: name=eth0,bridge=vmbr1,tag=30,ip=192.0.2.40/24,gw=192.0.2.1\n")
	out, err := plainOn(t, h, Config{IP: "192.0.2.40/24", Gateway: "192.0.2.1", DNS: "192.0.2.53", PVEEntry: "no"})
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := "net0: name=eth0,bridge=vmbr1,tag=30,ip=192.0.2.40/24,gw=192.0.2.1\nnet1: name=eth1,bridge=vmbr0,ip=dhcp\n"
	if got := string(h.exec.pushed["/var/lib/kubehenge/network"]); got != want {
		t.Errorf("the appliance's network = %q, want %q", got, want)
	}
}

func TestUpgradeRecordsTheContainersNetwork(t *testing.T) {
	t.Parallel()
	h, r, out := upgradeHarness(t)
	h.exec.on("pct config 100", "hostname: kubehenge\ntags: kubehenge\nnet0: name=eth0,bridge=web,ip=dhcp\n")
	for try := range 2 {
		h.exec.pushed = nil
		if _, err := r.Upgrade(context.Background(), out); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if got := string(h.exec.pushed["/var/lib/kubehenge/network"]); got != "net0: name=eth0,bridge=web,ip=dhcp\n" {
			t.Errorf("upgrade %d: the appliance's network = %q", try+1, got)
		}
	}
	recorded := slices.IndexFunc(h.exec.calls, func(c string) bool {
		return strings.HasPrefix(c, "pct push 100 ") && strings.Contains(c, " /var/lib/kubehenge/network ")
	})
	upgraded := slices.IndexFunc(h.exec.calls, func(c string) bool { return strings.HasPrefix(c, "pct exec 100 -- flock") })
	if recorded < 0 || recorded > upgraded {
		t.Errorf("the network is recorded before the upgrade: %v", h.exec.calls)
	}
	if strings.Contains(upgradeScript, "/var/lib/kubehenge/") {
		t.Error("the upgrade script sets aside or puts back what is in the interface's state")
	}
}

func TestUpgradeSaysItWaitsForApt(t *testing.T) {
	t.Parallel()
	h, r, out := upgradeHarness(t)
	h.exec.fail("pct exec 100 -- dpkg-query", 1)
	h.exec.fail("pct exec 100 -- flock -n /run/kubehenge-apt.lock true", 1)
	if _, err := r.Upgrade(context.Background(), out); err != nil || !strings.Contains(out.String(), "waiting for the appliance's own apt run") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestUpgradeKeepsTheNetworkItCannotRead(t *testing.T) {
	t.Parallel()
	h, r, out := upgradeHarness(t)
	h.exec.on("pct config 100", "hostname: kubehenge\ntags: kubehenge\n")
	if _, err := r.Upgrade(context.Background(), out); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got, ok := h.exec.pushed["/var/lib/kubehenge/network"]; ok {
		t.Errorf("a configuration without cards wrote %q", got)
	}
	entries := configEntries("net0: name=eth0,bridge=vmbr1\n\n[before]\nnet0: name=eth0,bridge=vmbr9\n")
	if entries["net0"] != "name=eth0,bridge=vmbr1" {
		t.Errorf("the container's card is %q", entries["net0"])
	}
}

func TestUpgradeSetsTheTimeServers(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		conf, want string
	}{
		"host has servers": {"server ntp1.corp.example iburst\nserver 192.0.2.123\n", "ntp1.corp.example,192.0.2.123"},
		"host has none":    {"", ""},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, r, out := upgradeHarness(t)
			writeTestFile(t, filepath.Join(h.root, chronyConf), []byte(tt.conf))
			if _, err := r.Upgrade(context.Background(), out); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			call := strings.TrimRight(h.exec.last("pct exec 100 -- flock -n -E 75"), " ")
			if tt.want != "" && !strings.HasSuffix(call, " "+tt.want) {
				t.Errorf("the call does not end with the time servers %q: %s", tt.want, call)
			}
			if tt.want == "" && strings.Contains(call, ".example") {
				t.Errorf("a host with no time servers handed some over: %s", call)
			}
		})
	}
	if !strings.Contains(upgradeScript, "grep -v \"^KUBEHENGE_TIME_SERVERS=\"") {
		t.Error("the upgrade script does not replace the time servers line")
	}
}
