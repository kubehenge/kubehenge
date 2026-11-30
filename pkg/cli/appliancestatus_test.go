package cli

import (
	"testing"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

func TestPrintSiteStatusShowsThePlacesAndTheNode(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		places []appliance.SitePlace
		fault  string
		want   string
	}{
		"none": {nil, "", "Site CA  None\n"},
		"a slow cluster": {
			[]appliance.SitePlace{{Place: "Workload clusters", State: "Rolling out, slow: team-a/web"}},
			"",
			"Site CA, Workload clusters  Rolling out, slow: team-a/web\n",
		},
		"places and a node": {
			[]appliance.SitePlace{{Place: "Appliance", State: "In use"}, {Place: "Management nodes", State: "From the next apply"}},
			"Node 10.0.0.11 refused tuf-repo-cdn.sigstore.dev's certificate. Check the Site CA.",
			"Site CA, Appliance         In use\nSite CA, Management nodes  From the next apply\nCertificate                Node 10.0.0.11 refused tuf-repo-cdn.sigstore.dev's certificate. Check the Site CA.\n",
		},
	} {
		cmd := &cobra.Command{}
		var out testWriter
		cmd.SetOut(&out)
		if err := printSiteStatus(cmd, tc.places, tc.fault); err != nil {
			t.Fatal(err)
		}
		if string(out) != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", name, out, tc.want)
		}
	}
}

type testWriter []byte

func (w *testWriter) Write(p []byte) (int, error) { *w = append(*w, p...); return len(p), nil }
