package pve

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// newAccountsFor is Accounts for a fake Proxmox VE, which is made to refuse the booleans the real
// one refuses.
func newAccountsFor(t *testing.T, srv *httptest.Server) *Accounts {
	t.Helper()
	srv.Config.Handler = strictBooleans(srv.Config.Handler)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := NewAccounts(Config{URL: srv.URL, CAFile: ca})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func strictBooleans(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		names := []string{"privsep", "propagate", "enabled", "skipsmart", "include-partitions", "running"}
		// Elsewhere delete is a list of settings.
		if r.URL.Path == "/api2/json/access/acl" {
			names = append(names, "delete")
		}
		for name, values := range r.Form {
			if slices.Contains(names, name) && values[0] != "0" && values[0] != "1" {
				http.Error(w, "Parameter verification failed: "+name+" type check ('boolean') failed - got '"+values[0]+"'", http.StatusBadRequest)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
