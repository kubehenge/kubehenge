package appliance

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// oidcProbeTimeout bounds the probe of each of the all-clusters providers at a save.
	oidcProbeTimeout = 5 * time.Second
	// oidcProbeParallel is how many providers are probed at once.
	oidcProbeParallel = 4
)

// markPublicIssuers sets PublicIssuer on every provider without a CA of its own whose issuer
// serves its discovery document to a client that trusts roots only, through the saved proxy. The
// site CA replaces the system's roots for such an issuer, so it must not be added there. Only a
// completed handshake that fails verification turns it off. An issuer that did not answer keeps
// the value of the saved settings was, so a network fault cannot change a provider, and a new one
// stays off. It returns the issuers that did not answer.
func (s *Settings) markPublicIssuers(ctx context.Context, roots *x509.CertPool, proxmoxURL string, was *Settings) []string {
	if s.SiteCA == "" {
		return nil
	}
	s.ClusterOIDC = slices.Clone(s.ClusterOIDC)
	transport, err := s.Proxy.Transport(s.NoProxyList(proxmoxURL))
	if err != nil {
		return nil
	}
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: oidcProbeTimeout}
	results := probeIssuers(ctx, client, s.ClusterOIDC)
	var unreachable []string
	for i := range s.ClusterOIDC {
		p := &s.ClusterOIDC[i]
		p.PublicIssuer = false
		if p.CertificateAuthority != "" {
			continue
		}
		switch results[i] {
		case probeVerified:
			p.PublicIssuer = true
		case probeRejected:
		case probeUnreachable:
			unreachable = append(unreachable, p.IssuerURL)
			if was != nil {
				for j := range was.ClusterOIDC {
					if was.ClusterOIDC[j].IssuerURL == p.IssuerURL {
						p.PublicIssuer = was.ClusterOIDC[j].PublicIssuer
					}
				}
			}
		}
	}
	return unreachable
}

// probeIssuers probes every provider without a CA of its own, a few at a time, each with its own
// oidcProbeTimeout so a slow one cannot use up the time of the rest.
func probeIssuers(ctx context.Context, client *http.Client, providers []OIDCProvider) []probeResult {
	results := make([]probeResult, len(providers))
	var probing sync.WaitGroup
	slots := make(chan struct{}, oidcProbeParallel)
	for i := range providers {
		if providers[i].CertificateAuthority != "" {
			continue
		}
		probing.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			probeCtx, cancel := context.WithTimeout(ctx, oidcProbeTimeout)
			defer cancel()
			results[i] = issuerVerifies(probeCtx, client, providers[i].IssuerURL)
		})
	}
	probing.Wait()
	return results
}

type probeResult int

const (
	probeVerified probeResult = iota
	probeRejected
	probeUnreachable
)

func issuerVerifies(ctx context.Context, client *http.Client, issuer string) probeResult {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(issuer, "/")+"/.well-known/openid-configuration", http.NoBody)
	if err != nil {
		return probeRejected
	}
	resp, err := client.Do(req)
	if err != nil {
		if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
			return probeRejected
		}
		return probeUnreachable
	}
	_ = resp.Body.Close()
	return probeVerified
}
