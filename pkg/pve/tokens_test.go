package pve

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestOwnTokens(t *testing.T) {
	t.Parallel()
	var calls []string
	mux := http.NewServeMux()
	mux.HandleFunc("/api2/json/access/users/web@pve/token", func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		// Proxmox VE writes privsep as 1 or 0.
		body := map[string]any{"data": []map[string]any{
			{"tokenid": "ci", "comment": "pipeline", "expire": 1800000000, "privsep": 1},
			{"tokenid": "all", "privsep": 0},
		}}
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Error(err)
		}
	})
	mux.HandleFunc("/api2/json/access/users/web@pve/token/ci", func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path+" "+r.FormValue("privsep")+" "+r.FormValue("expire")+" "+r.FormValue("comment"))
		if r.Header.Get("Cookie") != "PVEAuthCookie=PVE:web@pve:1" || r.Header.Get("Csrfpreventiontoken") != "csrf" {
			http.Error(w, "authentication failure", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodDelete {
			if err := json.NewEncoder(w).Encode(map[string]any{"data": nil}); err != nil {
				t.Error(err)
			}
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"full-tokenid": "web@pve!ci", "value": "5ec2e7"}}); err != nil {
			t.Error(err)
		}
	})
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := NewAccounts(Config{URL: srv.URL, CAFile: ca})
	if err != nil {
		t.Fatal(err)
	}
	ticket := &Ticket{Username: "web@pve", Ticket: "PVE:web@pve:1", CSRF: "csrf"}

	got, err := a.ListTokens(t.Context(), ticket, "web@pve")
	want := []APIToken{{Name: "ci", Comment: "pipeline", Expire: 1800000000, PrivSep: true}, {Name: "all"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ListTokens = %+v, %v", got, err)
	}
	id, secret, err := a.CreateToken(t.Context(), ticket, "web@pve", "ci", "pipeline", 1800000000, true)
	if err != nil || id != "web@pve!ci" || secret != "5ec2e7" {
		t.Fatalf("CreateToken = %q, %q, %v", id, secret, err)
	}
	if err := a.DeleteToken(t.Context(), ticket, "web@pve", "ci"); err != nil {
		t.Fatal(err)
	}
	wantCalls := []string{
		"GET /api2/json/access/users/web@pve/token",
		"POST /api2/json/access/users/web@pve/token/ci true 1800000000 pipeline",
		"DELETE /api2/json/access/users/web@pve/token/ci   ",
	}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("calls = %q", calls)
	}
}
