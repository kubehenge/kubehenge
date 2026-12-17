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
	oidcProbeTimeout  = 5 * time.Second
	oidcProbeParallel = 4
)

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
