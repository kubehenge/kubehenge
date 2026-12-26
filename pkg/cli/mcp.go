package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

const (
	assistantKeyEnv = "KUBEHENGE_ASSISTANT_KEY"
	mcpPath         = "/mcp"
	// mcpFault is a code of the range JSON-RPC leaves to implementations.
	mcpFault         = -32000
	mcpVersionHeader = "Mcp-Protocol-Version"
	mcpSessionHeader = "Mcp-Session-Id"
	mcpInitialize    = "initialize" //nolint:misspell // MCP's method name
)

var errMessageTooLarge = errors.New("the appliance's message is over 64 MiB")

func newMCPCommand() *cobra.Command {
	var keyFile, caFile, fingerprint string
	cmd := &cobra.Command{
		Use:   "mcp [URL]",
		Short: "Connect an AI assistant over stdio",
		Long: `Speak the Model Context Protocol on standard input and output, and pass each message to the
appliance. Your assistant starts this command.

The address is URL, else the one kubehenge login saved. The sign-in itself is never used. The key
comes from --key-file or ` + assistantKeyEnv + `.`,
		Example: `  kubehenge mcp https://kubehenge.example.org --key-file ~/assistant-key
  kubehenge mcp --key-file ~/assistant-key --ca ca.pem`,
		Args: argsSay(cobra.MaximumNArgs(1), "give one address at most"),
		RunE: func(cmd *cobra.Command, args []string) error {
			l, err := mcpAddress(cmd.Context(), args, caFile)
			if err != nil {
				return err
			}
			b, err := newMCPBridge(cmd.Context(), l, fingerprint)
			if err != nil {
				return err
			}
			key, err := secretFrom(keyFile, assistantKeyEnv)
			if err != nil {
				return err
			}
			if b.key = strings.TrimSpace(key); b.key == "" {
				return errors.New("no key: give --key-file or " + assistantKeyEnv)
			}
			b.out, b.errs = cmd.OutOrStdout(), cmd.ErrOrStderr()
			return b.run(cmd.Context(), cmd.InOrStdin())
		},
	}
	f := cmd.Flags()
	f.StringVar(&keyFile, "key-file", "", "file holding the assistant's key, else "+assistantKeyEnv+" holds it")
	f.StringVar(&caFile, "ca", "", "PEM file with the CA of the appliance's certificate, trusted beside the system trust store")
	f.StringVar(&fingerprint, "fingerprint", "", "SHA-256 fingerprint of the appliance's certificate or its CA, trusted alone")
	cmd.MarkFlagsMutuallyExclusive("ca", "fingerprint")
	return cmd
}

// mcpAddress is where the appliance is and the CA to trust it by, and never a sign-in.
func mcpAddress(ctx context.Context, args []string, caFile string) (*login, error) {
	l := &login{}
	if len(args) == 1 {
		l.URL = interfaceURL(args[0])
	} else {
		saved, err := readLogin(ctx)
		if errors.Is(err, errNotLoggedIn) {
			return nil, errors.New("no address: give one, or run kubehenge login URL")
		}
		if err != nil {
			return nil, err
		}
		l.URL, l.CA, l.CAFile = saved.URL, saved.CA, saved.CAFile
	}
	if caFile != "" {
		raw, err := readNamedFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("--ca: %w", err)
		}
		l.CA, l.CAFile = string(raw), caFile
	}
	return l, nil
}

// mcpBridge passes JSON-RPC messages between stdio and the appliance's Streamable HTTP endpoint.
type mcpBridge struct {
	endpoint, key string
	http          *http.Client
	limit         int

	// mu guards all below, the writers included.
	mu        sync.Mutex
	out, errs io.Writer
	inFlight  map[any]context.CancelFunc
	// version and session are what the handshake agreed, in the revisions that have one.
	version, session string
}

func newMCPBridge(ctx context.Context, l *login, fingerprint string) (*mcpBridge, error) {
	u, err := url.Parse(l.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return nil, fmt.Errorf("%q is not an https address", l.URL)
	}
	u.Path = strings.TrimSuffix(strings.TrimSuffix(u.Path, "/"), mcpPath) + mcpPath
	u.RawPath, u.RawQuery, u.Fragment = "", "", ""
	if fingerprint != "" {
		l.CA, l.CAFile = "", ""
	}
	c, err := newInterfaceClient(ctx, l)
	if err != nil {
		return nil, err
	}
	if fingerprint != "" {
		if err := pinFingerprint(c.http, fingerprint, u.Hostname()); err != nil {
			return nil, err
		}
	}
	// An event stream lasts as long as its request.
	c.http.Timeout = 0
	c.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &mcpBridge{endpoint: u.String(), http: c.http, limit: maxInterfaceAnswer, inFlight: map[any]context.CancelFunc{}}, nil
}

// pinFingerprint has client trust only a chain that holds the certificate of the fingerprint.
func pinFingerprint(client *http.Client, fingerprint, host string) error {
	want := strings.ToUpper(strings.ReplaceAll(fingerprint, ":", ""))
	if sum, err := hex.DecodeString(want); err != nil || len(sum) != sha256.Size {
		return errors.New("--fingerprint: not a SHA-256 fingerprint")
	}
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		return errors.New("--fingerprint: the transport takes no TLS settings")
	}
	transport.TLSClientConfig.InsecureSkipVerify = true //nolint:gosec // VerifyConnection verifies against the pinned certificate
	transport.TLSClientConfig.VerifyConnection = func(cs tls.ConnectionState) error {
		return verifyPinned(cs.PeerCertificates, want, host)
	}
	return nil
}

// verifyPinned verifies the presented chain with the pinned certificate as its only root. A pinned
// server certificate is taken at any address, as --ca takes it.
func verifyPinned(chain []*x509.Certificate, want, host string) error {
	if len(chain) == 0 {
		return errors.New("the appliance presented no certificate")
	}
	intermediates := x509.NewCertPool()
	for _, c := range chain[1:] {
		intermediates.AddCert(c)
	}
	for i, c := range chain {
		if strings.ReplaceAll(appliance.Fingerprint(c), ":", "") != want {
			continue
		}
		roots := x509.NewCertPool()
		roots.AddCert(c)
		opts := x509.VerifyOptions{Roots: roots, Intermediates: intermediates}
		if i > 0 {
			opts.DNSName = host
		}
		if _, err := chain[0].Verify(opts); err != nil {
			return fmt.Errorf("verifying the pinned certificate: %w", err)
		}
		return nil
	}
	return fmt.Errorf("the certificate %s does not match --fingerprint", appliance.Fingerprint(chain[0]))
}

// mcpMessage is what the bridge reads of a message from the assistant.
type mcpMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params mcpParams       `json:"params"`
}

type mcpParams struct {
	Name      string          `json:"name"`
	URI       string          `json:"uri"`
	RequestID json.RawMessage `json:"requestId"`
	Meta      mcpMeta         `json:"_meta"`
}

type mcpMeta struct {
	Version string `json:"io.modelcontextprotocol/protocolVersion"`
}

// idKey is a request's id as a value to compare, else nil.
func idKey(raw json.RawMessage) any {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	switch v.(type) {
	case string, float64:
		return v
	}
	return nil
}

func (m *mcpMessage) isRequest() bool { return m.Method != "" && idKey(m.ID) != nil }

// run passes on every line of in until it ends, then drops what is still in flight.
func (b *mcpBridge) run(ctx context.Context, in io.Reader) error {
	ctx, cancel := context.WithCancel(ctx)
	var calls sync.WaitGroup
	defer calls.Wait()
	defer cancel()
	lines := b.read(ctx, in)
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("stopped: %w", ctx.Err())
		case line, open := <-lines:
			if !open {
				return nil
			}
			b.take(ctx, &calls, line)
		}
	}
}

// read sends the lines of in, apart from run so that a signal ends a run that waits for input.
func (b *mcpBridge) read(ctx context.Context, in io.Reader) <-chan []byte {
	lines := make(chan []byte)
	go func() {
		defer close(lines)
		r := bufio.NewReader(in)
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				if !errors.Is(err, io.EOF) {
					b.complain(fmt.Errorf("reading stdin: %w", err))
				}
				return
			}
			select {
			case lines <- line:
			case <-ctx.Done():
				return
			}
		}
	}()
	return lines
}

// take starts the delivery of one line, beside those in flight.
func (b *mcpBridge) take(ctx context.Context, calls *sync.WaitGroup, line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return
	}
	m := &mcpMessage{}
	if err := json.Unmarshal(line, m); err != nil {
		b.complain(fmt.Errorf("stdin: not a JSON-RPC message: %w", err))
		return
	}
	if m.Method == "notifications/cancelled" && !b.cancel(idKey(m.Params.RequestID)) {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	if m.isRequest() {
		b.mu.Lock()
		b.inFlight[idKey(m.ID)] = cancel
		b.mu.Unlock()
	}
	calls.Go(func() {
		defer cancel()
		if err := b.deliver(ctx, line, m); err != nil && ctx.Err() == nil {
			b.fail(ctx, m, err)
		}
		if m.isRequest() {
			b.mu.Lock()
			delete(b.inFlight, idKey(m.ID))
			b.mu.Unlock()
		}
	})
}

// cancel closes the stream of the request of key, which cancels it in a revision without
// handshake. It tells whether the appliance is to be told as well, as the revisions with one ask.
func (b *mcpBridge) cancel(key any) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if stop := b.inFlight[key]; stop != nil {
		stop()
	}
	return b.version != ""
}

func (b *mcpBridge) deliver(ctx context.Context, line []byte, m *mcpMessage) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.endpoint, bytes.NewReader(line))
	if err != nil {
		return fmt.Errorf("the appliance's address: %w", err)
	}
	b.setHeaders(req, m)
	res, err := b.http.Do(req)
	if _, untrusted := errors.AsType[*tls.CertificateVerificationError](err); untrusted {
		return fmt.Errorf("reaching the appliance: %w: give --ca or --fingerprint", err)
	}
	if err != nil {
		return fmt.Errorf("reaching the appliance: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= http.StatusMultipleChoices {
		return b.refused(ctx, res, m)
	}
	if !m.isRequest() {
		return nil
	}
	if m.Method == mcpInitialize {
		b.mu.Lock()
		b.session = res.Header.Get(mcpSessionHeader)
		b.mu.Unlock()
	}
	switch kind, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type")); kind {
	case "text/event-stream":
		return b.stream(ctx, res.Body, m)
	case "application/json":
		return b.single(ctx, res.Body, m)
	}
	return fmt.Errorf("the appliance answered %s without a message", res.Status)
}

func (b *mcpBridge) setHeaders(req *http.Request, m *mcpMessage) {
	req.Header.Set("Authorization", "Bearer "+b.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if version := m.Params.Meta.Version; version != "" {
		req.Header.Set(mcpVersionHeader, version)
		req.Header.Set("Mcp-Method", m.Method)
		switch m.Method {
		case "tools/call", "prompts/get":
			req.Header.Set("Mcp-Name", mcpHeaderValue(m.Params.Name))
		case "resources/read":
			req.Header.Set("Mcp-Name", mcpHeaderValue(m.Params.URI))
		}
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if m.Method == mcpInitialize || b.version == "" {
		return
	}
	req.Header.Set(mcpVersionHeader, b.version)
	if b.session != "" {
		req.Header.Set(mcpSessionHeader, b.session)
	}
}

// mcpHeaderValue encodes a value a header cannot carry as it is, as the specification says.
func mcpHeaderValue(v string) string {
	const prefix, suffix = "=?base64?", "?="
	encode := v != strings.TrimSpace(v) || strings.HasPrefix(v, prefix) && strings.HasSuffix(v, suffix) ||
		strings.ContainsFunc(v, func(r rune) bool { return r < ' ' && r != '\t' || r > '~' })
	if !encode {
		return v
	}
	return prefix + base64.StdEncoding.EncodeToString([]byte(v)) + suffix
}

// refused handles an answer that is no success. A JSON-RPC error in it goes through, since the
// assistant chooses the protocol revision by it.
func (b *mcpBridge) refused(ctx context.Context, res *http.Response, m *mcpMessage) error {
	if res.StatusCode < http.StatusBadRequest {
		return fmt.Errorf("the appliance answered %s: redirects are not followed", res.Status)
	}
	var answer struct {
		Version string          `json:"jsonrpc"`
		Error   json.RawMessage `json:"error"`
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, int64(b.limit)))
	if err == nil && m.isRequest() && json.Unmarshal(raw, &answer) == nil && answer.Version == "2.0" && len(answer.Error) > 0 {
		b.complain(fmt.Errorf("the appliance answered %s", res.Status))
		b.reply(ctx, m.ID, answer.Error)
		return nil
	}
	switch res.StatusCode {
	case http.StatusUnauthorized:
		return errors.New("the appliance refused the key (401)")
	case http.StatusServiceUnavailable:
		return errors.New("the appliance is not ready (503): try again")
	}
	return fmt.Errorf("the appliance answered %s", res.Status)
}

func (b *mcpBridge) single(ctx context.Context, body io.Reader, m *mcpMessage) error {
	raw, err := io.ReadAll(io.LimitReader(body, int64(b.limit)+1))
	if err != nil {
		return fmt.Errorf("reading the appliance's answer: %w", err)
	}
	if len(raw) > b.limit {
		return errMessageTooLarge
	}
	answered, err := b.relay(ctx, raw, m)
	if err == nil && !answered {
		err = errors.New("the appliance sent no answer to the request")
	}
	return err
}

// stream relays the events of body up to the answer to m.
func (b *mcpBridge) stream(ctx context.Context, body io.Reader, m *mcpMessage) error {
	lines := bufio.NewScanner(body)
	lines.Buffer(nil, b.limit)
	var event mcpEvent
	for lines.Scan() {
		if line := lines.Bytes(); len(line) > 0 {
			if err := event.add(line, b.limit); err != nil {
				return err
			}
			continue
		}
		if data := event.message(); len(data) > 0 {
			if answered, err := b.relay(ctx, data, m); answered || err != nil {
				return err
			}
		}
		event = mcpEvent{data: event.data[:0]}
	}
	switch err := lines.Err(); {
	case errors.Is(err, bufio.ErrTooLong):
		return errMessageTooLarge
	case err != nil:
		return fmt.Errorf("reading the appliance's stream: %w", err)
	}
	return errors.New("the stream ended before the answer")
}

// mcpEvent is one server-sent event as far as it has been read.
type mcpEvent struct {
	kind string
	data []byte
}

func (e *mcpEvent) add(line []byte, limit int) error {
	field, value, _ := bytes.Cut(line, []byte(":"))
	value = bytes.TrimPrefix(value, []byte(" "))
	switch string(field) {
	case "data":
		if len(e.data)+len(value) > limit {
			return errMessageTooLarge
		}
		// An empty data line primes a stream and carries no message.
		if len(value) > 0 {
			e.data = append(append(e.data, value...), '\n')
		}
	case "event":
		e.kind = string(value)
	}
	return nil
}

func (e *mcpEvent) message() []byte {
	if e.kind != "" && e.kind != "message" {
		return nil
	}
	return e.data
}

// relay writes one message of the appliance, on one line, and tells whether it answers m.
func (b *mcpBridge) relay(ctx context.Context, raw []byte, m *mcpMessage) (bool, error) {
	var line bytes.Buffer
	var got struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Compact(&line, raw); err != nil {
		return false, fmt.Errorf("the appliance's message: %w", err)
	}
	if err := json.Unmarshal(line.Bytes(), &got); err != nil {
		return false, fmt.Errorf("the appliance's message: %w", err)
	}
	answers := got.Method == "" && idKey(got.ID) == idKey(m.ID)
	if answers && m.Method == mcpInitialize {
		var agreed struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if json.Unmarshal(got.Result, &agreed) == nil {
			b.mu.Lock()
			b.version = agreed.ProtocolVersion
			b.mu.Unlock()
		}
	}
	b.emit(ctx, line.Bytes())
	return answers, nil
}

// emit writes one message to stdout, unless its request was cancelled.
func (b *mcpBridge) emit(ctx context.Context, message []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	if _, err := b.out.Write(append(message, '\n')); err != nil {
		_, _ = fmt.Fprintln(b.errs, "kubehenge mcp: writing stdout:", err)
	}
}

func (b *mcpBridge) complain(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, _ = fmt.Fprintln(b.errs, "kubehenge mcp:", err)
}

func (b *mcpBridge) fail(ctx context.Context, m *mcpMessage, fault error) {
	b.complain(fault)
	if !m.isRequest() {
		return
	}
	detail, err := json.Marshal(map[string]any{"code": mcpFault, "message": fault.Error()})
	if err != nil {
		b.complain(err)
		return
	}
	b.reply(ctx, m.ID, detail)
}

// reply answers the request of id with an error.
func (b *mcpBridge) reply(ctx context.Context, id, detail json.RawMessage) {
	message, err := json.Marshal(struct {
		Version string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   json.RawMessage `json:"error"`
	}{"2.0", id, detail})
	if err != nil {
		b.complain(err)
		return
	}
	b.emit(ctx, message)
}
