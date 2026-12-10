package appliance

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"slices"
	"strings"
	"time"
)

// oidcProbeTimeout bounds the whole probe of the all-clusters providers at a save.
const oidcProbeTimeout = 5 * time.Second

// markPublicIssuers sets PublicIssuer on every provider without a CA of its own whose issuer
// serves its discovery document to a client that trusts roots only, through the saved proxy. The
// site CA replaces the system's roots for such an issuer, so it must not be added there. Any
// failure leaves the provider as it is, which gets the site CA.
func (s *Settings) markPublicIssuers(ctx context.Context, roots *x509.CertPool, proxmoxURL string) {
	if s.SiteCA == "" {
		return
	}
	s.ClusterOIDC = slices.Clone(s.ClusterOIDC)
	transport, err := s.Proxy.Transport(s.NoProxyList(proxmoxURL))
	if err != nil {
		return
	}
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: oidcProbeTimeout}
	ctx, cancel := context.WithTimeout(ctx, oidcProbeTimeout)
	defer cancel()
	for i := range s.ClusterOIDC {
		p := &s.ClusterOIDC[i]
		p.PublicIssuer = p.CertificateAuthority == "" && issuerVerifies(ctx, client, p.IssuerURL)
	}
}

func issuerVerifies(ctx context.Context, client *http.Client, issuer string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(issuer, "/")+"/.well-known/openid-configuration", http.NoBody)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return true
}
