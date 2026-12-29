package installer

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// An address typed without a prefix takes the prefix of the network. Without a known network it
// needs one, and nothing but an IPv4 address passes.
func TestParseAddress4PrefixIsOptional(t *testing.T) {
	t.Parallel()
	known := netip.MustParsePrefix("192.0.2.9/24")
	for _, c := range []struct {
		text  string
		known netip.Prefix
		want  string
	}{
		{"192.0.2.40", known, "192.0.2.40/24"},
		{"192.0.2.40/25", known, "192.0.2.40/25"},
		{"192.0.2.40", netip.Prefix{}, ""},
		{"192.0.2.40/25", netip.Prefix{}, "192.0.2.40/25"},
		{"2001:db8::1", known, ""},
		{"192.0.2.400", known, ""},
	} {
		got, ok := ParseAddress4(c.text, c.known)
		if (c.want == "") == ok || (ok && got.String() != c.want) {
			t.Errorf("%q: got %v %v, want %q", c.text, got, ok, c.want)
		}
	}
}

// A gateway found for another subnet is moved onto the address's subnet with its host part, and
// none is formed where the result would be the address itself or a network address.
func TestGuessGatewayKeepsTheHostPart(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		addr, known, want string
	}{
		{"198.51.100.40/24", "192.0.2.1", "198.51.100.1"},
		{"192.0.2.40/24", "192.0.2.1", "192.0.2.1"},
		{"198.51.100.1/24", "192.0.2.1", ""},
		{"198.51.100.40/24", "", ""},
		{"198.51.100.40/24", "2001:db8::1", ""},
	} {
		if got := GuessGateway(netip.MustParsePrefix(c.addr), c.known); got != c.want {
			t.Errorf("%s with %s: %q, want %q", c.addr, c.known, got, c.want)
		}
	}
}

// Addresses that cannot work are refused with the reason: a network or broadcast address, a gateway
// outside the subnet or equal to the address, and for IPv6 a link-local address.
func TestAddressPairsThatCannotWork(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		addr, gateway, want string
	}{
		{"192.0.2.0/24", "192.0.2.1", "network or broadcast address"},
		{"192.0.2.255/24", "192.0.2.1", "network or broadcast address"},
		{"192.0.2.40/24", "192.0.2.40", "both 192.0.2.40"},
		{"192.0.2.40/24", "198.51.100.1", "outside 192.0.2.0/24"},
		{"192.0.2.40/24", "192.0.2.255", "network or broadcast address"},
		{"192.0.2.40/24", "192.0.2.1", ""},
		{"192.0.2.40/24", "", ""},
	} {
		err := checkPair(netip.MustParsePrefix(c.addr), c.gateway)
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s via %s: %v, want %q", c.addr, c.gateway, err, c.want)
		}
	}
	if err := checkPair6(netip.MustParsePrefix("fe80::1/64"), ""); err == nil {
		t.Error("a link-local address was accepted")
	}
	if err := checkPair6(netip.MustParsePrefix("2001:db8::5/64"), "fe80::1"); err != nil {
		t.Errorf("a link-local gateway was refused: %v", err)
	}
	if err := checkPair6(netip.MustParsePrefix("2001:db8::5/64"), "2001:db8:1::1"); err == nil {
		t.Error("an IPv6 gateway outside the prefix was accepted")
	}
}

func TestOutsideSubnetSaysSo(t *testing.T) {
	t.Parallel()
	known := netip.MustParsePrefix("192.0.2.9/24")
	if msg := OutsideSubnet(known, netip.MustParsePrefix("198.51.100.4/24")); !strings.Contains(msg, "outside 192.0.2.0/24") {
		t.Errorf("outside: %q", msg)
	}
	if msg := OutsideSubnet(known, netip.MustParsePrefix("192.0.2.4/24")); msg != "" {
		t.Errorf("inside: %q", msg)
	}
	if msg := OutsideSubnet(netip.Prefix{}, netip.MustParsePrefix("192.0.2.4/24")); msg != "" {
		t.Errorf("unknown subnet: %q", msg)
	}
}

// An entry set by hand holds its address, whatever a probe would find.
func TestNeighbourTableMakesAnAddressInUse(t *testing.T) {
	t.Parallel()
	h := newHarness(t, opts{})
	h.exec.on("ip neigh show 192.0.2.60 dev vmbr0", "192.0.2.60 lladdr 02:00:00:00:00:01 PERMANENT\n")
	got := h.node.CheckAddress(context.Background(), "192.0.2.60", Link{"vmbr0", "192.0.2.1", true})
	if !got.Taken() || !strings.Contains(got.Detail, "neighbour table") {
		t.Errorf("a neighbour-table entry was not in use: %+v", got)
	}
}

// A neighbour the node remembers, such as a container just deleted, frees its address once nothing
// answers the probe, and still holds it where the probe cannot tell.
func TestRememberedNeighbourIsProbed(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"REACHABLE", "STALE"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, opts{})
			h.exec.on("ip neigh show 192.0.2.60 dev vmbr0", "192.0.2.60 lladdr 02:00:00:00:00:01 "+state+"\n")
			ctx := context.Background()
			if got := h.node.CheckAddress(ctx, "192.0.2.60", Link{"vmbr0", "192.0.2.1", true}); got.State != AddrFree {
				t.Errorf("a silent remembered neighbour was not free: %+v", got)
			}
			if got := h.node.CheckAddress(ctx, "192.0.2.60", Link{"vmbr0", "", false}); !got.Taken() || !strings.Contains(got.Detail, "neighbour table") {
				t.Errorf("a remembered neighbour the probe cannot judge was not in use: %+v", got)
			}
			h.take("192.0.2.60")
			if got := h.node.CheckAddress(ctx, "192.0.2.60", Link{"vmbr0", "192.0.2.1", true}); !got.Taken() {
				t.Errorf("a remembered neighbour that answers was not in use: %+v", got)
			}
		})
	}
}

// Saved answers fill what the command line left open and nothing it gave, and keep only what this
// node still has. The file holds no secret.
func TestRestoreKeepsWhatStillFits(t *testing.T) {
	t.Parallel()
	h := newHarness(t, opts{})
	s := prepared(t, h, Config{Name: "given.example.org"})
	saved := &savedAnswers{
		Name: "saved.example.org", DNS: "192.0.2.53", Bridge: "vmbr9", Storage: "nowhere", Hostname: "kept",
		TrustedProxies: []string{"192.0.2.99"},
	}
	if !s.Restore(context.Background(), saved) || !s.Restored {
		t.Fatal("nothing was restored")
	}
	c := s.Cfg
	switch {
	case c.Name != "given.example.org":
		t.Errorf("a flag was overwritten: %q", c.Name)
	case c.DNS != "192.0.2.53" || c.Hostname != "kept" || len(c.TrustedProxies) != 1:
		t.Errorf("open options were not restored: %+v", c)
	case c.Bridge == "vmbr9" || c.Storage == "nowhere":
		t.Errorf("a network or storage this node lacks was restored: %q %q", c.Bridge, c.Storage)
	}
	if s2 := prepared(t, h, Config{}); s2.Restore(context.Background(), nil) || s2.Restored {
		t.Error("restored from nothing")
	}
}

func TestSavedAnswersRoundTripWithoutSecrets(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state", "answers.json")
	cfg := Config{CTID: "105", IP: "192.0.2.40/24", Gateway: "192.0.2.1", CertFile: "/root/c.pem", KeyFile: "/root/secret.key", Name: "kubehenge.example.org", //nolint:gosec // test data.
		CertPassphraseFile: "/root/pass.txt", passphrase: "hunter2"}
	if err := saveAnswers(path, &cfg); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path) //nolint:gosec // the test's own temporary file
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "hunter2") || strings.Contains(string(data), "pass.txt") {
		t.Errorf("the file holds the passphrase or its file: %s", data)
	}
	got := loadAnswers(path)
	if got == nil || got.IP != "192.0.2.40/24" || got.CTID != "105" || got.Name != "kubehenge.example.org" {
		t.Errorf("loaded %+v", got)
	}
	removeAnswers(path)
	if loadAnswers(path) != nil {
		t.Error("the answers stayed after their removal")
	}
}

// The plan is the same rows for the screen, the plain output and the dry run.
func TestPlanTextListsWhatIsCreated(t *testing.T) {
	t.Parallel()
	h := newHarness(t, opts{})
	s := prepared(t, h, Config{IP: "192.0.2.40/24", Gateway: "192.0.2.1", PVEEntry: "no"})
	plan := s.PlanText(true)
	for _, want := range []string{"IPv4", "192.0.2.40/24 via 192.0.2.1", "IPv6", "DNS", "Resources", "Storage", "Proxmox VE API", "you choose to keep or remove"} {
		if !strings.Contains(plan, want) {
			t.Errorf("the plan lacks %q:\n%s", want, plan)
		}
	}
	s.Cfg.KeepFailed = true
	if plan = s.PlanText(true); !strings.Contains(plan, "the container is kept") {
		t.Errorf("--keep-failed is not in the plan:\n%s", plan)
	}
	if plan = s.PlanText(false); strings.Contains(plan, "you choose") {
		t.Errorf("the plain plan offers a choice:\n%s", plan)
	}
}

// A saved value the option checks refuse is dropped, as one the flags gave would be refused, and
// the values beside it that pass still come back.
func TestRestoreDropsWhatTheChecksRefuse(t *testing.T) {
	t.Parallel()
	h := newHarness(t, opts{})
	s := prepared(t, h, Config{})
	saved := &savedAnswers{
		Bridge: "vmbr0", MTU: "abc", IP: "192.0.2.40/24", Hostname: "bad_host!", DNS: "192.0.2.53", Name: "not a name",
		TrustedProxies: []string{"nowhere"}, PVEEntry: "maybe",
	}
	s.Restore(context.Background(), saved)
	c := s.Cfg
	switch {
	case c.MTU != "" || c.IP != "192.0.2.40/24":
		t.Errorf("want the address without the bad MTU, got %q %q", c.MTU, c.IP)
	case c.Hostname != DefaultHostname || c.Name != "" || len(c.TrustedProxies) != 0 || c.PVEEntry != "":
		t.Errorf("a refused value was restored: %q %q %v %q", c.Hostname, c.Name, c.TrustedProxies, c.PVEEntry)
	case c.DNS != "192.0.2.53":
		t.Errorf("a value that passes was dropped: %q", c.DNS)
	}
	if err := c.Validate(); err != nil {
		t.Errorf("the restored options fail their checks: %v", err)
	}
	want := []string{"MTU", "DNS name", "host name", "Proxmox VE entry", "trusted proxies"}
	if !slices.Equal(s.Dropped, want) {
		t.Errorf("want %v named as dropped, got %v", want, s.Dropped)
	}
}

// A container ID and a host name the flags gave win over saved ones, even when they equal the
// defaults.
func TestRestoreKeepsTheGivenIDAndHostname(t *testing.T) {
	t.Parallel()
	h := newHarness(t, opts{})
	saved := &savedAnswers{CTID: "105", Hostname: "saved"}
	s := prepared(t, h, Config{CTID: "100", Hostname: DefaultHostname})
	s.Restore(context.Background(), saved)
	if s.Cfg.CTID != "100" || s.Cfg.Hostname != DefaultHostname {
		t.Errorf("--ctid 100 --hostname kubehenge given, restored %q %q", s.Cfg.CTID, s.Cfg.Hostname)
	}
	s = prepared(t, h, Config{})
	s.Restore(context.Background(), saved)
	if s.Cfg.CTID != "105" || s.Cfg.Hostname != "saved" {
		t.Errorf("nothing given, restored %q %q", s.Cfg.CTID, s.Cfg.Hostname)
	}
}

// Without an IPv6 setting the container takes no IPv6, and the address read back from it is IPv4 only.
func TestIPv4OnlyContainerHasNoIPv6(t *testing.T) {
	t.Parallel()
	h := newHarness(t, opts{dhcp: true})
	if _, err := plainOn(t, h, Config{IP: "dhcp", PVEEntry: "no"}); err != nil {
		t.Fatal(err)
	}
	if create := h.exec.last("pct create"); strings.Contains(create, "ip6=") {
		t.Errorf("an IPv4-only container was given IPv6: %s", create)
	}
}
