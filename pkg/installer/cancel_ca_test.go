package installer

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The node's own certificate given as the CA would break at its renewal, so it is refused.
func TestLeafGivenAsCAIsRefused(t *testing.T) {
	t.Parallel()
	u := newHarness(t, opts{untrusted: true})
	given := filepath.Join(t.TempDir(), "leaf.pem")
	writeTestFile(t, given, encodeCerts(u.chain[0]))
	_, err := u.node.DecideCA(context.Background(), &Config{ProxmoxCA: given}, "https://pve1.example.com:8006")
	if err == nil || !strings.Contains(err.Error(), "own certificate, not a CA") || !strings.Contains(err.Error(), "CA that signed it") {
		t.Fatalf("a leaf as the CA: %v", err)
	}
}

// A file with the node's leaf and its CA, as a fullchain, names the CA and is accepted.
func TestFullchainGivenAsCAIsAccepted(t *testing.T) {
	t.Parallel()
	u := newHarness(t, opts{untrusted: true})
	given := filepath.Join(t.TempDir(), "fullchain.pem")
	writeTestFile(t, given, encodeCerts(u.chain[0], u.chain[1]))
	got, err := u.node.DecideCA(context.Background(), &Config{ProxmoxCA: given}, "https://pve1.example.com:8006")
	if err != nil || got.Kind != CAGiven || got.Fingerprint != fingerprint(u.chain[1]) {
		t.Fatalf("a fullchain as the CA: %+v, %v", got, err)
	}
}

// A root does not vouch for a leaf whose intermediate the API leaves out, so the refusal names it.
func TestCAFileWithoutTheIssuerNamesIt(t *testing.T) {
	t.Parallel()
	u := newHarness(t, opts{untrusted: true})
	u.chain = u.chain[:1]
	_, err := u.node.DecideCA(context.Background(), &Config{ProxmoxCA: filepath.Join(u.root, clusterCA)}, "https://pve1.example.com:8006")
	if err == nil || !strings.Contains(err.Error(), "did not sign. Add the certificate of CN=Corporate Root to the file") {
		t.Fatalf("a file without the issuer: %v", err)
	}
}

// cancelledCreate runs a plain install cancelled during the create, with destroy failing as it does
// when Proxmox VE already removed its own container.
func cancelledCreate(t *testing.T, setup func(*harness)) string {
	t.Helper()
	h := newHarness(t, opts{})
	h.exec.stall("pct create")
	h.exec.failWith("pct destroy", "Configuration file 'nodes/pve1/lxc/100.conf' does not exist\n")
	if setup != nil {
		setup(h)
	}
	s := prepared(t, h, Config{IP: "192.0.2.40/24", Gateway: "192.0.2.1", PVEEntry: "no"})
	var out strings.Builder
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for h.exec.count("pct create") == 0 && ctx.Err() == nil {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	err := RunPlain(ctx, s, func(func(Event)) *Runner { return h.runner(s, nil) }, &out)
	cancel()
	if err == nil {
		t.Fatal("no error")
	}
	return err.Error() + "\n" + out.String()
}

func TestCancelledCreateSaysCancelledAndNoHintWhenGone(t *testing.T) {
	t.Parallel()
	got := cancelledCreate(t, nil)
	if !strings.Contains(got, "Cancelled") || strings.Contains(got, "could not create container") {
		t.Errorf("not said as a cancel: %q", got)
	}
	if strings.Contains(got, "could not be removed") || strings.Contains(got, "pct destroy 100 --purge") {
		t.Errorf("a removal hint for nothing: %q", got)
	}
}

func TestCancelledCreateKeepsTheHintWhenTheContainerIsLeft(t *testing.T) {
	t.Parallel()
	got := cancelledCreate(t, (*harness).holdAfterDestroy)
	if !strings.Contains(got, "could not be removed. Remove it with: pct destroy 100 --purge") {
		t.Errorf("no hint for a container left over: %q", got)
	}
}
