package templates

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

// A failure that a wrong proxy or Site CA causes is the same on every try, so it is reported at once
// with where to look, where any other transport error is tried again.
func TestEgressFailuresAreFinalAndNameTheProxyAndCA(t *testing.T) {
	t.Parallel()
	var tlsHits, refusedHits, deadHits atomic.Int32
	tlsServer := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { tlsHits.Add(1) }))
	t.Cleanup(tlsServer.Close)
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		refusedHits.Add(1)
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	t.Cleanup(refusing.Close)
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL, err := url.Parse(dead.URL)
	if err != nil {
		t.Fatal(err)
	}
	dead.Close()
	for name, tc := range map[string]struct {
		client  *http.Client
		address string
		counter *atomic.Int32
		hits    int32
	}{
		"a certificate from an unknown authority": {&http.Client{}, tlsServer.URL, &tlsHits, 0},
		"a proxy that cannot be reached":          {&http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(deadURL)}}, "http://example.invalid/", &deadHits, 0},
		"a 407":                                   {&http.Client{}, refusing.URL, &refusedHits, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := &Sources{HTTP: tc.client}
			var clock pairClock
			clock.use(s)
			_, err := s.get(context.Background(), tc.address)
			if err == nil || !Final(err) || !strings.HasSuffix(err.Error(), EgressHint) {
				t.Fatalf("got %v, want a final error ending in %q", err, EgressHint)
			}
			if len(clock.waits) != 0 || tc.counter.Load() != tc.hits {
				t.Errorf("waited %v and sent %d requests, want no waits and %d", clock.waits, tc.counter.Load(), tc.hits)
			}
		})
	}
}

func TestCosignGetsTheSavedProxyAndCA(t *testing.T) {
	t.Parallel()
	s := &Sources{Outbound: func() ([]string, error) {
		return []string{"HTTPS_PROXY=http://proxy.example:3128", "SSL_CERT_FILE=/ca.pem"}, nil
	}}
	env, err := s.cosignEnv("HOME=/h")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"HTTPS_PROXY=http://proxy.example:3128", "SSL_CERT_FILE=/ca.pem", "HOME=/h"} {
		found := false
		for _, e := range env {
			found = found || e == want
		}
		if !found {
			t.Errorf("cosign's environment lacks %s", want)
		}
	}
}
