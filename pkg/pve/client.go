// Package pve connects to the Proxmox VE API.
package pve

import (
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

// Config locates the Proxmox VE API and how to sign in.
type Config struct {
	// URL is the API's address, such as https://pve.example.org:8006.
	URL string
	// Token is an API token as user@realm!name=secret.
	Token string
	// CAFile is a PEM file with the CA that signed the API's certificate, or any certificate of its
	// chain, each taken as a trust anchor. Empty means the system's trust store.
	CAFile string
	// Insecure skips verifying the API's certificate, as the administrator chose at install.
	Insecure bool
}

// Connect returns a client for the API that signs in with the token. It makes no request.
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

// ConnectSession returns a client for the API that acts with a user's session ticket, or the API
// token in its place, for work done on behalf of a signed-in user. It makes no request.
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

// Upstream returns the API's address and a transport that verifies its certificate, for passing on
// calls that carry credentials of their own. cfg.Token is not used. It makes no request.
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

// CheckStatus wraps a transport so that it fails on the answers go-proxmox would take as success.
// Connect and ConnectSession already use it, and a test's client needs it to see what they see.
func CheckStatus(next http.RoundTripper) http.RoundTripper { return statusChecked{next} }

// Reason says in a few words why a call to a node failed: the status Proxmox VE answered with and
// its reason text, as `HTTP 596: certificate verify failed`, or that the node did not answer in time.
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

// RefusedError is Proxmox VE refusing a request: a 401 for credentials it does not accept, a 403
// for privileges the account lacks. It is a proxmox.ErrNotAuthorized as well, the error go-proxmox
// gives both.
type RefusedError struct {
	// StatusCode is the answer's status, http.StatusUnauthorized or http.StatusForbidden.
	StatusCode int
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("HTTP %d: %s", e.StatusCode, proxmox.ErrNotAuthorized.Error())
}

func (*RefusedError) Unwrap() error { return proxmox.ErrNotAuthorized }

// Unauthenticated tells whether Proxmox VE refused a request's credentials, as for an API token that
// expired, was revoked or is wrong, rather than a privilege the account lacks.
func Unauthenticated(err error) bool {
	var refused *RefusedError
	return (errors.As(err, &refused) && refused.StatusCode == http.StatusUnauthorized) || errors.Is(err, ErrAuthentication)
}

// statusChecked turns into an error every answer go-proxmox would take as success without
// looking. go-proxmox fails only on 400, 500 and 501, so a 502 to 504 from a proxy in front of the
// API, or a 595 or 596 when pveproxy cannot reach the node a call is forwarded to, would otherwise
// read as a write that happened. go-proxmox maps 401 and 403 alike to ErrNotAuthorized, so they
// become a RefusedError that keeps the status. Kubehenge's clients sign in with a token or a ticket,
// for which go-proxmox makes no new session on a 401.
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

// transport returns the API's base URL and an HTTP client that verifies its certificate.
func (cfg Config) transport() (string, *http.Client, error) {
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", nil, fmt.Errorf("the Proxmox VE URL %q must be https://host[:port]", cfg.URL)
	}
	t, err := cfg.pool()
	if err != nil {
		return "", nil, err
	}
	return strings.TrimSuffix(u.String(), "/") + "/api2/json", &http.Client{Timeout: requestTimeout, Transport: failover{t}}, nil
}

// apiClient is transport for Connect and ConnectSession. A read's timeout holds for each address it
// tries, so that a node that hangs leaves the next one time to answer.
func (cfg Config) apiClient() (string, *http.Client, error) {
	base, httpClient, err := cfg.transport()
	if err != nil {
		return "", nil, err
	}
	t, err := cfg.pool()
	if err != nil {
		return "", nil, err
	}
	httpClient.Transport = statusChecked{failover{readBounded{t}}}
	return base, httpClient, nil
}

// pool returns the connection pool for the CA cfg trusts.
func (cfg Config) pool() (connections, error) {
	var pem []byte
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

// readRequestTimeout bounds a read of one address, which Proxmox VE answers from its own state. Writes and the calls
// that wait on a task keep requestTimeout. It is a variable only for the test that waits it out.
var readRequestTimeout = 30 * time.Second

// readBounded ends a GET or HEAD after readRequestTimeout. The method tells a read from a write, so
// no caller has to name itself. Calls passed on through Upstream do not go through it.
type readBounded struct{ next http.RoundTripper }

func (r readBounded) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		return r.next.RoundTrip(req) //nolint:wrapcheck // a RoundTripper passes its transport's error on
	}
	ctx, cancel := context.WithTimeout(req.Context(), readRequestTimeout)
	resp, err := r.next.RoundTrip(req.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err //nolint:wrapcheck // a RoundTripper passes its transport's error on
	}
	resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

// cancelOnClose keeps a read's deadline running until its body has been read.
type cancelOnClose struct {
	io.ReadCloser

	cancel context.CancelFunc
}

func (c *cancelOnClose) Close() error {
	defer c.cancel()
	return c.ReadCloser.Close() //nolint:wrapcheck // passes the body's error on
}

const (
	requestTimeout = 5 * time.Minute
	// idleConnsPerHost keeps the connections in use reusable: the interface asks about up to eight
	// clusters at once and the controller reconciles four, while Go's default of two idle
	// connections per host would close most of them after each request.
	idleConnsPerHost = 16
	// idleConnTimeout drops a connection before pveproxy closes it after five idle seconds.
	idleConnTimeout = 3 * time.Second
	// keepAlive is Go's default interval of TCP keep-alive probes.
	keepAlive = 30 * time.Second
)

// connections sends reads over kept connections and every other request over a connection of its
// own. pveproxy answers some calls, query-url-metadata among them, inside the worker that took
// them. While one waits, that worker serves nothing, and afterwards it drops every connection it
// held, requests already sent on them included. Go sends a dropped read again on a new connection,
// which only a worker that is serving accepts, but never a write.
type connections struct{ reads, writes *http.Transport }

func (c connections) RoundTrip(req *http.Request) (*http.Response, error) {
	t := c.writes
	if req.Method == http.MethodGet || req.Method == http.MethodHead {
		t = c.reads
	}
	resp, err := t.RoundTrip(req)
	return resp, certificateNamed(err)
}

// transports holds one connection pool per CA, keyed by its PEM ("" for the system's trust store)
// and whether verification is skipped, shared by every client: each new connection costs pveproxy
// a TLS handshake, and the credentials go with each request, never with the connection.
var transports = struct {
	sync.Mutex

	byPEM map[transportKey]connections
}{byPEM: map[transportKey]connections{}}

// readHeaderWait is how long a read waits for the answer's header before the next address is tried.
// A var so that a test can shorten it. A write waits as long as requestTimeout, since it may take
// long and is never sent again.
var readHeaderWait = 60 * time.Second

// dialWait is the wait for one address to accept a connection. A var so that a test can shorten it.
var dialWait = connectWait

// lookupHost is a var so that a test can replace the resolver.
var lookupHost = net.DefaultResolver.LookupHost

// dialResolved resolves a host name under the request's own context, then gives each address its
// own connect wait. The wait must not cover the lookup: a slow resolver is not a node that is down.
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
		MinVersion: tls.VersionTLS12,
		// Only on the administrator's --proxmox-insecure.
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
