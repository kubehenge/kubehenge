package mcpbridge

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/ui"
)

// consenting signs in to the interface in place of a person in a browser, allows the assistant of
// link and follows the way back to the bridge.
func consenting(certFile, link string) error {
	raw, err := os.ReadFile(filepath.Clean(certFile))
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(raw)
	jar, err := cookiejar.New(nil)
	if err != nil {
		return err
	}
	client := &http.Client{
		Jar: jar, Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	u, err := url.Parse(link)
	if err != nil {
		return err
	}
	csrf := ""
	do := func(method, address, body string, into any) (string, error) {
		req, reqErr := http.NewRequestWithContext(context.Background(), method, address, strings.NewReader(body))
		if reqErr != nil {
			return "", reqErr
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Kubehenge-Csrf", csrf)
		res, doErr := client.Do(req)
		if doErr != nil {
			return "", doErr
		}
		defer func() { _ = res.Body.Close() }()
		answer, readErr := io.ReadAll(res.Body)
		if readErr != nil {
			return "", readErr
		}
		if res.StatusCode >= http.StatusBadRequest {
			return "", fmt.Errorf("%s %s: %d %s", method, address, res.StatusCode, answer)
		}
		var decodeErr error
		if into != nil {
			decodeErr = json.Unmarshal(answer, into)
		}
		return res.Header.Get("Location"), decodeErr
	}
	base := u.Scheme + "://" + u.Host
	var session struct {
		CSRF string `json:"csrf"`
	}
	if _, err = do(http.MethodPost, base+"/api/session", `{"username":"admin@pve","password":"demo"}`, &session); err != nil {
		return err
	}
	csrf = session.CSRF
	to, err := do(http.MethodGet, link, "", nil)
	if err != nil {
		return err
	}
	asked, err := url.Parse(to)
	if err != nil {
		return err
	}
	var allowed struct {
		Location string `json:"location"`
	}
	consent := `{"allow":true,"switches":{},"ends":"` + time.Now().Add(time.Hour).Format(time.RFC3339) + `"}`
	if _, err = do(http.MethodPost, base+"/api/assistants/consent/"+asked.Query().Get("request"), consent, &allowed); err != nil {
		return err
	}
	go func() {
		_, _ = do(http.MethodGet, allowed.Location, "", nil)
	}()
	return nil
}

func TestMCPConnectsToTheInterfaceAndSurvivesARenewedCertificate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	certFile, keyFile := writeCertificate(t, dir)
	cert := ui.NewInterfaceCertificate("", certFile, keyFile)
	if err := cert.Load(time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	served := func() string {
		c, err := cert.GetCertificate(&tls.ClientHelloInfo{})
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := x509.ParseCertificate(c.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		return appliance.Fingerprint(parsed)
	}

	srv := httptest.NewUnstartedServer(nil)
	s := &ui.Server{Certificate: cert, PublicURL: "https://" + srv.Listener.Addr().String()}
	cleanup, err := ui.SetUpDemo(t.Context(), s, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	srv.Config.Handler = s.Handler()
	srv.Config.SetKeepAlivesEnabled(false)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12, GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		c, helloErr := cert.GetCertificate(hello)
		if helloErr != nil {
			return nil, helloErr
		}
		return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{*c}}, nil
	}}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	loginFile := filepath.Join(t.TempDir(), "login.json")
	ctx := connectContext(t, loginFile, func(link string) error { return consenting(certFile, link) })
	out, err := runConnect(ctx, t, srv.URL, "--client", "Test", "--fingerprint", served())
	if err != nil || !strings.Contains(out, "Connected.") {
		t.Fatalf("connect: %v\n%s", err, out)
	}

	run := startMCP(t, loginFile, srv.URL, "--client", "Test")
	run.answerTo(`{"jsonrpc":"2.0","id":10,"method":"`+mcpInitialize+`","params":{"protocolVersion":"2025-11-25"}}`, `"id":10`)
	call := func(replaced bool) {
		t.Helper()
		got := run.answerTo(toolCall, `"id":1`)
		if !strings.Contains(got, "clusters") || strings.Contains(got, `"isError":true`) || strings.Contains(got, replacedNotice) != replaced {
			t.Fatalf("tool call: %s", got)
		}
	}
	call(false)

	first := served()
	writeCertificate(t, dir)
	if err = cert.Load(time.Now(), nil); err != nil || served() == first {
		t.Fatalf("the certificate was not renewed: %v", err)
	}
	call(true)
	call(false)
	if err = run.end(); err != nil {
		t.Fatal(err)
	}
}
