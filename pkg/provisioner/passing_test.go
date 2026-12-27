package provisioner

import (
	"context"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-logr/logr/funcr"
	"github.com/luthermonson/go-proxmox"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

func TestPassing(t *testing.T) {
	t.Parallel()
	status := func(s string) error { return &pve.APIError{Method: "GET", Path: "/nodes/pve2/network", Status: s} }
	clusters := schema.GroupResource{Resource: "clusters"}
	for _, err := range []error{
		status("595 Connection refused"), status("596 Connection timed out"), status("503 Service Unavailable"),
		context.DeadlineExceeded, apierrors.NewConflict(clusters, "a", errors.New("changed")),
		apierrors.NewTimeoutError("request did not complete within requested timeout", 1),
	} {
		if !Passing(err) {
			t.Errorf("%v is not passing", err)
		}
	}
	for _, err := range []error{
		nil, &pve.RefusedError{StatusCode: http.StatusUnauthorized}, &pve.RefusedError{StatusCode: http.StatusForbidden},
		x509.UnknownAuthorityError{},
		apierrors.NewForbidden(clusters, "a", errors.New("no")),
		errors.Join(status("595 Connection refused"), &pve.RefusedError{StatusCode: http.StatusForbidden}),
	} {
		if Passing(err) {
			t.Errorf("%v is passing", err)
		}
	}
}

func TestANodeThatDoesNotAnswerIsSaidOncePerOutage(t *testing.T) {
	t.Parallel()
	down := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/nodes"):
			_, _ = w.Write([]byte(`{"data":[{"node":"pve2","status":"online"}]}`))
		case strings.HasSuffix(r.URL.Path, "/nodes/pve2/network") && down:
			w.WriteHeader(595)
		default:
			_, _ = w.Write([]byte(`{"data":[]}`))
		}
	}))
	t.Cleanup(srv.Close)
	api := proxmox.NewClient(srv.URL+"/api2/json", proxmox.WithHTTPClient(&http.Client{Transport: pve.CheckStatus(http.DefaultTransport)}))
	var lines []string
	ctx := ctrl.LoggerInto(t.Context(), funcr.New(func(_, args string) { lines = append(lines, args) }, funcr.Options{}))
	p := &Proxmox{Client: api}
	look := func() { p.readNetworks(ctx, &Sites{}) }

	look()
	look()
	if len(lines) != 1 || !strings.Contains(lines[0], `"node"="pve2"`) || strings.Contains(lines[0], `"error"=`) {
		t.Fatalf("lines of one outage: %q", lines)
	}
	down = false
	look()
	down = true
	look()
	if len(lines) != 2 {
		t.Errorf("lines after a second outage: %q", lines)
	}
}
