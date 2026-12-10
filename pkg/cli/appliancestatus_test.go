package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

func TestPrintStatusShowsTheManagementClusterAndThePlaces(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		management string
		places     []appliance.SitePlace
		fault      string
		want       string
	}{
		"none":              {"Ready", nil, "", "Management cluster  Ready\nSite CA             None\n"},
		"a slow cluster":    {"Ready", []appliance.SitePlace{{Place: "Workload clusters", State: "Rolling out, slow: team-a/web"}}, "", "Management cluster          Ready\nSite CA, Workload clusters  Rolling out, slow: team-a/web\n"},
		"places and a node": {"Ready", []appliance.SitePlace{{Place: "Appliance", State: "In use"}, {Place: "Management nodes", State: "From the next apply"}}, "Node 10.0.0.11 refused tuf-repo-cdn.sigstore.dev's certificate. Check the Site CA.", "Management cluster         Ready\nSite CA, Appliance         In use\nSite CA, Management nodes  From the next apply\nCertificate                Node 10.0.0.11 refused tuf-repo-cdn.sigstore.dev's certificate. Check the Site CA.\n"},
		"degraded":          {"Degraded", nil, "", "Management cluster  Degraded\nSite CA             None\n"},
		"not set up":        {"Not set up", nil, "", "Management cluster  Not set up\nSite CA             None\n"},
	} {
		cmd := &cobra.Command{}
		var out testWriter
		cmd.SetOut(&out)
		if err := printStatus(cmd, tc.management, time.Time{}, time.Time{}, tc.places, tc.fault); err != nil {
			t.Fatal(err)
		}
		if string(out) != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", name, out, tc.want)
		}
	}
}

func TestPrintStatusShowsWhenTheCertificateExpires(t *testing.T) {
	t.Parallel()
	cmd := &cobra.Command{}
	var out testWriter
	cmd.SetOut(&out)
	if err := printStatus(cmd, "Ready", time.Date(2027, 10, 31, 12, 0, 0, 0, time.UTC), time.Date(2027, 11, 30, 12, 0, 0, 0, time.UTC), nil, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "Interface certificate   Expires ") || !strings.Contains(string(out), "Management credentials  Expires ") {
		t.Errorf("got %q", out)
	}
}

type testWriter []byte

func (w *testWriter) Write(p []byte) (int, error) { *w = append(*w, p...); return len(p), nil }
