package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const (
	locationsPath       = "/api/locations"
	locationRunTimeout  = 30 * time.Minute
	locationTokenEnv    = "KUBEHENGE_LOCATION_TOKEN"    //nolint:gosec // a variable's name
	locationPasswordEnv = "KUBEHENGE_LOCATION_PASSWORD" //nolint:gosec // a variable's name
)

type locationRequest struct {
	appliance.LocationRequest

	SignIn     appliance.LocationSignIn `json:"signIn"`
	Passphrase string                   `json:"passphrase,omitempty"`
	Templates  bool                     `json:"templates,omitempty"`
}

type locationRow struct {
	ID          string             `json:"id"`
	DisplayName string             `json:"displayName"`
	URL         string             `json:"url"`
	Unfinished  bool               `json:"unfinished"`
	NeedsSignIn bool               `json:"needsSignIn"`
	Conditions  []metav1.Condition `json:"conditions"`
	Clusters    []string           `json:"clusters"`
}

type locationsAnswer struct {
	Locations []locationRow      `json:"locations"`
	Job       *appliance.JobView `json:"job"`
}

func (l *locationRow) state() string {
	state := "Checking"
	if ready := meta.FindStatusCondition(l.Conditions, provisioner.LocationReady); ready != nil {
		state = "Not ready"
		if ready.Status == metav1.ConditionTrue {
			state = "Ready"
		}
	}
	switch {
	case l.Unfinished:
		return "Not finished"
	case l.NeedsSignIn:
		return state + ", needs sign-in"
	}
	return state
}

func (l *locationRow) ready() error {
	c := meta.FindStatusCondition(l.Conditions, provisioner.LocationReady)
	switch {
	case c == nil:
		return errors.New("it has not been checked yet")
	case c.Status != metav1.ConditionTrue:
		return errors.New(c.Message)
	}
	return nil
}

type locationStarted struct {
	Makes []string `json:"makes"`
	Note  string   `json:"note"`
}

type locationSignInFlags struct {
	user, passwordFile, tokenFile, totp, passphraseFile string
}

func (f *locationSignInFlags) register(cmd *cobra.Command) {
	flags := cmd.Flags()
	flags.StringVar(&f.user, "user", "", "administrator of that Proxmox VE, such as root@pam")
	flags.StringVar(&f.passwordFile, "password-file", "", "file holding that password, else "+locationPasswordEnv+" holds it")
	flags.StringVar(&f.tokenFile, "token-file", "", "file holding an administrator's API token there, else "+locationTokenEnv+" holds it")
	flags.StringVar(&f.totp, "totp", "", "a TOTP code, for an account with a second factor")
	flags.StringVar(&f.passphraseFile, "passphrase-file", "", passphraseFileUsage)
}

// read takes the secrets for this run only: nothing of them is kept.
func (f *locationSignInFlags) read(req *locationRequest) error {
	var err error
	if f.user == "" {
		req.SignIn.Token, err = secretFrom(f.tokenFile, locationTokenEnv)
	} else {
		req.SignIn.Username, req.SignIn.Code = f.user, f.totp
		req.SignIn.Password, err = secretFrom(f.passwordFile, locationPasswordEnv)
	}
	if err != nil {
		return err
	}
	if f.user != "" && req.SignIn.Password == "" && isTerminal(os.Stdin) {
		if req.SignIn.Password, err = askPassword(f.user); err != nil {
			return err
		}
	}
	req.Passphrase, err = secretFrom(f.passphraseFile, "KUBEHENGE_PASSPHRASE")
	return err
}

type locationTrustFlags struct {
	fingerprint string
	insecure    bool
}

func (f *locationTrustFlags) register(cmd *cobra.Command) {
	flags := cmd.Flags()
	flags.StringVar(&f.fingerprint, "fingerprint", "", "SHA-256 fingerprint of the certificate's CA, for one that is not trusted")
	flags.BoolVar(&f.insecure, "insecure", false,
		"do not check the certificate. Whoever is on the network path can then read the tokens and take that Proxmox VE over")
}

// trust asks the appliance what the address serves and holds an untrusted CA to the fingerprint given.
func (f *locationTrustFlags) trust(ctx context.Context, s *applianceSession, address string, req *locationRequest) error {
	if f.insecure {
		req.Insecure = true
		return nil
	}
	var found appliance.LocationCertificate
	if _, err := s.call(ctx, http.MethodPost, locationsPath+"/certificate", map[string]string{"url": address}, &found); err != nil {
		return err
	}
	switch {
	case found.Trusted:
		req.Trusted = true
		return nil
	case f.fingerprint == "":
		return fmt.Errorf("the certificate of %s is not trusted. Its CA is %s with fingerprint %s. "+
			"Compare it on that Proxmox VE, then give --fingerprint", address, found.Subject, found.Fingerprint)
	case !strings.EqualFold(f.fingerprint, found.Fingerprint):
		return fmt.Errorf("%s serves a CA with fingerprint %s, not the one given", address, found.Fingerprint)
	}
	req.CACertificate = found.CA
	return nil
}

func newLocationCommand() *cobra.Command {
	o := &applianceOptions{}
	cmd := &cobra.Command{
		Use:   "location",
		Short: "Add and look after further Proxmox VEs",
		Long: `Add and look after further Proxmox VEs, on which one management cluster creates clusters too.

Run it in the appliance, signed in with "kubehenge login". An administrator's sign-in or API token on the
further Proxmox VE is used for one run and not kept.`,
	}
	cmd.AddCommand(o.addLocationCommand(), o.changeLocationCommand(), o.removeLocationCommand(),
		o.forgetLocationCommand(), o.listLocationsCommand(), o.checkLocationCommand())
	return cmd
}

func (o *applianceOptions) addLocationCommand() *cobra.Command {
	var req locationRequest
	var signIn locationSignInFlags
	var trust locationTrustFlags
	cmd := &cobra.Command{
		Use:   "add ADDRESS",
		Short: "Add a Proxmox VE and make Kubehenge's accounts there",
		Long: `Add a Proxmox VE and make Kubehenge's accounts, roles and pools there, with the fewest rights.
What is left out comes from that Proxmox VE, and is asked for only where it has more than one answer.
Running it again finishes a run that stopped half way.`,
		Example: `  KUBEHENGE_LOCATION_TOKEN=... kubehenge location add pve2.example.org
  kubehenge location add pve2.example.org --user root@pam --password-file ~/password --bridge vmbr0`,
		Args: argsSay(cobra.ExactArgs(1), "give the Proxmox VE's address"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := signIn.read(&req); err != nil {
				return err
			}
			req.URL = args[0]
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				if err := trust.trust(ctx, s, req.URL, &req); err != nil {
					return err
				}
				return runLocation(ctx, cmd, s, http.MethodPost, locationsPath, &req)
			})
		},
	}
	signIn.register(cmd)
	trust.register(cmd)
	f := cmd.Flags()
	f.StringVar(&req.ID, "id", "", "the location's name in clusters: 2 to 32 characters of a-z, 0-9 and -")
	f.StringVar(&req.DisplayName, "name", "", "the name the interface shows")
	f.StringVar(&req.ClusterURL, "cluster-url", "", "address clusters reach its API at, where it is another")
	f.StringSliceVar(&req.Storages, "storage", nil, "storages for VM disks, else all that hold them")
	f.StringVar(&req.BootstrapStorage, "bootstrap-storage", "", "storage for cloud-init images")
	f.StringSliceVar(&req.Bridges, "bridge", nil, "bridges clusters use")
	f.StringVar(&req.Gateway, "gateway", "", "gateway new clusters there start with")
	f.StringSliceVar(&req.DNSServers, "dns", nil, "DNS servers new clusters there start with")
	return cmd
}

func (o *applianceOptions) changeLocationCommand() *cobra.Command {
	var req locationRequest
	var signIn locationSignInFlags
	var trust locationTrustFlags
	cmd := &cobra.Command{
		Use:   "change NAME",
		Short: "Change a Proxmox VE's address or certificate, or finish and update its accounts",
		Long: `Change a further Proxmox VE's address or certificate. With an administrator's sign-in or token
there, it also finishes a run that stopped half way and makes the accounts this release needs.`,
		Args: argsSay(cobra.ExactArgs(1), "give the location's name"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := signIn.read(&req); err != nil {
				return err
			}
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				address := req.URL
				if address == "" && (trust.fingerprint != "" || trust.insecure) {
					l, err := findLocation(ctx, s, args[0])
					if err != nil {
						return err
					}
					address = l.URL
				}
				if address != "" {
					if err := trust.trust(ctx, s, address, &req); err != nil {
						return err
					}
				}
				return runLocation(ctx, cmd, s, http.MethodPut, locationsPath+"/"+url.PathEscape(args[0]), &req)
			})
		},
	}
	signIn.register(cmd)
	trust.register(cmd)
	f := cmd.Flags()
	f.StringVar(&req.URL, "url", "", "its new address")
	f.StringVar(&req.DisplayName, "name", "", "the name the interface shows")
	f.StringVar(&req.ClusterURL, "cluster-url", "", "address clusters reach its API at")
	return cmd
}

func (o *applianceOptions) removeLocationCommand() *cobra.Command {
	var req locationRequest
	var signIn locationSignInFlags
	cmd := &cobra.Command{
		Use:   "remove NAME",
		Short: "Remove a Proxmox VE with no clusters, and Kubehenge's users, roles and pools there",
		Args:  argsSay(cobra.ExactArgs(1), "give the location's name"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := signIn.read(&req); err != nil {
				return err
			}
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				return runLocation(ctx, cmd, s, http.MethodDelete, locationsPath+"/"+url.PathEscape(args[0]), &req)
			})
		},
	}
	signIn.register(cmd)
	cmd.Flags().BoolVar(&req.Templates, "templates", false, "delete its VM templates too")
	return cmd
}

func (o *applianceOptions) forgetLocationCommand() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "forget NAME --yes",
		Short: "Give up a Proxmox VE that is gone for good, with its clusters, and list what is left there",
		Args:  argsSay(cobra.ExactArgs(1), "give the location's name"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				if !yes {
					return refuseForget(ctx, s, args[0])
				}
				path := locationsPath + "/" + url.PathEscape(args[0]) + "/forget"
				return runLocation(ctx, cmd, s, http.MethodPost, path, &locationRequest{})
			})
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm that its clusters are given up, which cannot be undone")
	return cmd
}

func refuseForget(ctx context.Context, s *applianceSession, id string) error {
	l, err := findLocation(ctx, s, id)
	if err != nil {
		return err
	}
	if len(l.Clusters) == 0 {
		return errors.New("forgetting a location cannot be undone: add --yes")
	}
	return fmt.Errorf("forgetting %s gives up the clusters %s, which cannot be undone: add --yes", id, strings.Join(l.Clusters, ", "))
}

func runLocation(ctx context.Context, cmd *cobra.Command, s *applianceSession, method, path string, req *locationRequest) error {
	var started locationStarted
	if _, err := s.call(ctx, method, path, req, &started); err != nil {
		return err
	}
	if len(started.Makes) > 0 {
		if err := say(cmd, "It makes "+strings.Join(started.Makes, ", ")+".\n"+started.Note); err != nil {
			return err
		}
	}
	var ended *appliance.JobView
	printed := 0
	err := follow(ctx, locationRunTimeout, "the run", "the appliance, so look with kubehenge location list", func(ctx context.Context) (bool, error) {
		var v locationsAnswer
		if _, err := s.call(ctx, http.MethodGet, locationsPath, nil, &v); err != nil {
			return false, err
		}
		if v.Job == nil {
			return true, errors.New("the interface shows no run")
		}
		printed = printLog(cmd.OutOrStdout(), v.Job, printed)
		if v.Job.State == appliance.StateRunning {
			return false, nil
		}
		ended = v.Job
		return true, nil
	})
	if err != nil {
		return err
	}
	if ended.State == appliance.StateFailed {
		return errors.New(ended.Error)
	}
	return say(cmd, "Done")
}

func findLocation(ctx context.Context, s *applianceSession, id string) (*locationRow, error) {
	var v locationsAnswer
	if _, err := s.call(ctx, http.MethodGet, locationsPath, nil, &v); err != nil {
		return nil, err
	}
	for i := range v.Locations {
		if v.Locations[i].ID == id {
			return &v.Locations[i], nil
		}
	}
	return nil, fmt.Errorf("there is no location %s", id)
}

func (o *applianceOptions) listLocationsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the further Proxmox VEs",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				var v locationsAnswer
				if err := o.get(ctx, cmd, s, locationsPath, &v); err != nil {
					return err
				}
				t := table(cmd)
				row(t, "NAME", "ADDRESS", "STATE", "CLUSTERS")
				for i := range v.Locations {
					l := &v.Locations[i]
					row(t, l.ID, l.URL, l.state(), strings.Join(l.Clusters, ", "))
				}
				return flush(t)
			})
		},
	}
	o.outputFlag(cmd)
	return cmd
}

func (o *applianceOptions) checkLocationCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "check NAME",
		Short: "Show what the management cluster finds at a Proxmox VE, and exit 1 unless it is ready",
		Args:  argsSay(cobra.ExactArgs(1), "give the location's name"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return o.signedIn(cmd, func(ctx context.Context, s *applianceSession) error {
				var v locationsAnswer
				if _, err := s.call(ctx, http.MethodGet, locationsPath, nil, &v); err != nil {
					return err
				}
				for i := range v.Locations {
					if v.Locations[i].ID != args[0] {
						continue
					}
					t := table(cmd)
					for _, c := range v.Locations[i].Conditions {
						row(t, c.Type, string(c.Status), c.Message)
					}
					if err := flush(t); err != nil {
						return err
					}
					return v.Locations[i].ready()
				}
				return fmt.Errorf("there is no location %s", args[0])
			})
		},
	}
}
