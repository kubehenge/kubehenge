package cli

import (
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/pflag"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

func parsedProxmoxFlags(t *testing.T, args ...string) (*pve.Config, func() error) {
	t.Helper()
	conn := &pve.Config{}
	f := pflag.NewFlagSet("test", pflag.ContinueOnError)
	use := proxmoxFlags(f, conn)
	if err := f.Parse(args); err != nil {
		t.Fatal(err)
	}
	return conn, use
}

func TestFallbackURLsMakeTheClientsFailOver(t *testing.T) {
	// The environment is read when the flags are made, so this test cannot run in parallel.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"version":"9.0"}}`))
	}))
	t.Cleanup(srv.Close)
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
	primary := "https://" + l.Addr().String()
	t.Setenv("KUBEHENGE_PROXMOX_FALLBACK_URLS", " , "+srv.URL+",")
	conn, use := parsedProxmoxFlags(t, "--proxmox-url", primary, "--proxmox-insecure")
	if err = use(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pve.SetFallbacks(primary, nil) })
	c, err := pve.Connect(pve.Config{URL: conn.URL, Token: "kubehenge@pve!controller=s3cret", Insecure: conn.Insecure}) //nolint:gosec // test data
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.Version(t.Context()); err != nil {
		t.Errorf("the call did not fail over: %v", err)
	}
}

func TestControllerEndpointCarriesTheFallbacks(t *testing.T) {
	// The environment is read when the flags are made, so this test cannot run in parallel.
	t.Setenv("KUBEHENGE_PROXMOX_FALLBACK_URLS", "https://pve2.example.test:8006, https://pve3.example.test:8006")
	conn := &pve.Config{}
	cmd := newControllerCommand(conn)
	if err := cmd.ParseFlags([]string{"--proxmox-url", "https://pve1.example.test:8006/"}); err != nil {
		t.Fatal(err)
	}
	got := controllerEndpoint(conn, "ca", fallbackURLs(cmd.Flags()))
	want := []string{"https://pve2.example.test:8006", "https://pve3.example.test:8006"}
	if got.URL != "https://pve1.example.test:8006" || !slices.Equal(got.Fallbacks, want) {
		t.Errorf("endpoint = %+v, want fallbacks %v", got, want)
	}
}

func TestFallbackURLsAreChecked(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"http://b:8006", "https://pve1.example.test:8006", "b:8006"} {
		_, use := parsedProxmoxFlags(t, "--proxmox-url", "https://pve1.example.test:8006", "--proxmox-fallback-urls", bad)
		if err := use(); err == nil || !strings.Contains(err.Error(), "https://host") && !strings.Contains(err.Error(), "primary") {
			t.Errorf("%s: got %v", bad, err)
		}
	}
	if _, use := parsedProxmoxFlags(t); use() != nil {
		t.Error("no fallbacks and no URL is no error")
	}
}
