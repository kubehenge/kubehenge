package appliance

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http/httpproxy"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const (
	kibibyte         = 1024
	maxProxyCABundle = 256 * kibibyte
	maxNoProxy       = 200
)

const (
	schemeHTTP  = "http"
	schemeHTTPS = "https"
)

var alwaysNoProxy = []string{"localhost", "127.0.0.1", ".svc", ".cluster.local"}

var noProxyEntry = regexp.MustCompile(`^[A-Za-z0-9*._:/\[\]-]+$`)

var proxyHost = regexp.MustCompile(`^([A-Za-z0-9]([-A-Za-z0-9.]*[A-Za-z0-9])?|[0-9A-Fa-f:]+)$`)

type Proxy struct {
	URL           string   `json:"url,omitempty"`
	User          string   `json:"user,omitempty"`
	Password      string   `json:"password,omitempty"`
	PasswordSet   bool     `json:"passwordSet,omitempty"`
	ClearPassword bool     `json:"clearPassword,omitempty"`
	NoProxy       []string `json:"noProxy,omitempty"`
	CABundle      string   `json:"caBundle,omitempty"`
	Bundle        string   `json:"bundle,omitempty"`
}

func (p *Proxy) Enabled() bool { return p != nil && p.URL != "" }

const redactedPassword = "xxxxx"

func (p *Proxy) FullURL() string {
	if p == nil || p.User == "" {
		if p == nil {
			return ""
		}
		return p.URL
	}
	u, err := url.Parse(p.URL)
	if err != nil {
		return p.URL
	}
	if p.Password == "" {
		u.User = url.User(p.User)
	} else {
		u.User = url.UserPassword(p.User, p.Password)
	}
	return u.String()
}

func (p *Proxy) Redacted() *Proxy {
	if p == nil {
		return nil
	}
	out := *p
	out.PasswordSet = p.Password != ""
	out.Password = ""
	out.ClearPassword = false
	return &out
}

func (p *Proxy) KeepsSecret(saved *Proxy) {
	if p == nil {
		return
	}
	if p.Password == "" && !p.ClearPassword && saved != nil && p.User != "" && p.User == saved.User {
		p.Password = saved.Password
	}
	p.ClearPassword = false
	p.PasswordSet = false
}

func (p *Proxy) Secrets() []string {
	if p == nil || p.Password == "" {
		return nil
	}
	userinfo := url.UserPassword(p.User, p.Password).String()
	secrets := []string{
		userinfo, p.User + ":" + p.Password,
		url.QueryEscape(p.Password), url.PathEscape(p.Password), p.Password,
	}
	if _, escaped, found := strings.Cut(userinfo, ":"); found {
		secrets = append(secrets, escaped)
	}
	return secrets
}

func checkProxySetting(p *Proxy, pr *problems) {
	if p == nil {
		return
	}
	if p.URL == "" {
		if len(p.NoProxy) > 0 || p.CABundle != "" {
			pr.addf("Proxy address: needed for its exceptions and certificate authority")
		}
		return
	}
	u, err := url.Parse(p.URL)
	switch {
	case err != nil || (u.Scheme != schemeHTTP && u.Scheme != schemeHTTPS) || u.Hostname() == "":
		pr.addf("Proxy address: an http:// or https:// URL with a host, such as http://proxy.example.com:3128")
	case !proxyHost.MatchString(u.Hostname()):
		pr.addf("Proxy address: a host of letters, digits, dots and hyphens, with no underscore or trailing dot")
	case (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "":
		pr.addf("Proxy address: no path, query or fragment")
	case u.User != nil:
		pr.addf("Proxy address: no user name or password, which have fields of their own")
	}
	if p.Password != "" && p.User == "" {
		pr.addf("Proxy password: needs a user name")
	}
	checkProxyExceptions(p, pr)
	if p.CABundle != "" {
		if plain, err := provisioner.PlainAuthorityBundle(p.CABundle, maxProxyCABundle); err != nil {
			pr.addf("Proxy certificate authority: %s", err)
		} else {
			p.CABundle = plain
		}
	}
}

func checkProxyExceptions(p *Proxy, pr *problems) {
	if len(p.NoProxy) > maxNoProxy {
		pr.addf("Proxy exceptions: at most %d", maxNoProxy)
	}
	for _, e := range p.NoProxy {
		if !noProxyEntry.MatchString(e) {
			pr.addf("Proxy exceptions: %q is no host name, domain, address or network", e)
			continue
		}
		if strings.Contains(e, "/") {
			if _, err := netip.ParsePrefix(e); err != nil {
				pr.addf("Proxy exceptions: %q is no network such as 10.0.0.0/8", e)
			}
		}
	}
}

func (s *Settings) NoProxyList(proxmoxURLs ...string) []string {
	if !s.Proxy.Enabled() {
		return nil
	}
	list := slices.Clone(alwaysNoProxy)
	for _, raw := range proxmoxURLs {
		if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
			list = append(list, u.Hostname())
		}
	}
	for _, a := range slices.Concat(s.NodeAddresses, s.NodeAddressesIPv6) {
		if prefix, err := netip.ParsePrefix(a); err == nil {
			list = append(list, prefix.Masked().String())
		}
	}
	if r, err := s.ranges(); err == nil {
		list = append(list, r.pods...)
		list = append(list, r.services...)
	}
	list = append(list, s.Proxy.NoProxy...)
	seen := map[string]bool{}
	return slices.DeleteFunc(list, func(e string) bool {
		dup := seen[e]
		seen[e] = true
		return dup
	})
}

func (s *Settings) EgressWarnings() []string {
	if !s.Proxy.Enabled() {
		return nil
	}
	var out []string
	var addresses []string
	for _, registry := range slices.Sorted(maps.Keys(s.RegistryMirrors)) {
		addresses = append(addresses, s.RegistryMirrors[registry]...)
	}
	if s.ReleaseMirror != nil {
		addresses = append(addresses, s.ReleaseMirror.URL)
	}
	if line := provisioner.MirrorProxyWarning(provisioner.MirrorsViaProxy(addresses, s.NoProxyList(""))); line != "" {
		out = append(out, line)
	}
	return out
}

func (p *Proxy) Env(noProxy []string) []string {
	if !p.Enabled() {
		return nil
	}
	joined := strings.Join(noProxy, ",")
	full := p.FullURL()
	return []string{
		"HTTP_PROXY=" + full, "HTTPS_PROXY=" + full, "NO_PROXY=" + joined,
		"http_proxy=" + full, "https_proxy=" + full, "no_proxy=" + joined,
	}
}

func (p *Proxy) Transport(noProxy []string) (*http.Transport, error) {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("http.DefaultTransport has been replaced by one that cannot be cloned")
	}
	t := base.Clone()
	if !p.Enabled() {
		return t, nil
	}
	cfg := httpproxy.Config{HTTPProxy: p.FullURL(), HTTPSProxy: p.FullURL(), NoProxy: strings.Join(noProxy, ",")}
	proxyFunc := cfg.ProxyFunc()
	t.Proxy = func(r *http.Request) (*url.URL, error) { return proxyFunc(r.URL) }
	if p.CABundle != "" {
		pool, err := x509.SystemCertPool()
		if err != nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM([]byte(p.trust())) {
			return nil, errors.New("the proxy certificate authority holds no PEM certificate")
		}
		t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
	}
	return t, nil
}

func (p *Proxy) trust() string {
	if p.Bundle != "" {
		return p.Bundle
	}
	return p.CABundle
}

type SavedTransport struct {
	Dir        string
	ProxmoxURL string
	ExtraCA    string

	mu    sync.Mutex
	stamp time.Time
	size  int64
	rt    http.RoundTripper
}

func (t *SavedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rt, err := t.current()
	if err != nil {
		return nil, err
	}
	return rt.RoundTrip(r) //nolint:wrapcheck // the transport's own errors
}

func (t *SavedTransport) Clone() (*http.Transport, error) {
	rt, err := t.current()
	if err != nil {
		return nil, err
	}
	base, ok := rt.(*http.Transport)
	if !ok {
		return nil, errors.New("the saved transport is not an http.Transport")
	}
	return base.Clone(), nil
}

func (t *SavedTransport) current() (http.RoundTripper, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	path := filepath.Join((&Appliance{Dir: t.Dir}).workdir(), "settings.json")
	info, statErr := os.Stat(path)
	if t.rt != nil && statErr == nil && info.ModTime().Equal(t.stamp) && info.Size() == t.size {
		return t.rt, nil
	}
	saved := (&Appliance{Dir: t.Dir}).SavedSettings()
	var p *Proxy
	var noProxy []string
	if saved != nil {
		p, noProxy = saved.Proxy, saved.NoProxyList((&Appliance{Dir: t.Dir, ProxmoxURL: t.ProxmoxURL}).Endpoints()...)
	}
	transport, err := p.Transport(noProxy)
	if err != nil {
		return nil, fmt.Errorf("the saved proxy setting: %w", err)
	}
	if !p.Enabled() {
		transport.Proxy = http.ProxyFromEnvironment
	}
	if saved != nil {
		if err = saved.ReleaseMirror.Mirror().Trust(transport); err != nil {
			return nil, fmt.Errorf("the saved release mirror: %w", err)
		}
		if err = trustSiteCA(transport, saved.siteTrust()); err != nil {
			return nil, fmt.Errorf("the saved site CA: %w", err)
		}
	}
	if err = trustSiteCA(transport, t.ExtraCA); err != nil {
		return nil, err
	}
	t.rt = transport
	if statErr == nil {
		t.stamp, t.size = info.ModTime(), info.Size()
	}
	return t.rt, nil
}
