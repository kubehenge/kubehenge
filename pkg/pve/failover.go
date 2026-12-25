package pve

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// connectWait bounds a connection to the API, TLS handshake included. Go's default is 30
	// seconds, which would make a node that is down cost every request that long before it fails over.
	connectWait = 5 * time.Second
	// apiPort is the port of Proxmox VE's API on every node.
	apiPort = "8006"
	// nodeType is the type of a node's entry in the cluster's lists.
	nodeType = "node"
)

// ring is the addresses of one API: its primary, then its fallbacks in order. One is in use.
type ring struct {
	// hosts are the URL hosts, the primary's first. They never change after the ring is made.
	hosts []string
	inUse int
}

// rings holds the ring of each primary's host, kept in memory for the process.
var rings = struct {
	sync.Mutex

	byPrimary map[string]*ring
}{byPrimary: map[string]*ring{}}

// endpointHost is the host of an https://host[:port] URL.
func endpointHost(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.User != nil {
		return "", fmt.Errorf("the Proxmox VE URL %q must be https://host[:port]", raw)
	}
	return hostKey(u.Host), nil
}

// hostKey is a URL host as the rings know it: lower case, with the API's port where it has none.
func hostKey(host string) string {
	host = strings.ToLower(host)
	if _, _, err := net.SplitHostPort(host); err != nil {
		return net.JoinHostPort(strings.Trim(host, "[]"), apiPort)
	}
	return host
}

// SetFallbacks names further addresses of the API at primary, tried in order when the one in use
// gives no connection. It holds for every client of this process. An empty list removes them.
func SetFallbacks(primary string, fallbacks []string) error {
	host, err := endpointHost(primary)
	if err != nil {
		return err
	}
	hosts := []string{host}
	for _, f := range fallbacks {
		h, hostErr := endpointHost(f)
		if hostErr != nil {
			return fmt.Errorf("a Proxmox VE fallback URL: %w", hostErr)
		}
		if slices.Contains(hosts, h) {
			return fmt.Errorf("the Proxmox VE fallback URL %q is the primary or listed twice", f)
		}
		hosts = append(hosts, h)
	}
	rings.Lock()
	defer rings.Unlock()
	switch old := rings.byPrimary[host]; {
	case len(hosts) == 1:
		delete(rings.byPrimary, host)
	case old == nil:
		rings.byPrimary[host] = &ring{hosts: hosts}
	case !slices.Equal(old.hosts, hosts):
		rings.byPrimary[host] = &ring{hosts: hosts, inUse: max(slices.Index(hosts, old.hosts[old.inUse]), 0)}
	}
	return nil
}

// Fallback is the URL of the fallback in use for the API at primary, "" while the primary is.
func Fallback(primary string) string {
	host, err := endpointHost(primary)
	if err != nil {
		return ""
	}
	r, i := current(host)
	if i == 0 {
		return ""
	}
	return "https://" + r.hosts[i]
}

// current is the ring of the API a request goes to, and the index in it that is in use.
func current(host string) (*ring, int) {
	rings.Lock()
	defer rings.Unlock()
	r := rings.byPrimary[hostKey(host)]
	if r == nil {
		return nil, 0
	}
	return r, r.inUse
}

// moveFrom has the next address take over from i, unless another request has moved it already.
func (r *ring) moveFrom(i int) {
	rings.Lock()
	defer rings.Unlock()
	if r.inUse == i {
		r.inUse = (i + 1) % len(r.hosts)
	}
}

// failover sends a request to the address in use, and on to the others when it gets no connection.
// A read is also sent again when the connection broke before the answer's header. A write that got
// a connection is never sent again, nor is one whose body cannot be replayed, but its failure still
// moves the address in use for the caller's own retry. Any HTTP answer is final.
type failover struct{ next http.RoundTripper }

// cloneFor copies req to host, setting connected once a connection is got. Every copy after the first
// gets a fresh body.
func cloneFor(req *http.Request, host string, attemptNumber int, connected *atomic.Bool) (*http.Request, error) {
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }}
	attempt := req.Clone(httptrace.WithClientTrace(req.Context(), trace))
	attempt.URL.Host, attempt.Host = host, host
	if attemptNumber > 0 && req.Body != nil && req.Body != http.NoBody {
		body, err := req.GetBody()
		if err != nil {
			return nil, fmt.Errorf("replaying the request's body: %w", err)
		}
		attempt.Body = body
	}
	return attempt, nil
}

// ended says whether the request's context has ended. A deadline means the node did not answer in
// time: the request is over, but the next one goes elsewhere. A cancelled context says nothing
// about the node.
func (r *ring) ended(ctx context.Context, i int) bool {
	err := ctx.Err()
	if errors.Is(err, context.DeadlineExceeded) {
		r.moveFrom(i)
	}
	return err != nil
}

func (f failover) RoundTrip(req *http.Request) (*http.Response, error) {
	r, start := current(req.URL.Host)
	if r == nil {
		return f.next.RoundTrip(req) //nolint:wrapcheck // a RoundTripper passes its transport's error on
	}
	replayable := req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
	read := req.Method == http.MethodGet || req.Method == http.MethodHead
	var primaryErr, firstErr error
	for n := range r.hosts {
		i := (start + n) % len(r.hosts)
		var connected atomic.Bool
		attempt, err := cloneFor(req, r.hosts[i], n, &connected)
		if err != nil {
			return nil, err
		}
		resp, err := f.next.RoundTrip(attempt)
		if err == nil {
			return resp, nil
		}
		if r.ended(req.Context(), i) {
			return nil, err //nolint:wrapcheck // a RoundTripper passes its transport's error on
		}
		r.moveFrom(i)
		if i == 0 {
			primaryErr = err
		}
		if firstErr == nil {
			firstErr = err
		}
		if !replayable || (connected.Load() && !read) {
			break
		}
	}
	// The primary's error, so that today's messages stay as they are.
	if primaryErr != nil {
		return nil, primaryErr
	}
	return nil, firstErr
}

// OtherNodes lists the address of every member node but the one that answers the call, by node.
func OtherNodes(ctx context.Context, get Getter) (map[string]string, error) {
	var res []clusterNode
	if err := get(ctx, "/cluster/status", &res); err != nil {
		return nil, err
	}
	addresses := map[string]string{}
	for _, r := range res {
		if r.Type == nodeType && r.IP != "" && r.Local == 0 {
			addresses[r.Name] = r.IP
		}
	}
	return addresses, nil
}

// FallbackFor returns the URL a node's API is reached at from here with a certificate cfg
// verifies, "" where there is none, and whether the node gave a connection. address is the node's
// address, with a port where it is not 8006. An address is preferred to a name in its certificate
// that resolves to it, since it survives an outage of DNS.
func FallbackFor(ctx context.Context, cfg Config, address string) (string, bool) {
	pool, err := cfg.pool()
	if err != nil {
		return "", false
	}
	conf := pool.reads.TLSClientConfig
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		host, port = strings.Trim(address, "[]"), apiPort
	}
	ctx, cancel := context.WithTimeout(ctx, connectWait)
	defer cancel()
	dial := net.JoinHostPort(host, port)
	answered, err := handshake(ctx, dial, host, conf)
	if err == nil {
		return "https://" + dial, true
	}
	var mismatch x509.HostnameError
	if !answered || !errors.As(err, &mismatch) || mismatch.Certificate == nil {
		return "", answered
	}
	for _, name := range mismatch.Certificate.DNSNames {
		if strings.HasPrefix(name, "*") || !resolvesTo(ctx, name, host) {
			continue
		}
		if _, err = handshake(ctx, dial, name, conf); err == nil {
			return "https://" + net.JoinHostPort(name, port), true
		}
	}
	return "", true
}

// handshake connects to dial and verifies the certificate for serverName, and says whether the
// connection was made.
func handshake(ctx context.Context, dial, serverName string, conf *tls.Config) (bool, error) {
	conn, err := (&net.Dialer{Timeout: connectWait}).DialContext(ctx, "tcp", dial)
	if err != nil {
		return false, fmt.Errorf("connecting to %s: %w", dial, err)
	}
	defer func() { _ = conn.Close() }()
	c := conf.Clone()
	c.ServerName = serverName
	return true, tls.Client(conn, c).HandshakeContext(ctx) //nolint:wrapcheck // the caller reads the verification error's type
}

func resolvesTo(ctx context.Context, name, host string) bool {
	want, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	found, err := net.DefaultResolver.LookupNetIP(ctx, "ip", name)
	return err == nil && slices.ContainsFunc(found, func(a netip.Addr) bool { return a.Unmap() == want.Unmap() })
}
