package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"github.com/kubehenge/kubehenge/pkg/appliance"
)

// statusCommand shows the appliance as Administration does: its health, whether the management cluster is set up,
// the interface certificate's and the management credentials' expiry, and the Site CA: where it is in force, and the management node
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
					Credentials  time.Time             `json:"credentialsExpire"`
					SiteCAPlaces []appliance.SitePlace `json:"siteCAPlaces"`
					SiteFault    string                `json:"siteFault"`
				}
				raw, err := s.call(ctx, http.MethodGet, "/api/setup", nil, &v)
				if err != nil {
					return err
				}
				if o.output == "" {
					switch {
					case !v.Appliance:
						return errNoAppliance
					case !v.Allowed:
						return errSetupNotAllowed
					}
				}
				// "Ready" in the setup answer only says the cluster exists. Its health is the interface's verdict.
				management := "Not set up"
				if v.Ready {
					var h struct {
						Verdict string `json:"verdict"`
					}
					if _, err := s.call(ctx, http.MethodGet, "/api/setup/health", nil, &h); err != nil {
						return err
					}
					management = h.Verdict
				}
				if o.output != "" {
					return printWithHealth(cmd, raw, management, o.output)
				}
				return printStatus(cmd, management, v.Expires, v.Credentials, v.SiteCAPlaces, v.SiteFault)
			})
		},
	}
	o.outputFlag(cmd)
	return cmd
}

// printWithHealth prints the setup answer as it is, with the management cluster's verdict added.
func printWithHealth(cmd *cobra.Command, raw []byte, verdict, format string) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return fmt.Errorf("reading the answer: %w", err)
	}
	quoted, err := json.Marshal(verdict)
	if err != nil {
		return fmt.Errorf("encoding the verdict: %w", err)
	}
	fields["health"] = quoted
	out, err := json.Marshal(fields)
	if err != nil {
		return fmt.Errorf("encoding the answer: %w", err)
	}
	return printAnswer(cmd, out, format)
}

func printStatus(cmd *cobra.Command, management string, expires, credentials time.Time, places []appliance.SitePlace, fault string) error {
	t := table(cmd)
	row(t, "Management cluster", management)
	if !expires.IsZero() {
		row(t, "Interface certificate", "Expires "+expires.Local().Format("2 Jan 2006")) //nolint:gosmopolitan // a person reads the date in their own zone
	}
	if !credentials.IsZero() {
		row(t, "Management credentials", "Expires "+credentials.Local().Format("2 Jan 2006")) //nolint:gosmopolitan // a person reads the date in their own zone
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
