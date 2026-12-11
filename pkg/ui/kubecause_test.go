package ui

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestKubeCauseNamesTheKind(t *testing.T) {
	t.Parallel()
	gr := schema.GroupResource{Resource: "clusters"}
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"refused", fmt.Errorf("dial tcp 10.0.0.2:6443: %w", syscall.ECONNREFUSED), "refused the connection"},
		{"TLS", fmt.Errorf("Get: %w", x509.UnknownAuthorityError{}), "certificate is not trusted"},
		{"TLS text", errors.New("tls: failed to verify certificate: x509: certificate has expired"), "certificate is not trusted"},
		{"unauthorised", apierrors.NewUnauthorized("expired"), "refused the interface's credential"},
		{"forbidden", apierrors.NewForbidden(gr, "x", errors.New("no")), "denied the interface's account"},
		{"timeout", fmt.Errorf("list: %w", context.DeadlineExceeded), "timed out"},
		{"server timeout", apierrors.NewServerTimeout(gr, "list", 1), "timed out"},
		{"unknown", errors.New("boom"), "the management cluster did not answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := kubeCause(tc.err); !strings.Contains(got, tc.want) {
				t.Errorf("kubeCause = %q, want it to hold %q", got, tc.want)
			}
		})
	}
}

func TestKubeErrorAnswersWithTheCause(t *testing.T) {
	t.Parallel()
	s := &Server{Log: slog.New(slog.DiscardHandler)}
	w := httptest.NewRecorder()
	s.kubeError(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody), fmt.Errorf("dial: %w", syscall.ECONNREFUSED))
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "refused the connection") {
		t.Errorf("answered %d %q", w.Code, w.Body.String())
	}
}
