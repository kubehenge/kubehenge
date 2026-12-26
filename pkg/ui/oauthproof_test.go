package ui

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func askProof(t *testing.T, h http.Handler, secret string, certificate []byte) bool {
	t.Helper()
	key := sha256.Sum256([]byte(secret))
	hashed := sha256.Sum256(key[:])
	enc := base64.RawURLEncoding
	body := `{"nonce":"` + enc.EncodeToString(hashed[:]) + `","hash":"` + enc.EncodeToString(hashed[:]) + `"}`
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://kubehenge.example/oauth/proof", strings.NewReader(body)))
	expect(t, rec, http.StatusOK)
	mac := hmac.New(sha256.New, key[:])
	_, _ = mac.Write(append(hashed[:], certificate...))
	return decodeInto[map[string]string](t, rec)["proof"] == enc.EncodeToString(mac.Sum(nil))
}

func TestTheProofAndTheRedirectFollowTheCertificateServed(t *testing.T) {
	t.Parallel()
	h, b := assisting(t)
	c := &InterfaceCertificate{}
	serve := func() []byte {
		pair := tlsPair(t, issueCertificate(t, h.clock, h.clock.AddDate(1, 0, 0), []string{"kubehenge.example"}))
		c.live.Store(&servedCertificate{pair: pair, source: certificateUploaded})
		sum := sha256.Sum256(pair.Leaf.Raw)
		return sum[:]
	}
	h.server.Certificate = c
	first := serve()
	exchange := consentTo(h, b)
	if got := exchange.Get("fingerprint"); got != hex.EncodeToString(first) {
		t.Errorf("fingerprint %q, want %x", got, first)
	}
	rec := h.form("/oauth/token", exchange)
	expect(t, rec, http.StatusOK)
	access, ok := decodeInto[map[string]any](t, rec)["access_token"].(string)
	if !ok {
		t.Fatal("no access token:", rec.Body)
	}
	if !askProof(t, h.handler, access, first) {
		t.Error("no proof for the certificate served")
	}
	second := serve()
	if !askProof(t, h.handler, access, second) {
		t.Error("no proof for the certificate that replaced it")
	}

	// httptest's peer.
	h.server.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	h.handler = h.server.Handler()
	if got := consentTo(h, b).Get("fingerprint"); got != "proxied" {
		t.Errorf("behind a trusted proxy: %q", got)
	}
}

func TestDemoServesTheProof(t *testing.T) {
	t.Parallel()
	_, b := newDemo(t)
	if askProof(t, b.handler, "unknown", nil) {
		t.Error("an unknown secret is proven")
	}
}
