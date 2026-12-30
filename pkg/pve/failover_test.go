package pve

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// answerer is a Proxmox VE API that names itself and counts what it receives.
type answerer struct {
	*httptest.Server

	hits atomic.Int32
	body atomic.Value
}

func newAnswerer(t *testing.T, name string, status int) *answerer {
	t.Helper()
	a := &answerer{}
	a.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.hits.Add(1)
		raw, _ := io.ReadAll(r.Body)
		a.body.Store(string(raw))
		w.WriteHeader(status)
		_, _ = w.Write([]byte(name))
	}))
	t.Cleanup(a.Close)
	return a
}

// dead is the address of a node that refuses connections.
func dead(t *testing.T) string {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
	return "https://" + l.Addr().String()
}

// trustFile is a CA file for the certificate every httptest server serves.
func trustFile(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// ringFor names the fallbacks of primary for this test and returns the config that reaches it.
func ringFor(t *testing.T, ca, primary string, fallbacks ...string) Config {
	t.Helper()
	if err := SetFallbacks(primary, fallbacks); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetFallbacks(primary, nil) })
	return Config{URL: primary, CAFile: ca}
}

func inUse(t *testing.T, primary string) int {
	t.Helper()
	host, err := endpointHost(primary)
	if err != nil {
		t.Fatal(err)
	}
	_, i := current(host)
	return i
}

// send makes one request to the API's /version. A body that is not a *strings.Reader cannot be replayed.
func send(ctx context.Context, cfg Config, method string, body io.Reader) (string, error) {
	base, client, err := cfg.transport()
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, method, base+"/version", body)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	return strings.TrimSpace(resp.Status + " " + string(raw)), err
}

func TestWithoutFallbacksARefusedRequestFailsAsItDid(t *testing.T) {
	t.Parallel()
	ok := newAnswerer(t, "x", http.StatusOK)
	cfg := Config{URL: dead(t), CAFile: trustFile(t, ok.Server)}
	_, err := send(t.Context(), cfg, http.MethodGet, nil)
	if err == nil || !strings.Contains(err.Error(), "connect") && !strings.Contains(err.Error(), "refused") {
		t.Fatalf("got %v, want the dial error", err)
	}
}

func TestAReadMovesToTheFallbackAndStaysThere(t *testing.T) {
	t.Parallel()
	fallback := newAnswerer(t, "fallback", http.StatusOK)
	primary := dead(t)
	cfg := ringFor(t, trustFile(t, fallback.Server), primary, fallback.URL)
	for range 2 {
		got, err := send(t.Context(), cfg, http.MethodGet, nil)
		if err != nil || got != "200 OK fallback" {
			t.Fatalf("got %q, %v", got, err)
		}
	}
	if i := inUse(t, primary); i != 1 {
		t.Errorf("address in use = %d, want the fallback", i)
	}
}

func TestAWriteThatGotNoConnectionIsSentOnceToTheFallback(t *testing.T) {
	t.Parallel()
	fallback := newAnswerer(t, "fallback", http.StatusOK)
	cfg := ringFor(t, trustFile(t, fallback.Server), dead(t), fallback.URL)
	got, err := send(t.Context(), cfg, http.MethodPost, strings.NewReader("payload"))
	if err != nil || got != "200 OK fallback" {
		t.Fatalf("got %q, %v", got, err)
	}
	if fallback.hits.Load() != 1 || fallback.body.Load() != "payload" {
		t.Errorf("fallback got %d requests with body %v", fallback.hits.Load(), fallback.body.Load())
	}
}

// brokenAfterRequest accepts a request and drops the connection without an answer.
func brokenAfterRequest(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			return
		}
		if conn, _, err := hijacker.Hijack(); err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAWriteThatGotAConnectionIsNeverSentAgainButTheNextOneMoves(t *testing.T) {
	t.Parallel()
	primary := brokenAfterRequest(t)
	fallback := newAnswerer(t, "fallback", http.StatusOK)
	cfg := ringFor(t, trustFile(t, fallback.Server), primary.URL, fallback.URL)
	if _, err := send(t.Context(), cfg, http.MethodPost, strings.NewReader("a")); err == nil {
		t.Fatal("the write that lost its connection succeeded")
	}
	if fallback.hits.Load() != 0 {
		t.Fatal("the write was sent again")
	}
	if got, err := send(t.Context(), cfg, http.MethodPost, strings.NewReader("b")); err != nil || got != "200 OK fallback" {
		t.Fatalf("next write: got %q, %v", got, err)
	}
}

func TestAReadThatLostItsConnectionIsSentToTheFallback(t *testing.T) {
	t.Parallel()
	primary := brokenAfterRequest(t)
	fallback := newAnswerer(t, "fallback", http.StatusOK)
	cfg := ringFor(t, trustFile(t, fallback.Server), primary.URL, fallback.URL)
	if got, err := send(t.Context(), cfg, http.MethodGet, nil); err != nil || got != "200 OK fallback" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestABodyThatCannotBeReplayedIsSentOnceAndTheRetryLandsOnTheFallback(t *testing.T) {
	t.Parallel()
	fallback := newAnswerer(t, "fallback", http.StatusOK)
	cfg := ringFor(t, trustFile(t, fallback.Server), dead(t), fallback.URL)
	if _, err := send(t.Context(), cfg, http.MethodPost, io.NopCloser(strings.NewReader("a"))); err == nil {
		t.Fatal("the write succeeded")
	}
	if fallback.hits.Load() != 0 {
		t.Fatal("a body that cannot be replayed was sent to the fallback")
	}
	if got, err := send(t.Context(), cfg, http.MethodPost, io.NopCloser(strings.NewReader("a"))); err != nil || got != "200 OK fallback" {
		t.Fatalf("retry: got %q, %v", got, err)
	}
}

func TestAnyHTTPAnswerIsFinal(t *testing.T) {
	t.Parallel()
	fallback := newAnswerer(t, "fallback", http.StatusOK)
	for _, status := range []int{http.StatusInternalServerError, 595, 596, http.StatusUnauthorized} {
		primary := newAnswerer(t, "primary", status)
		cfg := ringFor(t, trustFile(t, fallback.Server), primary.URL, fallback.URL)
		got, err := send(t.Context(), cfg, http.MethodGet, nil)
		if err != nil || !strings.HasSuffix(got, " primary") {
			t.Errorf("status %d: got %q, %v", status, got, err)
		}
		if inUse(t, primary.URL) != 0 {
			t.Errorf("status %d moved the address in use", status)
		}
	}
	if fallback.hits.Load() != 0 {
		t.Error("an answer of the primary's was not final")
	}
}

func TestAPrimaryWhoseCertificateDoesNotNameItsHostFailsOver(t *testing.T) {
	t.Parallel()
	fallback := newAnswerer(t, "fallback", http.StatusOK)
	// The test server's certificate lists 127.0.0.1 and not localhost.
	primary := "https://localhost:" + strings.Split(fallback.URL, ":")[2]
	cfg := ringFor(t, trustFile(t, fallback.Server), primary, fallback.URL)
	if got, err := send(t.Context(), cfg, http.MethodGet, nil); err != nil || got != "200 OK fallback" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestWhenEveryAddressFailsTheErrorIsThePrimarys(t *testing.T) {
	t.Parallel()
	other := newAnswerer(t, "x", http.StatusOK)
	primary := "https://localhost:" + strings.Split(other.URL, ":")[2]
	cfg := ringFor(t, trustFile(t, other.Server), primary, dead(t))
	_, err := send(t.Context(), cfg, http.MethodGet, nil)
	if _, ok := errors.AsType[*CertificateNameError](err); !ok {
		t.Fatalf("got %v, want the primary's CertificateNameError", err)
	}
}

func TestTheFallbackInUseStopsAndThePrimaryAnswersAgain(t *testing.T) {
	t.Parallel()
	primary := newAnswerer(t, "primary", http.StatusOK)
	cfg := ringFor(t, trustFile(t, primary.Server), primary.URL, dead(t))
	rings.Lock()
	r := rings.byPrimary[strings.ToLower(strings.TrimPrefix(primary.URL, "https://"))]
	r.inUse = 1
	rings.Unlock()
	if got, err := send(t.Context(), cfg, http.MethodGet, nil); err != nil || got != "200 OK primary" {
		t.Fatalf("got %q, %v", got, err)
	}
	if i := inUse(t, primary.URL); i != 0 {
		t.Errorf("address in use = %d, want the primary", i)
	}
}

func TestAnEndedContextDoesNotMoveOn(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	primary := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		panic(http.ErrAbortHandler)
	}))
	t.Cleanup(primary.Close)
	fallback := newAnswerer(t, "fallback", http.StatusOK)
	cfg := ringFor(t, trustFile(t, primary), primary.URL, fallback.URL)
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-started
		cancel()
	}()
	if _, err := send(ctx, cfg, http.MethodGet, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want the context's error", err)
	}
	if fallback.hits.Load() != 0 || inUse(t, primary.URL) != 0 {
		t.Error("an ended request moved on")
	}
}

func TestAPrimaryThatNeverCompletesAConnectionFailsOverAfterTheConnectWait(t *testing.T) {
	t.Parallel()
	silent, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = silent.Close() })
	go func() {
		for {
			c, acceptErr := silent.Accept()
			if acceptErr != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	fallback := newAnswerer(t, "fallback", http.StatusOK)
	cfg := ringFor(t, trustFile(t, fallback.Server), "https://"+silent.Addr().String(), fallback.URL)
	if got, err := send(t.Context(), cfg, http.MethodGet, nil); err != nil || got != "200 OK fallback" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestManyReadsAtOnceAllFindTheOneAddressThatAnswers(t *testing.T) {
	t.Parallel()
	second := newAnswerer(t, "second", http.StatusOK)
	primary := dead(t)
	cfg := ringFor(t, trustFile(t, second.Server), primary, second.URL, dead(t))
	var wg sync.WaitGroup
	errs := make(chan error, 50)
	for range 50 {
		wg.Go(func() {
			if got, err := send(t.Context(), cfg, http.MethodGet, nil); err != nil || got != "200 OK second" {
				errs <- errors.Join(err, errors.New(got))
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if i := inUse(t, primary); i != 1 {
		t.Errorf("address in use = %d, want the second", i)
	}
}

func TestSetFallbacksRefusesWhatIsNotAnotherHTTPSAddress(t *testing.T) {
	t.Parallel()
	primary := "https://pve1.example.test:8006"
	for _, bad := range []string{"http://b", primary, "https://pve1.example.test:8006/", "https://b/api", "b"} {
		if err := SetFallbacks(primary, []string{bad}); err == nil {
			t.Errorf("fallback %q accepted", bad)
		}
	}
	if err := SetFallbacks(primary, []string{"https://b:8006", "https://c"}); err != nil {
		t.Fatal(err)
	}
	if err := SetFallbacks(primary, nil); err != nil {
		t.Fatal(err)
	}
	if r, _ := current("pve1.example.test:8006"); r != nil {
		t.Error("the list was not removed")
	}
}

func TestOtherNodesLeavesOutTheNodeThatAnswers(t *testing.T) {
	t.Parallel()
	status := func(body string) Getter {
		return func(_ context.Context, path string, out any) error {
			if path != "/cluster/status" {
				t.Errorf("path %s", path)
			}
			return json.Unmarshal([]byte(body), out)
		}
	}
	got, err := OtherNodes(t.Context(), status(`[{"type":"cluster","name":"c"},{"type":"node","name":"a","ip":"192.0.2.1","local":1},{"type":"node","name":"b","ip":"192.0.2.2","local":0},{"type":"node","name":"c","ip":"192.0.2.3"}]`))
	if err != nil || len(got) != 2 || got["b"] != "192.0.2.2" || got["c"] != "192.0.2.3" {
		t.Errorf("got %v, %v", got, err)
	}
	got, err = OtherNodes(t.Context(), status(`[{"type":"node","name":"a","local":1}]`))
	if err != nil || len(got) != 0 {
		t.Errorf("one node: got %v, %v", got, err)
	}
	refused := errors.New("refused")
	if _, err = OtherNodes(t.Context(), func(context.Context, string, any) error { return refused }); !errors.Is(err, refused) {
		t.Errorf("got %v", err)
	}
}

// nodeAt serves a node's API at network and address, with a certificate for the names and
// addresses signed by ca, and returns the address it listens on.
func nodeAt(t *testing.T, network, address string, ca *issued, dns []string, ips ...string) string {
	t.Helper()
	cert := &x509.Certificate{
		Subject: pkix.Name{CommonName: "node"}, DNSNames: dns,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, ip := range ips {
		cert.IPAddresses = append(cert.IPAddresses, net.ParseIP(ip))
	}
	leaf := issue(t, cert, ca)
	l, err := (&net.ListenConfig{}).Listen(t.Context(), network, address)
	if err != nil {
		t.Skipf("no %s listener: %v", network, err)
	}
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	_ = srv.Listener.Close()
	srv.Listener = l
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leaf.der}, PrivateKey: leaf.key}}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return l.Addr().String()
}

func authorityFile(t *testing.T, ca *issued) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFallbackForNamesTheURLACertificateOfTheCAVerifies(t *testing.T) {
	t.Parallel()
	ca := issue(t, authority("Cluster CA"), nil)
	other := issue(t, authority("Other CA"), nil)
	cfg := Config{CAFile: authorityFile(t, ca)}
	for _, tc := range []struct {
		name     string
		address  string
		cfg      Config
		want     func(address string) string
		answered bool
	}{
		{
			name:    "its address is listed",
			address: nodeAt(t, "tcp", "127.0.0.1:0", ca, nil, "127.0.0.1"), cfg: cfg, answered: true,
			want: func(a string) string { return "https://" + a },
		},
		{
			name:    "a name that resolves to its address is listed",
			address: nodeAt(t, "tcp", "127.0.0.1:0", ca, []string{"localhost"}), cfg: cfg, answered: true,
			want: func(a string) string { return "https://localhost:" + a[strings.LastIndex(a, ":")+1:] },
		},
		{
			name:    "only a name that resolves elsewhere is listed",
			address: nodeAt(t, "tcp", "127.0.0.1:0", ca, []string{"no-such-node.invalid"}), cfg: cfg, answered: true,
			want: func(string) string { return "" },
		},
		{
			name:    "another CA signed it",
			address: nodeAt(t, "tcp", "127.0.0.1:0", other, nil, "127.0.0.1"), cfg: cfg, answered: true,
			want: func(string) string { return "" },
		},
		{
			name:    "another CA signed it, and verification is off",
			address: nodeAt(t, "tcp", "127.0.0.1:0", other, nil, "127.0.0.1"), cfg: Config{CAFile: cfg.CAFile, Insecure: true}, answered: true,
			want: func(a string) string { return "https://" + a },
		},
		{
			name:    "its address is IPv6",
			address: nodeAt(t, "tcp6", "[::1]:0", ca, nil, "::1"), cfg: cfg, answered: true,
			want: func(a string) string { return "https://" + a },
		},
		{
			name:    "nothing listens",
			address: strings.TrimPrefix(dead(t), "https://"), cfg: cfg,
			want: func(string) string { return "" },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, answered := FallbackFor(t.Context(), tc.cfg, tc.address)
			if got != tc.want(tc.address) || answered != tc.answered {
				t.Errorf("got %q, %t; want %q, %t", got, answered, tc.want(tc.address), tc.answered)
			}
		})
	}
}

// hung is a node that finishes the TLS handshake and then never answers.
func hung(t *testing.T) *httptest.Server {
	t.Helper()
	done := make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-done }))
	srv.Listener = mustLoopback(t)
	srv.StartTLS()
	t.Cleanup(func() { close(done); srv.Close() })
	return srv
}

func mustLoopback(t *testing.T) net.Listener {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// shortHeaderWait is not parallel: it sets a package variable that parallel tests do not read
// while it runs.
func shortHeaderWait(t *testing.T) {
	t.Helper()
	old := readHeaderWait
	readHeaderWait = 200 * time.Millisecond
	// The transports already made, and those made now, must not outlive the short wait.
	transports.Lock()
	kept := transports.byPEM
	transports.byPEM = map[transportKey]connections{}
	transports.Unlock()
	t.Cleanup(func() {
		readHeaderWait = old
		transports.Lock()
		transports.byPEM = kept
		transports.Unlock()
	})
}

func TestAReadToAHungNodeFailsOverAfterTheHeaderWait(t *testing.T) { //nolint:paralleltest // sets a package variable that parallel tests would race on
	shortHeaderWait(t)
	primary := hung(t)
	fallback := newAnswerer(t, "fallback", http.StatusOK)
	cfg := ringFor(t, trustFile(t, primary), primary.URL, fallback.URL)
	if got, err := send(t.Context(), cfg, http.MethodGet, nil); err != nil || got != "200 OK fallback" {
		t.Fatalf("got %q, %v", got, err)
	}
	if i := inUse(t, primary.URL); i != 1 {
		t.Errorf("address in use = %d, want the fallback", i)
	}
}

func TestAWriteToAHungNodeIsNotSentAgainButTheNextRequestMoves(t *testing.T) { //nolint:paralleltest // sets a package variable that parallel tests would race on
	shortHeaderWait(t)
	primary := hung(t)
	fallback := newAnswerer(t, "fallback", http.StatusOK)
	cfg := ringFor(t, trustFile(t, primary), primary.URL, fallback.URL)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := send(ctx, cfg, http.MethodPost, strings.NewReader("x")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want the deadline", err)
	}
	if fallback.hits.Load() != 0 {
		t.Error("the write was sent again")
	}
	if i := inUse(t, primary.URL); i != 1 {
		t.Errorf("address in use = %d, want the fallback", i)
	}
}

func TestAHostWithoutAPortIsTheSameAsOneWithTheAPIsPort(t *testing.T) {
	t.Parallel()
	if err := SetFallbacks("https://pve.example.test", []string{"https://pve.example.test:8006"}); err == nil {
		t.Error("the primary listed again with its port was accepted")
	}
	if err := SetFallbacks("https://Pve3.example.test:8006", []string{"https://b", "https://B:8006"}); err == nil {
		t.Error("a fallback listed twice, with and without its port, was accepted")
	}
	if err := SetFallbacks("https://pve4.example.test", []string{"https://b"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetFallbacks("https://pve4.example.test", nil) })
	if r, _ := current("pve4.example.test:8006"); r == nil {
		t.Error("the ring is not found by the host with its port")
	}
	if r, _ := current("PVE4.example.test"); r == nil {
		t.Error("the ring is not found by the host without a port")
	}
}
