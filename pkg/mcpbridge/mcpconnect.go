package mcpbridge

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/gofrs/flock"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pkg/browser"
	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/atomicfile"
	"github.com/kubehenge/kubehenge/pkg/certfiles"
	"github.com/kubehenge/kubehenge/pkg/mcp/guide"
)

const (
	storeMode        = 0o600
	connectTool      = "connect"
	defaultAssistant = "AI assistant"
	signInLifetime   = 20 * time.Minute
	refreshEarly     = time.Minute
	refreshLimit     = 2 * Timeout
	retryGrowth      = 2
	lockPause        = 20 * time.Millisecond
	proofPath        = "/oauth/proof"
	proxiedPrint     = "proxied"
	answerStop       = "stop"
	signInEnv        = "KUBEHENGE_MCP_SIGNIN"
	authorisePath    = "/oauth/authorize?"
	failedProxy      = "proxy"
	failedOld        = "old"
	firstRetry       = 2 * time.Second
	lastRetry        = time.Minute
	replacedNotice   = "The certificate was replaced. The appliance proved it is the same one."
	trustQuestion    = "Trust this certificate, or stop?"
	newQuestion      = "This is not the certificate you trusted. Trust the new one, or stop?"
	proxyQuestion    = "Is a reverse proxy in front of Kubehenge?"
)

var (
	errPinMismatch = errors.New("does not match --fingerprint")
	errOtherPrint  = errors.New("the browser reached another certificate than this computer did. " +
		"A reverse proxy in front of Kubehenge does that, and so does someone in between. The sign-in code was not sent")
	errTooOld = errors.New("this appliance's release is too old for a sign-in in the browser. The sign-in code was not sent")
	errEnded  = errors.New("the connection to Kubehenge has ended: the assistant was removed, reached its end date or was signed out")
)

type openerKey struct{}

func openBrowser(ctx context.Context, link string) error {
	if open, ok := ctx.Value(openerKey{}).(func(string) error); ok {
		return open(link)
	}
	// Standard output carries the protocol.
	browser.Stdout, browser.Stderr = os.Stderr, os.Stderr
	if err := browser.OpenURL(link); err != nil {
		return fmt.Errorf("opening the browser: %w", err)
	}
	return nil
}

type mcpConnection struct {
	Pin      string    `json:"pin,omitempty"`
	ClientID string    `json:"clientId,omitempty"`
	Access   string    `json:"access,omitempty"`
	Refresh  string    `json:"refresh,omitempty"`
	Expires  time.Time `json:"expires,omitzero"`
	// Failed is why a sign-in in the background failed, for the next run to tell.
	Failed string `json:"failed,omitempty"`
}

type untrustedError struct {
	seen  string
	cause error
}

func (e *untrustedError) Error() string { return e.cause.Error() }

func (e *untrustedError) Unwrap() error { return e.cause }

func plainPrint(fingerprint string) string {
	return strings.ToUpper(strings.ReplaceAll(fingerprint, ":", ""))
}

func validPrint(fingerprint string) bool {
	sum, err := hex.DecodeString(plainPrint(fingerprint))
	return err == nil && len(sum) == sha256.Size
}

func (b *mcpBridge) trust(client *http.Client, host string) error {
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		return errors.New("the transport takes no TLS settings")
	}
	roots, name := transport.TLSClientConfig.RootCAs, transport.TLSClientConfig.ServerName
	if name == "" {
		name = host
	}
	transport.TLSClientConfig.InsecureSkipVerify = true //nolint:gosec // VerifyConnection verifies
	transport.TLSClientConfig.VerifyConnection = func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return errors.New("the appliance presented no certificate")
		}
		seen := certfiles.Fingerprint(cs.PeerCertificates[0])
		b.mu.Lock()
		pin := b.pin
		b.mu.Unlock()
		var err error
		switch {
		case pin != "" && plainPrint(pin) == plainPrint(seen):
			err = verifyPinned(cs.PeerCertificates, plainPrint(pin), host)
		case b.fingerprint != "":
			err = verifyPinned(cs.PeerCertificates, plainPrint(b.fingerprint), host)
			if errors.Is(err, errPinMismatch) {
				return &untrustedError{seen, err}
			}
		default:
			intermediates := x509.NewCertPool()
			for _, c := range cs.PeerCertificates[1:] {
				intermediates.AddCert(c)
			}
			opts := x509.VerifyOptions{Roots: roots, Intermediates: intermediates, DNSName: name}
			if _, verr := cs.PeerCertificates[0].Verify(opts); verr != nil {
				return &untrustedError{seen, fmt.Errorf("verifying the certificate: %w", verr)}
			}
		}
		if err == nil {
			b.mu.Lock()
			b.seen = seen
			b.mu.Unlock()
		}
		return err
	}
	return nil
}

func (b *mcpBridge) load() (mcpConnection, error) {
	all, err := b.loadAll()
	return all[b.entry()], err
}

func (b *mcpBridge) entry() string { return b.base + " " + b.client }

func (b *mcpBridge) loadAll() (map[string]mcpConnection, error) {
	all := map[string]mcpConnection{}
	var raw []byte
	err := WhileHeld(func() error {
		var readErr error
		if raw, readErr = os.ReadFile(b.store); readErr != nil {
			return fmt.Errorf("reading the connections: %w", readErr)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return all, nil
	}
	if err != nil {
		return all, err
	}
	if err := json.Unmarshal(raw, &all); err != nil {
		return all, fmt.Errorf("%s is damaged: delete it and run kubehenge mcp connect %s again", b.store, b.base)
	}
	return all, nil
}

func (b *mcpBridge) update(ctx context.Context, change func(*mcpConnection) error) error {
	if err := os.MkdirAll(filepath.Dir(b.store), DirMode); err != nil {
		return fmt.Errorf("keeping the connection: %w", err)
	}
	unlock, err := b.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	all, err := b.loadAll()
	if err != nil {
		return err
	}
	c := all[b.entry()]
	if err = change(&c); err != nil {
		return err
	}
	all[b.entry()] = c
	return b.keep(all)
}

// ForgetSignIn deletes what this computer keeps of the sign-in of the OAuth client, and tells
// whether it held one. The string is the file it is kept in.
func ForgetSignIn(ctx context.Context, clientID string) (string, bool, error) {
	loginFile, err := Path(ctx)
	if err != nil {
		return "", false, err
	}
	b := &mcpBridge{store: connectionsFile(loginFile)}
	ofClient := func(_ string, c mcpConnection) bool { return c.ClientID == clientID }
	all, err := b.loadAll()
	if err != nil {
		return b.store, false, err
	}
	kept := len(all)
	maps.DeleteFunc(all, ofClient)
	if len(all) == kept {
		return b.store, false, nil
	}
	unlock, err := b.lock(ctx)
	if err != nil {
		return b.store, true, err
	}
	defer unlock()
	if all, err = b.loadAll(); err != nil {
		return b.store, true, err
	}
	maps.DeleteFunc(all, ofClient)
	if len(all) > 0 {
		return b.store, true, b.keep(all)
	}
	if err = WhileHeld(func() error { return os.Remove(b.store) }); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return b.store, true, fmt.Errorf("deleting the connections: %w", err)
	}
	return b.store, true, nil
}

func connectionsFile(loginFile string) string {
	return filepath.Join(filepath.Dir(loginFile), "assistants.json")
}

func (b *mcpBridge) lock(ctx context.Context) (func(), error) {
	lock := flock.New(b.store + ".lock")
	if _, err := lock.TryLockContext(ctx, lockPause); err != nil {
		return nil, fmt.Errorf("locking the connections: %w", err)
	}
	return func() { _ = lock.Unlock() }, nil
}

func (b *mcpBridge) keep(all map[string]mcpConnection) error {
	raw, err := json.Marshal(all)
	if err != nil {
		return fmt.Errorf("keeping the connection: %w", err)
	}
	return WhileHeld(func() error { return atomicfile.Write(b.store, bytes.NewReader(raw), storeMode) })
}

func (b *mcpBridge) bearer(ctx context.Context, stale string) (string, error) {
	if b.key != "" {
		return b.key, nil
	}
	c, err := b.load()
	if err != nil || c.Access == "" || (c.Access != stale && time.Until(c.Expires) > refreshEarly) {
		return c.Access, err
	}
	var token string
	// The appliance rotates the refresh token, so losing the answer would end the sign-in.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshLimit)
	defer cancel()
	err = b.update(ctx, func(c *mcpConnection) error {
		if c.Access != "" && (c.Access == stale || time.Until(c.Expires) <= refreshEarly) {
			grantErr := b.grant(ctx, c, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {c.Refresh}})
			if errors.Is(grantErr, errEnded) {
				c.Access, c.Refresh = "", ""
				return nil
			}
			if grantErr != nil {
				return grantErr
			}
		}
		token = c.Access
		return nil
	})
	if err == nil && token == "" {
		err = errEnded
	}
	return token, err
}

func (b *mcpBridge) grant(ctx context.Context, c *mcpConnection, form url.Values) error {
	form.Set("client_id", c.ClientID)
	var got struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Expires int64  `json:"expires_in"`
		Error   string `json:"error"`
		Why     string `json:"error_description"`
	}
	status, err := b.ask(ctx, b.http, "/oauth/token", "application/x-www-form-urlencoded", form.Encode(), &got)
	switch {
	case got.Error == "invalid_grant":
		return errEnded
	case err != nil:
		return err
	case strings.HasPrefix(got.Why, "stopped:"):
		return errors.New(got.Why)
	case status != http.StatusOK || got.Access == "":
		return fmt.Errorf("the appliance gave no sign-in (%d %s): try again shortly", status, got.Error)
	}
	c.Access, c.Refresh, c.Expires = got.Access, got.Refresh, time.Now().Add(time.Duration(got.Expires)*time.Second)
	return nil
}

func (b *mcpBridge) ask(ctx context.Context, client *http.Client, path, kind, body string, into any) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.base+path, strings.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("the appliance's address: %w", err)
	}
	req.Header.Set("Content-Type", kind)
	res, err := client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("reaching the appliance: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if err := json.NewDecoder(io.LimitReader(res.Body, MaxAnswer)).Decode(into); err != nil && res.StatusCode < http.StatusMultipleChoices {
		return res.StatusCode, fmt.Errorf("the appliance's answer to %s: %w", path, err)
	}
	return res.StatusCode, nil
}

func (b *mcpBridge) reach(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.base+"/.well-known/oauth-authorization-server", http.NoBody)
	if err != nil {
		return fmt.Errorf("the appliance's address: %w", err)
	}
	res, err := b.http.Do(req)
	if err != nil {
		return fmt.Errorf("reaching the appliance: %w", err)
	}
	_ = res.Body.Close()
	return nil
}

func (b *mcpBridge) proving(ctx context.Context, do func() error) error {
	err := do()
	untrusted, ok := errors.AsType[*untrustedError](err)
	if !ok {
		return err
	}
	proven, proveErr := b.recover(ctx, untrusted.seen)
	switch {
	case proveErr != nil:
		return proveErr
	case proven:
		return do()
	}
	return err
}

func (b *mcpBridge) recover(ctx context.Context, seen string) (bool, error) {
	b.recovering.Lock()
	defer b.recovering.Unlock()
	c, err := b.load()
	if err != nil {
		return false, err
	}
	b.mu.Lock()
	known := b.pin == seen
	if c.Pin == seen {
		b.pin, known = seen, true
	}
	b.mu.Unlock()
	secret := b.key
	if secret == "" {
		secret = c.Access
	}
	if known || secret == "" {
		return known, nil
	}
	proven, err := b.prove(ctx, seen, secret)
	if err != nil || !proven {
		return false, err
	}
	if err := b.update(ctx, func(c *mcpConnection) error { c.Pin = seen; return nil }); err != nil {
		return false, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pin != "" || b.fingerprint != "" || c.Pin != "" {
		b.notice = replacedNotice
	}
	b.pin = seen
	return true, nil
}

func (b *mcpBridge) prove(ctx context.Context, seen, secret string) (bool, error) {
	transport, ok := b.http.Transport.(*http.Transport)
	if !ok {
		return false, errors.New("the transport takes no TLS settings")
	}
	only := transport.Clone()
	defer only.CloseIdleConnections()
	only.TLSClientConfig.VerifyConnection = func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 || certfiles.Fingerprint(cs.PeerCertificates[0]) != seen {
			return errors.New("the certificate changed again")
		}
		return nil
	}
	h := sha256.Sum256([]byte(secret))
	hashed := sha256.Sum256(h[:])
	nonce := make([]byte, sha256.Size)
	_, _ = rand.Read(nonce) // crypto/rand.Read never fails
	enc := base64.RawURLEncoding
	body, err := json.Marshal(map[string]string{"nonce": enc.EncodeToString(nonce), "hash": enc.EncodeToString(hashed[:])})
	if err != nil {
		return false, fmt.Errorf("asking for the proof: %w", err)
	}
	var got struct {
		Proof string `json:"proof"`
	}
	status, err := b.ask(ctx, &http.Client{Transport: only, CheckRedirect: b.http.CheckRedirect}, proofPath, "application/json", string(body), &got)
	if status == http.StatusServiceUnavailable {
		return false, errors.New("the appliance has a new certificate and is not ready to prove it is the same one: try again shortly")
	}
	if err != nil || status != http.StatusOK {
		return false, err
	}
	sum, err := hex.DecodeString(plainPrint(seen))
	if err != nil {
		return false, fmt.Errorf("the certificate's fingerprint: %w", err)
	}
	mac := hmac.New(sha256.New, h[:])
	_, _ = mac.Write(slices.Concat(nonce, sum))
	proof, err := enc.DecodeString(got.Proof)
	return err == nil && hmac.Equal(proof, mac.Sum(nil)), nil
}

type mcpSignIn struct {
	link string
	done chan struct{}
	err  error
}

// open starts the browser beside the link, which is given whether or not one opens.
func (b *mcpBridge) open(ctx context.Context, link string) {
	go func() {
		if err := openBrowser(ctx, link); err != nil {
			b.complain(err)
		}
	}()
}

func keyWay(base string) string {
	return "make a key on the Assistants page, save it to a file and add `kubehenge mcp " + base +
		" --key-file FILE` as the MCP server"
}

func (b *mcpBridge) signIn(ctx context.Context) (*mcpSignIn, error) {
	computer, err := os.Hostname()
	if err != nil {
		computer = "this computer"
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("waiting for the browser on 127.0.0.1: %w", err)
	}
	redirect := "http://" + listener.Addr().String() + "/callback"
	clientID, err := b.register(ctx, b.client+" on "+computer, redirect)
	if err != nil {
		_ = listener.Close()
		return nil, err
	}
	state, verifier := rand.Text(), rand.Text()+rand.Text()
	challenge := sha256.Sum256([]byte(verifier))
	s := &mcpSignIn{done: make(chan struct{}), link: b.base + authorisePath + url.Values{
		"response_type": {codeParam}, "client_id": {clientID}, "redirect_uri": {redirect}, "state": {state},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"},
	}.Encode()}
	answered := make(chan error, 1)
	var once sync.Once
	server := &http.Server{ReadHeaderTimeout: Timeout, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/callback" || q.Get("state") != state {
			http.NotFound(w, r)
			return
		}
		once.Do(func() {
			err := b.redeem(ctx, q, &mcpConnection{ClientID: clientID}, url.Values{
				"grant_type": {"authorization_code"}, "redirect_uri": {redirect}, "code_verifier": {verifier},
			})
			page := "Kubehenge is connected. Go back to your assistant."
			if err != nil {
				page = "Kubehenge is not connected. Go back to your assistant."
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = io.WriteString(w, page)
			answered <- err
		})
	})}
	b.calls.Go(func() {
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			b.complain(fmt.Errorf("waiting for the browser: %w", err))
		}
	})
	b.calls.Go(func() {
		defer close(s.done)
		select {
		case s.err = <-answered:
		case <-time.After(signInLifetime):
			s.err = errors.New("nobody signed in within 20 minutes")
		case <-ctx.Done():
			s.err = fmt.Errorf("stopped: %w", ctx.Err())
		}
		closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = server.Shutdown(closing)
	})
	return s, nil
}

func (b *mcpBridge) register(ctx context.Context, name, redirect string) (string, error) {
	body, err := json.Marshal(map[string]any{"client_name": name, "redirect_uris": []string{redirect}})
	if err != nil {
		return "", fmt.Errorf("registering: %w", err)
	}
	var got struct {
		ID string `json:"client_id"`
	}
	status, err := b.ask(ctx, b.http, "/oauth/register", "application/json", string(body), &got)
	switch {
	case status == http.StatusNotFound:
		return "", fmt.Errorf("sign-in by browser is off, since the appliance at %s has no public address. "+
			"Ask the person to set it, or to %s", b.base, keyWay(b.base))
	case err != nil:
		return "", err
	case got.ID == "":
		return "", fmt.Errorf("the appliance did not register the assistant (%d): try again shortly", status)
	}
	return got.ID, nil
}

func (b *mcpBridge) redeem(ctx context.Context, q url.Values, c *mcpConnection, form url.Values) error {
	if refused := q.Get("error"); refused == "access_denied" {
		return errors.New("the person did not allow the connection on the Kubehenge page")
	} else if refused != "" {
		return fmt.Errorf("the appliance refused the sign-in: %s", refused)
	}
	b.mu.Lock()
	seen, behindProxy := b.seen, b.behindProxy
	b.mu.Unlock()
	switch got := q.Get("fingerprint"); {
	case got == "":
		return fmt.Errorf("%w. Ask the person to %s", errTooOld, keyWay(b.base))
	case got != proxiedPrint && plainPrint(got) != plainPrint(seen) && !behindProxy:
		return errOtherPrint
	}
	form.Set(codeParam, q.Get(codeParam))
	if err := b.grant(ctx, c, form); err != nil {
		return err
	}
	c.Pin = seen
	if err := b.update(ctx, func(kept *mcpConnection) error { *kept = *c; return nil }); err != nil {
		return err
	}
	b.mu.Lock()
	b.pin = seen
	b.mu.Unlock()
	b.online(b.life) //nolint:contextcheck // the tools are told of for as long as the bridge runs
	return nil
}

type connectArgs struct {
	Trust       string `json:"trust"`
	BehindProxy string `json:"behind_proxy"`
}

func mcpConnectTool() map[string]any {
	return map[string]any{
		"name":  connectTool,
		"title": "Connect to Kubehenge",
		"description": "Connect this assistant to Kubehenge. It returns a link for the person to sign in with, or a question. " +
			"Call it again after they have signed in. Give trust or behind_proxy only with the person's answer.",
		"inputSchema": map[string]any{"type": "object", "properties": map[string]any{
			"trust":        textArgument("The fingerprint the person chose to trust, or stop"),
			"behind_proxy": textArgument("yes once the person says a reverse proxy is in front, or stop"),
		}},
	}
}

func textArgument(means string) map[string]any {
	return map[string]any{"type": "string", "description": means}
}

func textContent(text string) map[string]any {
	return map[string]any{"type": mcpText, mcpText: text}
}

func question(argument, text string, options ...map[string]string) string {
	raw, err := json.Marshal(map[string]any{
		"ask": map[string]any{"argument": argument, "question": text, "options": options}, "changed": false,
	})
	if err != nil {
		return text
	}
	return string(raw)
}

func option(value, means string) map[string]string {
	return map[string]string{"value": value, "means": means}
}

// certificateQuestion is the question about a certificate and what may have caused it.
func (b *mcpBridge) certificateQuestion() (string, string) {
	c, _ := b.load()
	if b.fingerprint == "" && c.Pin == "" && c.Access == "" {
		return trustQuestion, "A self-signed certificate does this, and so does someone in between. The answer is saved."
	}
	why := "A reinstall does this, so does a new certificate on a reverse proxy, a renewal that the appliance " +
		"cannot prove (as after a sign-out or on an old release), and someone in between. The answer is saved"
	if b.key != "" || c.Access != "" {
		why += ", and the saved sign-in will be used with the new certificate"
	}
	return newQuestion, why + "."
}

func (b *mcpBridge) askTrust(seen string) string {
	ask, why := b.certificateQuestion()
	return question("trust", ask+" This computer does not trust the certificate of "+b.base+". "+why+
		" Its SHA-256 fingerprint is "+seen+". Nothing was sent. Call the connect tool with trust set to the person's answer.",
		option(seen, "Trust this certificate"), option(answerStop, "Stop"))
}

func (b *mcpBridge) connect(ctx context.Context, args connectArgs) (string, error) {
	b.connecting.Lock()
	defer b.connecting.Unlock()
	if args.Trust == answerStop || args.BehindProxy == answerStop {
		b.signing = nil
		return "Stopped. Nothing was sent. Call connect again if the person changes their mind.", nil
	}
	if args.Trust != "" {
		if err := b.trustNew(ctx, args.Trust); err != nil {
			return "", err
		}
	}
	if err := b.proving(ctx, func() error { return b.reach(ctx) }); err != nil {
		if untrusted, ok := errors.AsType[*untrustedError](err); ok {
			return b.askTrust(untrusted.seen), nil
		}
		return "", fmt.Errorf("%w. Check that this computer reaches %s, then call connect again", err, b.base)
	}
	if args.BehindProxy == "yes" {
		b.mu.Lock()
		b.behindProxy, b.signing = true, nil
		b.mu.Unlock()
	}
	if b.signing != nil {
		if answer, err := b.signedIn(b.signing); answer != "" || err != nil {
			return answer, err
		}
	}
	token, err := b.bearer(ctx, "")
	if err != nil && !errors.Is(err, errEnded) {
		return "", err
	}
	if token != "" {
		b.online(ctx)
		return "Connected to " + b.base + ".", nil
	}
	s, err := b.signIn(b.life) //nolint:contextcheck // the sign-in outlives this call
	if err != nil {
		return "", err
	}
	b.signing = s
	b.open(b.life, s.link) //nolint:contextcheck // the browser outlives this call
	return b.waitingFor(s), nil
}

// trustNew saves the person's yes to a certificate. The sign-in stays: to ask for a new one after
// a changed certificate, drop Access and Refresh here.
func (b *mcpBridge) trustNew(ctx context.Context, sum string) error {
	if !validPrint(sum) {
		return errors.New("trust: give the fingerprint from the question, or stop")
	}
	if err := b.update(ctx, func(c *mcpConnection) error { c.Pin = sum; return nil }); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pin = sum
	return nil
}

func (b *mcpBridge) signedIn(s *mcpSignIn) (string, error) {
	select {
	case <-s.done:
	default:
		return b.waitingFor(s), nil
	}
	b.signing = nil
	if errors.Is(s.err, errOtherPrint) {
		return question("behind_proxy", proxyQuestion+" "+s.err.Error()+
			". If there is one, call connect with behind_proxy set to yes.",
			option("yes", "A reverse proxy is in front"), option(answerStop, "Stop")), nil
	}
	if errors.Is(s.err, errTooOld) {
		return "", s.err
	}
	if s.err != nil {
		return "", fmt.Errorf("%w. Call connect again to retry", s.err)
	}
	return "", nil
}

func (b *mcpBridge) waitingFor(s *mcpSignIn) string {
	return "Give the person this link, ask them to sign in and press Connect, then call connect again:\n" + s.link +
		"\nA browser opens by itself where there is one. If this computer has none, " + keyWay(b.base) + "."
}

// online tells the client to list the tools again, once, if it was last given none of the appliance's.
func (b *mcpBridge) online(ctx context.Context) {
	b.mu.Lock()
	was := b.offline
	b.offline = false
	b.mu.Unlock()
	if !was {
		return
	}
	message, err := json.Marshal(map[string]any{jsonRPCKey: jsonRPC, "method": "notifications/tools/list_changed"})
	if err != nil {
		b.complain(err)
		return
	}
	b.emit(ctx, message)
}

// connected tells whether the appliance takes this assistant's sign-in now.
func (b *mcpBridge) connected(ctx context.Context) (bool, error) {
	line, err := json.Marshal(map[string]any{jsonRPCKey: jsonRPC, "id": 1, "method": mcpPing})
	if err != nil {
		return false, fmt.Errorf("asking the appliance: %w", err)
	}
	var ok bool
	err = b.proving(ctx, func() error {
		token, fault := b.bearer(ctx, "")
		if fault != nil || token == "" {
			return fault
		}
		res, fault := b.post(ctx, line, &mcpMessage{Method: mcpPing}, token)
		if fault != nil {
			return fault
		}
		_ = res.Body.Close()
		ok = res.StatusCode == http.StatusOK
		return nil
	})
	return ok, err
}

// watch waits for the tools to be there, beside an assistant that only listed them.
func (b *mcpBridge) watch() {
	for pause := firstRetry; ; pause = min(retryGrowth*pause, lastRetry) {
		select {
		case <-b.life.Done():
			return
		case <-time.After(pause):
		}
		ok, err := b.connected(b.life)
		if ok {
			b.online(b.life)
		}
		b.mu.Lock()
		// An untrusted certificate waits for the person, which the connect tool sees to.
		_, asks := errors.AsType[*untrustedError](err)
		done := !b.offline || asks
		if done {
			b.watching = false
		}
		b.mu.Unlock()
		if done {
			return
		}
	}
}

func (b *mcpBridge) handshake(ctx context.Context, m *mcpMessage) error {
	version := m.Params.ProtocolVersion
	if version > lastHandshake || !slices.Contains(sdk.SupportedProtocolVersions(), version) {
		version = lastHandshake
	}
	b.mu.Lock()
	b.version = version
	b.mu.Unlock()
	instructions := guide.Instructions
	if c, err := b.load(); b.key == "" && (err != nil || c.Access == "") {
		instructions += "\nNot connected yet: call connect.\n"
	}
	return b.answer(ctx, m.ID, map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{mcpTools: map[string]any{"listChanged": true}},
		"serverInfo":      map[string]any{"name": "kubehenge", "version": "1"},
		"instructions":    instructions,
	})
}

// local answers for the appliance while there is no way to it.
func (b *mcpBridge) local(ctx context.Context, m *mcpMessage, why string) error {
	if !m.isRequest() {
		return nil
	}
	switch m.Method {
	case mcpToolsList:
		tools := []any{}
		if b.key == "" {
			tools = append(tools, mcpConnectTool())
		}
		b.mu.Lock()
		b.offline = true
		start := !b.watching
		b.watching = true
		b.mu.Unlock()
		if start {
			b.calls.Go(b.watch)
		}
		return b.answer(ctx, m.ID, map[string]any{mcpTools: tools})
	case mcpToolsCall:
		return b.answer(ctx, m.ID, toolText(why, false))
	}
	detail, err := json.Marshal(map[string]any{codeParam: -32601, mcpMessageIs: "Method not found while not connected"})
	if err != nil {
		return fmt.Errorf("writing the answer: %w", err)
	}
	b.reply(ctx, m.ID, detail)
	return nil
}

func toolText(text string, failed bool) map[string]any {
	return map[string]any{"content": []any{textContent(text)}, "isError": failed}
}

func (b *mcpBridge) answer(ctx context.Context, id json.RawMessage, result map[string]any) error {
	message, err := json.Marshal(map[string]any{jsonRPCKey: jsonRPC, "id": id, "result": result})
	if err != nil {
		return fmt.Errorf("writing the answer: %w", err)
	}
	b.emit(ctx, message)
	return nil
}

func (b *mcpBridge) amend(message []byte, m *mcpMessage) []byte {
	b.mu.Lock()
	notice := b.notice
	b.mu.Unlock()
	if m.Method != mcpToolsList && (m.Method != mcpToolsCall || notice == "") {
		return message
	}
	var whole, result map[string]json.RawMessage
	if json.Unmarshal(message, &whole) != nil || json.Unmarshal(whole["result"], &result) != nil {
		return message
	}
	var key string
	var value any
	switch m.Method {
	case mcpToolsList:
		var tools []any
		if b.key != "" || json.Unmarshal(result[mcpTools], &tools) != nil || tools == nil || result["nextCursor"] != nil {
			return message
		}
		key, value = mcpTools, slices.Concat(tools, []any{mcpConnectTool()})
	default:
		var content []any
		if json.Unmarshal(result["content"], &content) != nil {
			return message
		}
		key, value = "content", slices.Concat(content, []any{textContent(notice)})
	}
	var err error
	if result[key], err = json.Marshal(value); err != nil {
		return message
	}
	if whole["result"], err = json.Marshal(result); err != nil {
		return message
	}
	var amended bytes.Buffer
	encoder := json.NewEncoder(&amended)
	encoder.SetEscapeHTML(false)
	if encoder.Encode(whole) != nil {
		return message
	}
	if key == "content" {
		b.mu.Lock()
		b.notice = ""
		b.mu.Unlock()
	}
	return bytes.TrimSpace(amended.Bytes())
}

type mcpConnect struct {
	options     mcpOptions
	behindProxy bool
}

func newMCPConnectCommand() *cobra.Command {
	var c mcpConnect
	cmd := &cobra.Command{
		Use:   "connect [URL]",
		Short: "Sign an AI assistant in through the browser",
		Long: `Print a link where a person signs in to Kubehenge and allows this assistant, and open it in the
browser. The sign-in is kept in a file only you can read, which kubehenge mcp uses for the same
address and --client. When the output is not a terminal, as when an assistant runs the command, it
returns at once and the sign-in finishes in the background.

The address is URL, else the one kubehenge login saved.`,
		Example: `  kubehenge mcp connect https://kubehenge.example.org --client "Claude Code"`,
		Args:    ArgsSay(cobra.MaximumNArgs(1), "give one address at most"),
		RunE:    c.run,
	}
	c.options.add(cmd)
	cmd.Flags().BoolVar(&c.behindProxy, "behind-proxy", false, "a reverse proxy is in front of Kubehenge, as the person said")
	return cmd
}

func (c *mcpConnect) run(cmd *cobra.Command, args []string) error {
	b, err := c.options.bridge(cmd, args)
	if err != nil {
		return err
	}
	defer b.calls.Wait()
	ctx, cancel := context.WithCancel(cmd.Context())
	defer cancel()
	b.life, b.behindProxy = ctx, c.behindProxy
	again := "kubehenge mcp connect " + b.base + c.options.flags(b.client)
	if err = c.trusted(ctx, b, again); err != nil {
		return err
	}
	add := "add `kubehenge mcp " + b.base + c.options.serveFlags(b.client) + "` as an MCP server named kubehenge " +
		"for all projects, if it is not added yet. Tell the person if you need a restart to see it."
	// The process left behind only waits for the browser.
	child := os.Getenv(signInEnv) != ""
	if !child {
		if err = b.failedBefore(ctx, again); err != nil {
			return err
		}
		if ok, _ := b.connected(ctx); ok {
			return Say(cmd, "Connected. Now "+add)
		}
		if f, ok := cmd.OutOrStdout().(*os.File); ok && !term.IsTerminal(f.Fd()) {
			return c.leaveWaiting(ctx, cmd, b, args, "The sign-in finishes in the background. Now "+add+
				" To check the sign-in, run: "+again)
		}
	}
	s, err := b.signIn(ctx)
	if err != nil {
		return err
	}
	link := "Sign in and press Connect:\n" + s.link +
		"\nA browser opens by itself where there is one. If this computer has none, " + keyWay(b.base) + "."
	if err := Say(cmd, link); err != nil {
		return err
	}
	if child {
		if err := b.letGo(cmd); err != nil {
			return err
		}
	}
	b.open(ctx, s.link)
	<-s.done
	switch {
	case s.err == nil:
		return Say(cmd, "Connected. Now "+add)
	case child:
		return b.update(ctx, func(kept *mcpConnection) error { kept.Failed = failureOf(s.err); return nil })
	}
	return b.signInFailed(failureOf(s.err), again)
}

// trusted checks the certificate before anything is sent, and saves a fingerprint the person gave.
func (c *mcpConnect) trusted(ctx context.Context, b *mcpBridge, again string) error {
	if err := b.proving(ctx, func() error { return b.reach(ctx) }); err != nil {
		untrusted, ok := errors.AsType[*untrustedError](err)
		if !ok {
			return fmt.Errorf("%w. Check the address and that this computer reaches it, then run: %s", err, again)
		}
		ask, why := b.certificateQuestion()
		c.options.fingerprint, c.options.caFile = untrusted.seen, ""
		return fmt.Errorf("nothing was sent: this computer does not trust the certificate of %s, SHA-256 %s. %s "+
			"Ask the person: %s If they say trust, run: kubehenge mcp connect %s%s",
			b.base, untrusted.seen, why, ask, b.base, c.options.flags(b.client))
	}
	if c.options.fingerprint == "" {
		return nil
	}
	b.mu.Lock()
	seen := b.seen
	b.mu.Unlock()
	return b.trustNew(ctx, seen)
}

func (c *mcpConnect) leaveWaiting(ctx context.Context, cmd *cobra.Command, b *mcpBridge, args []string, then string) error {
	child := c.options.childArgs(args, b.client)
	if c.behindProxy {
		child = append(child, "--behind-proxy")
	}
	text, err := signInBeside(ctx, child)
	if err != nil {
		return err
	}
	return Say(cmd, text+then)
}

func failureOf(err error) string {
	switch {
	case errors.Is(err, errOtherPrint):
		return failedProxy
	case errors.Is(err, errTooOld):
		return failedOld
	}
	return err.Error()
}

func (b *mcpBridge) signInFailed(failure, again string) error {
	switch failure {
	case failedProxy:
		return fmt.Errorf("%w. Ask the person: %s If there is one, run: %s --behind-proxy", errOtherPrint, proxyQuestion, again)
	case failedOld:
		return fmt.Errorf("%w. Ask the person to %s", errTooOld, keyWay(b.base))
	}
	return fmt.Errorf("%s. To try again, run: %s", failure, again)
}

// failedBefore tells once why the last sign-in in the background failed.
func (b *mcpBridge) failedBefore(ctx context.Context, again string) error {
	kept, err := b.load()
	if err != nil || kept.Failed == "" {
		return err
	}
	if err := b.update(ctx, func(c *mcpConnection) error { c.Failed = ""; return nil }); err != nil {
		return err
	}
	if kept.Failed == failedProxy && b.behindProxy {
		return nil
	}
	return b.signInFailed(kept.Failed, again)
}

func (o *mcpOptions) childArgs(args []string, client string) []string {
	child := append([]string{"mcp", "connect"}, args...)
	child = append(child, "--client", client)
	if o.caFile != "" {
		child = append(child, "--ca", o.caFile)
	}
	if o.fingerprint != "" {
		child = append(child, "--fingerprint", o.fingerprint)
	}
	return child
}

type signInCommandKey struct{}

// signInBeside starts this command again as a process of its own, which outlives this one and
// waits for the browser, and returns what it says before it lets go of its output.
func signInBeside(ctx context.Context, args []string) (string, error) {
	var child *exec.Cmd
	if build, ok := ctx.Value(signInCommandKey{}).(func([]string) *exec.Cmd); ok {
		child = build(args)
	} else {
		self, err := os.Executable()
		if err != nil {
			return "", fmt.Errorf("starting the sign-in: %w", err)
		}
		child = exec.CommandContext(context.WithoutCancel(ctx), self, args...) //nolint:gosec // this program itself
	}
	read, write, err := os.Pipe()
	if err != nil {
		return "", fmt.Errorf("starting the sign-in: %w", err)
	}
	defer func() { _ = read.Close() }()
	child.Env = append(child.Environ(), signInEnv+"=1")
	child.Stdout, child.Stderr = write, write
	detach(child)
	err = child.Start()
	_ = write.Close()
	if err != nil {
		return "", fmt.Errorf("starting the sign-in: %w", err)
	}
	said, err := io.ReadAll(read)
	if err == nil && strings.Contains(string(said), authorisePath) {
		_ = child.Process.Release()
		return string(said), nil
	}
	_ = child.Wait()
	return "", fmt.Errorf("starting the sign-in: %s", strings.TrimSpace(string(said)))
}

// letGo closes the pipes to the process that started this one, which waits for that.
func (b *mcpBridge) letGo(cmd *cobra.Command) error {
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("letting go of the output: %w", err)
	}
	out, errs := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = null, null
	cmd.SetOut(null)
	cmd.SetErr(null)
	b.mu.Lock()
	b.out, b.errs = null, null
	b.mu.Unlock()
	_, _ = out.Close(), errs.Close()
	return nil
}
