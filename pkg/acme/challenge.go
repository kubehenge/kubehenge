package acme

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/go-acme/lego/v5/challenge/http01"
	"github.com/go-acme/lego/v5/challenge/tlsalpn01"
)

const ALPNProtocol = tlsalpn01.ACMETLS1Protocol

type challenges struct {
	mu    sync.RWMutex
	certs map[string]*tls.Certificate
	paths map[string]string
}

type alpnProvider struct{ c *challenges }

func (p *alpnProvider) Present(_ context.Context, domain, _, keyAuth string) error {
	cert, err := tlsalpn01.ChallengeCert(domain, keyAuth)
	if err != nil {
		return err //nolint:wrapcheck // lego names the failure
	}
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	if p.c.certs == nil {
		p.c.certs = map[string]*tls.Certificate{}
	}
	p.c.certs[strings.ToLower(domain)] = cert
	return nil
}

func (p *alpnProvider) CleanUp(_ context.Context, domain, _, _ string) error {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	delete(p.c.certs, strings.ToLower(domain))
	return nil
}

type httpProvider struct{ c *challenges }

func (p *httpProvider) Present(_ context.Context, _, token, keyAuth string) error {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	if p.c.paths == nil {
		p.c.paths = map[string]string{}
	}
	p.c.paths[http01.ChallengePath(token)] = keyAuth
	return nil
}

func (p *httpProvider) CleanUp(_ context.Context, _, token, _ string) error {
	p.c.mu.Lock()
	defer p.c.mu.Unlock()
	delete(p.c.paths, http01.ChallengePath(token))
	return nil
}

func (m *Manager) ChallengeCertificate(hello *tls.ClientHelloInfo) *tls.Certificate {
	if hello == nil || !slices.Contains(hello.SupportedProtos, ALPNProtocol) {
		return nil
	}
	m.challenges.mu.RLock()
	defer m.challenges.mu.RUnlock()
	return m.challenges.certs[strings.ToLower(hello.ServerName)]
}

func (m *Manager) ALPNPending(hello *tls.ClientHelloInfo) bool {
	return m.ChallengeCertificate(hello) != nil
}

func (m *Manager) ConfigForClient(base *tls.Config) func(*tls.ClientHelloInfo) (*tls.Config, error) {
	return func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		if !m.ALPNPending(hello) {
			return nil, nil
		}
		cfg := base.Clone()
		cfg.NextProtos = append(slices.Clone(cfg.NextProtos), ALPNProtocol)
		return cfg, nil
	}
}

func (m *Manager) HTTPHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.challenges.mu.RLock()
		keyAuth, ok := m.challenges.paths[r.URL.Path]
		m.challenges.mu.RUnlock()
		if ok && r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(keyAuth))
			return
		}
		target := url.URL{Scheme: "https", Host: hostOf(r.Host), Path: r.URL.Path, RawQuery: r.URL.RawQuery}
		http.Redirect(w, r, target.String(), http.StatusPermanentRedirect)
	})
}

func hostOf(hostport string) string {
	if i := strings.LastIndex(hostport, ":"); i >= 0 && !strings.HasSuffix(hostport, "]") {
		hostport = hostport[:i]
	}
	return hostport
}
