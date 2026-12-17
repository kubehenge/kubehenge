package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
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
)

const (
	interfaceTimeout     = 2 * time.Minute
	replacedLoginTimeout = 10 * time.Second
	maxInterfaceAnswer   = maxExportFile
	loginFileEnv         = "KUBEHENGE_LOGIN_FILE"
	urlEnv               = "KUBEHENGE_URL"
	caEnv                = "KUBEHENGE_CA"
	tokenEnv             = "KUBEHENGE_PROXMOX_TOKEN" //nolint:gosec // the name of a variable, not a credential
	loginDirMode         = 0o700
	heldTries            = 100
	heldPause            = 10 * time.Millisecond
	csrfHeader           = "X-Kubehenge-Csrf"
	clientHeader         = "X-Kubehenge-Client"
	notLoggedIn          = "not signed in: run kubehenge login URL"
)

type login struct {
	URL    string `json:"url"`
	CA     string `json:"ca,omitempty"`
	CAFile string `json:"caFile,omitempty"`
	Token  string `json:"token,omitempty"`
	Cookie string `json:"cookie,omitempty"`
	Value  string `json:"value,omitempty"`
	CSRF   string `json:"csrf,omitempty"`
}

func signedInAs(user, token string) string {
	if user == "" {
		user, _, _ = strings.Cut(token, "=")
	}
	if user == "" {
		return ""
	}
	return " as " + user
}

type loginFileKey struct{}

func loginPath(ctx context.Context) (string, error) {
	if p, ok := ctx.Value(loginFileKey{}).(string); ok {
		return p, nil
	}
	if p := os.Getenv(loginFileEnv); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("finding the config folder: %w (set %s)", err, loginFileEnv)
	}
	return filepath.Join(dir, "kubehenge", "login.json"), nil
}

func readLogin(ctx context.Context) (*login, error) {
	path, err := loginPath(ctx)
	if err != nil {
		return nil, err
	}
	var raw []byte
	err = whileHeld(func() error {
		var readErr error
		if raw, readErr = os.ReadFile(path); readErr != nil { //nolint:gosec // the user's own login file
			return fmt.Errorf("reading the login: %w", readErr)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errNotLoggedIn
	}
	if err != nil {
		return nil, err
	}
	var l login
	if err := json.Unmarshal(raw, &l); err != nil || l.URL == "" {
		return nil, errors.New("the sign-in file is damaged: run kubehenge login URL again")
	}
	return &l, nil
}

func (l *login) save(ctx context.Context) error {
	path, err := loginPath(ctx)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), loginDirMode); err != nil {
		return fmt.Errorf("keeping the login: %w", err)
	}
	raw, err := json.Marshal(l)
	if err != nil {
		return fmt.Errorf("keeping the login: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".login-*.json")
	if err != nil {
		return fmt.Errorf("keeping the login: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(raw)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = whileHeld(func() error { return os.Rename(tmp.Name(), path) })
	}
	if err != nil {
		return fmt.Errorf("keeping the login: %w", err)
	}
	return nil
}

func whileHeld(do func() error) error {
	err := do()
	for try := 0; err != nil && !errors.Is(err, fs.ErrNotExist) && try < heldTries; try++ {
		time.Sleep(heldPause)
		err = do()
	}
	return err
}

type interfaceClient struct {
	login     *login
	http      *http.Client
	signingIn bool
}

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
	if installer := trustIn(ctx).installerCert; caFile == "" && isFile(installer) {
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

type interfaceTrust struct {
	systemRoots               func() (*x509.CertPool, error)
	installerCert, storedCert string
}

type trustKey struct{}

func trustIn(ctx context.Context) interfaceTrust {
	if t, ok := ctx.Value(trustKey{}).(interfaceTrust); ok {
		return t
	}
	return interfaceTrust{systemRoots: x509.SystemCertPool, installerCert: appliance.InstallerCertificatePath, storedCert: appliance.InterfaceCertificatePath}
}

func (t interfaceTrust) caOf(file string) (string, error) {
	if file != t.installerCert {
		raw, err := os.ReadFile(file) //nolint:gosec // the file the login was made with
		if err != nil {
			return "", fmt.Errorf("reading the login's CA: %w", err)
		}
		return string(raw), nil
	}
	leaf, _, err := appliance.ServedCertificate(t.installerCert, t.storedCert, time.Now())
	if err != nil {
		return "", err //nolint:wrapcheck // the error names the file
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Raw})), nil
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func newInterfaceClient(ctx context.Context, l *login) (*interfaceClient, error) {
	defaults, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("http.DefaultTransport has been replaced by one that cannot be cloned")
	}
	transport := defaults.Clone()
	trust := trustIn(ctx)
	if l.CAFile != "" {
		if ca, err := trust.caOf(l.CAFile); err == nil {
			l.CA = ca
		}
	}
	roots, _ := trust.systemRoots()
	if l.CA != "" {
		if roots == nil {
			roots = x509.NewCertPool()
		}
		if !roots.AppendCertsFromPEM([]byte(l.CA)) {
			name := l.CAFile
			if name == "" {
				name = "the login's CA"
			}
			return nil, fmt.Errorf("%s holds no PEM certificate", name)
		}
	}
	transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12, ServerName: servedName(l.CA)}
	return &interfaceClient{login: l, http: &http.Client{Transport: transport, Timeout: interfaceTimeout}}, nil
}

func servedName(pemData string) string {
	cert := firstCertificate(pemData)
	if cert == nil {
		return ""
	}
	if len(cert.DNSNames) > 0 {
		return cert.DNSNames[0]
	}
	if len(cert.IPAddresses) > 0 {
		return cert.IPAddresses[0].String()
	}
	return ""
}

func firstCertificate(pemData string) *x509.Certificate {
	block, _ := pem.Decode([]byte(pemData))
	if block == nil {
		return nil
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil
	}
	return cert
}

func openAppliance(ctx context.Context) (*interfaceClient, error) {
	c, err := openInterface(ctx)
	if err != nil {
		return nil, err
	}
	c.pinExpired()
	return c, nil
}

var errOtherCertificate = errors.New("the interface serves a certificate other than the login's expired one")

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

func caPath(file string) string {
	if file == "" {
		return "<path>"
	}
	return file
}

const versionHeader = "X-Kubehenge-Version"

var errLoginEnded = errors.New("the login has ended")

type tokenRefusedError struct{ url string }

func (e tokenRefusedError) Error() string {
	return "the API token was refused: make a new one and run kubehenge login " + e.url + " --token-file again"
}

func (tokenRefusedError) Is(target error) bool { return target == errLoginEnded }

func (c *interfaceClient) open(ctx context.Context, method, path string, body any) (*http.Response, error) {
	res, err := c.send(ctx, method, path, body)
	if errors.Is(err, errLoginEnded) && c.adoptLoginOnFile(ctx) {
		return c.send(ctx, method, path, body)
	}
	return res, err
}

func (c *interfaceClient) adoptLoginOnFile(ctx context.Context) bool {
	fresh, err := readLogin(ctx)
	if err != nil || fresh.URL != c.login.URL || fresh.Value == c.login.Value && fresh.Token == c.login.Token {
		return false
	}
	c.login = fresh
	return true
}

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
	req.Header.Set(clientHeader, "cli")
	switch {
	case c.login.Token != "":
		req.Header.Set("Authorization", "PVEAPIToken="+c.login.Token)
	case c.login.Cookie != "":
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
	signInStep := method != http.MethodDelete && strings.HasPrefix(path, "/api/session")
	if res.StatusCode == http.StatusUnauthorized && res.Header.Get(versionHeader) == "" && !signInStep {
		if c.login.Token != "" {
			return nil, tokenRefusedError{c.login.URL}
		}
		return nil, fmt.Errorf("%w: run kubehenge login %s again. Scripts should sign in with an API token, which lasts a year", errLoginEnded, c.login.URL)
	}
	return nil, refused(req, res, answer)
}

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

func refusalOf(status string, answer []byte) error {
	var e struct {
		Error        string                  `json:"error"`
		MissingRoots []appliance.MissingRoot `json:"missingRoots"`
	}
	if json.Unmarshal(answer, &e) != nil || e.Error == "" {
		return fmt.Errorf("the interface answered %s", status)
	}
	if len(e.MissingRoots) > 0 {
		return &missingRootsError{message: e.Error, roots: e.MissingRoots}
	}
	return errors.New(e.Error)
}

type notFoundError struct{ error }

func (e *notFoundError) Unwrap() error { return e.error }

func unreached(method string, err error) error {
	if timeout, ok := errors.AsType[net.Error](err); ok && timeout.Timeout() && method != http.MethodGet {
		return errors.New("the interface did not answer in time. The request may still be running. Check before you run it again")
	}
	return fmt.Errorf("reaching the interface: %w", err)
}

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
			if caFile == "" {
				if installer := trustIn(cmd.Context()).installerCert; isFile(installer) {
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
			unused, _ := readLogin(cmd.Context())
			saveErr := l.save(cmd.Context())
			if saveErr != nil {
				unused = l
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), replacedLoginTimeout)
			_ = endSession(ctx, unused)
			cancel()
			if saveErr != nil {
				return saveErr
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

func interfaceURL(typed string) string {
	typed = strings.TrimSuffix(typed, "/")
	if !strings.Contains(typed, "://") {
		return "https://" + typed
	}
	return typed
}

func signInTo(ctx context.Context, l *login, user, passwordFile, tokenFile, totp string) error {
	if u, err := url.Parse(l.URL); err != nil || u.Hostname() == "" {
		return fmt.Errorf("%q is not an address: give the interface's, such as https://kubehenge.example.org", l.URL)
	}
	if user != "" && tokenFile != "" {
		return errors.New("give --user or --token-file, not both")
	}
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
	if err != nil || !pending {
		return err
	}
	if totp == "" {
		return fmt.Errorf("%s has a second factor: give --totp", user)
	}
	_, err = c.signInStep(ctx, "/api/session/second-factor", map[string]string{"kind": "totp", "code": totp})
	return err
}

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

func (c *interfaceClient) signInStep(ctx context.Context, path string, body map[string]string) (bool, error) {
	res, err := c.open(ctx, http.MethodPost, path, body)
	if err != nil {
		return false, err
	}
	defer func() { _ = res.Body.Close() }()
	l := c.login
	var sess struct {
		CSRF         string `json:"csrf"`
		SecondFactor any    `json:"secondFactor"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxInterfaceAnswer)).Decode(&sess); err != nil {
		return false, fmt.Errorf("the interface's answer: %w", err)
	}
	for _, cookie := range res.Cookies() {
		l.Cookie, l.Value = cookie.Name, cookie.Value
	}
	l.CSRF = sess.CSRF
	if l.Value == "" {
		return false, errors.New("the interface set no session")
	}
	return sess.SecondFactor != nil, nil
}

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
