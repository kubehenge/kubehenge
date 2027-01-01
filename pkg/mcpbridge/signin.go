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
	Timeout      = 2 * time.Minute
	MaxAnswer    = 64 << 20
	LoginFileEnv = "KUBEHENGE_LOGIN_FILE"
	DirMode      = 0o700
	heldTries    = 100
	heldPause    = 10 * time.Millisecond
)

var ErrNotLoggedIn = errors.New("not signed in: run kubehenge login URL")

type Login struct {
	URL    string `json:"url"`
	CA     string `json:"ca,omitempty"`
	CAFile string `json:"caFile,omitempty"`
	Token  string `json:"token,omitempty"`
	Cookie string `json:"cookie,omitempty"`
	Value  string `json:"value,omitempty"`
	CSRF   string `json:"csrf,omitempty"`
}

type FileKey struct{}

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

func WhileHeld(do func() error) error {
	err := do()
	for try := 0; err != nil && !errors.Is(err, fs.ErrNotExist) && try < heldTries; try++ {
		time.Sleep(heldPause)
		err = do()
	}
	return err
}

type Trust struct {
	SystemRoots               func() (*x509.CertPool, error)
	InstallerCert, StoredCert string
}

type TrustKey struct{}

func TrustIn(ctx context.Context) Trust {
	if t, ok := ctx.Value(TrustKey{}).(Trust); ok {
		return t
	}
	return Trust{SystemRoots: x509.SystemCertPool, InstallerCert: certfiles.InstallerCertificatePath, StoredCert: certfiles.InterfaceCertificatePath}
}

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

func InterfaceURL(typed string) string {
	typed = strings.TrimSuffix(typed, "/")
	if !strings.Contains(typed, "://") {
		return "https://" + typed
	}
	return typed
}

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

func Say(cmd *cobra.Command, line string) error {
	if _, err := fmt.Fprintln(cmd.OutOrStdout(), line); err != nil {
		return fmt.Errorf("writing the answer: %w", err)
	}
	return nil
}

func UsageError(cmd *cobra.Command, message string) error {
	return fmt.Errorf("%s\nUsage: %s", message, cmd.UseLine())
}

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

func Quoted(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = strconv.Quote(a)
	}
	return strings.Join(q, " ")
}

func TrimNewline(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}
