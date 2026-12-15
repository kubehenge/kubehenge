package cli

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/luthermonson/go-proxmox"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/templates"
	"github.com/kubehenge/kubehenge/pkg/ui"
)

func newTemplateCommand(conn *pve.Config) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "template",
		Short: "Manage the VM templates clusters are cloned from",
		Long: `Manage the VM templates clusters are cloned from.

Signed in with "kubehenge login", every command but one goes through the interface, as its pages
do, so its rights and checks apply and no token or kubeconfig is needed. If you are not signed in, or with a
flag the interface has no counterpart for (named in each command's help), a command reaches the
Proxmox VE API with a token from --token-file or KUBEHENGE_PROXMOX_TOKEN, written as
user@realm!name=secret, and reads the management cluster from KUBECONFIG. Use that where the
appliance is not reachable, and in automation. "kubehenge logout" goes back to it.`,
	}
	useFallbacks := proxmoxFlags(cmd.PersistentFlags(), conn)
	var tokenFile string
	cmd.PersistentFlags().StringVar(&tokenFile, "token-file", "", "file holding a Proxmox VE API token, else KUBEHENGE_PROXMOX_TOKEN holds it")
	cmd.PersistentPreRunE = func(*cobra.Command, []string) error {
		if err := useFallbacks(); err != nil {
			return err
		}
		if tokenFile == "" {
			return nil
		}
		token, err := secretFrom(tokenFile, "KUBEHENGE_PROXMOX_TOKEN")
		conn.Token = token
		return err
	}
	cmd.AddCommand(newTemplateCreateCommand(conn), newTemplateListCommand(conn), newTemplateDeleteCommand(conn), newTemplateRolloutCommand(), newTemplateRefreshCommand(conn))
	return cmd
}

func connect(cmd *cobra.Command, conn *pve.Config) (*templates.Builder, error) {
	if conn.Token == "" {
		return nil, errors.New(directOf(cmd).noToken())
	}
	api, err := pve.Connect(*conn)
	if err != nil {
		return nil, fmt.Errorf("connecting to Proxmox VE: %w", err)
	}
	proxy, err := templates.ProxyFromEnvironment()
	if err != nil {
		return nil, fmt.Errorf("reading the proxy and certificate authorities: %w", err)
	}
	sources := templates.DefaultSources(provisioner.DefaultReleasePins().Talos())
	if sources.HTTP.Transport, err = trustingTransport(proxy.CABundle); err != nil {
		return nil, fmt.Errorf("the certificate authorities in %s: %w", templates.CAFileEnv, err)
	}
	return &templates.Builder{Client: api, Sources: sources, Proxy: proxy}, nil
}

// trustingTransport is the default transport, which goes through the proxy the environment names,
// trusting the authorities the guests trust beside the system's: a proxy that inspects TLS re-signs
// the publishers' keys and checksums too.
func trustingTransport(caBundle string) (http.RoundTripper, error) {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("http.DefaultTransport has been replaced by one that cannot be cloned")
	}
	t := base.Clone()
	if caBundle == "" {
		return t, nil
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		return nil, fmt.Errorf("the system's authorities: %w", err)
	}
	if !pool.AppendCertsFromPEM([]byte(caBundle)) {
		return nil, errors.New("they hold no PEM certificate")
	}
	t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
	return t, nil
}

// trustSite gives the build what the appliance's builds trust for the same authorities: those in
// CAFileEnv with the renamed copies of their roots that Go needs behind TLS inspection, found as the
// appliance finds them. chains reads the hosts' chains, through the environment's proxy when nil.
func trustSite(ctx context.Context, b *templates.Builder, chains appliance.SiteChains) error {
	if b.Proxy == nil || b.Proxy.CABundle == "" {
		return nil
	}
	trust, err := appliance.TrustFor(ctx, b.Proxy.CABundle, chains)
	if err == nil {
		b.Proxy.CABundle = trust
		b.Sources.HTTP.Transport, err = trustingTransport(trust)
	}
	if err != nil {
		return fmt.Errorf("the certificate authorities in %s: %w", templates.CAFileEnv, err)
	}
	return nil
}

// poolFlag is the pool a template command works in. Clusters clone only from the templates in their
// management cluster's template pool.
func poolFlag(cmd *cobra.Command, pool *string, usage string) {
	cmd.Flags().StringVar(pool, poolFlagName, "kubehenge-templates", usage)
}

const poolFlagName = "pool"

// connectToPool is connect with the builder looking in pool, once the pool is a name.
func connectToPool(cmd *cobra.Command, conn *pve.Config, pool string) (*templates.Builder, error) {
	if err := checkNames(map[string]string{poolFlagName: pool}); err != nil {
		return nil, err
	}
	b, err := connect(cmd, conn)
	if err != nil {
		return nil, err
	}
	b.Pool = pool
	return b, nil
}

// checkNames holds the values of the flags to the interface's check of a Proxmox VE name. An empty
// value passes, since an empty pool looks in every pool and the others have defaults.
func checkNames(flags map[string]string) error {
	for _, flag := range slices.Sorted(maps.Keys(flags)) {
		for value := range strings.SplitSeq(flags[flag], ",") {
			if value = strings.TrimSpace(value); value != "" && !ui.ValidProxmoxName(value) {
				return fmt.Errorf("--%s %q is no Proxmox VE name: it starts with a letter or digit and holds letters, digits, dots, dashes and underscores", flag, value)
			}
		}
	}
	return nil
}

func newTemplateListCommand(conn *pve.Config) *cobra.Command {
	var pool string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List Kubehenge's templates in the template pool",
		Long: `List Kubehenge's templates in the template pool.

Signed in, the interface lists them. --pool takes the direct way, which needs a Proxmox VE API token.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := viaLogin(cmd, "pool")
			if err != nil {
				return err
			}
			if c != nil {
				view, listErr := listInterfaceTemplates(cmd.Context(), c)
				if listErr != nil {
					return listErr
				}
				return printInterfaceTemplates(cmd, view.Templates)
			}
			b, err := connectToPool(cmd, conn, pool)
			if err != nil {
				return err
			}
			inv, err := b.Inventory(cmd.Context())
			if err != nil {
				return fmt.Errorf("listing the templates: %w", err)
			}
			for _, r := range inv.Templates {
				line := fmt.Sprintf("%d %s %s %s", r.VMID, r.Node, r.Name, strings.Join(templates.ParseTags(r.Tags), ";"))
				if hw, recorded := inv.Hardware[r.VMID]; recorded {
					line += " " + hw.String()
				}
				if _, err = fmt.Fprintln(cmd.OutOrStdout(), line); err != nil {
					return fmt.Errorf("writing the list: %w", err)
				}
			}
			return nil
		},
	}
	poolFlag(cmd, &pool, "pool to list the templates of, or empty for every pool")
	return cmd
}

// nodeOSValue is a node OS on the command line, as one word such as almalinux-10.
type nodeOSValue struct{ o *templates.NodeOS }

func (v nodeOSValue) String() string { return v.o.String() }

func (v nodeOSValue) Set(s string) error {
	o, err := templates.ParseNodeOS(s)
	if err != nil {
		return err //nolint:wrapcheck // the flag's own message
	}
	*v.o = o
	return nil
}

func (nodeOSValue) Type() string { return "node-os" }

// nodeOSFlag adds --node-os, which starts at the default node OS.
func nodeOSFlag(f *pflag.FlagSet, o *templates.NodeOS) {
	*o = templates.DefaultNodeOS
	f.Var(nodeOSValue{o}, "node-os", "operating system of the nodes (rke2, k3s, kubeadm): "+strings.Join(templates.AvailableNodeOSes(), ", "))
}

func newTemplateDeleteCommand(conn *pve.Config) *cobra.Command {
	var (
		req            templates.Request
		pool           string
		build          string
		classNamespace string
		roll           bool
	)
	cmd := &cobra.Command{
		Use:   "delete {talos|rke2|k3s|kubeadm}",
		Short: "Delete the template for a distribution, if it exists",
		Long: `Delete the template for a distribution, if it exists. For a node OS template that is every
build, or with --build the one build with that tag, as kubehenge template list shows it.

A build that a cluster's machines are cloned from is refused, as in the interface, naming the
clusters. Deleting it would replace their nodes at once, outside their upgrade windows. Those
clusters are read from the management cluster KUBECONFIG points at. For a broken build,
--roll-clusters deletes it anyway and replaces those clusters' nodes now with clones of the build
before it. The last build of a template is never deleted while a cluster runs it.

Signed in, the interface deletes and applies the same checks, naming the clusters, and no
kubeconfig is needed. --roll-clusters and --pool take the direct way, with a Proxmox VE API token
and KUBECONFIG.`,
		Args:      argsSay(cobra.ExactArgs(1), distributionArg),
		ValidArgs: templates.DistributionNames(),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Distribution = templates.Distribution(args[0])
			t, err := templates.Plan(&req)
			if err != nil {
				return fmt.Errorf("the template: %w", err)
			}
			var deleted int
			c, err := viaLogin(cmd, "roll-clusters", "pool")
			if err != nil {
				return err
			}
			if c != nil {
				deleted, err = deleteViaInterface(cmd, c, &t, build)
				return reportNoneDeleted(cmd, &t, build, deleted, err)
			}
			b, err := connectToPool(cmd, conn, pool)
			if err != nil {
				return err
			}
			users := func(list []*proxmox.ClusterResource) (map[string][]string, error) {
				facts, ferr := b.Facts(cmd.Context())
				if ferr != nil {
					return nil, fmt.Errorf("reading what the builds installed: %w", ferr)
				}
				return buildUsers(cmd.Context(), directOf(cmd), classNamespace, list, facts)
			}
			deleted, err = deleteTemplate(cmd, b, &t, build, deleteChecks{users: users, roll: roll})
			return reportNoneDeleted(cmd, &t, build, deleted, err)
		},
	}
	f := cmd.Flags()
	f.StringVar(&req.TalosVersion, "talos-version", templates.DefaultTalosVersion, "Talos release (talos)")
	nodeOSFlag(f, &req.NodeOS)
	f.StringVar(&req.KubernetesVersion, "kubernetes-version", "", "Kubernetes release (kubeadm)")
	f.StringVar(&build, "build", "", "the build to delete, such as build-202610181200, else every build")
	f.StringVar(&classNamespace, "class-namespace", "kubehenge-system", "namespace of Kubehenge's ClusterClasses in the management cluster")
	f.BoolVar(&roll, "roll-clusters", false, "delete builds that clusters run too, replacing their nodes now with clones of the build before, outside their upgrade windows")
	poolFlag(cmd, &pool, "pool the template is in, or empty to look in every pool")
	return cmd
}

// reportNoneDeleted ends a delete: its error, else a word that nothing matched.
func reportNoneDeleted(cmd *cobra.Command, t *templates.Template, build string, deleted int, err error) error {
	if err != nil {
		return fmt.Errorf("deleting template %s: %w", t.LineName, err)
	}
	if deleted == 0 && build != "" {
		return fmt.Errorf("%s has no build %s", t.LineName, build)
	}
	if deleted == 0 {
		if _, err = fmt.Fprintf(cmd.ErrOrStderr(), "no template carries the tags %s\n", strings.Join(t.Tags, ";")); err != nil {
			return fmt.Errorf("writing the result: %w", err)
		}
	}
	return nil
}

var distributionArg = "give the distribution: " + joinList(templates.DistributionNames(), "or")

// deleteChecks are what deleteTemplate checks a build against before it deletes it: who clones
// from each build of the pool (provisioner.BuildUsers), and whether builds in use may go.
type deleteChecks struct {
	users func(list []*proxmox.ClusterResource) (map[string][]string, error)
	roll  bool
}

// buildUsers reads who clones from the builds from the management cluster, with the soak its
// refresh is set to.
func buildUsers(ctx context.Context, direct directWay, classNamespace string, list []*proxmox.ClusterResource, facts map[uint64]templates.BuildFacts) (map[string][]string, error) {
	cfg, err := ctrl.GetConfig()
	if err != nil {
		return nil, managementConfigError(direct, err)
	}
	kube, err := managementKube(cfg)
	if err != nil {
		return nil, err
	}
	soak, err := refreshSoak(ctx, kube, classNamespace)
	if err != nil {
		return nil, err
	}
	users, err := provisioner.BuildUsers(ctx, kube, classNamespace, list, facts, soak)
	if err != nil {
		return nil, fmt.Errorf("finding which clusters run the builds: %w", err)
	}
	return users, nil
}

// refreshSoak is how long a build waits before clusters move to it: the template refresh's setting,
// else the controller's default.
func refreshSoak(ctx context.Context, kube client.Client, classNamespace string) (time.Duration, error) {
	cm := &corev1.ConfigMap{}
	err := kube.Get(ctx, client.ObjectKey{Namespace: classNamespace, Name: provisioner.TemplateRefreshName}, cm)
	switch {
	case err == nil:
		schedule, perr := provisioner.ParseRefreshSchedule(cm.Data)
		if perr != nil {
			return 0, fmt.Errorf("reading the template refresh's soak: %w", perr)
		}
		return schedule.Soak, nil
	case apierrors.IsNotFound(err):
		return provisioner.DefaultNodeImageSoak, nil
	}
	return 0, fmt.Errorf("reading the template refresh's soak: %w", err)
}

// refusedBuilds are the builds of a line that may not be deleted, and why: those clusters run,
// unless checks.roll allows it, and with it those that would leave the clusters no build at all.
func refusedBuilds(builds, doomed []templates.Built, checks deleteChecks) ([]string, error) {
	list := make([]*proxmox.ClusterResource, 0, len(builds))
	for _, b := range builds {
		list = append(list, b.Resource)
	}
	users, err := checks.users(list)
	if err != nil {
		return nil, err
	}
	var refused []string
	for _, b := range doomed {
		who := users[strings.Join(templates.NormaliseTags(templates.ParseTags(b.Resource.Tags)), ";")]
		switch {
		case len(who) == 0:
		case len(doomed) == len(builds):
			refused = append(refused, fmt.Sprintf("%s: %s clone from it, and no build of the template would be left for them", b.Resource.Name, strings.Join(who, ", ")))
		case !checks.roll:
			refused = append(refused, fmt.Sprintf("%s: %s clone from it. --roll-clusters deletes it and replaces their nodes now, outside their upgrade windows", b.Resource.Name, strings.Join(who, ", ")))
		}
	}
	return refused, nil
}

// deleteTemplate deletes the templates of a line, or one build of it, and says how many it deleted.
// It deletes nothing when a build it would delete is refused.
func deleteTemplate(cmd *cobra.Command, b *templates.Builder, t *templates.Template, build string, checks deleteChecks) (int, error) {
	if !t.Refreshed() {
		if build != "" {
			return 0, fmt.Errorf("%s has no builds", t.LineName)
		}
		vmid, err := b.Delete(cmd.Context(), t)
		if err != nil {
			return 0, fmt.Errorf("deleting %s: %w", t.Name, err)
		}
		if vmid == 0 {
			return 0, nil
		}
		return 1, reportDeleted(cmd, vmid, t.Name)
	}
	builds, err := b.Builds(cmd.Context(), t)
	if err != nil {
		return 0, fmt.Errorf("listing the builds of %s: %w", t.LineName, err)
	}
	var doomed []templates.Built
	for _, built := range builds {
		if build == "" || templates.BuildTag(built.At) == build {
			doomed = append(doomed, built)
		}
	}
	if len(doomed) == 0 {
		return 0, nil
	}
	refused, err := refusedBuilds(builds, doomed, checks)
	if err != nil {
		return 0, err
	}
	if len(refused) > 0 {
		return 0, fmt.Errorf("refused, nothing deleted:\n  %s", strings.Join(refused, "\n  "))
	}
	deleted := 0
	for _, built := range doomed {
		if err = b.DeleteBuild(cmd.Context(), built.Resource); err != nil {
			return deleted, fmt.Errorf("deleting %s: %w", built.Resource.Name, err)
		}
		deleted++
		if err = reportDeleted(cmd, built.Resource.VMID, built.Resource.Name); err != nil {
			return deleted, err
		}
	}
	return deleted, nil
}

func reportDeleted(cmd *cobra.Command, id any, name string) error {
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "deleted %v %s\n", id, name); err != nil {
		return fmt.Errorf("writing the result: %w", err)
	}
	return nil
}

// builderFlags are the flags that say where and how templates are built.
type builderFlags struct {
	builder templates.Builder
	address string
	gateway string
	dns     []string
	// vmIDRange is start-end, the VM IDs the builds take.
	vmIDRange string
}

func (b *builderFlags) add(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&b.builder.Node, "node", "", "Proxmox VE node to create the template on (required). Several, separated by commas, build on the first that is online and whose CPU runs the node OS")
	f.StringVar(&b.builder.ImportStorage, "import-storage", "local", "file storage with the import content type, for the downloaded image")
	f.StringVar(&b.builder.Storage, "storage", "", "storage for the template's disk (default: the shared storage with the most room that takes disk images, or on a one-node cluster its own). A template on storage that is not shared can be cloned on its own node only")
	f.StringVar(&b.builder.ISOStorage, "iso-storage", "", "storage for the cloud-init ISO while preparing an image, else the node's first ISO storage")
	poolFlag(cmd, &b.builder.Pool, "pool the template is put in and looked for in, or empty to look in every pool")
	f.StringVar(&b.builder.Bridge, "bridge", "vmbr0", "bridge for the VM that writes a Talos image, the only build with a network")
	f.IntVar(&b.builder.VLAN, "vlan", 0, "VLAN tag for the Talos build's VM")
	f.StringVar(&b.vmIDRange, "vm-id-range", "", "VM IDs the template's VMs take, as start-end, both included (default: Proxmox VE's next free ID)")
	f.StringVar(&b.address, "build-address", "", "static address with prefix for the Talos build's VM, such as 192.0.2.50/24, else DHCP")
	f.StringVar(&b.gateway, "build-gateway", "", "gateway for --build-address, Talos only")
	f.StringSliceVar(&b.dns, "build-dns", nil, "DNS servers for --build-address, Talos only")
	f.BoolVar(&b.builder.KeepOnFailure, "keep-on-failure", false, "leave the VM in place when preparing an image fails")
	f.StringVar(&b.builder.Hardware.CPUType, "cpu-type", "", "QEMU CPU type of the template, which its clones keep. host gives them the node's own CPU (default: the newest build's, else the least its node OS runs on, "+templates.DefaultCPUType+" for most)")
	for _, o := range b.options() {
		f.Bool(o.flag, o.def, o.usage+" (default: the newest build's, else "+strconv.FormatBool(o.def)+")")
	}
	_ = cmd.MarkFlagRequired("node")
}

// splitNodes are the nodes a --node value names.
func splitNodes(value string) []string {
	var nodes []string
	for n := range strings.SplitSeq(value, ",") {
		if n = strings.TrimSpace(n); n != "" {
			nodes = append(nodes, n)
		}
	}
	return nodes
}

// hardwareOption is a boolean VM option of the template, with the flag that sets it.
type hardwareOption struct {
	flag, usage string
	def         bool
	set         **bool
}

func (b *builderFlags) options() []hardwareOption {
	h := &b.builder.Hardware
	return []hardwareOption{
		{"ssd", "present the template's disk to the guest as an SSD", true, &h.SSD},
		{"discard", "pass the guest's trims on to the storage, which gives back thin-provisioned space", true, &h.Discard},
		{"iothread", "serve the template's disk from an IO thread of its own", false, &h.IOThread},
		{"numa", "give the guest a NUMA topology (the machines need at least 2 cores)", false, &h.NUMA},
	}
}

// hardware reads the hardware flags the command line set, and refuses a CPU type Proxmox VE does
// not know.
func (b *builderFlags) hardware(cmd *cobra.Command) error {
	if err := templates.ValidateCPUType(b.builder.Hardware.CPUType); err != nil {
		return fmt.Errorf("--cpu-type: %w", err)
	}
	for _, o := range b.options() {
		if !cmd.Flags().Changed(o.flag) {
			continue
		}
		v, err := cmd.Flags().GetBool(o.flag)
		if err != nil {
			return fmt.Errorf("--%s: %w", o.flag, err)
		}
		*o.set = &v
	}
	return nil
}

// idRange gives the builder the VM IDs of --vm-id-range, none when the flag is empty.
func (b *builderFlags) idRange() error {
	if b.vmIDRange == "" {
		return nil
	}
	r, err := provisioner.ParseVMIDRange(b.vmIDRange)
	if err != nil {
		return fmt.Errorf("--vm-id-range: %w", err)
	}
	b.builder.FirstVMID, b.builder.LastVMID = int(r.Start), int(r.End)
	return nil
}

// refuseNetwork says why the build network flags do not apply to a build that has no network,
// instead of ignoring them.
func refuseNetwork(cmd *cobra.Command, d templates.Distribution, nodeOS templates.NodeOS) error {
	if !templates.BuildsOffline(d, nodeOS) {
		return nil
	}
	for _, name := range []string{"bridge", "vlan", "build-address", "build-gateway", "build-dns"} {
		if cmd.Flags().Changed(name) {
			return fmt.Errorf("--%s applies to Talos builds only. A %s template on %s builds with no network", name, d, nodeOS.Family)
		}
	}
	return nil
}

// connect signs the builder in, with its log on the command's standard error.
func (b *builderFlags) connect(cmd *cobra.Command, conn *pve.Config) (*templates.Builder, error) {
	// Cobra's required check passes --node "", which would reach the API as /nodes//.
	if len(splitNodes(b.builder.Node)) == 0 {
		return nil, errors.New("--node needs the Proxmox VE node to build on, such as --node pve1")
	}
	if err := checkNames(map[string]string{"node": b.builder.Node, "storage": b.builder.Storage, "bridge": b.builder.Bridge, poolFlagName: b.builder.Pool}); err != nil {
		return nil, err
	}
	if err := b.hardware(cmd); err != nil {
		return nil, err
	}
	if err := b.idRange(); err != nil {
		return nil, err
	}
	var err error
	switch {
	case b.address != "":
		if b.builder.Network, err = parseNetwork(b.address, b.gateway, b.dns); err != nil {
			return nil, err
		}
	case b.gateway != "" || len(b.dns) > 0:
		return nil, errors.New("--build-gateway and --build-dns need --build-address")
	}
	c, err := connect(cmd, conn)
	if err != nil {
		return nil, err
	}
	b.builder.Client, b.builder.Sources, b.builder.Proxy = c.Client, c.Sources, c.Proxy
	if err = trustSite(cmd.Context(), &b.builder, nil); err != nil {
		return nil, err
	}
	// Progress is best effort. A closed stderr must not fail the build.
	b.builder.Log = func(format string, a ...any) { _, _ = fmt.Fprintf(cmd.ErrOrStderr(), format+"\n", a...) }
	nodes := splitNodes(b.builder.Node)
	if len(nodes) > 1 {
		b.builder.Candidates = nodes
	}
	b.builder.Node = nodes[0]
	storage, note, err := resolveStorage(cmd.Context(), c.Client, b.builder.Storage, nodes)
	if err != nil {
		return nil, err
	}
	b.builder.Storage = storage
	if note != "" {
		b.builder.Log("%s", note)
	}
	return &b.builder, nil
}

func newTemplateCreateCommand(conn *pve.Config) *cobra.Command {
	var (
		req      templates.Request
		flags    builderFlags
		newBuild bool
	)
	cmd := &cobra.Command{
		Use:   "create {talos|rke2|k3s|kubeadm}",
		Short: "Create the template for a distribution on a Proxmox VE node, unless it exists",
		Long: `Create the template for a distribution on a Proxmox VE node, unless it exists.

Talos templates are baked from Sidero's imager, installer base and QEMU guest agent, each pinned by
digest, and need the build VM's network. RKE2, k3s and kubeadm templates are built from a node
OS (--node-os) and its packages alone, which the appliance downloads and checks. They carry cloud-init, the QEMU guest agent and
SELinux enforcing with the distribution's policy. kubeadm templates add containerd, the kubelet and
kubeadm at one Kubernetes version. Every image and package is checked against its publisher's
signature.

Node OS templates are built again for their updates. Each build is a template of its own, tagged
with when it was made. Clusters move to a new build inside their upgrade windows. Without
--new-build the newest build is kept when there is one.

A template is made by a VM that boots a node OS's cloud image and builds the node from the packages
and images this command downloaded and checked, which the VM reads from a disk of its own. It has
no network device. A Talos template's VM writes the pinned image and must reach the registries,
through DHCP or the --build-address network.

Signed in, the interface builds it, as its Administration page does, and the command follows the
build to its end. Ending the command leaves the build running there. --pool, --vm-id-range,
--keep-on-failure and several nodes in --node take the direct way. That reads the API token from
--token-file or KUBEHENGE_PROXMOX_TOKEN.`,
		Args:      argsSay(cobra.ExactArgs(1), distributionArg),
		ValidArgs: templates.DistributionNames(),
		RunE: func(cmd *cobra.Command, args []string) error {
			req.Distribution = templates.Distribution(args[0])
			if done, err := flags.createViaLogin(cmd, &req, newBuild); done || err != nil {
				return err
			}
			t, err := planSigned(cmd, &req)
			if err != nil {
				return err
			}
			builder, err := flags.connect(cmd, conn)
			if err != nil {
				return err
			}
			now := time.Now()
			makeTemplate := func(ctx context.Context) (int, error) { return builder.Ensure(ctx, &t, now) }
			if newBuild && t.Refreshed() {
				build, buildErr := t.Build(now)
				if buildErr != nil {
					return fmt.Errorf("naming the build of %s: %w", t.LineName, buildErr)
				}
				t = build
				makeTemplate = func(ctx context.Context) (int, error) { return builder.Create(ctx, &t) }
			}
			// As the interface and the refresh do: a mirror or a node can fail for a while. A VM kept
			// for inspection would stop the next attempt, so --keep-on-failure gets one.
			vmid, err := retryFor(builder).Do(cmd.Context(), t.LineName, makeTemplate)
			if err != nil {
				return fmt.Errorf("creating template %s: %w", t.LineName, err)
			}
			if _, err = fmt.Fprintf(cmd.OutOrStdout(), "%d %s\n", vmid, t.LineName); err != nil {
				return fmt.Errorf("writing the result: %w", err)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&req.TalosVersion, "talos-version", templates.DefaultTalosVersion, "Talos release (talos)")
	nodeOSFlag(f, &req.NodeOS)
	f.StringVar(&req.KubernetesVersion, "kubernetes-version", "", "Kubernetes release, such as v1.36.5 (kubeadm)")
	f.BoolVar(&newBuild, "new-build", false, "build a node OS template again even if a build of it exists")
	flags.add(cmd)
	cmd.PreRunE = func(_ *cobra.Command, args []string) error {
		if args[0] == string(templates.Kubeadm) && req.KubernetesVersion == "" {
			return errors.New("kubeadm templates need --kubernetes-version")
		}
		return refuseNetwork(cmd, templates.Distribution(args[0]), req.NodeOS)
	}
	return cmd
}

// retryFor is the retry of a build, one attempt when the VM is kept for inspection.
func retryFor(b *templates.Builder) *templates.Retry {
	retry := &templates.Retry{Log: b.Log}
	if b.KeepOnFailure {
		retry.Attempts = 1
	}
	return retry
}

// createViaLogin has the interface build the template the flags describe, and tells whether it did:
// not without a login, nor with a flag or several nodes it has no counterpart for. The interface
// checks the release's signature and the placement itself. Without --new-build, a template that
// exists is reported and nothing is built.
func (b *builderFlags) createViaLogin(cmd *cobra.Command, req *templates.Request, newBuild bool) (bool, error) { //nolint:revive // newBuild is the flag's value
	nodes := splitNodes(b.builder.Node)
	if len(nodes) > 1 {
		if _, err := readLogin(cmd.Context()); err == nil {
			markDirect(cmd, "node")
		}
		return false, nil
	}
	c, err := viaLogin(cmd, "pool", "vm-id-range", "keep-on-failure")
	if c == nil || err != nil {
		return false, err
	}
	if len(nodes) == 0 {
		return true, errors.New("--node needs the Proxmox VE node to build on, such as --node pve1")
	}
	if err = b.hardware(cmd); err != nil {
		return true, err
	}
	t, err := templates.Plan(req)
	if err != nil {
		return true, fmt.Errorf("the template: %w", err)
	}
	view, err := listInterfaceTemplates(cmd.Context(), c)
	if err != nil {
		return true, err
	}
	if line := view.ofLine(&t); len(line) > 0 && !newBuild {
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "%d %s\n", line[0].VMID, t.LineName)
		return true, wrapPrint(err)
	}
	h := b.builder.Hardware
	body := interfaceBuild{
		Distribution: string(req.Distribution), KubernetesVersion: req.KubernetesVersion,
		Node: nodes[0], Storage: b.builder.Storage, ImportStorage: b.builder.ImportStorage, ISOStorage: b.builder.ISOStorage,
		CPUType: h.CPUType, SSD: h.SSD, Discard: h.Discard, IOThread: h.IOThread, NUMA: h.NUMA,
	}
	if req.Distribution == templates.Talos {
		body.TalosVersion = req.TalosVersion
		body.Bridge, body.VLAN = b.builder.Bridge, b.builder.VLAN
		body.BuildAddress, body.BuildGateway, body.BuildDNS = b.address, b.gateway, b.dns
	} else {
		body.NodeOS = req.NodeOS.String()
	}
	return true, createViaInterface(cmd, c, &t, &body)
}

// releaseSignatureTimeout bounds one request to the registry Kubernetes' images are in.
const releaseSignatureTimeout = 15 * time.Second

// kubernetesRegistryKey carries a test's registry in place of templates.KubernetesRegistry.
type kubernetesRegistryKey struct{}

// releaseSignatures checks a Kubernetes release's signature before a kubeadm template is built.
func releaseSignatures(ctx context.Context) *templates.ReleaseSignatures {
	registry, ok := ctx.Value(kubernetesRegistryKey{}).(string)
	if !ok {
		registry = templates.KubernetesRegistry
	}
	return &templates.ReleaseSignatures{Registry: registry, HTTP: &http.Client{Timeout: releaseSignatureTimeout}}
}

// planSigned plans the template, and refuses a kubeadm one of a Kubernetes release whose images
// carry no signature of Kubernetes' release, which its build would refuse.
func planSigned(cmd *cobra.Command, req *templates.Request) (templates.Template, error) {
	t, err := templates.Plan(req)
	if err != nil {
		return templates.Template{}, fmt.Errorf("the template: %w", err)
	}
	if req.Distribution != templates.Kubeadm {
		return t, nil
	}
	note, err := releaseSignatures(cmd.Context()).Check(cmd.Context(), req.KubernetesVersion)
	if err != nil {
		return templates.Template{}, fmt.Errorf("--kubernetes-version: %w", err)
	}
	if note != "" {
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), note)
	}
	return t, nil
}

// parseNetwork is the static network of the VM that prepares an image.
func parseNetwork(address, gateway string, dns []string) (*templates.Network, error) {
	n := &templates.Network{}
	var err error
	if n.Address, err = netip.ParsePrefix(address); err != nil {
		return nil, fmt.Errorf("--build-address %q: give the address with its prefix, such as 192.0.2.50/24", address)
	}
	if n.Gateway, err = netip.ParseAddr(gateway); err != nil {
		return nil, fmt.Errorf("--build-gateway %q is not an IP address", gateway)
	}
	if !n.Address.Contains(n.Gateway) {
		return nil, fmt.Errorf("gateway %s is outside %s", n.Gateway, n.Address)
	}
	for _, d := range dns {
		a, parseErr := netip.ParseAddr(d)
		if parseErr != nil {
			return nil, fmt.Errorf("--build-dns %q is not an IP address", d)
		}
		n.DNS = append(n.DNS, a)
	}
	return n, nil
}
