package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/diagnose"
)

// diagnoseTimeout bounds the reading of a bundle, the providers' logs being the most of it.
const diagnoseTimeout = 5 * time.Minute

// defaultUpdateSpool is where the appliance updater keeps its requests and status.json.
const defaultUpdateSpool = "/var/lib/kubehenge-update"

// bundleMode keeps a bundle to its writer: its logs may hold what the redaction misses.
const bundleMode = 0o600

func newClientset(cfg *rest.Config) (kubernetes.Interface, error) { //nolint:ireturn // the bundle takes client-go's interface, which its tests fill with client-go's fake
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("a client of the management cluster: %w", err)
	}
	return cs, nil
}

func newDiagnoseCommand() *cobra.Command {
	o := &clusterOptions{}
	var output, kubeconfig, classNamespace string
	var management bool
	cmd := &cobra.Command{
		Use:   "diagnose NAME",
		Short: "Write a cluster's or the management cluster's support bundle",
		Long: `Write a cluster's support bundle, a .tar.gz of what helps find why it is stuck.

It holds the Cluster and every object of Cluster API and its providers that belongs to it, the boot
logs the controller read for its machines, and their events. It adds the recent lines that name
them from the logs of Kubehenge's controller, the Cluster API provider for Proxmox VE (capmox) and
the Add-on Provider for Helm, and the matching lines of the interface's journal. It holds no
Secret, and passwords and tokens are replaced by ` + "[REDACTED]" + `.

The interface writes it for the user "kubehenge login" signed in, who needs Sys.Modify on the
cluster's pool. With --kubeconfig, which is for when the interface is down, the command reads the
management cluster directly instead, and -n names the cluster's namespace.

With --management it writes the management cluster's own bundle, for a failed run or upgrade: the
run's log, why the providers are not ready, the failed pods and Jobs, the warnings, and the logs
of the controller and the providers. That needs the setup's privileges. Attach either bundle to a
report of the problem. Kubehenge sends nothing itself.`,
		Args: func(cmd *cobra.Command, args []string) error {
			if management {
				return cobra.NoArgs(cmd, args)
			}
			return argsSay(cobra.ExactArgs(1), clusterNameArg)(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if management {
				return diagnoseManagement(cmd, o, kubeconfig, classNamespace, output)
			}
			if kubeconfig != "" {
				return diagnoseDirect(cmd, kubeconfig, classNamespace, o.namespace, args[0], output)
			}
			path, err := o.clusterPath(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return writeBundle(cmd, o, path+"/support-bundle", output)
		},
	}
	cmd.Flags().StringVarP(&output, "file", "f", "", "file to write, else the name the interface gives it")
	f := cmd.Flags()
	f.BoolVar(&management, "management", false, "write the management cluster's bundle, for a failed run or upgrade")
	f.StringVar(&kubeconfig, "kubeconfig", "", "the management cluster's kubeconfig, to read it directly in place of the interface")
	f.StringVar(&classNamespace, "class-namespace", "kubehenge-system", "with --kubeconfig, the namespace of Kubehenge's ClusterClasses and controller")
	o.namespaceFlag(f)
	return cmd
}

// writeBundle saves the interface's bundle to a new file, which goes again when the copy fails.
func writeBundle(cmd *cobra.Command, o *clusterOptions, path, output string) error {
	res, err := o.open(cmd.Context(), http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if output == "" {
		_, params, parseErr := mime.ParseMediaType(res.Header.Get("Content-Disposition"))
		if output = filepath.Base(params["filename"]); parseErr != nil || output == "." || output == string(filepath.Separator) {
			output = "support-bundle.tar.gz"
		}
	}
	f, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, bundleMode) //nolint:gosec // the file the user names to write the bundle to
	if err != nil {
		return fmt.Errorf("--file: %w", err)
	}
	_, err = io.Copy(f, res.Body)
	err = errors.Join(err, f.Close())
	if err != nil {
		_ = os.Remove(output)
		return fmt.Errorf("writing the bundle: %w", err)
	}
	if _, err = fmt.Fprintln(cmd.OutOrStdout(), output); err != nil {
		return fmt.Errorf("naming the bundle: %w", err)
	}
	return nil
}

// diagnoseManagement writes the management cluster's bundle, from the interface or directly.
func diagnoseManagement(cmd *cobra.Command, o *clusterOptions, kubeconfig, classNamespace, output string) error {
	if kubeconfig == "" {
		return writeBundle(cmd, o, "/api/setup/management-bundle", output)
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		return fmt.Errorf("--kubeconfig: %w", err)
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), diagnoseTimeout)
	defer cancel()
	if output == "" {
		output = diagnose.ManagementName(time.Now())
	}
	write := func(ctx context.Context, f io.Writer, src *diagnose.Source) error {
		src.Explain = func(ctx context.Context) []string { return appliance.ExplainFailure(ctx, src.Clientset, src.Kube) }
		return diagnose.WriteManagement(ctx, f, src)
	}
	if err = writeDirect(ctx, cfg, classNamespace, output, write); err != nil {
		return err
	}
	if _, err = fmt.Fprintln(cmd.OutOrStdout(), output); err != nil {
		return fmt.Errorf("naming the bundle: %w", err)
	}
	return nil
}

// diagnoseDirect writes the bundle from the management cluster itself, as the interface does.
func diagnoseDirect(cmd *cobra.Command, kubeconfig, classNamespace, namespace, name, output string) error {
	if namespace == "" {
		return errors.New("--kubeconfig needs the cluster's namespace: add -n NAMESPACE")
	}
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	if err != nil {
		return fmt.Errorf("--kubeconfig: %w", err)
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), diagnoseTimeout)
	defer cancel()
	if output == "" {
		output = diagnose.Name(namespace, name, time.Now())
	}
	write := func(ctx context.Context, f io.Writer, src *diagnose.Source) error {
		return diagnose.Write(ctx, f, src, namespace, name)
	}
	if err = writeDirect(ctx, cfg, classNamespace, output, write); err != nil {
		return err
	}
	if _, err = fmt.Fprintln(cmd.OutOrStdout(), output); err != nil {
		return fmt.Errorf("naming the bundle: %w", err)
	}
	return nil
}

// writeDirect writes a bundle to a new file, which goes again when the bundle fails.
func writeDirect(ctx context.Context, cfg *rest.Config, classNamespace, output string, write func(context.Context, io.Writer, *diagnose.Source) error) error {
	kube, err := managementKube(cfg)
	if err != nil {
		return err
	}
	cs, err := newClientset(cfg)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, bundleMode) //nolint:gosec // the file the user names to write the bundle to
	if err != nil {
		return fmt.Errorf("--file: %w", err)
	}
	src := &diagnose.Source{
		Kube: kube, Clientset: cs, ControllerNamespace: classNamespace,
		Journal: diagnose.ApplianceJournal, UpdateJournal: diagnose.ApplianceUpdateJournal,
		UpdateStatus: func() ([]byte, error) { return os.ReadFile(appliance.Spool(defaultUpdateSpool).StatusPath()) },
	}
	err = errors.Join(write(ctx, f, src), f.Close())
	if err != nil {
		_ = os.Remove(output)
		return err
	}
	return nil
}
