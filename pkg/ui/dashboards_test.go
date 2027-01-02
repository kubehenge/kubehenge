package ui

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	kubefake "k8s.io/client-go/kubernetes/fake"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/plugin"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const dashboardPluginFile = `apiVersion: kubehenge.dev/v1beta1
kind: PluginFile
name: acme.web
version: 1.0.0
requires: ">=0.9.0"
title: Web
description: A web page about the cluster.
license: Apache-2.0
addon:
  slot: dashboard
  open: {service: web, port: 80}
  charts:
    - release: web
      namespace: web
      repository: oci://registry.example.com/charts
      chart: web
      version: 1.0.0@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
`

func dashboardObjects(t *testing.T, names ...string) []client.Object {
	t.Helper()
	public, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&provisioner.Plugin{
		Metadata: metav1.ObjectMeta{Name: "acme.web", Namespace: "kubehenge-system"},
		Spec:     provisioner.PluginSpec{PublicKey: base64.StdEncoding.EncodeToString(public)},
	})
	if err != nil {
		t.Fatal(err)
	}
	stored := &unstructured.Unstructured{Object: obj}
	stored.SetGroupVersionKind(provisioner.PluginGVK)
	objects := make([]client.Object, 0, 2+2*len(names))
	objects = append(objects, stored, &corev1.ConfigMap{
		Namespace: "kubehenge-system", Name: "file-web", Labels: map[string]string{"kubehenge.dev/plugin-file": "acme.web"},
		Data: map[string]string{"plugin.yaml": dashboardPluginFile, "plugin.yaml.sig": plugin.Sign([]byte(dashboardPluginFile), key)},
	})
	for _, name := range names {
		c := cluster("default", name)
		c.UID = types.UID("uid-" + name)
		c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, variableOf("plugins", `{"acme.web":{}}`))
		objects = append(objects, c, &corev1.Secret{
			Namespace: "default", Name: provisioner.IdentitySecretName(name, provisioner.IdentityDashboard),
			Annotations: map[string]string{
				provisioner.DashboardTargetAnnotation: "web/web", provisioner.IdentityExpiresAnnotation: "2030-01-01T00:00:00Z",
			},
			Data: map[string][]byte{
				provisioner.IdentityServerKey: []byte("https://10.0.0.20:6443"), provisioner.IdentityTokenKey: []byte("reach-web"),
			},
		})
	}
	return objects
}

type dashboardSeen struct {
	mu      sync.Mutex
	headers []http.Header
}

func (s *dashboardSeen) last() http.Header {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.headers[len(s.headers)-1]
}

// withDashboard points the dashboard ports at a fake pod that echoes WebSocket bytes.
func withDashboard(t *testing.T, h *harness, ports int) *dashboardSeen {
	t.Helper()
	seen := &dashboardSeen{}
	pod := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.mu.Lock()
		seen.headers = append(seen.headers, r.Header.Clone())
		seen.mu.Unlock()
		if r.Header.Get("Upgrade") != "" {
			echoSocket(w)
			return
		}
		w.Header().Add("Set-Cookie", sessionCookie+"=planted; Path=/; Secure")
		w.Header().Add("Set-Cookie", "own=1; Path=/; Domain=example")
		w.Header().Set("Clear-Site-Data", `"*"`)
		_, _ = io.WriteString(w, "from the dashboard")
	}))
	t.Cleanup(pod.Close)
	first := freePort(t)
	h.server.Dashboards = &Dashboards{
		First: first, Last: first + ports - 1, InterfacePort: 443, Host: "127.0.0.1",
		StateFile: filepath.Join(t.TempDir(), "ports.json"),
		Dial: func(ctx context.Context, _ *DashboardTarget) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", pod.Listener.Addr().String())
		},
	}
	t.Cleanup(h.server.Dashboards.Close)
	h.server.ConnectWorkload = func(string, []byte, string) (*Workload, error) {
		ready := true
		name, port := "http", int32(8080)
		return &Workload{Kube: kubefake.NewClientset(
			&corev1.Service{Namespace: "web", Name: "web", Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: "http", Port: 80}}}},
			&discoveryv1.EndpointSlice{
				Namespace: "web", Name: "web-1", Labels: map[string]string{discoveryv1.LabelServiceName: "web"},
				Ports: []discoveryv1.EndpointPort{{Name: &name, Port: &port}},
				Endpoints: []discoveryv1.Endpoint{{
					Addresses: []string{"10.244.0.5"}, Conditions: discoveryv1.EndpointConditions{Ready: &ready},
					TargetRef: &corev1.ObjectReference{Kind: "Pod", Name: "web-pod"},
				}},
			},
		)}, nil
	}
	return seen
}

func echoSocket(w http.ResponseWriter) {
	conn, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	_, _ = buffered.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	_ = buffered.Flush()
	_, _ = io.Copy(conn, buffered)
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatal("not a TCP address")
	}
	return addr.Port
}

func openDashboardOf(t *testing.T, b *browser, name string) dashboardOpened {
	t.Helper()
	rec := b.do(http.MethodPost, "/api/clusters/default/"+name+"/dashboard", "")
	expect(t, rec, http.StatusOK)
	var opened dashboardOpened
	if err := json.Unmarshal(rec.Body.Bytes(), &opened); err != nil {
		t.Fatal(err)
	}
	return opened
}

func portOf(t *testing.T, opened dashboardOpened) int {
	t.Helper()
	port, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(opened.URL, "https://kubehenge.example:"), "/"))
	if err != nil {
		t.Fatalf("opened %+v: %v", opened, err)
	}
	return port
}

type dashboardAnswer struct {
	status  int
	header  http.Header
	cookies []*http.Cookie
}

func dashboardGet(t *testing.T, port int, headers map[string]string) dashboardAnswer {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/", port), http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	visitor := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := visitor.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	return dashboardAnswer{status: resp.StatusCode, header: resp.Header, cookies: resp.Cookies()}
}

func signedInDashboard(t *testing.T, names ...string) (*harness, *browser, *dashboardSeen) {
	t.Helper()
	h := newHarness(t, dashboardObjects(t, names...)...)
	seen := withDashboard(t, h, len(names))
	b := h.browser()
	b.signIn("admin@pve")
	return h, b, seen
}

func TestADashboardKeepsTheInterfacesAndOtherClustersCookiesOut(t *testing.T) {
	t.Parallel()
	_, b, seen := signedInDashboard(t, "one", "two")
	port := portOf(t, openDashboardOf(t, b, "one"))
	resp := dashboardGet(t, port, map[string]string{
		"Cookie":           sessionCookie + "=" + b.cookie + "; kh-dash-uid-one.own=1; kh-dash-uid-two.own=2; other=3",
		"X-Forwarded-User": "root", "X-Auth-Request-Email": "root@example.com", "Impersonate-User": "root",
		"Authorization": "Bearer the-dashboards-own",
	})
	if resp.status != http.StatusOK {
		t.Fatalf("status %d", resp.status)
	}
	got := seen.last()
	if got.Get("Cookie") != "own=1" {
		t.Errorf("the dashboard saw the cookies %q", got.Get("Cookie"))
	}
	for _, name := range []string{"X-Forwarded-User", "X-Auth-Request-Email", "Impersonate-User"} {
		if got.Get(name) != "" {
			t.Errorf("the dashboard saw %s", name)
		}
	}
	if got.Get("Authorization") != "Bearer the-dashboards-own" {
		t.Error("the dashboard's own sign-in did not reach it")
	}
	set := make([]string, 0, len(resp.cookies))
	for _, c := range resp.cookies {
		set = append(set, c.Name)
		if !c.HttpOnly || !c.Secure || c.Domain != "" {
			t.Errorf("cookie %+v", c)
		}
	}
	if want := "kh-dash-uid-one." + sessionCookie + " kh-dash-uid-one.own"; strings.Join(set, " ") != want {
		t.Errorf("cookies set %v, want %s", set, want)
	}
	if resp.header.Get("Clear-Site-Data") != "" {
		t.Error("the dashboard could sign the browser out")
	}
}

func TestADashboardNeedsTheSignInAndTheCluster(t *testing.T) {
	t.Parallel()
	h, b, seen := signedInDashboard(t, "one", "two")
	viewer := h.browser()
	viewer.signIn("viewer@pve")
	expect(t, viewer.do(http.MethodPost, "/api/clusters/default/two/dashboard", ""), http.StatusNotFound)
	two := portOf(t, openDashboardOf(t, b, "two"))
	cookie := sessionCookie + "=" + viewer.cookie
	navigate := map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document", "Sec-Fetch-Site": "same-site"}
	for name, c := range map[string]struct {
		headers map[string]string
		status  int
		to      string
	}{
		"no right":             {map[string]string{"Cookie": cookie}, http.StatusNotFound, ""},
		"signed out":           {nil, http.StatusUnauthorized, ""},
		"signed out, visiting": {navigate, http.StatusSeeOther, "http://127.0.0.1:443/clusters/default/two/dashboard"},
		"another origin reads": {map[string]string{"Cookie": cookie, "Sec-Fetch-Site": "same-site"}, http.StatusForbidden, ""},
		"a service worker":     {map[string]string{"Service-Worker": "script"}, http.StatusForbidden, ""},
	} {
		resp := dashboardGet(t, two, c.headers)
		if resp.status != c.status || resp.header.Get("Location") != c.to {
			t.Errorf("%s: status %d to %q, want %d to %q", name, resp.status, resp.header.Get("Location"), c.status, c.to)
		}
	}
	if len(seen.headers) != 0 {
		t.Error("a refused request reached the dashboard")
	}
}

func TestTheInterfaceRefusesChangesFromAnotherPort(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for name, c := range map[string]struct {
		header, value string
		status        int
	}{
		"another port":        {"Origin", "https://kubehenge.example:8444", http.StatusForbidden},
		"same site":           {"Sec-Fetch-Site", "same-site", http.StatusForbidden},
		"its own page":        {"Sec-Fetch-Site", "same-origin", http.StatusOK},
		"its own origin":      {"Origin", "https://kubehenge.example", http.StatusOK},
		"a command, no pages": {"Accept", "*/*", http.StatusOK},
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "https://kubehenge.example/api/session", strings.NewReader(`{"username":"admin@pve","password":"secret"}`))
		req.RemoteAddr = "192.0.2.10:50000"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(c.header, c.value)
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		if rec.Code != c.status {
			t.Errorf("%s: status %d, want %d: %s", name, rec.Code, c.status, rec.Body)
		}
	}
}

func TestADashboardsWebSocketPassesUntilSignOut(t *testing.T) {
	t.Parallel()
	_, b, _ := signedInDashboard(t, "one")
	port := portOf(t, openDashboardOf(t, b, "one"))
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err = conn.SetDeadline(time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintf(conn, "GET /ws HTTP/1.1\r\nHost: kubehenge.example:%d\r\nOrigin: https://kubehenge.example:%d\r\n"+
		"Cookie: %s=%s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", port, port, sessionCookie, b.cookie)
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %+v", resp)
	}
	if _, err = io.WriteString(conn, "ping\n"); err != nil {
		t.Fatal(err)
	}
	if got, readErr := reader.ReadString('\n'); got != "ping\n" {
		t.Fatalf("echo %q: %v", got, readErr)
	}
	expect(t, b.do(http.MethodDelete, "/api/session", ""), http.StatusNoContent)
	if _, err = reader.ReadByte(); err == nil {
		t.Error("the WebSocket stays open after sign-out")
	}
}

func TestDashboardPortsAreKeptAndTheRangeRunsOut(t *testing.T) {
	t.Parallel()
	h := newHarness(t, dashboardObjects(t, "one", "two")...)
	withDashboard(t, h, 1)
	b := h.browser()
	b.signIn("admin@pve")
	port := portOf(t, openDashboardOf(t, b, "one"))
	if got := openDashboardOf(t, b, "two"); got.URL != "" || got.Command != "kubectl -n web port-forward svc/web 8080:80" {
		t.Errorf("with the range used up: %+v", got)
	}
	h.server.Dashboards.Close()
	again := &Dashboards{First: port, Last: port, InterfacePort: 443, Host: "127.0.0.1", StateFile: h.server.Dashboards.StateFile}
	t.Cleanup(again.Close)
	h.server.Dashboards = again
	if got := openDashboardOf(t, b, "two"); got.URL != "" {
		t.Errorf("another cluster took the kept port: %+v", got)
	}
	if got := portOf(t, openDashboardOf(t, b, "one")); got != port {
		t.Errorf("port %d after a restart, want %d", got, port)
	}
	gone := &clusterv1.Cluster{Namespace: "default", Name: "one"}
	if err := h.kube.Delete(t.Context(), gone); err != nil {
		t.Fatal(err)
	}
	if got := portOf(t, openDashboardOf(t, b, "two")); got != port {
		t.Errorf("port %d after its cluster went, want %d", got, port)
	}
}
