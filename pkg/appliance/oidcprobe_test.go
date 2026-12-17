package appliance

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// otherCAServer serves TLS with a certificate no root of the test trusts.
func otherCAServer(t *testing.T) *httptest.Server {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "other"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func TestMarkPublicIssuers(t *testing.T) {
	t.Parallel()
	ok := func(http.ResponseWriter, *http.Request) {}
	public := httptest.NewTLSServer(http.HandlerFunc(ok))
	t.Cleanup(public.Close)
	private := otherCAServer(t)
	gone := httptest.NewTLSServer(http.HandlerFunc(ok))
	gone.Close()

	roots := x509.NewCertPool()
	roots.AddCert(public.Certificate())

	s := &Settings{SiteCA: "site", ClusterOIDC: []OIDCProvider{
		{IssuerURL: public.URL, ClientID: "a"},
		{IssuerURL: private.URL, ClientID: "b"},
		{IssuerURL: gone.URL, ClientID: "c"},
		{IssuerURL: public.URL + "/own", ClientID: "d", CertificateAuthority: "own"},
	}}
	given := s.ClusterOIDC
	unreachable := s.markPublicIssuers(context.Background(), roots, "", nil)
	if len(unreachable) != 1 || unreachable[0] != gone.URL {
		t.Errorf("unreachable = %v, want only %s", unreachable, gone.URL)
	}
	for i, want := range []bool{true, false, false, false} {
		if got := s.ClusterOIDC[i].PublicIssuer; got != want {
			t.Errorf("provider %d: PublicIssuer = %v, want %v", i, got, want)
		}
	}
	if given[0].PublicIssuer {
		t.Error("the caller's providers were changed")
	}

	none := &Settings{ClusterOIDC: []OIDCProvider{{IssuerURL: public.URL, ClientID: "a"}}}
	none.markPublicIssuers(context.Background(), roots, "", nil)
	if none.ClusterOIDC[0].PublicIssuer {
		t.Error("probed although no site CA is set")
	}
}

func TestMarkPublicIssuersKeepsSavedAnswerWhenUnreachable(t *testing.T) {
	t.Parallel()
	gone := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	gone.Close()
	private := otherCAServer(t)

	was := &Settings{ClusterOIDC: []OIDCProvider{
		{IssuerURL: gone.URL, ClientID: "a", PublicIssuer: true},
		{IssuerURL: private.URL, ClientID: "b", PublicIssuer: true},
	}}
	s := &Settings{SiteCA: "site", ClusterOIDC: []OIDCProvider{
		{IssuerURL: gone.URL, ClientID: "a"},
		{IssuerURL: private.URL, ClientID: "b"},
		{IssuerURL: gone.URL + "/new", ClientID: "c"},
	}}
	s.markPublicIssuers(context.Background(), x509.NewCertPool(), "", was)
	for i, want := range []bool{true, false, false} {
		if got := s.ClusterOIDC[i].PublicIssuer; got != want {
			t.Errorf("provider %d: PublicIssuer = %v, want %v", i, got, want)
		}
	}
}

// Each provider has its own time to answer, so that a few slow ones do not make the later ones read
// as unreachable.
func TestMarkPublicIssuersGivesEachProviderItsOwnTime(t *testing.T) {
	t.Parallel()
	slow := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { time.Sleep(3 * time.Second) }))
	t.Cleanup(slow.Close)
	roots := x509.NewCertPool()
	roots.AddCert(slow.Certificate())
	s := &Settings{SiteCA: "site", ClusterOIDC: []OIDCProvider{
		{IssuerURL: slow.URL + "/a", ClientID: "a"}, {IssuerURL: slow.URL + "/b", ClientID: "b"}, {IssuerURL: slow.URL + "/c", ClientID: "c"},
	}}
	if unreachable := s.markPublicIssuers(context.Background(), roots, "", nil); len(unreachable) != 0 {
		t.Errorf("unreachable = %v, want none", unreachable)
	}
	for i := range s.ClusterOIDC {
		if !s.ClusterOIDC[i].PublicIssuer {
			t.Errorf("provider %d: PublicIssuer = false, want true", i)
		}
	}
}
