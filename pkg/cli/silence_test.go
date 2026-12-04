package cli

import (
	"bytes"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func runTop(t *testing.T, cmd *cobra.Command, url string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(loggedIn(t, url, "dev@pve!ci=secret"))
	return out.String(), err
}

func TestSilenceAndUnsilenceCallTheInterface(t *testing.T) {
	t.Parallel()
	fake := &fakeClusterAPI{}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)

	if out, err := runTop(t, newSilenceCommand(), srv.URL, "web", "--until-change"); err != nil || out != "cluster web silenced\n" {
		t.Fatalf("%q, %v", out, err)
	}
	if out, err := runTop(t, newSilenceCommand(), srv.URL, "web", "--machine", "web-w-1", "--until", "2026-10-14T08:00:00+02:00"); err != nil || out != "machine web-w-1 silenced\n" {
		t.Fatalf("%q, %v", out, err)
	}
	if out, err := runTop(t, newSilenceCommand(), srv.URL, "web", "--for", "4h"); err != nil || out != "cluster web silenced\n" {
		t.Fatalf("%q, %v", out, err)
	}
	if out, err := runTop(t, newUnsilenceCommand(), srv.URL, "web", "--machine", "web-w-1"); err != nil || out != "machine web-w-1 no longer silenced\n" {
		t.Fatalf("%q, %v", out, err)
	}
	if out, err := runTop(t, newUnsilenceCommand(), srv.URL, "web"); err != nil || out != "cluster web no longer silenced\n" {
		t.Fatalf("%q, %v", out, err)
	}
	fake.mu.Lock()
	sent := strings.Join(fake.sent, "\n")
	fake.mu.Unlock()
	for _, want := range []string{
		`PUT /api/clusters/clusters/web/silence {"change":true}`,
		`PUT /api/clusters/clusters/web/machines/web-w-1/silence {"until":"2026-10-14T06:00:00Z"}`,
		"DELETE /api/clusters/clusters/web/machines/web-w-1/silence",
		"DELETE /api/clusters/clusters/web/silence",
	} {
		if !strings.Contains(sent, want) {
			t.Errorf("sent\n%s\nmissing %s", sent, want)
		}
	}
	if !strings.Contains(sent, "PUT /api/clusters/clusters/web/silence {\"until\":") {
		t.Errorf("--for sent no end time:\n%s", sent)
	}
}

func TestSilenceRefusesWhatTheServerWould(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(&fakeClusterAPI{})
	t.Cleanup(srv.Close)
	for _, args := range [][]string{
		{"web"},
		{"web", "--for", "1h", "--until-change"},
		{"web", "--for", "0s"},
		{"web", "--until", "tomorrow"},
	} {
		if _, err := runTop(t, newSilenceCommand(), srv.URL, args...); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}
