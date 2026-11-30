package cli

import (
	"context"
	"time"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

// statusCommand shows the appliance as Administration does: whether the management cluster is set up,
// the interface certificate's expiry, and the Site CA: where it is in force, and the management node
// that refused a host's certificate.
func (o *applianceOptions) statusCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show the management cluster, the interface's certificate and the site CA",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				var v struct {
					Appliance    bool                  `json:"appliance"`
					Ready        bool                  `json:"ready"`
					Allowed      bool                  `json:"allowed"`
					Expires      time.Time             `json:"certificateExpires"`
					SiteCAPlaces []appliance.SitePlace `json:"siteCAPlaces"`
					SiteFault    string                `json:"siteFault"`
				}
				if err := o.get(ctx, cmd, s, "/api/setup", &v); err != nil {
					return err
				}
				switch {
				case !v.Appliance:
					return errNoAppliance
				case !v.Allowed:
					return errSetupNotAllowed
				}
				return printStatus(cmd, v.Ready, v.Expires, v.SiteCAPlaces, v.SiteFault)
			})
		},
	}
	o.jsonFlag(cmd)
	return cmd
}

func printStatus(cmd *cobra.Command, ready bool, expires time.Time, places []appliance.SitePlace, fault string) error { //nolint:revive // flag-parameter: ready is the state printed, not a mode
	t := table(cmd)
	management := "Not set up"
	if ready {
		management = "Ready"
	}
	row(t, "Management cluster", management)
	if !expires.IsZero() {
		row(t, "Interface certificate", "Expires "+expires.Local().Format("2 Jan 2006")) //nolint:gosmopolitan // a person reads the date in their own zone
	}
	if len(places) == 0 {
		row(t, "Site CA", "None")
	}
	for _, p := range places {
		row(t, "Site CA, "+p.Place, p.State)
	}
	if fault != "" {
		row(t, "Certificate", fault)
	}
	return flush(t)
}
