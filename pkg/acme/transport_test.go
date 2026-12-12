package acme

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
)

// tunnelProxy is a proxy that tunnels CONNECT requests and counts them.
func tunnelProxy(t *testing.T, connects *atomic.Int32) *url.URL {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "not a tunnel", http.StatusBadRequest)
			return
		}
		connects.Add(1)
		upstream, err := (&net.Dialer{}).DialContext(r.Context(), "tcp", r.URL.Host)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			_ = upstream.Close()
			return
		}
		conn, _, err := hijacker.Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		if _, err = conn.Write([]byte("HTTP/1.1 200 OK\r\n\r\n")); err != nil {
			_ = upstream.Close()
			return
		}
		go func() { _, _ = io.Copy(upstream, conn); _ = upstream.Close() }()
		go func() { _, _ = io.Copy(conn, upstream); _ = conn.Close() }()
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestDirectoryRequestsGoThroughTheBaseTransportAndTrustTheDirectoryCA(t *testing.T) {
	t.Parallel()
	directory := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	t.Cleanup(directory.Close)
	var connects atomic.Int32
	proxy := tunnelProxy(t, &connects)
	m := New("")
	m.Transport = func() (*http.Transport, error) {
		// The roots stand for the proxy's and the site's authorities, which SavedTransport trusts.
		return &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: &tls.Config{RootCAs: x509.NewCertPool(), MinVersion: tls.VersionTLS12}}, nil
	}
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: directory.Certificate().Raw}))
	client, err := m.httpClient(&Setting{DirectoryCA: ca})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Get(directory.URL) //nolint:noctx // a test server
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if connects.Load() != 1 {
		t.Errorf("the proxy tunnelled %d requests, want 1", connects.Load())
	}
	other, err := m.httpClient(&Setting{})
	if err != nil {
		t.Fatal(err)
	}
	if resp, err = other.Get(directory.URL); err == nil { //nolint:noctx // a test server
		_ = resp.Body.Close()
		t.Error("a directory no authority signs was reached without its CA")
	}
}
