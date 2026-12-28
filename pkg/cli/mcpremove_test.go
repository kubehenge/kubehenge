package cli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/mcpbridge"
)

func TestMCPRemoveEndsTheNamedAssistant(t *testing.T) {
	t.Parallel()
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			sent = append(sent, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = io.WriteString(w, `{"grants":[
			{"id":"g1","name":"laptop","person":"dev@pve","stopped":true,"switches":{"get_kubeconfig":"on"}},
			{"id":"g2","name":"twin","person":"dev@pve"},{"id":"g3","name":"twin","person":"ops@pve"}]}`)
	}))
	t.Cleanup(srv.Close)
	remove := func(name string) (string, error) {
		var out bytes.Buffer
		cmd := newMCPRemoveCommand()
		cmd.SetOut(&out)
		cmd.SetErr(io.Discard)
		cmd.SetArgs([]string{name})
		err := cmd.ExecuteContext(loggedIn(t, srv.URL, "dev@pve!ci=secret"))
		return out.String(), err
	}
	if _, err := remove("twin"); err == nil || !strings.Contains(err.Error(), "id g3") || len(sent) != 0 {
		t.Fatal(err, sent)
	}
	out, err := remove("laptop")
	if err != nil || !strings.Contains(out, "A kubeconfig it fetched keeps working.") {
		t.Fatal(err, out)
	}
	if !slices.Equal(sent, []string{"/api/assistants/g1"}) {
		t.Fatal(sent)
	}
}

func TestMCPRemoveSaysWhyNoAssistantIsListed(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"key":false,"why":"The grants cannot be read","grants":[]}`)
	}))
	t.Cleanup(srv.Close)
	cmd := newMCPRemoveCommand()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"laptop"})
	err := cmd.ExecuteContext(loggedIn(t, srv.URL, "dev@pve!ci=secret"))
	if err == nil || !strings.Contains(err.Error(), "The grants cannot be read") {
		t.Fatal(err)
	}
}

func TestMCPRemoveDeletesThisComputersSignIn(t *testing.T) {
	t.Parallel()
	var listed []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		listed = append(listed, r.URL.RawQuery)
		_, _ = io.WriteString(w, `{"grants":[{"id":"g1","name":"here","clientId":"khc_here"},
			{"id":"g2","name":"there","clientId":"khc_there"}]}`)
	}))
	t.Cleanup(srv.Close)
	ctx := loggedIn(t, srv.URL, "dev@pve!ci=secret")
	login, err := mcpbridge.Path(ctx)
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(filepath.Dir(login), "assistants.json")
	if err := os.WriteFile(store, []byte(`{"https://a x":{"clientId":"khc_here"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	remove := func(name string) string {
		var out bytes.Buffer
		cmd := newMCPRemoveCommand()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{name})
		if err := cmd.ExecuteContext(ctx); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	const deleted = "Its sign-in on this computer is deleted."
	if out := remove("there"); strings.Contains(out, deleted) {
		t.Fatal(out)
	}
	if _, err := os.Stat(store); err != nil {
		t.Fatal(err)
	}
	if out := remove("here"); !strings.Contains(out, deleted) {
		t.Fatal(out)
	}
	if _, err := os.Stat(store); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Mkdir(store, 0o700); err != nil {
		t.Fatal(err)
	}
	if out := remove("here"); !strings.Contains(out, "Warning: delete "+store) {
		t.Fatal(out)
	}
	if !slices.Equal(listed, []string{"keepNotice", "keepNotice", "keepNotice"}) {
		t.Fatal(listed)
	}
}
