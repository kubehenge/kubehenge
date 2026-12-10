package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func sendClosing(c *interfaceClient, method string) error {
	res, err := c.send(context.Background(), method, "/api/clusters", nil)
	if res != nil {
		_ = res.Body.Close()
	}
	return err
}

func TestATimedOutWriteSaysItMayStillBeRunning(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	c := &interfaceClient{login: &login{URL: srv.URL}, http: &http.Client{Timeout: 50 * time.Millisecond}}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		err := sendClosing(c, method)
		if err == nil || !strings.Contains(err.Error(), "may still be running") || strings.Contains(err.Error(), "Client.Timeout") {
			t.Errorf("%s: %v, want the request may still be running", method, err)
		}
	}
	if err := sendClosing(c, http.MethodGet); err == nil || !strings.HasPrefix(err.Error(), "reaching the interface") {
		t.Errorf("GET: %v, want the plain reading error", err)
	}
}
