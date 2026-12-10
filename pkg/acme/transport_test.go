package acme

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"
)

type markedTransport struct{}

func (markedTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, http.ErrNotSupported
}

func TestDirectoryIsReachedOverTheManagersTransport(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	m := New("")
	var gotCA string
	m.Transport = func(directoryCA string) http.RoundTripper {
		gotCA = directoryCA
		return markedTransport{}
	}
	hc, err := m.httpClient(&Setting{DirectoryCA: ca})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := hc.Transport.(markedTransport); !ok {
		t.Errorf("the directory is reached over %T, want the manager's transport", hc.Transport)
	}
	if gotCA != ca {
		t.Errorf("the transport was asked for CA %q, want the setting's own", gotCA)
	}
}
