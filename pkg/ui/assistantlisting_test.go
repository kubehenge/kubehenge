package ui

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/release"
)

func TestTheListingGivesWhatTheConnectPromptNeeds(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	pair := tlsPair(t, issueCertificate(t, h.clock.Add(-time.Hour), h.clock.AddDate(1, 0, 0), []string{"kubehenge.example"}))
	c := &InterfaceCertificate{}
	c.live.Store(&servedCertificate{pair: pair, source: certificateInstaller})
	h.server.Certificate = c
	got := listed(t, b)
	if got.Version != release.Version || got.Fingerprint != appliance.Fingerprint(pair.Leaf) {
		t.Fatalf("%q %q", got.Version, got.Fingerprint)
	}
	plain := httptest.NewRequestWithContext(t.Context(), "GET", "http://kubehenge.example/api/assistants", nil)
	proxied := httptest.NewRequestWithContext(context.WithValue(t.Context(), clientAddressKey{}, "192.0.2.1"),
		"GET", "https://kubehenge.example/api/assistants", nil)
	if h.server.pinned(plain) != "" || h.server.pinned(proxied) != "" {
		t.Fatal("a fingerprint behind a proxy")
	}
}
