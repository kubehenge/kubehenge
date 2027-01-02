package pve

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luthermonson/go-proxmox"
)

func TestClientsShareTheirConnections(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{}}`))
	}))
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := func(caFile string) *http.Transport {
		t.Helper()
		_, c, err := Config{URL: srv.URL, CAFile: caFile}.transport()
		if err != nil {
			t.Fatal(err)
		}
		p, ok := c.Transport.(failover).next.(connections)
		if !ok {
			t.Fatalf("transport %T", c.Transport)
		}
		return p.reads
	}
	first, second, system := pool(ca), pool(ca), pool("")
	if first != second {
		t.Error("two clients of one Proxmox VE have a connection pool each")
	}
	if first == system {
		t.Error("clients trusting different CAs share a connection pool")
	}
	if first.MaxIdleConnsPerHost < 12 {
		t.Errorf("%d idle connections kept, fewer than are in use at once", first.MaxIdleConnsPerHost)
	}
	c, err := Connect(Config{URL: srv.URL, Token: "kubehenge@pve!controller=s3cret", CAFile: ca}) //nolint:gosec // test data
	if err != nil {
		t.Fatal(err)
	}
	var reused atomic.Int32
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) {
		if i.Reused {
			reused.Add(1)
		}
	}})
	for range 10 {
		var v map[string]any
		if err := c.Get(ctx, "/version", &v); err != nil {
			t.Fatal(err)
		}
	}
	if reused.Load() == 0 {
		t.Error("ten requests one after another reused no connection")
	}
}

func TestWritesGoOnConnectionsOfTheirOwn(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{}}`))
	}))
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Connect(Config{URL: srv.URL, Token: "kubehenge@pve!controller=s3cret", CAFile: ca}) //nolint:gosec // test data
	if err != nil {
		t.Fatal(err)
	}
	var reused atomic.Int32
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{GotConn: func(i httptrace.GotConnInfo) {
		if i.Reused {
			reused.Add(1)
		}
	}})
	for range 3 {
		var v map[string]any
		if err := c.Get(ctx, "/version", &v); err != nil {
			t.Fatal(err)
		}
	}
	if reused.Load() == 0 {
		t.Fatal("three reads one after another reused no connection")
	}
	reused.Store(0)
	for _, write := range []func() error{
		func() error { return c.Post(ctx, "/access/roles", map[string]string{"roleid": "r"}, nil) },
		func() error { return c.Put(ctx, "/access/acl", map[string]string{"path": "/"}, nil) },
		func() error { return c.Delete(ctx, "/access/roles/r", nil) },
		func() error { return c.Post(ctx, "/access/roles", map[string]string{"roleid": "s"}, nil) },
	} {
		if err := write(); err != nil {
			t.Fatal(err)
		}
	}
	if n := reused.Load(); n != 0 {
		t.Errorf("%d writes went on a connection kept from an earlier request", n)
	}
}

func TestConnectedClientFailsOnEveryErrorStatus(t *testing.T) {
	t.Parallel()
	statuses := map[string]int{
		"/api2/json/version":   http.StatusOK,
		"/api2/json/proxy":     http.StatusBadGateway,
		"/api2/json/busy":      http.StatusServiceUnavailable,
		"/api2/json/node-gone": 595,
		"/api2/json/denied":    http.StatusForbidden,
		"/api2/json/revoked":   http.StatusUnauthorized,
		"/api2/json/missing":   http.StatusInternalServerError,
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(statuses[r.URL.Path])
		_, _ = w.Write([]byte(`{"data":null}`))
	}))
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Connect(Config{URL: srv.URL, Token: "kubehenge@pve!controller=s3cret", CAFile: ca}) //nolint:gosec // test data
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if err := c.Put(ctx, "/version", map[string]any{}, nil); err != nil {
		t.Errorf("a 200 failed: %v", err)
	}
	for _, path := range []string{"/proxy", "/busy", "/node-gone"} {
		err := c.Delete(ctx, path, nil)
		var apiErr *APIError
		if !errors.As(err, &apiErr) || !strings.HasPrefix(apiErr.Status, strconv.Itoa(statuses["/api2/json"+path])) {
			t.Errorf("%s: got %v, want the status as an error", path, err)
		}
	}
	if err := c.Delete(ctx, "/denied", nil); !proxmox.IsNotAuthorized(err) || Unauthenticated(err) {
		t.Errorf("a 403 gave %v, want go-proxmox's own not-authorised error for a missing privilege", err)
	}
	if err := c.Get(ctx, "/revoked", nil); !proxmox.IsNotAuthorized(err) || !Unauthenticated(err) {
		t.Errorf("a 401 gave %v, want go-proxmox's own not-authorised error for refused credentials", err)
	}
	if err := c.Delete(ctx, "/missing", nil); err == nil || !strings.HasPrefix(err.Error(), "500") {
		t.Errorf("a 500 gave %v, want go-proxmox's status line", err)
	}
}

func TestAReadThatTimesOutFailsOverToTheNextAddress(t *testing.T) { //nolint:paralleltest // sets a package variable that parallel tests would race on
	was := readRequestTimeout
	readRequestTimeout = time.Second
	t.Cleanup(func() { readRequestTimeout = was })
	primary := hung(t)
	fallback := newAnswerer(t, "fallback", http.StatusOK)
	cfg := ringFor(t, trustFile(t, primary), primary.URL, fallback.URL)
	cfg.Token = "kubehenge@pve!controller=s3cret"
	c, err := Connect(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var vms []any
	if err := ListVMs(t.Context(), c, &vms); err != nil && fallback.hits.Load() == 0 {
		t.Fatalf("the read did not reach the next address: %v", err)
	}
	if fallback.hits.Load() != 1 {
		t.Errorf("the next address was asked %d times, want once", fallback.hits.Load())
	}
}

func TestATokenTicketKeepsTheRemoteCA(t *testing.T) {
	t.Parallel()
	var authorisation atomic.Value
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorisation.Store(r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"data":null}`))
	}))
	t.Cleanup(srv.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	c, err := ConnectSession(Config{URL: srv.URL, Remote: &Remote{CA: ca}}, &Ticket{Token: "kubehenge@pve!ui=s3cret"}) //nolint:gosec // test data
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), "/version", nil); err != nil {
		t.Fatalf("with the location's own CA: %v", err)
	}
	if got := fmt.Sprint(authorisation.Load()); !strings.Contains(got, "kubehenge@pve!ui=s3cret") {
		t.Errorf("signed in with %q", got)
	}
}

func TestReadsEndAtTheReadTimeoutAndWritesDoNot(t *testing.T) { //nolint:paralleltest // sets a package variable that parallel tests would race on
	was := readRequestTimeout
	readRequestTimeout = 100 * time.Millisecond
	t.Cleanup(func() { readRequestTimeout = was })
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			<-r.Context().Done()
			panic(http.ErrAbortHandler)
		}
		time.Sleep(400 * time.Millisecond)
		_, _ = w.Write([]byte(`{"data":null}`))
	}))
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Connect(Config{URL: srv.URL, Token: "kubehenge@pve!controller=s3cret", CAFile: ca}) //nolint:gosec // test data
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Get(context.Background(), "/slow", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a read that hangs gave %v, want its deadline", err)
	}
	if err := c.Put(context.Background(), "/slow", map[string]any{}, nil); err != nil {
		t.Errorf("a write slower than the read timeout gave %v, want it to wait", err)
	}
}
