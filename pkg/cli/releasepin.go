package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/client-go/tools/clientcmd"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// pinFetchTimeout bounds the read of one release's checksum file and install script.
const pinFetchTimeout = time.Minute

// defaultClassNamespace is where the chart puts Kubehenge's ClusterClasses and the pins.
const defaultClassNamespace = "kubehenge-system"

// managementConfigError names the next step where no kubeconfig is set, in place of client-go's advice
// to set KUBERNETES_MASTER.
func managementConfigError(direct directWay, err error) error {
	if clientcmd.IsEmptyConfig(err) {
		return errors.New(direct.noKubeconfig())
	}
	return fmt.Errorf("the management cluster's API (KUBECONFIG): %w", err)
}

func pinStoreFor(direct directWay, namespace string) (*provisioner.PinStore, error) {
	cfg, err := ctrl.GetConfig()
	if err != nil {
		return nil, managementConfigError(direct, err)
	}
	kube, err := managementKube(cfg)
	if err != nil {
		return nil, err
	}
	return &provisioner.PinStore{Reader: kube, Writer: kube, Namespace: namespace}, nil
}

func newReleasePinCommand() *cobra.Command {
	var namespace, mirror, mirrorCA string
	var yes bool
	cmd := &cobra.Command{
		Use:   "pin VERSION",
		Short: "Pin an RKE2 or k3s release before its first use",
		Long: `Pin an RKE2 or k3s release before its first use, such as v1.36.6+rke2r1.

It reads the release's checksum file and install script and prints their SHA-256. Nodes will
install the release only if both still match. With --yes the pin is saved, with who added it.

When you are signed in, the interface reads the release and saves the pin, as its Release pins page does, with
the user's rights. --mirror, --mirror-ca and --namespace take the direct way instead: the release
is read from here and saved to the ConfigMap ` + provisioner.ReleasePinsName + ` in --namespace, which needs the
management cluster's API (KUBECONFIG) and a right to change that ConfigMap.`,
		Args: argsSay(cobra.ExactArgs(1), "give the release, such as v1.36.6+rke2r1"),
		RunE: func(cmd *cobra.Command, args []string) error {
			version := args[0]
			c, err := viaLogin(cmd, "mirror", "mirror-ca", "namespace")
			if err != nil {
				return err
			}
			pin, err := readPin(cmd.Context(), c, version, mirror, mirrorCA)
			if err != nil {
				return fmt.Errorf("pinning %s: %w", version, err)
			}
			out := cmd.OutOrStdout()
			if _, err = fmt.Fprintf(out, "%s\n  checksum file  %s\n  install script %s\n", version, pin.File, pin.Script); err != nil {
				return fmt.Errorf("printing: %w", err)
			}
			if !yes {
				return errors.New("not saved: add --yes to pin these")
			}
			if err = savePin(cmd.Context(), c, directOf(cmd), namespace, version, &pin); err != nil {
				return err
			}
			_, err = fmt.Fprintln(out, "pinned", version)
			return wrapPrint(err)
		},
	}
	cmd.Flags().StringVar(&namespace, "namespace", defaultClassNamespace, "namespace of Kubehenge's ClusterClasses")
	cmd.Flags().BoolVar(&yes, "yes", false, "save the pin after showing the digests")
	cmd.Flags().StringVar(&mirror, "mirror", "", "the release mirror the nodes download from, read in place of GitHub (the controller's --release-mirror)")
	cmd.Flags().StringVar(&mirrorCA, "mirror-ca", "", "a PEM file with the authority of a --mirror the usual authorities do not sign")
	return cmd
}

// releasePin is a release's digests as the interface takes and shows them.
type releasePin struct {
	Version string `json:"version"`
	File    string `json:"file,omitempty"`
	Script  string `json:"script,omitempty"`
}

// readPin reads a release's digests, through the interface when c is a client and from here
// otherwise.
func readPin(ctx context.Context, c *interfaceClient, version, mirror, mirrorCA string) (provisioner.ReleasePin, error) {
	if c != nil {
		pin, err := checkViaInterface(ctx, c, version)
		return pin, wrapPin(version, err)
	}
	checks, err := pinChecks(mirror, mirrorCA)
	if err != nil {
		return provisioner.ReleasePin{}, err
	}
	pin, err := checks.Digests(ctx, version)
	return pin, wrapPin(version, err)
}

// savePin saves the pin, through the interface when c is a client and to the ConfigMap otherwise.
func savePin(ctx context.Context, c *interfaceClient, direct directWay, namespace, version string, pin *provisioner.ReleasePin) error {
	if c != nil {
		_, err := c.call(ctx, http.MethodPost, "/api/release-pins", releasePin{Version: version, File: pin.File, Script: pin.Script}, nil)
		return wrapPin(version, err)
	}
	store, err := pinStoreFor(direct, namespace)
	if err != nil {
		return err
	}
	return wrapPin(version, store.Add(ctx, version, *pin, whoAmI(), time.Now()))
}

func wrapPin(version string, err error) error {
	if err != nil {
		return fmt.Errorf("pinning %s: %w", version, err)
	}
	return nil
}

// checkViaInterface has the interface read a release's digests.
func checkViaInterface(ctx context.Context, c *interfaceClient, version string) (provisioner.ReleasePin, error) {
	var got releasePin
	if _, err := c.call(ctx, http.MethodPost, "/api/release-pins/check", releasePin{Version: version}, &got); err != nil {
		return provisioner.ReleasePin{}, err
	}
	return provisioner.ReleasePin{File: got.File, Script: got.Script}, nil
}

// pinChecks reads releases from GitHub, or from the release mirror with its authority, through the
// proxy the environment names.
func pinChecks(address, caFile string) (*provisioner.ReleaseChecksums, error) {
	mirror := provisioner.ReleaseMirror{URL: address}
	if caFile != "" {
		ca, err := os.ReadFile(caFile) //nolint:gosec // the file the user names
		if err != nil {
			return nil, fmt.Errorf("--mirror-ca: %w", err)
		}
		mirror.CABundle = string(ca)
	}
	if err := mirror.Check(time.Now()); err != nil {
		return nil, fmt.Errorf("--mirror: %w", err)
	}
	httpClient, err := releaseClient(mirror)
	if err != nil {
		return nil, fmt.Errorf("--mirror-ca: %w", err)
	}
	return &provisioner.ReleaseChecksums{
		HTTP: httpClient, GitHub: pinsSources.github, Raw: pinsSources.raw,
		Mirror: func() provisioner.ReleaseMirror { return mirror },
	}, nil
}

// releaseClient reads releases through the proxy the environment names, and trusts the mirror's
// authority beside the usual ones.
func releaseClient(mirror provisioner.ReleaseMirror) (*http.Client, error) {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("the default HTTP transport is no *http.Transport")
	}
	transport := base.Clone()
	if err := mirror.Trust(transport); err != nil {
		return nil, err //nolint:wrapcheck // wrapped by its callers
	}
	return &http.Client{Timeout: pinFetchTimeout, Transport: transport}, nil
}

func newReleaseUnpinCommand() *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:   "unpin VERSION",
		Short: "Withdraw a release pin an administrator added",
		Long: `Withdraw a release pin added with kubehenge release pin. It is refused while a cluster runs the
release, and for a release this Kubehenge carries.

Signed in, the interface withdraws it, as its Release pins page does. --namespace takes the direct
way, which needs the management cluster's API (KUBECONFIG).`,
		Args: argsSay(cobra.ExactArgs(1), "give the release, such as v1.36.6+rke2r1"),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := viaLogin(cmd, "namespace")
			if err != nil {
				return err
			}
			if c != nil {
				_, err = c.call(cmd.Context(), http.MethodDelete, "/api/release-pins/"+url.PathEscape(args[0]), nil, nil)
			} else {
				var store *provisioner.PinStore
				if store, err = pinStoreFor(directOf(cmd), namespace); err != nil {
					return err
				}
				err = store.Remove(cmd.Context(), args[0])
			}
			if err != nil {
				return fmt.Errorf("unpinning %s: %w", args[0], err)
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), "unpinned", args[0])
			return wrapPrint(err)
		},
	}
	cmd.Flags().StringVar(&namespace, "namespace", defaultClassNamespace, "namespace of Kubehenge's ClusterClasses")
	return cmd
}

func wrapPrint(err error) error {
	if err != nil {
		return fmt.Errorf("printing: %w", err)
	}
	return nil
}

// whoAmI names the operating system user running the command, for the pin's record.
func whoAmI() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "unknown"
}
