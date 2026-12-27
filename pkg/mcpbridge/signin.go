package mcpbridge

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/certfiles"
)

const (
	// Timeout bounds each request to the interface.
	Timeout = 2 * time.Minute
	// MaxAnswer bounds what is read of one answer. An export the interface takes back is as large.
	MaxAnswer = 64 << 20
	// LoginFileEnv names the file the login is kept in, where the user's config folder is not the place.
	LoginFileEnv = "KUBEHENGE_LOGIN_FILE"
	// DirMode is the mode of the folder the sign-ins are kept in.
	DirMode   = 0o700
	heldTries = 100
	heldPause = 10 * time.Millisecond
)

// ErrNotLoggedIn says there is no login on file.
var ErrNotLoggedIn = errors.New("not signed in: run kubehenge login URL")

// Login is what `kubehenge login` keeps: where the interface is and how to reach it as one user. A
// password sign-in keeps the session it made, a token is kept as it is. CAFile, where CA was read
// from, is read again on every run, so that a certificate the appliance renews in place is
// trusted. CA stands in while the file is gone.
type Login struct {
	URL    string `json:"url"`
	CA     string `json:"ca,omitempty"`
	CAFile string `json:"caFile,omitempty"`
	Token  string `json:"token,omitempty"`
	Cookie string `json:"cookie,omitempty"`
	Value  string `json:"value,omitempty"`
	CSRF   string `json:"csrf,omitempty"`
}

// FileKey carries a login file's path in a context, for a caller that runs commands side by
// side and so cannot share the environment.
type FileKey struct{}

// Path is the file the login is kept in.
func Path(ctx context.Context) (string, error) {
	if p, ok := ctx.Value(FileKey{}).(string); ok {
		return p, nil
	}
	if p := os.Getenv(LoginFileEnv); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("finding the config folder: %w (set %s)", err, LoginFileEnv)
	}
	return filepath.Join(dir, "kubehenge", "login.json"), nil
}

// Read reads the login on file.
func Read(ctx context.Context) (*Login, error) {
	path, err := Path(ctx)
	if err != nil {
		return nil, err
	}
	var raw []byte
	err = WhileHeld(func() error {
		var readErr error
		if raw, readErr = os.ReadFile(path); readErr != nil { //nolint:gosec // the user's own login file
			return fmt.Errorf("reading the login: %w", readErr)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotLoggedIn
	}
	if err != nil {
		return nil, err
	}
	var l Login
	if err := json.Unmarshal(raw, &l); err != nil || l.URL == "" {
		return nil, errors.New("the sign-in file is damaged: run kubehenge login URL again")
	}
	return &l, nil
}

// Save keeps the login on file.
func (l *Login) Save(ctx context.Context) error {
	path, err := Path(ctx)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), DirMode); err != nil {
		return fmt.Errorf("keeping the login: %w", err)
	}
	raw, err := json.Marshal(l)
	if err != nil {
		return fmt.Errorf("keeping the login: %w", err)
	}
	// A command reading the login while another saves it sees the old file or the new one, never
	// half of one. CreateTemp makes the file readable by its owner alone.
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
		err = WhileHeld(func() error { return os.Rename(tmp.Name(), path) })
	}
	if err != nil {
		return fmt.Errorf("keeping the login: %w", err)
	}
	return nil
}

// WhileHeld runs do again while it fails other than for a missing file, for a second at most.
// Windows refuses to open or replace a file while another command replaces or reads it, and lets
// go of it a moment later. Elsewhere such a failure lasts.
func WhileHeld(do func() error) error {
	err := do()
	for try := 0; err != nil && !errors.Is(err, fs.ErrNotExist) && try < heldTries; try++ {
		time.Sleep(heldPause)
		err = do()
	}
	return err
}

// Trust is what the CLI trusts the interface's certificate by, beside a login's CA.
type Trust struct {
	// SystemRoots vouch for a certificate with or without the login's CA, so that a change to one
	// from a public or company CA needs no new login.
	SystemRoots func() (*x509.CertPool, error)
	// InstallerCert is the appliance's own certificate. A login made with it as its CA, as one in
	// the appliance is by default, trusts the certificate the interface serves instead: StoredCert
	// while that reads cleanly.
	InstallerCert, StoredCert string
}

// TrustKey carries a Trust in a context, for a test that cannot use the system's.
type TrustKey struct{}

// TrustIn is the Trust of ctx, else the system's and the appliance's.
func TrustIn(ctx context.Context) Trust {
	if t, ok := ctx.Value(TrustKey{}).(Trust); ok {
		return t
	}
	return Trust{SystemRoots: x509.SystemCertPool, InstallerCert: certfiles.InstallerCertificatePath, StoredCert: certfiles.InterfaceCertificatePath}
}

// CAOf reads a login's CA file again, so that a certificate renewed or changed in place is trusted.
func (t Trust) CAOf(file string) (string, error) {
	if file != t.InstallerCert {
		raw, err := os.ReadFile(file) //nolint:gosec // the file the login was made with
		if err != nil {
			return "", fmt.Errorf("reading the login's CA: %w", err)
		}
		return string(raw), nil
	}
	leaf, _, err := certfiles.ServedCertificate(t.InstallerCert, t.StoredCert, time.Now())
	if err != nil {
		return "", err //nolint:wrapcheck // the error names the file
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Raw})), nil
}

// HTTPClient reaches the interface of l, trusting what TrustIn and the CA of l vouch for.
func HTTPClient(ctx context.Context, l *Login) (*http.Client, error) {
	defaults, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("http.DefaultTransport has been replaced by one that cannot be cloned")
	}
	transport := defaults.Clone()
	trust := TrustIn(ctx)
	if l.CAFile != "" {
		if ca, err := trust.CAOf(l.CAFile); err == nil {
			l.CA = ca
		}
	}
	// A system whose roots do not read gives nil, which leaves Go to find them itself.
	roots, _ := trust.SystemRoots()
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
	return &http.Client{Transport: transport, Timeout: Timeout}, nil
}

// servedName is the name the first certificate of pemData is valid for, so that the interface's own
// certificate, given as the CA, is trusted by any address it is reached at. A CA names no host and
// gives "", then the address in the URL is checked.
func servedName(pemData string) string {
	cert := FirstCertificate(pemData)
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

// FirstCertificate is the first certificate of pemData, else nil.
func FirstCertificate(pemData string) *x509.Certificate {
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

// InterfaceURL is the address a user typed, as one with a scheme. An address without one is taken
// as https, which the interface serves, so that a bare host name works.
func InterfaceURL(typed string) string {
	typed = strings.TrimSuffix(typed, "/")
	if !strings.Contains(typed, "://") {
		return "https://" + typed
	}
	return typed
}

// SecretFrom reads a secret from file, when named, else from the environment variable env.
func SecretFrom(file, env string) (string, error) {
	if file == "" {
		return os.Getenv(env), nil
	}
	raw, err := ReadNamedFile(file)
	if err != nil {
		return "", err
	}
	return string(TrimNewline(raw)), nil
}

// ReadNamedFile reads a file the person running the command named. Its error names the file once,
// where the system's own names it twice.
func ReadNamedFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // the file the person running the command named
	var pathErr *fs.PathError
	switch {
	case err == nil:
		return raw, nil
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("%s does not exist. Give the path of an existing file", path)
	case errors.As(err, &pathErr):
		return nil, fmt.Errorf("reading %s: %w", path, pathErr.Err)
	}
	return nil, fmt.Errorf("reading %s: %w", path, err)
}

// Say writes one line of a command's answer.
func Say(cmd *cobra.Command, line string) error {
	if _, err := fmt.Fprintln(cmd.OutOrStdout(), line); err != nil {
		return fmt.Errorf("writing the answer: %w", err)
	}
	return nil
}

// UsageError is a refusal of the arguments, with the command's usage line under it.
func UsageError(cmd *cobra.Command, message string) error {
	return fmt.Errorf("%s\nUsage: %s", message, cmd.UseLine())
}

// ArgsSay runs check and, when it refuses the arguments, says what the command takes in place of
// cobra's count of them.
func ArgsSay(check cobra.PositionalArgs, want string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if check(cmd, args) == nil {
			return nil
		}
		if len(args) == 0 {
			return UsageError(cmd, want)
		}
		return UsageError(cmd, fmt.Sprintf("%s, not %s", want, Quoted(args)))
	}
}

// Quoted is args, each quoted.
func Quoted(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = strconv.Quote(a)
	}
	return strings.Join(q, " ")
}

// TrimNewline drops the line ends of a file's content.
func TrimNewline(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}
