package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

func newTemplateRolloutCommand() *cobra.Command {
	var (
		req            templates.Request
		build          string
		classNamespace string
	)
	cmd := &cobra.Command{
		Use:   "rollout {rke2|k3s|kubeadm} --build TAG",
		Short: "Move the clusters on a template line to one of its builds now",
		Long: `Move the clusters on a template line to one of its builds now.

It does what the scheduled refresh does for each cluster, without waiting for its upgrade window
or for the build to be old enough: the cluster's nodes are replaced one at a time with clones of
the build. Only clusters that run an older build move, and clusters with node image refreshes off
stay. It is refused while a cluster on the line is busy. The build is the tag kubehenge template
list shows, such as build-202610181200.

Signed in, the interface asks for the move, as its Templates page does. If you are not signed in, the
clusters are read from the management cluster KUBECONFIG points at. Without this command, annotate
each cluster with kubehenge.dev/node-image-rollout=<tag>.`,
		Args:      argsSay(cobra.ExactArgs(1), distributionArg),
		ValidArgs: templates.DistributionNames(),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Distribution = templates.Distribution(args[0])
			t, err := templates.Plan(&req)
			if err != nil {
				return fmt.Errorf("the template: %w", err)
			}
			c, err := viaLogin(cmd)
			if err != nil {
				return err
			}
			if c != nil {
				return rollOutViaInterface(cmd.Context(), c, cmd.OutOrStdout(), &t, build)
			}
			cfg, err := ctrl.GetConfig()
			if err != nil {
				return managementConfigError(directOf(cmd), err)
			}
			kube, err := managementKube(cfg)
			if err != nil {
				return err
			}
			return rollOut(cmd.Context(), kube, cmd.OutOrStdout(), classNamespace, &t, build)
		},
	}
	f := cmd.Flags()
	nodeOSFlag(f, &req.NodeOS)
	f.StringVar(&req.KubernetesVersion, "kubernetes-version", "", "Kubernetes release (kubeadm)")
	f.StringVar(&build, "build", "", "the build to move the clusters to, such as build-202610181200")
	f.StringVar(&classNamespace, "class-namespace", "kubehenge-system", "namespace of Kubehenge's ClusterClasses in the management cluster")
	return cmd
}

// rollOut asks the upgrader to move the clusters on the template's line that run an older build to
// the build, and names them. It asks nothing of a line a cluster is busy on.
func rollOut(ctx context.Context, kube client.Client, out io.Writer, classNamespace string, t *templates.Template, build string) error {
	if !t.Refreshed() {
		return fmt.Errorf("%s has no builds", t.LineName)
	}
	soak, err := refreshSoak(ctx, kube, classNamespace)
	if err != nil {
		return err
	}
	plan, err := provisioner.PlanRollout(ctx, kube, classNamespace, t.Tags, build, soak, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("finding the clusters on %s: %w", t.LineName, err)
	}
	switch {
	case len(plan.Busy) > 0:
		return fmt.Errorf("refused: %s busy. Roll out once they are settled", keyNames(plan.Busy))
	case len(plan.Move) == 0:
		return errors.New("no cluster moves: none runs an older build of " + t.LineName + ", or the build is not offered to them")
	}
	if err = provisioner.RequestRollout(ctx, kube, plan.Move, build); err != nil {
		return fmt.Errorf("rolling out %s: %w", build, err)
	}
	_, err = fmt.Fprintf(out, "rolling out %s to %s\n", build, keyNames(plan.Move))
	if err != nil {
		return fmt.Errorf("writing the result: %w", err)
	}
	return nil
}

func keyNames(keys []client.ObjectKey) string {
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = k.String()
	}
	return strings.Join(names, ", ")
}
