package cli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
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
