package cli

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

// statusCommand shows what Setup's status shows about the Site CA: where it is in force, and the
// management node that refused a host's certificate.
func (o *applianceOptions) statusCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show where the site CA is in force and any node that refused a certificate (the clusters' health is in 'kubehenge cluster list')",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				var v struct {
					Appliance    bool                  `json:"appliance"`
					Allowed      bool                  `json:"allowed"`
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
				return printSiteStatus(cmd, v.SiteCAPlaces, v.SiteFault)
			})
		},
	}
	o.jsonFlag(cmd)
	return cmd
}

func printSiteStatus(cmd *cobra.Command, places []appliance.SitePlace, fault string) error {
	t := table(cmd)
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
