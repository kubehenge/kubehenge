package cli

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/spf13/cobra"
)

const servicesAPI = "/api/services"

type servicesAnswer struct {
	Exists   bool              `json:"exists"`
	Cluster  *servicesHolder   `json:"cluster"`
	State    string            `json:"state"`
	Message  string            `json:"message"`
	Address  string            `json:"address"`
	Registry *servicesRegistry `json:"registry"`
	Backups  *servicesStore    `json:"backups"`
}

type servicesStore struct {
	Enabled bool             `json:"enabled"`
	Address string           `json:"address"`
	Clients []servicesHolder `json:"clients"`
}

type servicesHolder struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

type servicesRegistry struct {
	Enabled bool   `json:"enabled"`
	SizeGiB int    `json:"sizeGiB"`
	Address string `json:"address"`
}

type registryCredentials struct {
	Registry   string `json:"registry"`
	Repository string `json:"repository"`
	Username   string `json:"username"`
	Password   string `json:"password"`
	CA         string `json:"ca"`
}

func newServicesCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "services",
		Short: "Look after the shared services",
		Long: `Look after the shared services that one cluster, the services cluster, can run.

Create it with "kubehenge cluster create" and the variable servicesHost. These commands use your
sign-in from "kubehenge login".`,
	}
	cmd.AddCommand(newServicesStatusCommand(), newServicesCredentialsCommand(), newServicesForgetCommand())
	return cmd
}

func forgotten(before *servicesAnswer) string {
	if before.Backups == nil || len(before.Backups.Clients) == 0 {
		return "forgotten"
	}
	names := make([]string, len(before.Backups.Clients))
	for i, c := range before.Backups.Clients {
		names[i] = c.Namespace + "/" + c.Name
	}
	return "forgotten. Still set to back up to the backup store: " + strings.Join(names, ", ")
}

func askServices(cmd *cobra.Command, method, path string, out any) error {
	c, err := openInterface(cmd.Context())
	if err != nil {
		return err
	}
	_, err = c.call(cmd.Context(), method, path, nil, out)
	return err
}

func newServicesStatusCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "status",
		Short:   "Show the services cluster, its address and its state",
		Example: "  kubehenge services status",
		Args:    noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var answer servicesAnswer
			if err := askServices(cmd, http.MethodGet, servicesAPI, &answer); err != nil {
				return err
			}
			return printServices(cmd.OutOrStdout(), &answer)
		},
	}
}

func printServices(out io.Writer, answer *servicesAnswer) error {
	if answer.Cluster == nil {
		_, err := fmt.Fprintln(out, "not set up")
		return wrapPrint(err)
	}
	_, err := fmt.Fprintf(out, "cluster   %s/%s\nstate     %s\naddress   %s\n", answer.Cluster.Namespace, answer.Cluster.Name, answer.State, answer.Address)
	if err == nil && answer.Registry != nil && answer.Registry.Enabled {
		_, err = fmt.Fprintf(out, "registry  %s\n", answer.Registry.Address)
	}
	if err == nil && answer.Backups != nil && answer.Backups.Enabled {
		_, err = fmt.Fprintf(out, "backups   %s\n", answer.Backups.Address)
	}
	if err == nil && answer.Message != "" {
		_, err = fmt.Fprintf(out, "message   %s\n", answer.Message)
	}
	return wrapPrint(err)
}

func newServicesCredentialsCommand() *cobra.Command {
	var caOnly bool
	cmd := &cobra.Command{
		Use:   "credentials",
		Short: "Show what pushing to the registry needs: its address, user, password and CA",
		Long: `Show what pushing your own images to the registry needs. It prints the password.

Pulling needs no password, so anyone on the network can read what you push.`,
		Example: `  kubehenge services credentials
  kubehenge services credentials --ca > ca.crt`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var got registryCredentials
			if err := askServices(cmd, http.MethodGet, servicesAPI+"/push", &got); err != nil {
				return err
			}
			if caOnly {
				_, err := fmt.Fprint(cmd.OutOrStdout(), got.CA)
				return wrapPrint(err)
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "registry    %s\nrepository  %s\nusername    %s\npassword    %s\n", got.Registry, got.Repository, got.Username, got.Password)
			return wrapPrint(err)
		},
	}
	cmd.Flags().BoolVar(&caOnly, "ca", false, "print only the CA certificate your tools must trust")
	return cmd
}

func newServicesForgetCommand() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "forget",
		Short: "Remove the shared services' reserved address, CA and push password",
		Long: `Remove the reserved address, CA and push password, once the services cluster is deleted.

Until then, a services cluster made again comes up with the same address and CA, so what trusted it
still does. Afterwards a new one gets new ones.`,
		Example: "  kubehenge services forget --yes",
		Args:    noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !yes {
				return errors.New("this cannot be undone: add --yes")
			}
			var before servicesAnswer
			if err := askServices(cmd, http.MethodGet, servicesAPI, &before); err != nil {
				return err
			}
			if err := askServices(cmd, http.MethodDelete, servicesAPI, nil); err != nil {
				return err
			}
			return say(cmd, forgotten(&before))
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm the removal, which cannot be undone")
	return cmd
}
