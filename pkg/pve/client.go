// Package pve connects to the Proxmox VE API.
package pve

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/luthermonson/go-proxmox"
)

type Config struct {
	URL      string
	Token    string
	CAFile   string
	Insecure bool
	// CA is the PEM itself, used when CAFile is empty.
	CA       string
	Timeouts *Timeouts
}

type Timeouts struct {
	Read, Write time.Duration
}

func Connect(cfg Config) (*proxmox.Client, error) {
	id, secret, ok := strings.Cut(cfg.Token, "=")
	if !ok || !strings.Contains(id, "!") || secret == "" {
		return nil, errors.New("the Proxmox VE API token must be user@realm!name=secret")
	}
	base, httpClient, err := cfg.apiClient()
	if err != nil {
		return nil, err
	}
	return proxmox.NewClient(base, proxmox.WithHTTPClient(httpClient), proxmox.WithAPIToken(id, secret)), nil
}

func ConnectSession(cfg Config, t *Ticket) (*proxmox.Client, error) {
	if t != nil && t.Token != "" {
		return Connect(Config{URL: cfg.URL, Token: t.Token, CAFile: cfg.CAFile, Insecure: cfg.Insecure})
	}
	if t == nil || t.Ticket == "" || t.CSRF == "" {
		return nil, errors.New("a Proxmox VE session ticket with its CSRF token is needed")
	}
	base, httpClient, err := cfg.apiClient()
	if err != nil {
		return nil, err
	}
	return proxmox.NewClient(base, proxmox.WithHTTPClient(httpClient), proxmox.WithSession(t.Ticket, t.CSRF)), nil
}

func (cfg Config) Upstream() (*url.URL, http.RoundTripper, error) {
	_, httpClient, err := cfg.transport()
	if err != nil {
		return nil, nil, err
	}
	u, err := url.Parse(strings.TrimSuffix(cfg.URL, "/"))
	if err != nil {
		return nil, nil, fmt.Errorf("the Proxmox VE URL %q: %w", cfg.URL, err)
	}
	return u, httpClient.Transport, nil
}

func CheckStatus(next http.RoundTripper) http.RoundTripper { return statusChecked{next} }

func Reason(err error) string {
	var api *APIError
	switch {
	case errors.As(err, &api):
		code, text, _ := strings.Cut(api.Status, " ")
		if text = strings.TrimSpace(text); text != "" {
			return "HTTP " + code + ": " + text
		}
		return "HTTP " + code
	case errors.Is(err, context.DeadlineExceeded):
		return "no answer in time"
	case errors.Is(err, proxmox.ErrNotAuthorized), errors.Is(err, ErrForbidden), errors.Is(err, ErrAuthentication):
		return "not authorised"
	}
	return err.Error()
}

type RefusedError struct {
	StatusCode int
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("HTTP %d: %s", e.StatusCode, proxmox.ErrNotAuthorized.Error())
}

func (*RefusedError) Unwrap() error { return proxmox.ErrNotAuthorized }

func Unauthenticated(err error) bool {
	var refused *RefusedError
	return (errors.As(err, &refused) && refused.StatusCode == http.StatusUnauthorized) || errors.Is(err, ErrAuthentication)
}

type statusChecked struct{ next http.RoundTripper }

func (s statusChecked) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := s.next.RoundTrip(req)
	if err != nil {
		return nil, err //nolint:wrapcheck // a RoundTripper passes its transport's error on; http.Client adds the method and URL
	}
	switch c := resp.StatusCode; {
	case c >= 200 && c < 300, c == http.StatusBadRequest, c == http.StatusInternalServerError, c == http.StatusNotImplemented:
		return resp, nil
	case c == http.StatusUnauthorized, c == http.StatusForbidden:
		_ = resp.Body.Close()
		return nil, &RefusedError{StatusCode: c}
	}
	_ = resp.Body.Close()
	return nil, &APIError{Method: req.Method, Path: req.URL.Path, Status: resp.Status}
}

func (cfg Config) timeouts() Timeouts {
	if cfg.Timeouts == nil {
		return Timeouts{}
	}
	return *cfg.Timeouts
}

func (cfg Config) transport() (string, *http.Client, error) {
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", nil, fmt.Errorf("the Proxmox VE URL %q must be https://host[:port]", cfg.URL)
	}
	t, err := cfg.pool()
	if err != nil {
		return "", nil, err
	}
	return strings.TrimSuffix(u.String(), "/") + "/api2/json", &http.Client{Timeout: cmp.Or(cfg.timeouts().Write, requestTimeout), Transport: failover{t}}, nil
}

func (cfg Config) apiClient() (string, *http.Client, error) {
	base, httpClient, err := cfg.transport()
	if err != nil {
		return "", nil, err
	}
	t, err := cfg.pool()
	if err != nil {
		return "", nil, err
	}
	httpClient.Transport = statusChecked{failover{readBounded{next: t, limit: cfg.timeouts().Read}}}
	return base, httpClient, nil
}

func (cfg Config) pool() (connections, error) {
	pem := []byte(cfg.CA)
	if cfg.CAFile != "" {
		var err error
		if pem, err = os.ReadFile(cfg.CAFile); err != nil {
			return connections{}, fmt.Errorf("the Proxmox VE CA: %w", err)
		}
	}
	t, err := sharedTransport(pem, cfg.Insecure)
	if err != nil {
		return connections{}, fmt.Errorf("%s: %w", cfg.CAFile, err)
	}
	return t, nil
}

var readRequestTimeout = 30 * time.Second

type readBounded struct {
	next  http.RoundTripper
	limit time.Duration
}

func (r readBounded) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		return r.next.RoundTrip(req) //nolint:wrapcheck // a RoundTripper passes its transport's error on
	}
	ctx, cancel := context.WithTimeout(req.Context(), cmp.Or(r.limit, readRequestTimeout))
	resp, err := r.next.RoundTrip(req.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err //nolint:wrapcheck // a RoundTripper passes its transport's error on
	}
	resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

type cancelOnClose struct {
	io.ReadCloser

	cancel context.CancelFunc
}

func (c *cancelOnClose) Close() error {
	defer c.cancel()
	return c.ReadCloser.Close() //nolint:wrapcheck // passes the body's error on
}

const (
	requestTimeout   = 5 * time.Minute
	idleConnsPerHost = 16
	idleConnTimeout  = 3 * time.Second
	keepAlive        = 30 * time.Second
)

type connections struct{ reads, writes *http.Transport }

func (c connections) RoundTrip(req *http.Request) (*http.Response, error) {
	t := c.writes
	if req.Method == http.MethodGet || req.Method == http.MethodHead {
		t = c.reads
	}
	resp, err := t.RoundTrip(req)
	return resp, certificateNamed(err)
}

var transports = struct {
	sync.Mutex

	byPEM map[transportKey]connections
}{byPEM: map[transportKey]connections{}}

var readHeaderWait = 60 * time.Second

var dialWait = connectWait

var lookupHost = net.DefaultResolver.LookupHost

func dialResolved(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("split %q: %w", address, err)
	}
	addrs := []string{host}
	if net.ParseIP(host) == nil {
		if addrs, err = lookupHost(ctx, host); err != nil {
			return nil, &net.OpError{Op: "dial", Net: network, Err: err}
		}
	}
	dialer := &net.Dialer{Timeout: dialWait, KeepAlive: keepAlive}
	var first error
	for _, a := range addrs {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(a, port))
		if err == nil {
			return conn, nil
		}
		if first == nil {
			first = err
		}
	}
	if first == nil {
		first = &net.OpError{Op: "dial", Net: network, Err: errors.New("no address")}
	}
	return nil, first
}

type transportKey struct {
	pem      string
	insecure bool
}

func sharedTransport(pem []byte, insecure bool) (connections, error) {
	transports.Lock()
	defer transports.Unlock()
	key := transportKey{pem: string(pem), insecure: insecure}
	if t, ok := transports.byPEM[key]; ok {
		return t, nil
	}
	tlsConfig := &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: insecure, //nolint:gosec // the administrator's explicit choice for this API
	}
	if len(pem) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return connections{}, errors.New("no PEM certificate in it")
		}
		tlsConfig.RootCAs = pool
	}
	defaults, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return connections{}, errors.New("http.DefaultTransport has been replaced by one that cannot be cloned")
	}
	reads := defaults.Clone()
	reads.DialContext = dialResolved
	reads.TLSHandshakeTimeout = connectWait
	reads.TLSClientConfig = tlsConfig
	reads.Proxy = http.ProxyFromEnvironment
	reads.MaxIdleConnsPerHost = idleConnsPerHost
	reads.IdleConnTimeout = idleConnTimeout
	writes := reads.Clone()
	writes.ResponseHeaderTimeout = 0
	reads.ResponseHeaderTimeout = readHeaderWait
	writes.DisableKeepAlives = true
	c := connections{reads: reads, writes: writes}
	transports.byPEM[key] = c
	return c, nil
}
