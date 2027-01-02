package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

const locationFlagName = "location"

func locationFlag(cmd *cobra.Command, location *string) {
	cmd.Flags().StringVar(location, locationFlagName, "",
		"further Proxmox VE to build on, by the name of its Location object, with that location's builder token and settings")
}

// connectLocation is the connection to the location, and fills in what of its builder no flag names.
func connectLocation(cmd *cobra.Command, kube client.Reader, namespace, id, token string) (*pve.Config, error) {
	l, err := provisioner.ReadLocation(cmd.Context(), kube, namespace, id)
	if err != nil {
		return nil, fmt.Errorf("--location: %w", err)
	}
	if token == "" {
		if token, err = builderToken(cmd.Context(), kube, namespace, id); err != nil {
			return nil, err
		}
	}
	defaults := map[string]string{poolFlagName: l.Spec.TemplatePool}
	if t := l.Spec.TemplateBuilder; t != nil {
		defaults["node"], defaults["storage"], defaults["import-storage"], defaults["iso-storage"] = t.Node, t.Storage, t.ImportStorage, t.ISOStorage
	}
	for name, value := range defaults {
		if f := cmd.Flags().Lookup(name); value != "" && !f.Changed {
			if err = f.Value.Set(value); err != nil {
				return nil, fmt.Errorf("--%s: %w", name, err)
			}
		}
	}
	conn := provisioner.LocationAccess{Location: l}.Config(token)
	return &conn, nil
}

func (b *builderFlags) connectOn(cmd *cobra.Command, first *pve.Config, namespace, location string) (*templates.Builder, error) {
	at, err := buildOn(cmd, first, namespace, location)
	if err != nil {
		return nil, err
	}
	return b.connect(cmd, at)
}

// nodeFromLocation lifts the required --node, since a location names its builder node.
func nodeFromLocation(cmd *cobra.Command, location string) {
	if location != "" {
		cmd.Flag("node").Annotations = nil
	}
}

func builderToken(ctx context.Context, kube client.Reader, namespace, id string) (string, error) {
	name := provisioner.SecretOfLocation(id, provisioner.LocationBuilderUse)
	secret := &corev1.Secret{}
	if err := kube.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, secret); err != nil {
		return "", fmt.Errorf("reading the builder token of location %s: %w", id, err)
	}
	token := string(secret.Data[provisioner.LocationTokenKey])
	if token == "" {
		return "", errors.New("the Secret " + name + " holds no " + provisioner.LocationTokenKey)
	}
	return token, nil
}

// buildOn is the Proxmox VE a template is created on: the first, or the location --location names.
func buildOn(cmd *cobra.Command, first *pve.Config, namespace, id string) (*pve.Config, error) {
	if id == "" {
		return first, nil
	}
	var token string
	if cmd.Flags().Changed("token-file") {
		token = first.Token
	}
	cfg, err := ctrl.GetConfig()
	if err != nil {
		return nil, managementConfigError(directOf(cmd), err)
	}
	kube, err := managementKube(cfg)
	if err != nil {
		return nil, err
	}
	return connectLocation(cmd, kube, namespace, id, token)
}
