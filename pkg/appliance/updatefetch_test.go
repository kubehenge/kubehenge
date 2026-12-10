package appliance

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

// An update download that a wrong Site CA or a proxy's refusal fails is not tried again.
func TestFetchNamesTheProxyAndCAWhereTryingAgainCannotHelp(t *testing.T) {
	t.Parallel()
	tlsServer := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(tlsServer.Close)
	for name, address := range map[string]string{"an unknown authority": tlsServer.URL} {
		t.Run(name, func(t *testing.T) {
			_, err := fetch(context.Background(), &http.Client{}, address)
			if err == nil || !templates.Final(err) || !strings.HasSuffix(err.Error(), templates.EgressHint) {
				t.Fatalf("got %v, want a final error ending in %q", err, templates.EgressHint)
			}
		})
	}
	refusing := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	t.Cleanup(refusing.Close)
	_, err := fetch(context.Background(), refusing.Client(), refusing.URL)
	if err == nil || !templates.Final(err) || !strings.HasSuffix(err.Error(), templates.EgressHint) {
		t.Fatalf("407: got %v, want a final error ending in %q", err, templates.EgressHint)
	}
}
