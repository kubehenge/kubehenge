package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// gitopsAPI answers the deploy key routes of cluster web. The forge takes the key from the second
// time the key is read, and a cluster named off has no deploy key.
type gitopsAPI struct {
	mu    sync.Mutex
	reads int
}

func (g *gitopsAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case r.URL.Path == "/api/clusters":
		_, _ = io.WriteString(w, `[{"namespace":"clusters","name":"web"},{"namespace":"clusters","name":"off"}]`)
	case strings.Contains(r.URL.Path, "/off/"):
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":"GitOps is off or does not read its repository with a deploy key"}`)
	case r.Method == http.MethodPost:
		_, _ = io.WriteString(w, `{"deployKey":"ssh-ed25519 AAAA kubehenge clusters/web","deployKeyFingerprint":"SHA256:abc","state":"waiting"}`)
	default:
		g.reads++
		state := "waiting"
		if g.reads > 1 {
			state = "accepted"
		}
		_, _ = io.WriteString(w, `{"deployKey":"ssh-ed25519 AAAA kubehenge clusters/web","deployKeyFingerprint":"SHA256:abc","state":"`+state+`"}`)
	}
}

// gitops trust-host-key shows the keys and takes only the fingerprints named. With none and no
// answer, nothing is taken.
func TestClusterGitOpsTrustHostKey(t *testing.T) {
	t.Parallel()
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/clusters":
			_, _ = io.WriteString(w, `[{"namespace":"clusters","name":"web"}]`)
		case r.Method == http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			sent = append(sent, string(body))
			if !strings.Contains(string(body), "SHA256:new") {
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `{"error":"the host's new key changed or is gone. Check it again"}`)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			_, _ = io.WriteString(w, `{"gitops":{"hostKeys":["ssh-ed25519 SHA256:old"],"newHostKeys":["ssh-ed25519 SHA256:new"]}}`)
		}
	}))
	t.Cleanup(srv.Close)
	const keys = "trusted: ssh-ed25519 SHA256:old\nnew: ssh-ed25519 SHA256:new\n"

	out, err := runCluster(t, srv.URL, parityToken, "gitops", "trust-host-key", "web")
	if err == nil || !strings.HasPrefix(out, keys) || len(sent) != 0 {
		t.Errorf("unanswered = %q, %v, sent %q", out, err, sent)
	}
	out, err = runCluster(t, srv.URL, parityToken, "gitops", "trust-host-key", "web", "--fingerprint", "SHA256:new")
	if err != nil || out != keys+"cluster web: new host keys trusted\n" || len(sent) != 1 || sent[0] != `{"fingerprints":["SHA256:new"]}` {
		t.Errorf("--fingerprint = %q, %v, sent %q", out, err, sent)
	}
	out, err = runCluster(t, srv.URL, parityToken, "gitops", "trust-host-key", "web", "--fingerprint", "SHA256:other")
	if err == nil || !strings.HasPrefix(out, keys+keys) {
		t.Errorf("a changed offer = %q, %v", out, err)
	}
}

// gitops rotate-key prints the new public key, then waits until the repository takes it. A cluster
// with no deploy key is refused, and --no-wait stops after the key.
func TestClusterGitOpsRotateKey(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(&gitopsAPI{})
	t.Cleanup(srv.Close)

	out, errOut, err := runClusterWaiting(t, newClusterCommand(), srv.URL, parityToken, "gitops", "rotate-key", "web")
	want := "cluster web: pending deploy key SHA256:abc, to add to the repository:\nssh-ed25519 AAAA kubehenge clusters/web\ncluster web: the repository takes the new deploy key, and the cluster switches to it\n"
	if err != nil || out != want || errOut != "deploy key: waiting for the forge\n" {
		t.Errorf("rotate-key = %q, %q, %v", out, errOut, err)
	}

	out, err = runCluster(t, srv.URL, parityToken, "gitops", "rotate-key", "web", "--no-wait")
	if err != nil || strings.Contains(out, "takes") {
		t.Errorf("--no-wait = %q, %v", out, err)
	}

	_, err = runCluster(t, srv.URL, parityToken, "gitops", "rotate-key", "off")
	if err == nil || err.Error() != "GitOps is off or does not read its repository with a deploy key" {
		t.Errorf("a cluster with no deploy key: %v", err)
	}
}
