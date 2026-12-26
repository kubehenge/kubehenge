package cli

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

const toolCall = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_clusters"}}`

// fakeAppliance is the server side of connecting, as the design writes it.
type fakeAppliance struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex
	// cert is what is served, own what the appliance says it serves.
	cert, own           tls.Certificate
	access, challenge   string
	tokens, refreshes   int
	bearers, proofPosts []string
	// down answers as while the appliance restarts, cut drops the connection of a call, and a
	// refresh waits for hold, which asked announces.
	down, cut   bool
	hold, asked chan struct{}
}

func newFakeAppliance(t *testing.T) *fakeAppliance {
	t.Helper()
	f := &fakeAppliance{t: t}
	f.cert = signedBy(t, nil, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	f.own = f.cert
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	f.srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12, GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{f.cert}}, nil
	}}
	f.srv.Config.SetKeepAlivesEnabled(false)
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	return f
}

func printOfCert(t *testing.T, c *tls.Certificate) string {
	t.Helper()
	parsed, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	return appliance.Fingerprint(parsed)
}

func (f *fakeAppliance) replace() string {
	cert := signedBy(f.t, nil, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	f.mu.Lock()
	f.cert, f.own = cert, cert
	f.mu.Unlock()
	return printOfCert(f.t, &cert)
}

func (f *fakeAppliance) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	hold, asked := f.hold, f.asked
	f.mu.Unlock()
	if hold != nil && strings.Contains(string(body), "grant_type=refresh_token") {
		close(asked)
		<-hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if h := r.Header.Get("Authorization"); h != "" {
		f.bearers = append(f.bearers, h)
	}
	switch r.URL.Path {
	case "/oauth/register":
		mcpJSON(w, http.StatusCreated, `{"client_id":"khc_test"}`)
	case "/oauth/token":
		form, _ := url.ParseQuery(string(body))
		if form.Get("grant_type") == "refresh_token" {
			f.refreshes++
		} else if sum := sha256.Sum256([]byte(form.Get("code_verifier"))); base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge {
			mcpJSON(w, http.StatusBadRequest, `{"error":"invalid_grant"}`)
			return
		}
		f.tokens++
		f.access = "kha_" + strings.Repeat("a", f.tokens)
		mcpJSON(w, http.StatusOK, `{"access_token":"`+f.access+`","refresh_token":"khr_x","expires_in":3600}`)
	case "/oauth/proof":
		f.proofPosts = append(f.proofPosts, string(body))
		var ask struct {
			Nonce string `json:"nonce"`
			Hash  string `json:"hash"`
		}
		_ = json.Unmarshal(body, &ask)
		h := sha256.Sum256([]byte(f.access))
		hashed := sha256.Sum256(h[:])
		nonce, _ := base64.RawURLEncoding.DecodeString(ask.Nonce)
		sum, _ := hex.DecodeString(plainPrint(printOfCert(f.t, &f.own)))
		mac := hmac.New(sha256.New, h[:])
		_, _ = mac.Write(append(nonce, sum...))
		proof := mac.Sum(nil)
		if ask.Hash != base64.RawURLEncoding.EncodeToString(hashed[:]) {
			proof = hashed[:]
		}
		mcpJSON(w, http.StatusOK, `{"proof":"`+base64.RawURLEncoding.EncodeToString(proof)+`"}`)
	case "/mcp":
		if r.Header.Get("Authorization") != "Bearer "+f.access {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if f.cut && strings.Contains(string(body), mcpToolsCall) {
			panic(http.ErrAbortHandler)
		}
		var ask mcpMessage
		_ = json.Unmarshal(body, &ask)
		answer := `"error":{"code":-32601,"message":"Method not found"}`
		switch ask.Method {
		case mcpToolsList:
			answer = `"result":{"tools":[{"name":"list_clusters"}]}`
		case mcpToolsCall:
			answer = `"result":{"content":[{"type":"text","text":"two clusters"}]}`
		case mcpPing:
			answer = `"result":{}`
		}
		mcpJSON(w, http.StatusOK, `{"jsonrpc":"2.0","id":`+string(ask.ID)+`,`+answer+`}`)
	default:
		w.WriteHeader(http.StatusOK)
	}
}

// person signs in and presses Connect in place of a browser, which is sent back with fingerprint.
func (f *fakeAppliance) person(fingerprint func() string) func(string) error {
	return func(link string) error {
		u, err := url.Parse(link)
		if err != nil {
			return err
		}
		q := u.Query()
		f.mu.Lock()
		f.challenge = q.Get("code_challenge")
		f.mu.Unlock()
		back := q.Get("redirect_uri") + "?" + url.Values{
			"code": {"khx_code"}, "state": {q.Get("state")}, "fingerprint": {fingerprint()},
		}.Encode()
		if !strings.HasPrefix(back, "http://127.0.0.1:") {
			f.t.Errorf("redirect: %s", back)
		}
		go func() {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, back, http.NoBody)
			if err != nil {
				return
			}
			if res, err := http.DefaultClient.Do(req); err == nil {
				_ = res.Body.Close()
			}
		}()
		return nil
	}
}

func (f *fakeAppliance) served() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return printOfCert(f.t, &f.own)
}

func connectContext(t *testing.T, loginFile string, open func(string) error) context.Context {
	t.Helper()
	trust := interfaceTrust{
		systemRoots:   func() (*x509.CertPool, error) { return x509.NewCertPool(), nil },
		installerCert: filepath.Join(t.TempDir(), "none"),
	}
	ctx := context.WithValue(context.WithValue(t.Context(), loginFileKey{}, loginFile), trustKey{}, trust)
	return context.WithValue(ctx, openerKey{}, open)
}

func runConnect(ctx context.Context, t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := NewRoot() //nolint:contextcheck // NewRoot takes no context, Execute does
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(io.Discard)
	root.SetArgs(append([]string{"mcp", "connect"}, args...))
	err := Execute(ctx, root)
	return out.String(), err
}

func connectCall(args string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"connect","arguments":{` + args + `}}}`
}

// until calls connect until its answer holds want, past what else is on stdout.
func (r *mcpRun) until(args, want string) {
	r.t.Helper()
	deadline := time.Now().Add(mcpTestWait)
	r.send(connectCall(args))
	for time.Now().Before(deadline) {
		got := r.next()
		if strings.Contains(got, want) {
			return
		}
		if strings.Contains(got, `"id":1`) {
			time.Sleep(20 * time.Millisecond)
			r.send(connectCall(""))
		}
	}
	r.t.Fatalf("no answer with %q", want)
}

func TestMCPConnectsToASelfSignedApplianceAfterAYes(t *testing.T) {
	t.Parallel()
	f := newFakeAppliance(t)
	loginFile := filepath.Join(t.TempDir(), "login.json")
	ctx := connectContext(t, loginFile, f.person(f.served))
	_, err := runConnect(ctx, t, f.srv.URL, "--client", "Test")
	want := "run: kubehenge mcp connect " + f.srv.URL + ` --client "Test" --fingerprint ` + f.served()
	if err == nil || !strings.Contains(err.Error(), trustQuestion) || !strings.Contains(err.Error(), want) {
		t.Fatalf("without a fingerprint: %v", err)
	}
	if len(f.bearers) != 0 || f.tokens != 0 {
		t.Fatal("something was sent before the yes")
	}
	out, err := runConnect(ctx, t, f.srv.URL, "--client", "Test", "--fingerprint", f.served())
	if err != nil || !strings.Contains(out, "Connected.") || !strings.Contains(out, "/oauth/authorize?") {
		t.Fatalf("with it: %v\n%s", err, out)
	}
	run := startMCP(t, loginFile, f.srv.URL, "--client", "Test")
	run.send(toolCall)
	if got := run.next(); !strings.Contains(got, "two clusters") {
		t.Errorf("tool call: %s", got)
	}
	run.send(mcpListCall)
	if got := run.next(); !strings.Contains(got, "list_clusters") || !strings.Contains(got, `"name":"connect"`) {
		t.Errorf("tools: %s", got)
	}

	replaced := f.replace()
	run.send(toolCall)
	if got := run.next(); !strings.Contains(got, "two clusters") || !strings.Contains(got, replacedNotice) {
		t.Errorf("after a renewal: %s", got)
	}
	run.send(toolCall)
	if got := run.next(); !strings.Contains(got, "two clusters") || strings.Contains(got, replacedNotice) {
		t.Errorf("the call after: %s", got)
	}
	for _, body := range f.proofPosts {
		if strings.Contains(body, f.access) {
			t.Errorf("the token went with the proof request: %s", body)
		}
	}
	if err := run.end(); err != nil {
		t.Fatal(err)
	}
	if kept, err := (&mcpBridge{store: filepath.Join(filepath.Dir(loginFile), "assistants.json"), base: f.srv.URL, client: "Test"}).load(); err != nil || kept.Pin != replaced {
		t.Errorf("kept: %+v %v", kept, err)
	}
}

func TestMCPSendsNoTokenToAProxyBeforeAYes(t *testing.T) {
	t.Parallel()
	f := newFakeAppliance(t)
	loginFile := filepath.Join(t.TempDir(), "login.json")
	ctx := connectContext(t, loginFile, f.person(f.served))
	if _, err := runConnect(ctx, t, f.srv.URL, "--fingerprint", f.served()); err != nil {
		t.Fatal(err)
	}
	run := startMCP(t, loginFile, f.srv.URL)
	own := f.own
	proxy := f.replace()
	f.mu.Lock()
	f.own = own
	f.mu.Unlock()
	sent := len(f.bearers)
	run.send(toolCall)
	if got := run.next(); !strings.Contains(got, newQuestion) || !strings.Contains(got, proxy) {
		t.Errorf("tool call: %s", got)
	}
	f.mu.Lock()
	if len(f.bearers) != sent || len(f.proofPosts) != 1 {
		t.Errorf("%d tokens sent, %d proofs asked", len(f.bearers)-sent, len(f.proofPosts))
	}
	f.mu.Unlock()
	run.until(`"trust":"`+proxy+`"`, "Connected to")
	run.send(toolCall)
	for got := run.next(); !strings.Contains(got, "two clusters"); got = run.next() {
		t.Log(got)
	}
	if f.tokens != 1 {
		t.Errorf("%d sign-ins, want none after the yes", f.tokens)
	}
}

func TestMCPConnectAsksAboutAReverseProxy(t *testing.T) {
	t.Parallel()
	f := newFakeAppliance(t)
	cert := signedBy(t, nil, time.Now(), time.Now().Add(time.Hour))
	other := printOfCert(t, &cert)
	ctx := connectContext(t, filepath.Join(t.TempDir(), "login.json"), f.person(func() string { return other }))
	args := []string{f.srv.URL, "--fingerprint", f.served()}
	if _, err := runConnect(ctx, t, args...); err == nil || !strings.Contains(err.Error(), proxyQuestion) ||
		!strings.Contains(err.Error(), "--behind-proxy") || f.tokens != 0 {
		t.Errorf("%v, %d tokens", err, f.tokens)
	}
	if _, err := runConnect(ctx, t, append(args, "--behind-proxy")...); err != nil || f.tokens != 1 {
		t.Errorf("behind the proxy: %v, %d tokens", err, f.tokens)
	}
}

func TestMCPConnectToolSignsInFromTheChat(t *testing.T) {
	t.Parallel()
	f := newFakeAppliance(t)
	trust := interfaceTrust{
		systemRoots: func() (*x509.CertPool, error) {
			pool := x509.NewCertPool()
			pool.AddCert(f.srv.Certificate())
			parsed, err := x509.ParseCertificate(f.cert.Certificate[0])
			if err == nil {
				pool.AddCert(parsed)
			}
			return pool, err
		},
		installerCert: filepath.Join(t.TempDir(), "none"),
	}
	ctx := context.WithValue(context.WithValue(t.Context(), loginFileKey{}, filepath.Join(t.TempDir(), "login.json")), trustKey{}, trust)
	ctx = context.WithValue(ctx, openerKey{}, f.person(func() string { return "proxied" }))
	run := startMCPIn(ctx, t, f.srv.URL)
	run.send(`{"jsonrpc":"2.0","id":1,"method":"` + mcpInitialize + `","params":{"protocolVersion":"2025-11-25"}}`)
	if got := run.next(); !strings.Contains(got, `"listChanged":true`) {
		t.Errorf("handshake: %s", got)
	}
	run.send(mcpListCall)
	if got := run.next(); !strings.Contains(got, `"name":"connect"`) || strings.Contains(got, "list_clusters") {
		t.Errorf("tools: %s", got)
	}
	run.until("", "/oauth/authorize?")
	run.until("", "Connected to")
	run.send(mcpListCall)
	for got := run.next(); !strings.Contains(got, "list_clusters"); got = run.next() {
		t.Log(got)
	}
}

// valid fails on a line of stdout that is no JSON-RPC message.
func valid(t *testing.T, line string) {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		t.Fatalf("not JSON: %q: %v", line, err)
	}
	_, method := m["method"]
	_, result := m["result"]
	_, fault := m["error"]
	_, id := m["id"]
	if string(m["jsonrpc"]) != `"2.0"` || (method && (result || fault)) || (!method && (!id || result == fault)) {
		t.Fatalf("not a JSON-RPC message: %q", line)
	}
}

// answerTo reads stdout up to a line that holds want, and checks every line on the way.
func (r *mcpRun) answerTo(line, want string) string {
	r.t.Helper()
	if line != "" {
		r.send(line)
	}
	for {
		got := r.next()
		valid(r.t, got)
		if strings.Contains(got, want) {
			return got
		}
	}
}

func signedIn(t *testing.T, f *fakeAppliance) (context.Context, string) {
	t.Helper()
	loginFile := filepath.Join(t.TempDir(), "login.json")
	ctx := connectContext(t, loginFile, f.person(f.served))
	if _, err := runConnect(ctx, t, f.srv.URL, "--fingerprint", f.served()); err != nil {
		t.Fatal(err)
	}
	return ctx, loginFile
}

func kept(f *fakeAppliance, loginFile, client string) *mcpBridge {
	return &mcpBridge{store: filepath.Join(filepath.Dir(loginFile), "assistants.json"), base: f.srv.URL, client: client}
}

func TestMCPPrintsOnlyValidMessages(t *testing.T) {
	t.Parallel()
	f := newFakeAppliance(t)
	ctx := connectContext(t, filepath.Join(t.TempDir(), "login.json"), f.person(f.served))
	run := startMCPIn(ctx, t, f.srv.URL, "--fingerprint", f.served())
	probes := func(handshake string) {
		run.answerTo(`{"jsonrpc":"2.0","id":10,"method":"`+mcpInitialize+`","params":{"protocolVersion":"2025-11-25"}}`, handshake)
		for id, method := range []string{"server/discover", "resources/list", "prompts/list", "no/such_method"} {
			n := strconv.Itoa(20 + id)
			got := run.answerTo(`{"jsonrpc":"2.0","id":`+n+`,"method":"`+method+`"}`, `"id":`+n)
			if !strings.Contains(got, "-32601") {
				t.Errorf("%s: %s", method, got)
			}
		}
		run.answerTo(`{"jsonrpc":"2.0","id":30,"method":"ping"}`, `"id":30`)
	}
	probes(`"listChanged":true`)
	run.answerTo(mcpListCall, `"name":"connect"`)
	run.answerTo(connectCall(""), "/oauth/authorize?")
	run.answerTo("", "notifications/tools/list_changed")
	run.answerTo(mcpListCall, "list_clusters")
	probes(`"listChanged":true`)
}

func TestMCPNamesTheKeyWayForAnOldRelease(t *testing.T) {
	t.Parallel()
	f := newFakeAppliance(t)
	ctx := connectContext(t, filepath.Join(t.TempDir(), "login.json"), f.person(func() string { return "" }))
	for _, extra := range [][]string{nil, {"--behind-proxy"}} {
		_, err := runConnect(ctx, t, append([]string{f.srv.URL, "--fingerprint", f.served()}, extra...)...)
		if err == nil || !strings.Contains(err.Error(), "too old") || !strings.Contains(err.Error(), "--key-file") ||
			strings.Contains(err.Error(), "behind") || f.tokens != 0 {
			t.Errorf("%v: %v, %d tokens", extra, err, f.tokens)
		}
	}
	run := startMCPIn(ctx, t, f.srv.URL, "--fingerprint", f.served())
	run.send(connectCall(""))
	got := run.next()
	for deadline := time.Now().Add(mcpTestWait); !strings.Contains(got, "too old") && time.Now().Before(deadline); got = run.next() {
		time.Sleep(20 * time.Millisecond)
		run.send(connectCall(""))
	}
	if !strings.Contains(got, "--key-file") || strings.Contains(got, "behind_proxy") {
		t.Errorf("in the chat: %s", got)
	}
}

func TestMCPStoresARefreshWhateverHappensToItsCall(t *testing.T) {
	t.Parallel()
	f := newFakeAppliance(t)
	_, loginFile := signedIn(t, f)
	b := kept(f, loginFile, defaultAssistant)
	if err := b.update(t.Context(), func(c *mcpConnection) error { c.Expires = time.Now(); return nil }); err != nil {
		t.Fatal(err)
	}
	hold := make(chan struct{})
	f.mu.Lock()
	f.hold, f.asked = hold, make(chan struct{})
	f.mu.Unlock()
	run := startMCP(t, loginFile, f.srv.URL)
	run.send(toolCall)
	<-f.asked
	run.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
	run.answerTo(`{"jsonrpc":"2.0","id":2,"method":"ping"}`, `"id":2`)
	close(hold)
	if err := run.end(); err != nil {
		t.Fatal(err)
	}
	c, err := b.load()
	if err != nil || f.refreshes != 1 || c.Access != f.access || time.Until(c.Expires) < time.Minute {
		t.Errorf("%+v, %d refreshes, %v", c, f.refreshes, err)
	}
}

func TestMCPOutlivesARestartOfTheAppliance(t *testing.T) {
	t.Parallel()
	f := newFakeAppliance(t)
	_, loginFile := signedIn(t, f)
	down := func(is bool) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.down = is
	}
	down(true)
	run := startMCP(t, loginFile, f.srv.URL)
	run.answerTo(`{"jsonrpc":"2.0","id":0,"method":"`+mcpInitialize+`","params":{}}`, `"protocolVersion"`)
	if got := run.answerTo(mcpListCall, `"id":1`); !strings.Contains(got, `"name":"connect"`) {
		t.Errorf("tools while away: %s", got)
	}
	if got := run.answerTo(toolCall, `"id":1`); !strings.Contains(got, "Nothing was changed") {
		t.Errorf("a call while away: %s", got)
	}
	down(false)
	run.answerTo("", "notifications/tools/list_changed")
	run.answerTo(mcpListCall, "list_clusters")
}

func TestMCPSaysALostChangeMayHaveRun(t *testing.T) {
	t.Parallel()
	f := newFakeAppliance(t)
	_, loginFile := signedIn(t, f)
	f.mu.Lock()
	f.cut = true
	f.mu.Unlock()
	run := startMCP(t, loginFile, f.srv.URL)
	if got := run.answerTo(toolCall, `"id":1`); !strings.Contains(got, "may have run") || !strings.Contains(got, "read the state") {
		t.Errorf("%s", got)
	}
}

func TestMCPGivesTheLinkWhileTheBrowserStillOpens(t *testing.T) {
	t.Parallel()
	f := newFakeAppliance(t)
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	ctx := connectContext(t, filepath.Join(t.TempDir(), "login.json"), func(string) error { <-stuck; return nil })
	run := startMCPIn(ctx, t, f.srv.URL, "--fingerprint", f.served())
	got := run.answerTo(connectCall(""), `"id":1`)
	if !strings.Contains(got, "/oauth/authorize?") || !strings.Contains(got, "--key-file") {
		t.Errorf("%s", got)
	}
}

const signInProcess = "KUBEHENGE_TEST_SIGNIN"

// TestMCPSignInProcess is the process kubehenge mcp connect leaves behind, started by the test below.
func TestMCPSignInProcess(t *testing.T) {
	t.Parallel()
	spec := os.Getenv(signInProcess)
	if spec == "" {
		t.Skip("run by TestMCPConnectReturnsAtOnceForAnAssistant")
	}
	var args []string
	if err := json.Unmarshal([]byte(spec), &args); err != nil {
		t.Fatal(err)
	}
	ctx := connectContext(t, args[0], func(string) error { return nil })
	root := NewRoot()
	root.SetArgs(args[1:])
	if err := Execute(ctx, root); err != nil {
		t.Fatal(err)
	}
}

func TestMCPConnectReturnsAtOnceForAnAssistant(t *testing.T) {
	t.Parallel()
	f := newFakeAppliance(t)
	loginFile := filepath.Join(t.TempDir(), "login.json")
	ctx := context.WithValue(connectContext(t, loginFile, f.person(f.served)), signInCommandKey{}, func(args []string) *exec.Cmd {
		spec, err := json.Marshal(append([]string{loginFile}, args...))
		if err != nil {
			t.Fatal(err)
		}
		child := exec.CommandContext(context.Background(), os.Args[0], "-test.run=^TestMCPSignInProcess$") //nolint:gosec // the test itself
		child.Env = append(os.Environ(), signInProcess+"="+string(spec))
		return child
	})
	connect := func(client string) (string, error) {
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		root := NewRoot() //nolint:contextcheck // NewRoot takes no context, Execute does
		root.SetOut(write)
		root.SetErr(io.Discard)
		root.SetArgs([]string{"mcp", "connect", f.srv.URL, "--client", client, "--fingerprint", f.served()})
		said := make(chan string, 1)
		go func() {
			raw, _ := io.ReadAll(read)
			_ = read.Close()
			said <- string(raw)
		}()
		err = Execute(ctx, root)
		_ = write.Close()
		return <-said, err
	}
	signIn := func(client string, fingerprint func() string, done func(mcpConnection) bool) {
		out, err := connect(client)
		link := regexp.MustCompile(`https://\S+/oauth/authorize\?\S+`).FindString(out)
		if err != nil || link == "" || !strings.Contains(out, "in the background") || !strings.Contains(out, "--key-file") {
			t.Fatalf("%v: %s", err, out)
		}
		if err := f.person(fingerprint)(link); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(mcpTestWait); ; time.Sleep(20 * time.Millisecond) {
			c, err := kept(f, loginFile, client).load()
			if err == nil && done(c) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the sign-in did not finish: %+v %v", c, err)
			}
		}
	}
	signIn("Test", f.served, func(c mcpConnection) bool { return c.Access != "" })
	if out, err := connect("Test"); err != nil || !strings.Contains(out, "Connected.") || strings.Contains(out, authorizePath) {
		t.Errorf("the next run: %v: %s", err, out)
	}
	signIn("Old", func() string { return "" }, func(c mcpConnection) bool { return c.Failed != "" })
	if _, err := connect("Old"); err == nil || !strings.Contains(err.Error(), "too old") || !strings.Contains(err.Error(), "--key-file") {
		t.Errorf("after a sign-in that failed: %v", err)
	}
}

func TestMCPAsksWithTheCausesAndSavesTheAnswer(t *testing.T) {
	t.Parallel()
	f := newFakeAppliance(t)
	ctx, loginFile := signedIn(t, f)
	replaced := f.replace()
	f.mu.Lock()
	f.own = signedBy(t, nil, time.Now(), time.Now().Add(time.Hour))
	f.mu.Unlock()
	_, err := runConnect(ctx, t, f.srv.URL)
	for _, want := range []string{"reinstall", "renewal", "saved sign-in will be used", "The answer is saved"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("no %q: %v", want, err)
		}
	}
	if err != nil && strings.Contains(err.Error(), "this connection only") {
		t.Error(err)
	}
	out, err := runConnect(ctx, t, f.srv.URL, "--fingerprint", replaced)
	c, loadErr := kept(f, loginFile, defaultAssistant).load()
	if err != nil || loadErr != nil || !strings.Contains(out, "Connected.") || c.Pin != replaced || f.tokens != 1 {
		t.Errorf("%v %v: %q, pin %s, %d sign-ins", err, loadErr, out, c.Pin, f.tokens)
	}
}
