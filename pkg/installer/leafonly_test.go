package installer

import (
	"crypto/x509"
	"path/filepath"
	"strings"
	"testing"
)

// The API serves its leaf alone and its company CA is in the node's trust store: the chain is
// vouched for with no question.
func TestLeafOnlyWithCAInTrustStoreNeedsNoQuestion(t *testing.T) {
	t.Parallel()
	h := newHarness(t, opts{untrusted: true})
	writeTestFile(t, filepath.Join(h.root, systemCA), encodeCerts(h.chain[1]))
	h.chain = h.chain[:1]
	s := prepared(t, h, Config{})
	if s.Questions().TrustCA || s.CA.Kind != CASystem {
		t.Fatalf("asked %v for kind %v", s.Questions().TrustCA, s.CA.Kind)
	}
}

// The API serves its leaf alone and nothing here knows its CA. Once the user confirms, the install
// finishes and the appliance gets a certificate that vouches for the API.
func TestLeafOnlyTrustedAfterConfirm(t *testing.T) {
	t.Parallel()
	h := newHarness(t, opts{untrusted: true})
	h.chain = h.chain[:1]
	out, err := plainOn(t, h, Config{IP: "192.0.2.40/24", Gateway: "192.0.2.1", PVEEntry: "no", TrustServedCA: true})
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	h.exec.mu.Lock()
	pem, pushed := h.exec.pushed["/etc/kubehenge/proxmox-ca.pem.new"]
	h.exec.mu.Unlock()
	pool := x509.NewCertPool()
	if !pushed || !pool.AppendCertsFromPEM(pem) {
		t.Fatalf("pushed %v, no certificate in %q", pushed, pem)
	}
	if _, err := h.chain[0].Verify(x509.VerifyOptions{Roots: pool, DNSName: "pve1.example.com"}); err != nil {
		t.Errorf("the pushed CA does not vouch for the API: %v", err)
	}
	if !strings.Contains(out, "Kubehenge is running") {
		t.Errorf("no end line:\n%s", out)
	}
}
