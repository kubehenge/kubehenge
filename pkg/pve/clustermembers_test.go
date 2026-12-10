package pve

import (
	"errors"
	"net/http"
	"slices"
	"testing"
)

func TestClusterMembersAreTheCorosyncNodeList(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api2/json/cluster/config/nodes", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "PVEAuthCookie=PVE:alice@pve:1" {
			http.Error(w, "Permission check failed (/, Sys.Audit)", http.StatusForbidden)
			return
		}
		replyData(t, w, []map[string]any{{"node": "a", "nodeid": 1}, {"node": "c", "nodeid": 3}})
	})
	a := serveAPI(t, mux)
	got, err := a.ClusterMembers(t.Context(), alice)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "c"}; !slices.Equal(got, want) {
		t.Fatalf("members = %v, want %v", got, want)
	}
	if _, err = a.ClusterMembers(t.Context(), &Ticket{Username: "bob@pve", Ticket: "PVE:bob@pve:1"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("without Sys.Audit: %v, want ErrForbidden", err)
	}
}

func TestANodeOutsideAClusterHasNoMembers(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api2/json/cluster/config/nodes", func(w http.ResponseWriter, _ *http.Request) {
		replyData(t, w, []map[string]any{})
	})
	got, err := serveAPI(t, mux).ClusterMembers(t.Context(), alice)
	if err != nil || len(got) != 0 {
		t.Fatalf("members = %v, %v, want none", got, err)
	}
}
