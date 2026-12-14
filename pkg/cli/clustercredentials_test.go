package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// credentialAPI answers the credential routes of cluster web and records the changes.
type credentialAPI struct {
	mu   sync.Mutex
	sent []string
}

func (c *credentialAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	switch {
	case r.URL.Path == "/api/clusters":
		_, _ = io.WriteString(w, `[{"namespace":"clusters","name":"web"}]`)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/credentials/dns01"):
		_, _ = io.WriteString(w, `{"purpose":"dns01","set":true,"setBy":"admin@pve","setAt":"2027-03-01T12:00:00Z"}`)
	case r.Method == http.MethodGet:
		_, _ = io.WriteString(w, `{"set":false}`)
	case strings.HasSuffix(r.URL.Path, "/credentials/backup"):
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"error":"enter secretAccessKey"}`)
	default:
		c.mu.Lock()
		c.sent = append(c.sent, r.Method+" "+r.URL.Path+" "+string(body))
		c.mu.Unlock()
		_, _ = io.WriteString(w, `{}`)
	}
}

// credential set reads each value from a file or standard input, sends them to the route the
// interface has, and shows what the interface refuses.
func TestClusterCredentialSet(t *testing.T) {
	t.Parallel()
	api := &credentialAPI{}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)

	out, err := runCluster(t, srv.URL, parityToken, "credential", "set", "web", "dns01", "--from-file", writeTemp(t, "tok\n"))
	if err != nil || out != "dns01 credential of web is set\n" {
		t.Fatalf("set = %q, %v", out, err)
	}
	if want := `PUT /api/clusters/clusters/web/credentials/dns01 {"values":{"token":"tok"}}`; len(api.sent) != 1 || api.sent[0] != want {
		t.Errorf("sent %q, want %q", api.sent, want)
	}

	cmd := newClusterCommand()
	cmd.SetIn(strings.NewReader("secret\n"))
	_, _, err = runClusterWaiting(t, cmd, srv.URL, parityToken, "credential", "set", "web", "backup", "--from-file", "accessKeyID="+writeTemp(t, "id"), "--from-file", "secretAccessKey=-")
	if err == nil || err.Error() != "enter secretAccessKey" {
		t.Errorf("a refused credential: %v", err)
	}

	_, err = runCluster(t, srv.URL, parityToken, "credential", "set", "web", "backup", "--from-file", writeTemp(t, "x"))
	if err == nil || !strings.Contains(err.Error(), "give KEY=FILE") {
		t.Errorf("a bare file for two values: %v", err)
	}
	_, err = runCluster(t, srv.URL, parityToken, "credential", "set", "web", "dns01")
	if err == nil || !strings.Contains(err.Error(), "--from-file") {
		t.Errorf("no value: %v", err)
	}

	out, err = runCluster(t, srv.URL, parityToken, "credential", "list", "web")
	if err != nil || !strings.Contains(out, "set by admin@pve 2027-03-01T12:00:00Z") || !strings.Contains(out, "not set") {
		t.Errorf("list = %q, %v", out, err)
	}
	if out, err = runCluster(t, srv.URL, parityToken, "credential", "delete", "web", "dns01"); err != nil || out != "dns01 credential of web is deleted\n" {
		t.Errorf("delete = %q, %v", out, err)
	}
}
