package ui

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// Cancelling needs the rights and the CSRF token that starting a run needs. It stops the run under
// way, which ends failed as cancelled, and says so when nothing runs.
func TestCancellingTheRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := withManagementCluster(t, h)
	b := h.browser()
	b.signIn("admin@pve")
	expect(t, b.do("POST", "/api/setup/cancel", ""), http.StatusConflict)

	ticket := &pve.Ticket{Username: "admin@pve", Ticket: "PVE:admin@pve:1", CSRF: "csrf", Issued: time.Now()}
	waiting := make(chan struct{})
	err := a.Apply(a.SavedSettings(), nil, statePassphrase, ticket, func(ctx context.Context, _ []byte) error {
		close(waiting)
		<-ctx.Done()
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	<-waiting
	d := h.browser()
	d.signIn("dev@pve")
	expect(t, d.do("POST", "/api/setup/cancel", ""), http.StatusForbidden)
	b.csrf = ""
	expect(t, b.do("POST", "/api/setup/cancel", ""), http.StatusForbidden)
	if j := a.Current(); j.State != "running" {
		t.Fatalf("a refused cancel stopped the run: %+v", j)
	}
	c := h.browser()
	c.signIn("admin@pve")
	expect(t, c.do("POST", "/api/setup/cancel", ""), http.StatusNoContent)
	j := jobEnded(t, a)
	if j.State != "failed" || !strings.Contains(j.Error, "cancelled") || !strings.Contains(strings.Join(j.Log, "\n"), "Cancelled by admin@pve") {
		t.Errorf("the cancelled run = %+v", j)
	}
	expect(t, c.do("POST", "/api/setup/cancel", ""), http.StatusConflict)
}
