package installer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A datacenter without an http_proxy line, or with the line commented out, leaves the downloads
// direct. It sets the proxy variables, so it does not run in parallel.
func TestDatacenterOptionsWithoutAProxyLeaveDownloadsDirect(t *testing.T) {
	t.Setenv("https_proxy", "")
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("http_proxy", "")
	for name, data := range map[string]string{
		"empty":        "",
		"other keys":   "keyboard: de\nlanguage: en\n",
		"commented":    "#http_proxy: http://proxy.example.org:3128\n",
		"not the key":  "console: html5\nx_http_proxy: http://proxy.example.org:3128\n",
		"empty value":  "http_proxy:\nkeyboard: de\n",
		"blank value":  "http_proxy:   \n",
		"own the line": "keyboard: de\nhttp_proxy: http://proxy.example.org:3128\nconsole: html5\n",
	} {
		want := ""
		if name == "own the line" {
			want = "http://proxy.example.org:3128"
		}
		if got := DatacenterProxy([]byte(data)); got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
}

// The fetcher of an installer on a datacenter with a proxy sends its requests to that proxy, and
// one on a datacenter without sends them straight to the host.
func TestFetcherFollowsTheDatacenterProxy(t *testing.T) {
	var via string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		via = r.URL.Host
		w.WriteHeader(http.StatusOK)
	}))
	defer proxy.Close()
	t.Setenv("http_proxy", "")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("https_proxy", "")
	t.Setenv("HTTPS_PROXY", "")

	f := NewFetcher(proxy.URL)
	resp, err := f.Client.Get("http://releases.example.invalid/kubehenge.tar.gz") //nolint:noctx // a test of the transport's route.
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if via != "releases.example.invalid" {
		t.Errorf("the proxy was asked for %q", via)
	}

	direct := NewFetcher("")
	if resp, err := direct.Client.Get("http://releases.example.invalid/kubehenge.tar.gz"); err == nil { //nolint:noctx // as above.
		_ = resp.Body.Close()
		t.Error("a fetcher without a proxy reached a host that does not exist")
	}
}

// The proxy of the datacenter's options reaches the appliance's apt, which reads it from a file of
// its own, with the credentials the datacenter holds.
func TestDatacenterProxyReachesTheAppliancesApt(t *testing.T) {
	t.Parallel()
	h := newHarness(t, opts{})
	r := h.runner(h.session(Config{CTID: "900"}), nil)
	r.Proxy = DatacenterProxy([]byte("keyboard: de\nhttp_proxy: http://proxy.example.org:3128\n"))
	h.exec.fail("pct exec 900 -- dpkg-query", 1)
	if err := r.stepUpdates(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(h.work, "apt-proxy.conf"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Acquire::http::Proxy \"http://proxy.example.org:3128\";", "Acquire::https::Proxy \"http://proxy.example.org:3128\";"} {
		if !strings.Contains(string(got), want) {
			t.Errorf("apt's proxy file lacks %q: %s", want, got)
		}
	}
	if !strings.Contains(h.exec.last("pct push 900 "+filepath.Join(h.work, "apt-proxy.conf")), "/etc/apt/apt.conf.d/80kubehenge-proxy") {
		t.Error("the file does not go where apt reads it")
	}
}

// A proxy only the installer's shell names is not seen from the container, so apt gets it too, and
// a failed install names it.
func TestEnvironmentProxyReachesTheAppliancesApt(t *testing.T) {
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("http_proxy", "")
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("https_proxy", "http://env-proxy.example.org:3128")
	if got := aptProxy(""); got != "http://env-proxy.example.org:3128" {
		t.Errorf("apt's proxy from the environment = %q", got)
	}
	if got := aptProxy("http://dc.example.org:3128"); got != "http://dc.example.org:3128" {
		t.Errorf("the datacenter's proxy is not kept first: %q", got)
	}
	h := newHarness(t, opts{})
	r := h.runner(h.session(Config{CTID: "900"}), nil)
	r.Proxy = aptProxy("")
	h.exec.fail("pct exec 900 -- dpkg-query", 1)
	h.exec.fail("pct exec 900 -- flock -w 900 /run/kubehenge-apt.lock sh -c apt-get", 100)
	if err := r.stepUpdates(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.warnings) != 1 || !strings.Contains(r.warnings[0], "through the proxy http://env-proxy.example.org:3128") {
		t.Errorf("the warning does not name the proxy: %q", r.warnings)
	}
}
