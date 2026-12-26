package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

const (
	mcpTestKey  = "khk_test"
	mcpTestWait = 30 * time.Second
	mcpListCall = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
)

// mcpRun is one run of kubehenge mcp, fed and read through pipes.
type mcpRun struct {
	t     *testing.T
	in    *io.PipeWriter
	lines chan string
	done  chan error
	// errs is read only once the run has ended.
	errs bytes.Buffer
}

func startMCP(t *testing.T, loginFile string, args ...string) *mcpRun {
	t.Helper()
	trust := interfaceTrust{
		systemRoots:   func() (*x509.CertPool, error) { return x509.NewCertPool(), nil },
		installerCert: filepath.Join(t.TempDir(), "none"),
	}
	ctx := context.WithValue(context.WithValue(t.Context(), loginFileKey{}, loginFile), trustKey{}, trust)
	return startMCPIn(ctx, t, args...)
}

func startMCPIn(ctx context.Context, t *testing.T, args ...string) *mcpRun {
	t.Helper()
	inRead, inWrite := io.Pipe()
	outRead, outWrite := io.Pipe()
	r := &mcpRun{t: t, in: inWrite, lines: make(chan string, 16), done: make(chan error, 1)}
	root := NewRoot() //nolint:contextcheck // NewRoot takes no context, Execute does
	root.SetIn(inRead)
	root.SetOut(outWrite)
	root.SetErr(&r.errs)
	root.SetArgs(append([]string{"mcp"}, args...))
	go func() {
		err := Execute(ctx, root)
		_ = inRead.Close()
		_ = outWrite.Close()
		r.done <- err
	}()
	go func() {
		defer close(r.lines)
		scanner := bufio.NewScanner(outRead)
		scanner.Buffer(nil, maxInterfaceAnswer)
		for scanner.Scan() {
			r.lines <- scanner.Text()
		}
		if err := scanner.Err(); err != nil {
			t.Errorf("reading stdout: %v", err)
		}
	}()
	t.Cleanup(func() { _ = inWrite.Close() })
	return r
}

func (r *mcpRun) send(line string) {
	r.t.Helper()
	if _, err := io.WriteString(r.in, line+"\n"); err != nil {
		r.t.Fatalf("writing stdin: %v", err)
	}
}

func (r *mcpRun) next() string {
	r.t.Helper()
	select {
	case line, open := <-r.lines:
		if !open {
			r.t.Fatal("stdout ended")
		}
		return line
	case <-time.After(mcpTestWait):
		r.t.Fatal("no message on stdout")
	}
	return ""
}

// end closes stdin and waits for the command, which must leave nothing more on stdout.
func (r *mcpRun) end() error {
	r.t.Helper()
	_ = r.in.Close()
	select {
	case err := <-r.done:
		for line := range r.lines {
			r.t.Errorf("unexpected on stdout: %s", line)
		}
		return err
	case <-time.After(mcpTestWait):
		r.t.Fatal("the command did not end")
	}
	return nil
}

func mcpServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, body string)) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		handler(w, r, string(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// mcpArgs reach srv with its certificate as the CA and the key in a file.
func mcpArgs(t *testing.T, srv *httptest.Server) []string {
	t.Helper()
	ca := pemOf(&tls.Certificate{Certificate: [][]byte{srv.Certificate().Raw}})
	return []string{srv.URL, "--ca", writeTemp(t, string(ca)), "--key-file", writeTemp(t, mcpTestKey)}
}

func mcpJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func mcpEvents(w http.ResponseWriter, stream string) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, stream)
	_ = http.NewResponseController(w).Flush()
}

func mcpResult(id string) string { return `{"jsonrpc":"2.0","id":` + id + `,"result":{}}` }

// mcpFaultAnswer is a line of stdout that answers with an error.
type mcpFaultAnswer struct {
	ID    any          `json:"id"`
	Error mcpFaultBody `json:"error"`
}

type mcpFaultBody struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func faultOf(t *testing.T, line string) mcpFaultAnswer {
	t.Helper()
	var answer mcpFaultAnswer
	if err := json.Unmarshal([]byte(line), &answer); err != nil {
		t.Fatalf("%q: %v", line, err)
	}
	return answer
}

func TestMCPSendsTheKeyAndTheHeadersOfTheRevision(t *testing.T) {
	t.Parallel()
	seen := make(chan *http.Request, 2)
	srv := mcpServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		seen <- r.Clone(context.Background())
		mcpJSON(w, http.StatusOK, "{\n  \"jsonrpc\": \"2.0\",\n  \"id\": \"a\",\n  \"result\": {}\n}")
	})
	run := startMCP(t, "", mcpArgs(t, srv)...)
	for name, header := range map[string]string{"get_cluster": "get_cluster", "grün": "=?base64?Z3LDvG4=?="} {
		run.send(`{"jsonrpc":"2.0","id":"a","method":"tools/call","params":{"name":"` + name +
			`","_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}}`)
		if got := run.next(); got != mcpResult(`"a"`) {
			t.Errorf("stdout: %q", got)
		}
		r := <-seen
		for key, want := range map[string]string{
			"Authorization": "Bearer " + mcpTestKey, "Mcp-Protocol-Version": "2026-07-28", "Mcp-Method": "tools/call",
			"Mcp-Name": header, "Content-Type": "application/json", "Accept": "application/json, text/event-stream",
		} {
			if got := r.Header.Get(key); got != want {
				t.Errorf("%s: %q, want %q", key, got, want)
			}
		}
		if r.Method != http.MethodPost || r.URL.Path != "/mcp" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
	}
	if err := run.end(); err != nil {
		t.Fatal(err)
	}
}

func TestMCPKeepsWhatAnInitializeAgreed(t *testing.T) {
	t.Parallel()
	seen := make(chan string, 4)
	stopped := make(chan struct{})
	srv := mcpServer(t, func(w http.ResponseWriter, r *http.Request, body string) {
		seen <- r.Header.Get("Mcp-Protocol-Version") + " " + r.Header.Get("Mcp-Session-Id") + " " + body
		switch {
		case strings.Contains(body, `"method":"initialize"`): //nolint:misspell // MCP's method name
			w.Header().Set("Mcp-Session-Id", "s1")
			mcpJSON(w, http.StatusOK, `{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-11-25"}}`)
		case strings.Contains(body, `"id":1`):
			<-r.Context().Done()
			close(stopped)
		default:
			w.WriteHeader(http.StatusAccepted)
		}
	})
	run := startMCP(t, "", mcpArgs(t, srv)...)
	opening := `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}` //nolint:misspell // MCP's method name
	run.send(opening)
	run.next()
	if got := <-seen; got != "  "+opening {
		t.Errorf("handshake: %q", got)
	}
	run.send(mcpListCall)
	if got := <-seen; got != "2025-11-25 s1 "+mcpListCall {
		t.Errorf("after the handshake: %q", got)
	}
	cancelled := `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`
	run.send(cancelled)
	if got := <-seen; got != "2025-11-25 s1 "+cancelled {
		t.Errorf("cancellation: %q", got)
	}
	<-stopped
	if err := run.end(); err != nil {
		t.Fatal(err)
	}
}

func TestMCPClosesTheStreamOfACancelledRequest(t *testing.T) {
	t.Parallel()
	var posts atomic.Int32
	arrived, stopped := make(chan struct{}), make(chan struct{})
	srv := mcpServer(t, func(w http.ResponseWriter, r *http.Request, body string) {
		posts.Add(1)
		if strings.Contains(body, `"id":2`) {
			mcpJSON(w, http.StatusOK, mcpResult("2"))
			return
		}
		close(arrived)
		<-r.Context().Done()
		close(stopped)
	})
	run := startMCP(t, "", mcpArgs(t, srv)...)
	run.send(mcpListCall)
	<-arrived
	run.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
	<-stopped
	run.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if got := run.next(); got != mcpResult("2") {
		t.Errorf("stdout: %q", got)
	}
	if err := run.end(); err != nil || posts.Load() != 2 {
		t.Errorf("%v, %d posts", err, posts.Load())
	}
}

func TestMCPRelaysAnEventStream(t *testing.T) {
	t.Parallel()
	progress := `{"jsonrpc":"2.0","method":"notifications/progress","params":{}}`
	srv := mcpServer(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
		mcpEvents(w, ": keep-alive\r\n\r\nid: 1\ndata:\n\nevent: ping\ndata: {}\n\nevent: message\ndata: "+progress+
			"\n\ndata: {\"jsonrpc\":\"2.0\",\r\ndata: \"id\":1,\"result\":{}}\r\n\r\n")
	})
	run := startMCP(t, "", mcpArgs(t, srv)...)
	run.send(mcpListCall)
	for _, want := range []string{progress, mcpResult("1")} {
		if got := run.next(); got != want {
			t.Errorf("stdout: %q, want %q", got, want)
		}
	}
	if err := run.end(); err != nil {
		t.Fatal(err)
	}
}

func TestMCPFailsAStreamThatEndsWithoutTheAnswer(t *testing.T) {
	t.Parallel()
	srv := mcpServer(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
		mcpEvents(w, ": nothing\n\n")
	})
	run := startMCP(t, "", mcpArgs(t, srv)...)
	run.send(mcpListCall)
	if got := faultOf(t, run.next()); got.ID != 1.0 || !strings.Contains(got.Error.Message, "ended before the answer") {
		t.Errorf("%+v", got)
	}
	if err := run.end(); err != nil {
		t.Fatal(err)
	}
}

func TestMCPRunsRequestsInParallel(t *testing.T) {
	t.Parallel()
	second := make(chan struct{})
	srv := mcpServer(t, func(w http.ResponseWriter, _ *http.Request, body string) {
		if strings.Contains(body, `"id":1`) {
			<-second
			mcpJSON(w, http.StatusOK, mcpResult("1"))
			return
		}
		mcpJSON(w, http.StatusOK, mcpResult("2"))
	})
	run := startMCP(t, "", mcpArgs(t, srv)...)
	run.send(mcpListCall)
	run.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if got := run.next(); got != mcpResult("2") {
		t.Errorf("stdout: %q", got)
	}
	close(second)
	if got := run.next(); got != mcpResult("1") {
		t.Errorf("stdout: %q", got)
	}
	if err := run.end(); err != nil {
		t.Fatal(err)
	}
}

func TestMCPSaysWhatTheApplianceRefused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		status, code int
		body, want   string
	}{
		"401":          {http.StatusUnauthorized, mcpFault, "", "refused the key (401)"},
		"503":          {http.StatusServiceUnavailable, mcpFault, "busy", "not ready (503)"},
		"403":          {http.StatusForbidden, mcpFault, "", "403 Forbidden"},
		"its own code": {http.StatusNotFound, -32601, `{"jsonrpc":"2.0","error":{"code":-32601,"message":"Method not found"}}`, "Method not found"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := mcpServer(t, func(w http.ResponseWriter, _ *http.Request, _ string) {
				mcpJSON(w, tc.status, tc.body)
			})
			run := startMCP(t, "", mcpArgs(t, srv)...)
			run.send(mcpListCall)
			if got := faultOf(t, run.next()); got.ID != 1.0 || got.Error.Code != tc.code || !strings.Contains(got.Error.Message, tc.want) {
				t.Errorf("%+v", got)
			}
			if err := run.end(); err != nil || !strings.Contains(run.errs.String(), "kubehenge mcp: the appliance") {
				t.Errorf("%v, stderr %q", err, run.errs.String())
			}
		})
	}
}

func TestMCPFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	var followed atomic.Int32
	elsewhere := mcpServer(t, func(http.ResponseWriter, *http.Request, string) { followed.Add(1) })
	srv := mcpServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		http.Redirect(w, r, elsewhere.URL+"/mcp", http.StatusTemporaryRedirect)
	})
	run := startMCP(t, "", mcpArgs(t, srv)...)
	run.send(mcpListCall)
	if got := faultOf(t, run.next()).Error.Message; !strings.Contains(got, "redirects are not followed") {
		t.Errorf("%q", got)
	}
	if err := run.end(); err != nil || followed.Load() != 0 {
		t.Errorf("%v, %d requests followed the redirect", err, followed.Load())
	}
}

func TestMCPPassesHugeMessages(t *testing.T) {
	t.Parallel()
	huge := strings.Repeat("x", 4<<20)
	answer := `{"jsonrpc":"2.0","id":1,"result":{"text":"` + huge + `"}}`
	request := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"cursor":"` + huge + `"}}`
	for name, write := range map[string]func(http.ResponseWriter){
		"json":   func(w http.ResponseWriter) { mcpJSON(w, http.StatusOK, answer) },
		"stream": func(w http.ResponseWriter) { mcpEvents(w, "data: "+answer+"\n\n") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := mcpServer(t, func(w http.ResponseWriter, _ *http.Request, body string) {
				if body != request {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				write(w)
			})
			run := startMCP(t, "", mcpArgs(t, srv)...)
			run.send(request)
			if got := run.next(); got != answer {
				t.Errorf("%d bytes on stdout, want %d", len(got), len(answer))
			}
			if err := run.end(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMCPRefusesAMessageOverItsLimit(t *testing.T) {
	t.Parallel()
	const limit = 1 << 10
	b := &mcpBridge{limit: limit, out: io.Discard, errs: io.Discard}
	long := strings.Repeat("x", limit)
	m := &mcpMessage{ID: json.RawMessage("1"), Method: "tools/list"}
	for name, err := range map[string]error{
		"json":       b.single(t.Context(), strings.NewReader(long+"x"), m),
		"one line":   b.stream(t.Context(), strings.NewReader("data: "+long+"\n\n"), m),
		"many lines": b.stream(t.Context(), strings.NewReader(strings.Repeat("data: "+long[:limit/2]+"\n", 3)), m),
	} {
		if !errors.Is(err, errMessageTooLarge) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestMCPEndsAtOnceWhenStdinCloses(t *testing.T) {
	t.Parallel()
	arrived, stopped := make(chan struct{}), make(chan struct{})
	srv := mcpServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		mcpEvents(w, ": open\n\n")
		close(arrived)
		<-r.Context().Done()
		close(stopped)
	})
	run := startMCP(t, "", mcpArgs(t, srv)...)
	run.send(mcpListCall)
	<-arrived
	if err := run.end(); err != nil {
		t.Fatal(err)
	}
	<-stopped
}

func TestMCPTrustsOnlyWhatItIsGiven(t *testing.T) {
	t.Parallel()
	start, end := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	ca, other := signedBy(t, nil, start, end), signedBy(t, nil, start, end)
	leaf := signedBy(t, &ca, start, end)
	expired := signedBy(t, &ca, start.Add(-time.Hour), start)
	printOf := func(c tls.Certificate) string {
		parsed, err := x509.ParseCertificate(c.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		return appliance.Fingerprint(parsed)
	}
	for name, tc := range map[string]struct {
		serves       tls.Certificate
		trust, value string
		want         string
	}{
		"its CA":                 {leaf, "--ca", string(pemOf(&ca)), ""},
		"a wrong CA":             {leaf, "--ca", string(pemOf(&other)), "does not trust the certificate"},
		"nothing":                {leaf, "", "", "does not trust the certificate"},
		"its fingerprint":        {leaf, "--fingerprint", printOf(leaf), ""},
		"in lower case":          {leaf, "--fingerprint", strings.ToLower(strings.ReplaceAll(printOf(leaf), ":", "")), ""},
		"its CA's fingerprint":   {leaf, "--fingerprint", printOf(ca), ""},
		"another fingerprint":    {leaf, "--fingerprint", printOf(other), "not the certificate you trusted"},
		"an expired certificate": {expired, "--fingerprint", printOf(expired), "expired"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var reached atomic.Int32
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" {
					reached.Add(1)
				}
				mcpJSON(w, http.StatusOK, mcpResult("1"))
			}))
			chain := tls.Certificate{Certificate: [][]byte{tc.serves.Certificate[0], ca.Certificate[0]}, PrivateKey: tc.serves.PrivateKey}
			// As in serving, a client that names no server would get httptest's own certificate.
			srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12, GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
				return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{chain}}, nil
			}}
			srv.StartTLS()
			t.Cleanup(srv.Close)
			args := []string{srv.URL, "--key-file", writeTemp(t, mcpTestKey)}
			switch tc.trust {
			case "--ca":
				args = append(args, tc.trust, writeTemp(t, tc.value))
			case "--fingerprint":
				args = append(args, tc.trust, tc.value)
			}
			run := startMCP(t, "", args...)
			run.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_clusters"}}`)
			got := run.next()
			if tc.want == "" {
				if got != mcpResult("1") {
					t.Errorf("stdout: %q", got)
				}
			} else if !strings.Contains(got, tc.want) || reached.Load() != 0 {
				t.Errorf("%q, %d requests reached the server", got, reached.Load())
			}
			if err := run.end(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMCPTakesTheAddressAndCAOfTheSignInAndNoCredential(t *testing.T) {
	t.Parallel()
	seen := make(chan http.Header, 1)
	srv := mcpServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		seen <- r.Header.Clone()
		mcpJSON(w, http.StatusOK, mcpResult("1"))
	})
	loginFile := filepath.Join(t.TempDir(), "login.json")
	saved := &login{
		URL: srv.URL, CA: string(pemOf(&tls.Certificate{Certificate: [][]byte{srv.Certificate().Raw}})),
		Token: loginToken, Cookie: fakeCookie, Value: "session", CSRF: "csrf",
	}
	if err := saved.save(context.WithValue(t.Context(), loginFileKey{}, loginFile)); err != nil {
		t.Fatal(err)
	}
	run := startMCP(t, loginFile, "--key-file", writeTemp(t, mcpTestKey))
	run.send(mcpListCall)
	if got := run.next(); got != mcpResult("1") {
		t.Errorf("stdout: %q", got)
	}
	header := <-seen
	if header.Get("Authorization") != "Bearer "+mcpTestKey || header.Get("Cookie") != "" || header.Get(csrfHeader) != "" {
		t.Errorf("headers: %v", header)
	}
	if err := run.end(); err != nil {
		t.Fatal(err)
	}
}

func TestMCPTakesTheKeyFromTheEnvironment(t *testing.T) {
	t.Setenv(assistantKeyEnv, mcpTestKey)
	seen := make(chan string, 1)
	srv := mcpServer(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		seen <- r.Header.Get("Authorization")
		mcpJSON(w, http.StatusOK, mcpResult("1"))
	})
	// The first three arguments leave out --key-file.
	run := startMCP(t, "", mcpArgs(t, srv)[:3]...)
	run.send(mcpListCall)
	run.next()
	if got := <-seen; got != "Bearer "+mcpTestKey {
		t.Errorf("Authorization: %q", got)
	}
	if err := run.end(); err != nil {
		t.Fatal(err)
	}
}

func TestMCPRefusesToStartWithoutWhatItNeeds(t *testing.T) {
	t.Setenv(assistantKeyEnv, "")
	none := filepath.Join(t.TempDir(), "login.json")
	const address = "https://kubehenge.example.org"
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"an address":      {nil, "no address"},
		"https":           {[]string{"http://kubehenge.example.org"}, "is not an https address"},
		"a key in file":   {[]string{address, "--key-file", writeTemp(t, "")}, "holds no key"},
		"a fingerprint":   {[]string{address, "--fingerprint", "AB:CD"}, "not a SHA-256 fingerprint"},
		"one trust":       {[]string{address, "--fingerprint", "AB", "--ca", "ca.pem"}, "none of the others can be"},
		"a CA that reads": {[]string{address, "--ca", none}, "does not exist"},
		"a key argument":  {[]string{address, mcpTestKey}, "give one address at most"},
	} {
		run := startMCP(t, none, tc.args...)
		if err := run.end(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("without %s: %v", name, err)
		}
	}
}
