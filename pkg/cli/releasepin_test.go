package cli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// pinRun runs release pin against an interface that reads a release's digests and saves pins.
func pinRun(t *testing.T, args ...string) (string, bool, error) {
	t.Helper()
	var posted atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.URL.Path == "/api/release-pins" {
			posted.Store(true)
		}
		_, _ = io.WriteString(w, `{"file":"aaaa","script":"bbbb"}`)
	}))
	t.Cleanup(srv.Close)
	root := NewRoot()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(io.Discard)
	root.SetArgs(append([]string{"release", "pin", "v1.36.6+rke2r1"}, args...))
	err := Execute(loggedIn(t, srv.URL, "dev@pve!ci=secret"), root)
	return out.String(), posted.Load(), err
}

// A pin that was not saved is a failure, so a pipeline does not go green without it.
func TestReleasePinWithoutYesFailsAndSavesNothing(t *testing.T) {
	t.Parallel()
	out, saved, err := pinRun(t)
	if err == nil || !strings.Contains(err.Error(), "add --yes") || saved || !strings.Contains(out, "checksum file  aaaa") {
		t.Errorf("out %q, saved %v, err %v", out, saved, err)
	}
}

func TestReleasePinWithYesSaves(t *testing.T) {
	t.Parallel()
	out, saved, err := pinRun(t, "--yes")
	if err != nil || !saved || !strings.HasSuffix(out, "pinned v1.36.6+rke2r1\n") {
		t.Errorf("out %q, saved %v, err %v", out, saved, err)
	}
}
