package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/mcpbridge"
)

const (
	// replacedLoginTimeout bounds the ending of the login a new one replaces.
	replacedLoginTimeout = 10 * time.Second
	maxInterfaceAnswer   = mcpbridge.MaxAnswer
	loginFileEnv         = mcpbridge.LoginFileEnv
	urlEnv               = "KUBEHENGE_URL"
	caEnv                = "KUBEHENGE_CA"
	tokenEnv             = "KUBEHENGE_PROXMOX_TOKEN" //nolint:gosec // the name of a variable, not a credential
	csrfHeader           = "X-Kubehenge-Csrf"
	clientHeader         = "X-Kubehenge-Client"
	notLoggedIn          = "not signed in: run kubehenge login URL"
)

// The login file and the trust in the interface's certificate are the MCP bridge's too.
type (
	login          = mcpbridge.Login
	loginFileKey   = mcpbridge.FileKey
	interfaceTrust = mcpbridge.Trust
	trustKey       = mcpbridge.TrustKey
)

var (
	loginPath        = mcpbridge.Path
	readLogin        = mcpbridge.Read
	trustIn          = mcpbridge.TrustIn
	firstCertificate = mcpbridge.FirstCertificate
	interfaceURL     = mcpbridge.InterfaceURL
	secretFrom       = mcpbridge.SecretFrom
	readNamedFile    = mcpbridge.ReadNamedFile
	trimNewline      = mcpbridge.TrimNewline
	say              = mcpbridge.Say
	usageError       = mcpbridge.UsageError
	argsSay          = mcpbridge.ArgsSay
	quoted           = mcpbridge.Quoted
)

func newInterfaceClient(ctx context.Context, l *login) (*interfaceClient, error) {
	h, err := mcpbridge.HTTPClient(ctx, l)
	if err != nil {
		return nil, err //nolint:wrapcheck // worded where it arose
	}
	return &interfaceClient{login: l, http: h}, nil
}

// signedInAs is " as USER" for the user named or, for a token, its ID, which is all before the
// secret.
func signedInAs(user, token string) string {
	if user == "" {
		user, _, _ = strings.Cut(token, "=")
	}
	if user == "" {
		return ""
	}
	return " as " + user
}

// interfaceClient talks to Kubehenge's interface as the user of the login. Every command that
// reaches the interface uses it, so the interface's checks hold for all of them alike.
type interfaceClient struct {
	login *login
	http  *http.Client
	// signingIn is set while `kubehenge login` makes the login, where a refused certificate is fixed
	// by the --ca it is given and not by repeating the command.
	signingIn bool
}

// openInterface is a client for the login made from the environment, else for the login on file.
func openInterface(ctx context.Context) (*interfaceClient, error) {
	l, fromEnv, err := envLogin(ctx)
	if err == nil && !fromEnv {
		l, err = readLogin(ctx)
	}
	if err != nil {
		return nil, err
	}
	return newInterfaceClient(ctx, l)
}

// envLogin signs in for this run alone from KUBEHENGE_URL and KUBEHENGE_PROXMOX_TOKEN, and writes
// no file. KUBEHENGE_URL is the switch: it tells false when that is unset, so that the login on file
// is used, since a job may set the token alone for the template commands. As GH_TOKEN does for gh,
// the variables win over a stored login. KUBEHENGE_CA is login's --ca.
func envLogin(ctx context.Context) (*login, bool, error) {
	addr := os.Getenv(urlEnv)
	if addr == "" {
		return nil, false, nil
	}
	if os.Getenv(tokenEnv) == "" {
		return nil, false, fmt.Errorf("%s is set but %s is not: set both to sign in from the environment", urlEnv, tokenEnv)
	}
	l := &login{URL: interfaceURL(addr)}
	caFile := os.Getenv(caEnv)
	// As login does, in the appliance trust the certificate the interface serves.
	if installer := trustIn(ctx).InstallerCert; caFile == "" && isFile(installer) {
		caFile = installer
	}
	if caFile != "" {
		raw, err := os.ReadFile(caFile) //nolint:gosec // the file the user named
		if err != nil {
			return nil, false, fmt.Errorf("%s: %w", caEnv, err)
		}
		if l.CAFile, err = filepath.Abs(caFile); err != nil {
			return nil, false, fmt.Errorf("%s: %w", caEnv, err)
		}
		l.CA = string(raw)
	}
	if err := signInTo(ctx, l, "", "", "", ""); err != nil {
		return nil, false, err
	}
	return l, true, nil
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// openAppliance is openInterface for the appliance commands, which keep reaching the appliance
// once its own certificate has expired (pinExpired).
func openAppliance(ctx context.Context) (*interfaceClient, error) {
	c, err := openInterface(ctx)
	if err != nil {
		return nil, err
	}
	c.pinExpired()
	return c, nil
}

// errOtherCertificate refuses an interface that serves a certificate other than the expired one
// the login trusts.
var errOtherCertificate = errors.New("the interface serves a certificate other than the login's expired one")

// pinExpired trusts the login's CA after it has expired, as the appliance's own certificate given
// to login --ca does one day, by verifying it as of its first valid moment. Verifying it against the
// clock would lock the appliance's shell out of login and the appliance commands, recovery
// included, and the interface warns about the expiry itself. The cluster commands keep checking the
// clock. Only the very certificate is trusted then. An expired CA vouches for nothing it signed,
// which a clock turned back would otherwise take.
func (c *interfaceClient) pinExpired() {
	leaf := firstCertificate(c.login.CA)
	transport, ok := c.http.Transport.(*http.Transport)
	if leaf == nil || !ok || transport.TLSClientConfig == nil || time.Now().Before(leaf.NotAfter) {
		return
	}
	pinned := x509.NewCertPool()
	pinned.AddCert(leaf)
	transport.TLSClientConfig.RootCAs = pinned
	transport.TLSClientConfig.Time = func() time.Time { return leaf.NotBefore }
	transport.TLSClientConfig.VerifyConnection = func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 || !bytes.Equal(cs.PeerCertificates[0].Raw, leaf.Raw) {
			return errOtherCertificate
		}
		return nil
	}
}

// caPath is the --ca a new login takes: the file the login was made with, where it names one.
func caPath(file string) string {
	if file == "" {
		return "<path>"
	}
	return file
}

// versionHeader carries the interface's version, which it tells only a request whose session or
// token it took.
const versionHeader = "X-Kubehenge-Version"

// errLoginEnded says the interface no longer takes the login's session.
var errLoginEnded = errors.New("the login has ended")

// tokenRefusedError says the interface refused the API token. It is an errLoginEnded to the callers
// that carry on with a newer login.
type tokenRefusedError struct{ url string }

func (e tokenRefusedError) Error() string {
	return "the API token was refused: make a new one and run kubehenge login " + e.url + " --token-file again"
}

func (tokenRefusedError) Is(target error) bool { return target == errLoginEnded }

// open sends a request and returns the answer, its body unread, once it says the request went
// through. The caller closes the body. A command still running when kubehenge login replaces its
// login is told that the login has ended, and carries on with the one on file.
func (c *interfaceClient) open(ctx context.Context, method, path string, body any) (*http.Response, error) {
	res, err := c.send(ctx, method, path, body)
	if errors.Is(err, errLoginEnded) && c.adoptLoginOnFile(ctx) {
		return c.send(ctx, method, path, body)
	}
	return res, err
}

// adoptLoginOnFile takes over the login on file where that is another one for the same interface,
// and tells whether it did. A login for another interface is not taken: the command would go on
// there. The interface stays trusted as the command found it.
func (c *interfaceClient) adoptLoginOnFile(ctx context.Context) bool {
	fresh, err := readLogin(ctx)
	if err != nil || fresh.URL != c.login.URL || fresh.Value == c.login.Value && fresh.Token == c.login.Token {
		return false
	}
	c.login = fresh
	return true
}

// formBody is a request body that is already encoded, as an upload of files is, in place of the
// JSON a body is otherwise sent as.
type formBody struct {
	contentType string
	data        []byte
}

func (c *interfaceClient) send(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var payload io.Reader = http.NoBody
	contentType := ""
	switch b := body.(type) {
	case nil:
	case formBody:
		payload, contentType = bytes.NewReader(b.data), b.contentType
	default:
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encoding the request: %w", err)
		}
		payload, contentType = bytes.NewReader(raw), "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(c.login.URL, "/")+path, payload)
	if err != nil {
		return nil, fmt.Errorf("the interface's address: %w", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	setGeneration(ctx, req)
	// A password sign-in that says it is the CLI's lasts longer than a browser's and outlives a
	// restart of the interface.
	req.Header.Set(clientHeader, "cli")
	switch {
	case c.login.Token != "":
		req.Header.Set("Authorization", "PVEAPIToken="+c.login.Token)
	case c.login.Cookie != "":
		// A request cookie carries only a name and a value. Secure, HttpOnly and SameSite are
		// attributes of a Set-Cookie, which the server sets.
		req.AddCookie(&http.Cookie{Name: c.login.Cookie, Value: c.login.Value}) //nolint:gosec // a request cookie has no attributes
		req.Header.Set(csrfHeader, c.login.CSRF)
	}
	res, err := c.http.Do(req)
	if verr, refused := errors.AsType[*tls.CertificateVerificationError](err); refused || errors.Is(err, errOtherCertificate) {
		return nil, c.untrusted(err, verr)
	}
	if err != nil && strings.Contains(err.Error(), "server gave HTTP response to HTTPS client") {
		return nil, fmt.Errorf("reaching the interface: it serves plain http, not https. Run kubehenge login %s", strings.Replace(c.login.URL, "https://", "http://", 1))
	}
	if err != nil {
		return nil, unreached(method, err)
	}
	if res.StatusCode < http.StatusBadRequest {
		return res, nil
	}
	defer func() { _ = res.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(res.Body, maxInterfaceAnswer))
	if err != nil {
		return nil, fmt.Errorf("reading the interface's answer: %w", err)
	}
	// A 401 without the version refused the login itself. One with it refused something else, such
	// as nodes whose clocks disagree, and its reason says what. So does a sign-in step's refusal.
	signInStep := method != http.MethodDelete && strings.HasPrefix(path, "/api/session")
	if res.StatusCode == http.StatusUnauthorized && res.Header.Get(versionHeader) == "" && !signInStep {
		if c.login.Token != "" {
			return nil, tokenRefusedError{c.login.URL}
		}
		return nil, fmt.Errorf("%w: run kubehenge login %s again. Scripts should sign in with an API token, which lasts a year", errLoginEnded, c.login.URL)
	}
	return nil, refused(req, res, answer)
}

// refused is the error for an answer that refused the request. The interface's 412 for a change made
// against an older generation says to reload, which a command cannot.
func refused(req *http.Request, res *http.Response, answer []byte) error {
	if res.StatusCode == http.StatusPreconditionFailed && req.Header.Get(generationHeader) != "" {
		return errClusterChanged
	}
	refusal := refusalOf(res.Status, answer)
	if res.StatusCode == http.StatusNotFound {
		return &notFoundError{refusal}
	}
	return refusal
}

// refusalOf is the error an answer of status that refused the request carries.
func refusalOf(status string, answer []byte) error {
	var e struct {
		Error        string                  `json:"error"`
		Code         string                  `json:"code"`
		MissingRoots []appliance.MissingRoot `json:"missingRoots"`
	}
	if json.Unmarshal(answer, &e) != nil || e.Error == "" {
		return fmt.Errorf("the interface answered %s", status)
	}
	if len(e.MissingRoots) > 0 {
		return &missingRootsError{message: e.Error, roots: e.MissingRoots}
	}
	if e.Code == "earlierCluster" {
		return errors.New(e.Error + ". Confirm with --earlier")
	}
	return errors.New(e.Error)
}

// notFoundError is the interface's 404, which a wait reads as the thing followed being absent.
type notFoundError struct{ error }

func (e *notFoundError) Unwrap() error { return e.error }

// unreached is the error for a request that got no answer. A write that timed out may have been made
// all the same, which it says.
func unreached(method string, err error) error {
	if timeout, ok := errors.AsType[net.Error](err); ok && timeout.Timeout() && method != http.MethodGet {
		return errors.New("the interface did not answer in time. The request may still be running. Check before you run it again")
	}
	return fmt.Errorf("reaching the interface: %w", err)
}

// untrusted says how to reach an interface whose certificate the login does not trust. verr, when
// the handshake gives one, names the certificate presented.
func (c *interfaceClient) untrusted(err error, verr *tls.CertificateVerificationError) error {
	if c.signingIn {
		return fmt.Errorf("reaching the interface: %w: give --ca the CA of the interface's certificate", err)
	}
	if verr != nil && len(verr.UnverifiedCertificates) > 0 {
		return fmt.Errorf("reaching the interface: %w: it presents the certificate %s, which this login does not trust. Run kubehenge login %s --ca %s",
			err, appliance.Fingerprint(verr.UnverifiedCertificates[0]), c.login.URL, caPath(c.login.CAFile))
	}
	return fmt.Errorf("reaching the interface: %w: run kubehenge login %s --ca %s", err, c.login.URL, caPath(c.login.CAFile))
}

// call sends a request with body as JSON and returns the answer, decoded into out when given.
func (c *interfaceClient) call(ctx context.Context, method, path string, body, out any) ([]byte, error) {
	res, err := c.open(ctx, method, path, body)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxInterfaceAnswer+1))
	if err != nil {
		return nil, fmt.Errorf("reading the interface's answer: %w", err)
	}
	if len(raw) > maxInterfaceAnswer {
		return nil, errors.New("the interface's answer is over 64 MiB, the most a command reads")
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return nil, fmt.Errorf("the interface's answer: %w", err)
		}
	}
	return raw, nil
}

func newLoginCommand() *cobra.Command {
	var caFile, user, passwordFile, tokenFile, totp string
	cmd := &cobra.Command{
		Use:   "login URL",
		Short: "Sign in to Kubehenge's interface for the appliance and cluster commands",
		Long: `Sign in to Kubehenge's interface once. The appliance and cluster commands then use the login
until it ends or kubehenge logout removes it.

Give --user to sign in as a Proxmox VE user, with the password from --password-file or
KUBEHENGE_PASSWORD, else asked for without showing it, and --totp for an account with a second factor. That login lasts seven days
by default and ends sooner if Proxmox VE stops accepting the user. Scripts should sign in with an API
token instead, which lasts a year. On the appliance it survives
interface restarts and breaks of up to an hour and a half. A new login ends the one it replaces.

Give --token-file or set KUBEHENGE_PROXMOX_TOKEN to sign in with a Proxmox VE API token
(user@realm!name=secret) instead. That login lasts as long as the token.

The login is kept in kubehenge/login.json in your config folder (~/.config on Linux), readable by
you alone. It holds the session or the token. Set ` + loginFileEnv + ` to keep it elsewhere.`,
		Example: `  kubehenge login https://kubehenge.example.org --user root@pam --password-file ~/password
  kubehenge login https://kubehenge.example.org --token-file ~/token`,
		Args: argsSay(cobra.ExactArgs(1), "give the interface's address"),
		RunE: func(cmd *cobra.Command, args []string) error {
			l := &login{URL: interfaceURL(args[0])}
			// In the appliance the login trusts the certificate the interface serves, whichever it is.
			if caFile == "" {
				if installer := trustIn(cmd.Context()).InstallerCert; isFile(installer) {
					caFile = installer
				}
			}
			if caFile != "" {
				pem, err := os.ReadFile(caFile) //nolint:gosec // the file the user named
				if err != nil {
					return fmt.Errorf("--ca: %w", err)
				}
				if l.CAFile, err = filepath.Abs(caFile); err != nil {
					return fmt.Errorf("--ca: %w", err)
				}
				l.CA = string(pem)
			}
			if err := signInTo(cmd.Context(), l, user, passwordFile, tokenFile, totp); err != nil {
				return err
			}
			// One of two sessions is left without a file to use it, and would stay signed in for the
			// rest of its seven days: the one this login replaces or, when the new one cannot be
			// kept, the new one. An interface that is gone must not hold the command up for long.
			unused, _ := readLogin(cmd.Context())
			saveErr := l.Save(cmd.Context())
			if saveErr != nil {
				unused = l
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), replacedLoginTimeout)
			_ = endSession(ctx, unused)
			cancel()
			if saveErr != nil {
				return saveErr //nolint:wrapcheck // Save says what failed, as the command shows it
			}
			return say(cmd, "Signed in to "+l.URL+signedInAs(user, l.Token))
		},
	}
	f := cmd.Flags()
	f.StringVar(&caFile, "ca", "", "PEM file with the CA of the interface's certificate, trusted beside the system trust store. "+
		"In the appliance, the interface's own certificate is trusted without it")
	f.StringVar(&user, "user", "", "Proxmox VE user to sign in as, such as root@pam")
	f.StringVar(&passwordFile, "password-file", "", "file holding the user's password, else KUBEHENGE_PASSWORD holds it")
	f.StringVar(&tokenFile, "token-file", "", "file holding a Proxmox VE API token, else KUBEHENGE_PROXMOX_TOKEN holds it")
	f.StringVar(&totp, "totp", "", "a TOTP code, for an account with a second factor")
	return cmd
}

// signInTo fills in how l reaches the interface, by user and password or by token, and checks it.
func signInTo(ctx context.Context, l *login, user, passwordFile, tokenFile, totp string) error {
	// The address comes first: a wrong one makes every other complaint beside the point.
	if u, err := url.Parse(l.URL); err != nil || u.Hostname() == "" {
		return fmt.Errorf("%q is not an address: give the interface's, such as https://kubehenge.example.org", l.URL)
	}
	if user != "" && tokenFile != "" {
		return errors.New("give --user or --token-file, not both")
	}
	// A flag beats the environment, so --user signs in by password with the token variable set.
	if user == "" && tokenFile == "" && os.Getenv("KUBEHENGE_PROXMOX_TOKEN") == "" {
		return errors.New("give --user, or a token in --token-file or KUBEHENGE_PROXMOX_TOKEN")
	}
	c, err := newInterfaceClient(ctx, l)
	if err != nil {
		return err
	}
	c.signingIn = true
	c.pinExpired()
	if user == "" {
		if l.Token, err = secretFrom(tokenFile, "KUBEHENGE_PROXMOX_TOKEN"); err != nil {
			return err
		}
		_, err = c.call(ctx, http.MethodGet, "/api/session", nil, nil)
		return err
	}
	password, err := secretFrom(passwordFile, "KUBEHENGE_PASSWORD")
	if err != nil {
		return err
	}
	if password == "" && isTerminal(os.Stdin) {
		if password, err = askPassword(user); err != nil {
			return err
		}
	}
	if password == "" {
		return errors.New("no password: give --password-file or KUBEHENGE_PASSWORD")
	}
	pending, err := c.signInStep(ctx, "/api/session", map[string]string{"username": user, "password": password})
	if err != nil || pending == nil {
		return err
	}
	if !pending.TOTP {
		return fmt.Errorf("%s has no TOTP second factor, and the command line takes no other: give --token-file", user)
	}
	if totp == "" {
		return fmt.Errorf("%s has a second factor: give --totp", user)
	}
	_, err = c.signInStep(ctx, "/api/session/second-factor", map[string]string{"kind": "totp", "code": totp})
	return err
}

// secondFactor is what of the interface's second factors a command can answer.
type secondFactor struct {
	TOTP bool `json:"totp"`
}

// askPassword reads the user's password from the terminal without showing it.
func askPassword(user string) (string, error) {
	if _, err := fmt.Fprintf(os.Stderr, "Password for %s: ", user); err != nil {
		return "", fmt.Errorf("asking for the password: %w", err)
	}
	raw, err := term.ReadPassword(os.Stdin.Fd())
	_, _ = fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", fmt.Errorf("reading the password: %w", err)
	}
	return strings.TrimSpace(string(raw)), nil
}

// signInStep sends a sign-in step and keeps in the login the session its answer starts, and tells
// the second factor it waits for, if any. Each step ends the session it came with and starts
// another, so the last cookie the answer sets is the live one, as a browser would keep it.
func (c *interfaceClient) signInStep(ctx context.Context, path string, body map[string]string) (*secondFactor, error) {
	res, err := c.open(ctx, http.MethodPost, path, body)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	l := c.login
	var sess struct {
		CSRF         string        `json:"csrf"`
		SecondFactor *secondFactor `json:"secondFactor"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxInterfaceAnswer)).Decode(&sess); err != nil {
		return nil, fmt.Errorf("the interface's answer: %w", err)
	}
	for _, cookie := range res.Cookies() {
		l.Cookie, l.Value = cookie.Name, cookie.Value
	}
	l.CSRF = sess.CSRF
	if l.Value == "" {
		return nil, errors.New("the interface set no session")
	}
	return sess.SecondFactor, nil
}

// endSession ends the session l holds, if it is a login with one. It reaches the interface as login
// does, through the appliance's own certificate once that has expired. A session the interface has
// ended already is no failure. The request is sent as it is, since taking over the login on file
// would end that one.
func endSession(ctx context.Context, l *login) error {
	if l == nil || l.Cookie == "" {
		return nil
	}
	c, err := newInterfaceClient(ctx, l)
	if err != nil {
		return err
	}
	c.pinExpired()
	res, err := c.send(ctx, http.MethodDelete, "/api/session", nil)
	if errors.Is(err, errLoginEnded) {
		return nil
	}
	if err != nil {
		return err
	}
	_ = res.Body.Close()
	return nil
}

func newLogoutCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "End the login and forget it",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			l, _ := readLogin(cmd.Context())
			endErr := endSession(cmd.Context(), l)
			path, err := loginPath(cmd.Context())
			if err != nil {
				return err
			}
			switch err := os.Remove(path); {
			case errors.Is(err, fs.ErrNotExist):
				return say(cmd, "Not signed in")
			case err != nil:
				return fmt.Errorf("removing the login: %w", err)
			case endErr != nil:
				return fmt.Errorf("the login is forgotten, but its session at %s was not ended: %w", l.URL, endErr)
			}
			return say(cmd, "Signed out")
		},
	}
}
