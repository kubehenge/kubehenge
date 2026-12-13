package ui

import (
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/acme"
)

// An expiring certificate is told once, by whichever looks at it.
func TestAnExpiringCertificateGivesExactlyOneNotice(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.serveCertificate(h.clock.Add(10*24*time.Hour), []string{certificateHost}, certificateAddress.String())
	var found notifyFound
	h.server.findExpiries(&found)
	h.server.findCertificate(&found)
	if len(found.problems) != 1 || found.problems[0].Key != notifyInterfaceCertificateKey {
		t.Errorf("an expiring certificate shows %+v", found.problems)
	}
}

// The appliance CA's certificate is signed again by the running interface, not only at start.
func TestTheAppliancesCertificateIsSignedAgainWhileRunning(t *testing.T) {
	t.Parallel()
	h, a, c := administered(t)
	v := certificateOf(t, a.do("POST", "/api/appliance/certificate/appliance-ca", ""))
	log := slog.New(slog.DiscardHandler)
	c.renew(h.clock.AddDate(0, 0, 500), log)
	if c.fingerprint() != v.Fingerprint {
		t.Error("signed again with two thirds left")
	}
	c.renew(h.clock.AddDate(0, 0, 600), log)
	if c.fingerprint() == v.Fingerprint || c.served().source != certificateApplianceCA {
		t.Errorf("not signed again: %s from %s", c.fingerprint(), c.served().source)
	}
}

// ACME cannot order for an IP address, so the address is not changed to one while it is set.
func TestAnIPAddressIsRefusedAsTheAddressWhileACMEIsSet(t *testing.T) {
	t.Parallel()
	r := administeredWithACME(t)
	acmeView(t, r.a.do("PUT", "/api/appliance/certificate/acme", stagingRequest), http.StatusAccepted)
	waitFor(t, "the order to end", func() bool { return r.m.View().State == "issued" })
	before := r.h.server.PublicAddress()
	rec := r.a.do("PUT", "/api/appliance/certificate/address", `{"name":"192.0.2.50"}`)
	refusal(t, rec, http.StatusConflict, acme.CodeNoPublicName)
	if r.h.server.PublicAddress() != before {
		t.Errorf("the address became %s", r.h.server.PublicAddress())
	}
}
