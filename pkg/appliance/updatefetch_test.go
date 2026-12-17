package appliance

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

func closeBody(resp *http.Response) {
	if resp != nil {
		_ = resp.Body.Close()
	}
}

// An update download that a wrong Site CA or a proxy's refusal fails is not tried again.
func TestFetchNamesTheProxyAndCAWhereTryingAgainCannotHelp(t *testing.T) {
	t.Parallel()
	tlsServer := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(tlsServer.Close)
	for name, address := range map[string]string{"an unknown authority": tlsServer.URL} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			resp, err := fetch(context.Background(), &http.Client{}, address)
			closeBody(resp)
			if err == nil || !templates.Final(err) || !strings.HasSuffix(err.Error(), templates.EgressHint) {
				t.Fatalf("got %v, want a final error ending in %q", err, templates.EgressHint)
			}
		})
	}
	refusing := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	t.Cleanup(refusing.Close)
	resp, err := fetch(context.Background(), refusing.Client(), refusing.URL)
	closeBody(resp)
	if err == nil || !templates.Final(err) || !strings.HasSuffix(err.Error(), templates.EgressHint) {
		t.Fatalf("407: got %v, want a final error ending in %q", err, templates.EgressHint)
	}
}
