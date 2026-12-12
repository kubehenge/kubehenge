package appliance

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// A backup target without a CA of its own is trusted through the saved Site CA, as AWS S3 behind an
// inspecting proxy needs.
func TestOpenTargetTrustsTheSavedSiteCA(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	t.Cleanup(server.Close)
	site := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))

	listError := func(siteCA string) string {
		a := &Appliance{Dir: t.TempDir()}
		if err := os.MkdirAll(a.workdir(), privateDir); err != nil {
			t.Fatal(err)
		}
		s := settings("pve1")
		s.SiteCA = siteCA
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(a.workdir(), "settings.json"), raw, privateFile); err != nil {
			t.Fatal(err)
		}
		store, err := a.OpenTarget(&provisioner.BackupTarget{Name: "s3", Endpoint: server.URL, Bucket: "bucket"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.List(context.Background(), "")
		if err == nil {
			t.Fatal("the server refuses every request, yet the listing worked")
		}
		return err.Error()
	}
	if got := listError(site); strings.Contains(got, "x509") {
		t.Errorf("with the Site CA saved: %s", got)
	}
	if got := listError(""); !strings.Contains(got, "x509") {
		t.Errorf("without a Site CA the server was trusted: %s", got)
	}
}
