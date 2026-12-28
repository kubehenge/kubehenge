package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/ui"
)

// clusterOptions reach Kubehenge's interface as the user "kubehenge login" signed in.
type clusterOptions struct {
	namespace, output, node string
	// dryRun makes a change command print the interface's plan and change nothing.
	dryRun bool
	// noWait and timeout are the wait flags: --timeout left at 0 is the command's own default.
	noWait  bool
	timeout time.Duration
	// errOut takes warnings, which stay out of what a script reads from standard output.
	errOut io.Writer
}

func newClusterCommand() *cobra.Command {
	o := &clusterOptions{}
	cmd := &cobra.Command{
		Use:   "cluster",
		Short: "List, create, scale, upgrade and delete clusters through Kubehenge's interface",
		Long: `List, create, scale, upgrade and delete clusters through Kubehenge's interface.

Every command calls the interface as the user "kubehenge login" signed in. That user's privileges on
each cluster's pool decide what it may do, as they do for a user signed in to the interface.

--dry-run on a command that changes a cluster prints the plan the interface shows first, its steps and
warnings, and changes nothing.`,
		Example: `  kubehenge cluster list --node pve3
  kubehenge cluster upgrade web --version v1.37.2
  kubehenge cluster scale web --workers workers=5`,
		PersistentPreRun: func(cmd *cobra.Command, _ []string) { o.errOut = cmd.ErrOrStderr() },
	}

	list := &cobra.Command{
		Use:   "list",
		Short: "List the clusters the signed-in user may see",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.list(cmd.Context(), cmd.OutOrStdout())
		},
	}
	outputFlag(list.Flags(), &o.output, "print the interface's whole answer as json or yaml, else a table")
	list.Flags().StringVar(&o.node, "node", "", "only the clusters with machines on this Proxmox VE node")

	get := &cobra.Command{
		Use:   "get NAME",
		Short: "Print a cluster as the interface describes it, in JSON, a pool's label beside its name",
		Args:  argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			return o.raw(cmd.Context(), cmd.OutOrStdout(), http.MethodGet, args[0], "")
		},
	}
	o.namespaceFlag(get.Flags())
	outputFlag(get.Flags(), &o.output, "print as json or yaml")
	kubeconfig := &cobra.Command{
		Use:   "kubeconfig NAME",
		Short: "Print a cluster's admin kubeconfig, which needs Sys.Modify on its pool",
		Args:  argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			return o.raw(cmd.Context(), cmd.OutOrStdout(), http.MethodGet, args[0], "/kubeconfig")
		},
	}
	o.namespaceFlag(kubeconfig.Flags())

	var controlPlanes int32
	var workers []string
	scale := &cobra.Command{
		Use:   "scale NAME",
		Short: "Set a cluster's control-plane nodes or its pools' workers",
		Args:  argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			var planes *int32
			if cmd.Flags().Changed("control-planes") {
				planes = &controlPlanes
			}
			req, err := scaleRequest(planes, workers)
			if err != nil {
				return err
			}
			return o.change(cmd.Context(), cmd.OutOrStdout(), args[0], req)
		},
	}
	scale.Flags().Int32Var(&controlPlanes, "control-planes", 0, "control-plane nodes: 1, 3, 5 or 7")
	scale.Flags().StringArrayVar(&workers, workersName, nil, "a pool's workers as POOL=N, such as workers=3 for the default pool, repeated for more pools")
	o.namespaceFlag(scale.Flags())
	o.changeFlags(scale.Flags())

	var yes bool
	removal := clusterRemoval{}
	pause := o.pausedCommand("pause NAME", "Pause a cluster: nothing upgrades, renews certificates or replaces machines until it is resumed", true)
	resume := o.pausedCommand("resume NAME", "Resume a paused cluster, so that it upgrades, renews certificates and replaces machines again", false)
	deleteCmd := &cobra.Command{
		Use:   "delete NAME --yes",
		Short: "Delete a cluster, its VMs and its persistent volumes",
		Args:  argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				return errors.New("deleting a cluster cannot be undone: add --yes")
			}
			removal.Confirm = args[0]
			return o.delete(cmd.Context(), cmd.OutOrStdout(), removal)
		},
	}
	deleteCmd.Flags().BoolVar(&yes, "yes", false, "confirm the deletion, which cannot be undone")
	o.waitFlags(deleteCmd.Flags(), deleteWait)
	deleteCmd.Flags().BoolVar(&removal.DeleteEtcdSnapshots, "delete-etcd-snapshots", false, "delete its etcd snapshots on the backup volume too")
	o.namespaceFlag(deleteCmd.Flags())

	cmd.AddCommand(slices.Concat([]*cobra.Command{
		list, get, o.healthCommand(), kubeconfig, o.createCommand(), o.waitCommand(), o.backupCommand(), o.backupsCommand(), o.restoreCommand(), o.exportCommand(), o.restoreSecretsCommand(), scale, o.upgradeCommand(), o.acceptUpgradeCommand(), o.timeoutsCommand(), pause, resume, deleteCmd,
		o.poolCommand(), o.updateCommand(), o.credentialCommand(), o.gitopsCommand(), o.machineCommand(), o.etcdCommand(), o.etcdSnapshotsCommand(), o.removedEtcdSnapshotsCommand(),
	}, o.addonCommands())...)
	return cmd
}

// pausedCommand sets whether Cluster API reconciles a cluster. While it is paused nothing upgrades,
// renews certificates or replaces machines.
func (o *clusterOptions) pausedCommand(use, short string, paused bool) *cobra.Command {
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			return o.change(cmd.Context(), cmd.OutOrStdout(), args[0], map[string]any{"paused": paused})
		},
	}
	o.namespaceFlag(cmd.Flags())
	o.dryRunFlag(cmd.Flags())
	return cmd
}

func (o *clusterOptions) timeoutsCommand() *cobra.Command {
	var controlPlanes string
	var pools []string
	cmd := &cobra.Command{
		Use:   "timeouts NAME",
		Short: "Set how long a removed machine waits for its node's drain, volumes and deletion",
		Long: `Set how long a removed machine waits for its node before its deletion goes on without it.

A value is drain, detach or deletion, set to a duration such as 30m, or to 0 for never. The
drain is the eviction of the node's pods, and a pod it cannot evict is deleted with the machine. The
detach is the wait for the node's volumes. The deletion is the removal of the node's Node object.
A value left out is the cluster class's.`,
		Example: `  kubehenge cluster timeouts web --control-planes drain=30m,detach=10m --pool workers=drain=1h`,
		Args:    argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			req, err := timeoutsRequest(controlPlanes, pools)
			if err != nil {
				return err
			}
			return o.change(cmd.Context(), cmd.OutOrStdout(), args[0], req)
		},
	}
	cmd.Flags().StringVar(&controlPlanes, "control-planes", "", "the control planes' timeouts as drain=30m,detach=10m,deletion=1m")
	cmd.Flags().StringArrayVar(&pools, "pool", nil, "a pool's timeouts as POOL=drain=30m,detach=10m, repeated for more pools")
	o.namespaceFlag(cmd.Flags())
	o.changeFlags(cmd.Flags())
	return cmd
}

// etcdQuotaBounds are the etcd variable's quotaGiB limits, as the chart's schema has them.
const (
	minEtcdQuotaGiB = 2
	maxEtcdQuotaGiB = 8
)

func (o *clusterOptions) etcdCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "etcd", Short: "Set how large a cluster's etcd database may grow, or defragment it"}
	o.namespaceFlag(cmd.PersistentFlags())
	defrag := &cobra.Command{
		Use:   "defrag NAME",
		Short: "Defragment every etcd member of the cluster now, followers first, one at a time",
		Long: `Ask Kubehenge's controller to defragment every etcd member of the cluster at once, whatever the hour
and the fragmentation. Each member's reads and writes stop while it is defragmented. Without the
request the controller defragments large, fragmented members inside the cluster's upgrade window.`,
		Args: argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			path, err := o.clusterPath(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if _, err := o.call(cmd.Context(), http.MethodPost, path+"/etcd-defrag", nil); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "cluster %s: etcd defragmentation asked for\n", args[0])
			return nil
		},
	}
	var quota int
	set := &cobra.Command{
		Use:   "set NAME --quota-gib N",
		Short: "Set the size one etcd member's database may reach before etcd refuses writes",
		Args:  argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			if quota < minEtcdQuotaGiB || quota > maxEtcdQuotaGiB {
				return fmt.Errorf("--quota-gib is %d to %d, not %d", minEtcdQuotaGiB, maxEtcdQuotaGiB, quota)
			}
			return o.change(cmd.Context(), cmd.OutOrStdout(), args[0], map[string]any{variablesKey: map[string]any{"etcd": map[string]any{"quotaGiB": quota}}})
		},
	}
	set.Flags().IntVar(&quota, "quota-gib", 0, "the most one member's database may reach, in GiB: 2 to 8, lowered only while every member's database stays under 60% of it")
	_ = set.MarkFlagRequired("quota-gib")
	o.changeFlags(set.Flags())
	cmd.AddCommand(defrag, set)
	return cmd
}

const clusterNameArg = "give the cluster's name"

// listClusterUse is the usage of a list command of one cluster.
const listClusterUse = "list NAME"

// createFlags are the values of the create command's flags.
type createFlags struct {
	file, from, identity, class, version, namespace string
	bridge, storage, endpoint, gateway              string
	addresses, dns                                  []string
	withoutSecrets, yes                             bool
	grace, workers                                  int
	custom                                          *nodeCustomFlags
}

// proposalFlags go with a NAME, beside --class, --version, --namespace and --workers.
var proposalFlags = []string{"bridge", "storage", "endpoint", "addresses", "gateway", "dns"}

// clusterProposal is the interface's answer to a proposal.
type clusterProposal struct {
	Cluster   json.RawMessage    `json:"cluster"`
	Choices   []proposedChoice   `json:"choices"`
	Questions []proposedQuestion `json:"questions"`
}

type proposedChoice struct {
	Field  string `json:"field"`
	Value  string `json:"value"`
	Reason string `json:"reason"`
}

type proposedQuestion struct {
	Field    string   `json:"field"`
	Question string   `json:"question"`
	Answers  []string `json:"answers"`
}

// request is what the flags ask a proposal for.
func (f *createFlags) request(cmd *cobra.Command, name string) map[string]any {
	req := map[string]any{"name": name}
	for key, set := range map[string]string{
		"distribution": f.class, versionFlag: f.version, "namespace": f.namespace,
		"bridge": f.bridge, "storage": f.storage, "endpoint": f.endpoint, "gateway": f.gateway,
	} {
		if set != "" {
			req[key] = set
		}
	}
	for key, set := range map[string][]string{"addresses": f.addresses, "dns": f.dns} {
		if len(set) > 0 {
			req[key] = set
		}
	}
	if cmd.Flags().Changed(workersName) {
		req["workerReplicas"] = f.workers
	}
	return req
}

// createNamed asks the interface to propose the cluster NAME and the flags describe, prints what
// was chosen and creates it, unless a question is left.
func (o *clusterOptions) createNamed(cmd *cobra.Command, name string, f *createFlags) error {
	if f.file != "" || f.from != "" {
		return errors.New("give a name, or the request with -f, or an exported spec with --from, not more than one")
	}
	req := f.request(cmd, name)
	body, err := o.call(cmd.Context(), http.MethodPost, "/api/clusters/proposal", req)
	if err != nil {
		return err
	}
	var proposed clusterProposal
	if err = json.Unmarshal(body, &proposed); err != nil {
		return fmt.Errorf("reading the proposal: %w", err)
	}
	out := cmd.OutOrStdout()
	for _, c := range proposed.Choices {
		_, _ = fmt.Fprintf(out, "%s: %s (%s)\n", c.Field, c.Value, c.Reason)
	}
	if len(proposed.Questions) > 0 {
		var open strings.Builder
		for _, q := range proposed.Questions {
			flag := ""
			if cmd.Flags().Lookup(q.Field) != nil {
				flag = "--" + q.Field + ": "
			}
			_, _ = fmt.Fprintf(&open, "\n%s%s", flag, q.Question)
			if len(q.Answers) > 0 {
				_, _ = fmt.Fprintf(&open, " (%s)", strings.Join(q.Answers, ", "))
			}
		}
		return fmt.Errorf("not created, left to answer:%s", open.String())
	}
	return o.created(cmd.Context(), out, "/api/clusters", proposed.Cluster)
}

// createFromFile creates the cluster a request file (-f) or an exported spec (--from) describes.
func (o *clusterOptions) createFromFile(cmd *cobra.Command, f *createFlags) error {
	if f.class != "" || f.version != "" || f.namespace != "" || cmd.Flags().Changed(workersName) {
		return errors.New("--class, --version, --namespace and --workers go with a NAME")
	}
	if slices.ContainsFunc(proposalFlags, cmd.Flags().Changed) {
		return fmt.Errorf("--%s go with a NAME", strings.Join(proposalFlags, ", --"))
	}
	if (f.file == "") == (f.from == "") {
		return errors.New("give a name, the request with -f, or an exported spec with --from")
	}
	if f.from != "" {
		// An exported spec is created as it was saved, so that it matches what was backed up.
		if cmd.Flags().Changed(graceFlag) || f.custom.any() {
			return fmt.Errorf("--%s and the node customisation flags belong to -f", graceFlag)
		}
		return o.createFromSpec(cmd, f)
	}
	if f.identity != "" || f.withoutSecrets || f.yes {
		return errors.New("--identity, --without-secrets and --yes belong to --from")
	}
	var set *int
	if cmd.Flags().Changed(graceFlag) {
		set = &f.grace
	}
	return o.create(cmd.Context(), cmd.OutOrStdout(), f.file, set, f.custom)
}

func (o *clusterOptions) createCommand() *cobra.Command {
	f := &createFlags{custom: &nodeCustomFlags{}}
	create := &cobra.Command{
		Use:   "create (NAME | -f FILE | --from FILE)",
		Short: "Create a cluster from the interface's create request, or from an exported spec",
		Long: `Create a cluster from the interface's create request, in JSON or YAML.

The request is what the interface's wizard sends: name, class, version, controlPlaneReplicas,
workerReplicas, variables and namespace. The namespace is one the interface manages, or a new one, which is made.
The request is checked as the wizard's request is. The variables are the class's own, the ones its ClusterClass lists. The
wizard's "Copy as YAML" button on the last step writes a complete file to start from. The
smallest request is: name: web, class: talos, controlPlaneReplicas: 1, workerReplicas: 2.

With a NAME and no file, --class names the distribution, and the interface proposes the rest as the
wizard's defaults do. What it chose is printed. Where it cannot choose, the command stops and names
the flag that answers: --version, --bridge, --storage, --endpoint, --addresses, --gateway or --dns.

With -f, --` + graceFlag + ` sets hostOutageGraceMinutes over the file's value. The --node-*,
--kubelet-arg, --apiserver-arg, --controller-manager-arg, --scheduler-arg and --audit-* flags set the
cluster variable nodeCustomisation. They add to the lists in the file, and replace its audit policy
and audit webhook.

--from takes a spec saved by "kubehenge cluster export", or found in the backup target under
clusters/<namespace>.<name>/cluster.yaml, and creates the cluster it describes. The same checks apply.
The spec's Secrets are opened with the appliance's recovery key and made too. One that cannot be
opened is named before the cluster is created, with what follows, and the command asks whether to
go on. --yes goes on without asking. One that may not be made is left out and named.

--identity takes an age identity file that opens the Secrets sealed to one of the extra recipients
set in the backup settings. It opens them on this machine, so a new appliance needs no recovery key.`,
		Example: `  kubehenge cluster create web --class talos --workers 2
  kubehenge cluster create web --class talos --namespace team-a
  kubehenge cluster create web --class talos --storage local-lvm --bridge vmbr0
  kubehenge cluster create -f web.yaml
  kubehenge cluster create -f - --host-outage-grace-minutes 60 < web.yaml
  kubehenge cluster create --from web-export.yaml`,
		Args: argsSay(cobra.MaximumNArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				return o.createNamed(cmd, args[0], f)
			}
			return o.createFromFile(cmd, f)
		},
	}
	f.custom.register(create.Flags())
	o.waitFlags(create.Flags(), createWait)
	create.Flags().StringVar(&f.class, "class", "", "with a NAME, the distribution: talos, kubeadm, rke2 or k3s")
	create.Flags().StringVar(&f.version, versionFlag, "", "with a NAME, the Kubernetes version")
	create.Flags().IntVar(&f.workers, workersName, 0, "with a NAME, the number of workers")
	create.Flags().StringVar(&f.namespace, "namespace", "", "with a NAME, the namespace the cluster goes to: one the interface manages, or a new one, which is made")
	create.Flags().StringVar(&f.bridge, "bridge", "", "with a NAME, the network bridge")
	create.Flags().StringVar(&f.storage, "storage", "", "with a NAME, the storage for the VM disks")
	create.Flags().StringVar(&f.endpoint, "endpoint", "", "with a NAME, the Kubernetes API address")
	create.Flags().StringSliceVar(&f.addresses, "addresses", nil, "with a NAME, the node addresses, such as 192.0.2.10-192.0.2.19")
	create.Flags().StringVar(&f.gateway, "gateway", "", "with a NAME, the nodes' gateway as ADDRESS/PREFIX")
	create.Flags().StringSliceVar(&f.dns, "dns", nil, "with a NAME, the DNS servers")
	create.Flags().IntVar(&f.grace, graceFlag, 0, graceHelp())
	create.Flags().StringVarP(&f.file, "filename", "f", "", "the create request, or - for standard input")
	create.Flags().StringVar(&f.from, "from", "", "an exported cluster spec, or - for standard input")
	create.Flags().StringVar(&f.identity, "identity", "", "with --from, an age identity file that opens the spec's Secrets offline")
	create.Flags().BoolVar(&f.yes, "yes", false, "with --from, create without asking where Secrets cannot be restored")
	create.Flags().BoolVar(&f.withoutSecrets, "without-secrets", false, "with --from, go on where the spec's Secrets cannot be restored")
	_ = create.Flags().MarkDeprecated("without-secrets", "a create now goes on and names what it leaves out")
	return create
}

// namespaceFlag adds -n to a command that finds a cluster by its name. The others either list
// every namespace or, as create, take the namespace in the request.
func (o *clusterOptions) namespaceFlag(f *pflag.FlagSet) {
	f.StringVarP(&o.namespace, "namespace", "n", "", "the cluster's namespace, needed only when clusters in two namespaces share the name")
}

// machineAction is one of what a machine's row offers in the interface.
type machineAction struct {
	use, short, method, tail, done string
	// undoable is false for an action that takes the machine's VM and disks, which asks for --yes.
	undoable bool
	// forget is set for the action that lets go of a machine being deleted. Its request names the machine.
	forget bool
}

var machineActions = []machineAction{
	{"replace", "Delete the machine's VM and disks and have a new one made in its place", http.MethodPut, "/replacement", "replacing", false, false},
	{"keep", "Cancel a replacement that has not started", http.MethodDelete, "/replacement", "kept", true, false},
	{"delete", "Drain and delete a worker, its pool shrinking by one", http.MethodDelete, "", "deleting", false, false},
	{"cordon", "Stop new pods on the machine's node", http.MethodPut, "/cordon", "cordoned", true, false},
	{"uncordon", "Allow new pods on the machine's node again", http.MethodDelete, "/cordon", "uncordoned", true, false},
	{"reboot", "Shut the machine's VM down and start it again, which needs VM.PowerMgmt", http.MethodPost, "/reboot", "rebooting", true, false},
	{"forget", "Let go of a machine stuck deleting without destroying its VM, which needs Sys.Modify", http.MethodPut, "/forgotten", "asked to be forgotten", false, true},
}

// forgetBody names the machine in the request that asks to forget it, and is empty for the others.
func forgetBody(a *machineAction, machine string) any {
	if !a.forget {
		return nil
	}
	return map[string]string{confirmField: machine}
}

func (o *clusterOptions) machineCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "machine", Short: `Act on one of a cluster's machines, by its name in "kubehenge cluster get"`}
	o.namespaceFlag(cmd.PersistentFlags())
	for _, a := range machineActions {
		var yes bool
		sub := &cobra.Command{
			Use:   a.use + " NAME MACHINE",
			Short: a.short,
			Args:  argsSay(cobra.ExactArgs(2), "give the cluster's name and the machine's"),
			RunE: func(cmd *cobra.Command, args []string) error {
				if !a.undoable && !yes {
					if a.forget {
						return errors.New("forget leaves the machine's VM in Proxmox VE to be removed by hand: add --yes")
					}
					return fmt.Errorf("%s deletes the machine's VM and disks: add --yes", a.use)
				}
				path, err := o.clusterPath(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				if _, err := o.call(cmd.Context(), a.method, path+"/machines/"+url.PathEscape(args[1])+a.tail, forgetBody(&a, args[1])); err != nil {
					return err
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "machine %s %s\n", args[1], a.done)
				return nil
			},
		}
		if a.forget {
			sub.Flags().BoolVar(&yes, "yes", false, "confirm that the machine's VM may stay in Proxmox VE unmanaged")
		} else if !a.undoable {
			sub.Flags().BoolVar(&yes, "yes", false, "confirm that "+a.use+" may take the machine's VM and disks")
		}
		cmd.AddCommand(sub)
	}
	cmd.AddCommand(o.bootLogCommand())
	return cmd
}

// listedCluster is what list shows of the interface's description of a cluster.
type listedCluster struct {
	Namespace    string `json:"namespace"`
	Name         string `json:"name"`
	Distribution string `json:"distribution"`
	Version      string `json:"version"`
	// Running is the version the nodes run while an upgrade to Version is under way.
	Running      string            `json:"running"`
	Hosts        []string          `json:"hosts"`
	Phase        string            `json:"phase"`
	Available    bool              `json:"available"`
	Deleting     bool              `json:"deleting"`
	ControlPlane replicas          `json:"controlPlane"`
	Workers      replicas          `json:"workers"`
	Conditions   []listedCondition `json:"conditions"`
	// ControllerError, Machines and Talos are what the interface shows as failed, read by the waits.
	ControllerError string          `json:"controllerError"`
	Machines        []listedMachine `json:"machines"`
	Talos           *listedTalos    `json:"talos"`
	Deletion        *listedDeletion `json:"deletion"`
	// Verdict is the interface's verdict on the cluster's health, read beside the list.
	Verdict string `json:"-"`
	// Reason is the worst item the interface's health page found, as the fleet words it.
	Reason string `json:"-"`
}

type listedDeletion struct {
	Waiting []provisioner.DeletionWait `json:"waiting"`
}

// verdictWords are the words the interface gives a provisioned cluster by its health verdict.
var verdictWords = map[string]string{"degraded": "Degraded", verdictUnreachable: "Unreachable", "changing": "Updating"}

const conditionTrue = "True"

// phaseWords are the interface's words for the phases Cluster API names otherwise.
var phaseWords = map[string]string{"Provisioned": "Available", "Provisioning": "Creating"}

// upgrading tells whether the cluster is being upgraded, which the interface calls Upgrading.
func (c *listedCluster) upgrading() bool {
	return slices.ContainsFunc(c.Conditions, func(l listedCondition) bool {
		return l.Type == topologyReconciled && l.Status != conditionTrue && l.Reason == "ClusterUpgrading"
	})
}

// versionWord is the version, and while an upgrade is under way the one the nodes run, then the one
// they go to.
func (c *listedCluster) versionWord() string {
	if c.Running == "" || c.Running == c.Version {
		return c.Version
	}
	return c.Running + " -> " + c.Version
}

// word is the cluster's phase in the interface's words, or what its health says where the phase shows
// nothing wrong.
func (c *listedCluster) word() string {
	if c.Phase == "Provisioned" {
		if c.upgrading() {
			return "Upgrading"
		}
		if w, ok := verdictWords[c.Verdict]; ok {
			return w
		}
	}
	if w, ok := phaseWords[c.Phase]; ok {
		return w
	}
	return c.Phase
}

type listedCondition struct {
	Type    string `json:"type"`
	Status  string `json:"status"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

// status is the cluster's phase or health word, and the reason its upgrade is held where it is. A firewall that
// filters nothing is said beside it, since it holds nothing up.
func (c *listedCluster) status() string {
	held := func(kind string) *listedCondition {
		for i := range c.Conditions {
			if c.Conditions[i].Type == kind && c.Conditions[i].Status == conditionTrue {
				return &c.Conditions[i]
			}
		}
		return nil
	}
	if i := slices.IndexFunc(c.Conditions, func(l listedCondition) bool { return l.Type == provisioner.FirewallInactiveCondition }); i >= 0 {
		said := map[string]string{"True": ", firewall inactive (datacenter firewall off)", "Unknown": ", firewall state unknown"}[c.Conditions[i].Status]
		phase := *c
		phase.Conditions = slices.Delete(slices.Clone(c.Conditions), i, i+1)
		return phase.status() + said
	}
	switch {
	case c.pausedDeletion() != "":
		return c.word() + ", paused"
	case held(provisioner.UpgradeHeldCondition) != nil:
		return fmt.Sprintf("%s, upgrade held (%s)", c.word(), held(provisioner.UpgradeHeldCondition).Reason)
	case held(provisioner.NodeImageHeldCondition) != nil:
		return fmt.Sprintf("%s, node image refresh held (%s)", c.word(), held(provisioner.NodeImageHeldCondition).Reason)
	case held(provisioner.TemplateMissingCondition) != nil:
		return fmt.Sprintf("%s, machine changes wait for template (%s)", c.word(), strings.ToLower(held(provisioner.TemplateMissingCondition).Reason))
	case held(provisioner.TemplateNodeDownCondition) != nil:
		return c.word() + ", template node down"
	}
	return c.word()
}

// pausedDeletion is why a deletion waits on a paused cluster, or "".
func (c *listedCluster) pausedDeletion() string {
	if c.Deletion == nil {
		return ""
	}
	for _, w := range c.Deletion.Waiting {
		if strings.HasPrefix(w.Reason, provisioner.PausedDeletion) {
			return w.Reason
		}
	}
	return ""
}

type replicas struct {
	Desired   int32 `json:"desired"`
	Ready     int32 `json:"ready"`
	Available int32 `json:"available"`
	UpToDate  int32 `json:"upToDate"`
}

type listedTalos struct {
	Failed string `json:"failed"`
}

type listedMachine struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Phase   string `json:"phase"`
	Ready   bool   `json:"ready"`
	Waiting string `json:"waiting"`
}

const (
	outputJSON = "json"
	outputYAML = "yaml"
)

func (o *clusterOptions) list(ctx context.Context, out io.Writer) error {
	body, err := o.call(ctx, http.MethodGet, "/api/clusters", nil)
	if err != nil {
		return err
	}
	if o.output != "" && o.node == "" {
		return o.writeClusters(out, body, nil)
	}
	var clusters []listedCluster
	if err := json.Unmarshal(body, &clusters); err != nil {
		return fmt.Errorf("reading the clusters: %w", err)
	}
	if o.node != "" {
		clusters = slices.DeleteFunc(clusters, func(c listedCluster) bool { return !slices.Contains(c.Hosts, o.node) })
	}
	if o.output != "" {
		return o.writeClusters(out, body, clusters)
	}
	o.addVerdicts(ctx, clusters)
	w := tabwriter.NewWriter(out, 0, 0, columnGap, ' ', 0)
	_, _ = fmt.Fprintln(w, "NAMESPACE\tNAME\tDISTRIBUTION\tVERSION\tSTATUS\tCONTROL PLANES\tWORKERS\tNODES\tREASON")
	for i := range clusters {
		c := &clusters[i]
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%d/%d\t%d/%d\t%s\t%s\n", c.Namespace, c.Name, c.Distribution, c.versionWord(), c.status(),
			c.ControlPlane.Ready, c.ControlPlane.Desired, c.Workers.Ready, c.Workers.Desired, cmp.Or(strings.Join(c.Hosts, ","), "-"), cmp.Or(c.Reason, "-"))
	}
	if err := w.Flush(); err != nil {
		return fmt.Errorf("writing the clusters: %w", err)
	}
	return nil
}

// writeClusters prints the interface's answer as JSON or YAML. With --node it prints only the clusters
// kept, so that a script gets what a person sees.
func (o *clusterOptions) writeClusters(out io.Writer, body []byte, kept []listedCluster) error {
	if o.node != "" {
		var all []json.RawMessage
		if err := json.Unmarshal(body, &all); err != nil {
			return fmt.Errorf("reading the clusters: %w", err)
		}
		picked := []json.RawMessage{}
		for _, raw := range all {
			var c listedCluster
			if json.Unmarshal(raw, &c) == nil && slices.ContainsFunc(kept, func(k listedCluster) bool { return k.Namespace == c.Namespace && k.Name == c.Name }) {
				picked = append(picked, raw)
			}
		}
		var err error
		if body, err = json.Marshal(picked); err != nil {
			return fmt.Errorf("writing the clusters: %w", err)
		}
	}
	if o.output == outputYAML {
		doc, err := yaml.JSONToYAML(body)
		if err != nil {
			return fmt.Errorf("writing the clusters as YAML: %w", err)
		}
		_, err = out.Write(doc)
		return writeErr(err)
	}
	return writeIndented(out, body)
}

// fleetEntry is how the interface's fleet health lists one cluster.
type fleetEntry struct {
	Namespace string      `json:"namespace"`
	Name      string      `json:"name"`
	Verdict   string      `json:"verdict"`
	Attention []fleetItem `json:"attention"`
	More      int         `json:"more"`
}

type fleetItem struct {
	Section string `json:"section"`
	What    string `json:"what"`
}

// fleetReason is the reason the fleet shows for a cluster: its worst item and how many more there are.
// A workload's pods say nothing of the cluster itself, so they are left out as there.
func fleetReason(verdict string, attention []fleetItem, more int) string {
	if verdict == verdictUnreachable {
		return "API server unreachable"
	}
	items := slices.DeleteFunc(slices.Clone(attention), func(i fleetItem) bool { return i.Section == "pods" })
	if len(items) == 0 {
		return ""
	}
	if others := len(items) - 1 + more; others > 0 {
		return fmt.Sprintf("%s and %d more", items[0].What, others)
	}
	return items[0].What
}

// addVerdicts gives each cluster the verdict the interface shows for it. A list that cannot be read
// leaves the phases standing.
func (o *clusterOptions) addVerdicts(ctx context.Context, clusters []listedCluster) {
	body, err := o.call(ctx, http.MethodGet, "/api/fleet/health", nil)
	if err != nil {
		return
	}
	var found []fleetEntry
	if json.Unmarshal(body, &found) != nil {
		return
	}
	for i := range clusters {
		for _, f := range found {
			if f.Namespace == clusters[i].Namespace && f.Name == clusters[i].Name {
				clusters[i].Verdict = f.Verdict
				clusters[i].Reason = fleetReason(f.Verdict, f.Attention, f.More)
			}
		}
	}
}

// raw prints the interface's answer about the cluster named, JSON indented and anything else as it is.
// writeBody writes the interface's JSON answer indented, or as YAML for --output yaml.
func (o *clusterOptions) writeBody(out io.Writer, body []byte) error {
	if o.output == outputYAML {
		doc, err := yaml.JSONToYAML(body)
		if err != nil {
			return fmt.Errorf("writing the answer as YAML: %w", err)
		}
		_, err = out.Write(doc)
		return writeErr(err)
	}
	return writeIndented(out, body)
}

func (o *clusterOptions) raw(ctx context.Context, out io.Writer, method, name, tail string) error {
	path, err := o.clusterPath(ctx, name)
	if err != nil {
		return err
	}
	body, err := o.call(ctx, method, path+tail, nil)
	if err != nil {
		return err
	}
	if json.Valid(body) {
		return o.writeBody(out, body)
	}
	if _, err := out.Write(body); err != nil {
		return fmt.Errorf("writing the answer: %w", err)
	}
	return nil
}

func (o *clusterOptions) exportCommand() *cobra.Command {
	var file string
	cmd := &cobra.Command{
		Use:   "export NAME",
		Short: "Print a cluster's spec as the backup target keeps it, without Secrets' values",
		Args:  argsSay(cobra.ExactArgs(1), clusterNameArg),
		RunE: func(cmd *cobra.Command, args []string) error {
			return o.export(cmd.Context(), cmd.OutOrStdout(), args[0], file)
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "save the spec to this file")
	o.namespaceFlag(cmd.Flags())
	return cmd
}

// export saves a cluster's spec, as the backup target keeps it, to a file or the output.
func (o *clusterOptions) export(ctx context.Context, out io.Writer, name, file string) error {
	path, err := o.clusterPath(ctx, name)
	if err != nil {
		return err
	}
	body, err := o.call(ctx, http.MethodGet, path+"/spec", nil)
	if err != nil {
		return err
	}
	state, count := provisioner.SpecSecretsState(body)
	if file == "" {
		_, err = out.Write(body) // Its first line says whether the Secrets are in it.
		return err               //nolint:wrapcheck // the writer's own error
	}
	if err := os.WriteFile(file, body, privateFileMode); err != nil {
		return fmt.Errorf("saving the spec: %w", err)
	}
	_, _ = fmt.Fprintln(out, "spec saved to "+file+". "+secretsNote(state, count))
	return nil
}

func (o *clusterOptions) restoreSecretsCommand() *cobra.Command {
	var file, identity string
	var earlier bool
	cmd := &cobra.Command{
		Use:   "restore-secrets --from FILE",
		Short: "Put a cluster's missing Secrets back from its exported spec",
		Long: `Put back the Secrets an existing cluster has lost, from its exported spec.

The missing Secrets of the spec are made, and keys that are empty or damaged are put back. Every
other Secret stays, and the cluster is not changed. It takes VM.Allocate on the cluster's pool.

The Secrets are opened with the appliance's recovery key. --identity takes an age identity file that
opens those sealed to one of the extra recipients set in the backup settings, on this machine.`,
		Example: `  kubehenge cluster restore-secrets --from web-export.yaml`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.restoreSecrets(cmd.Context(), cmd.OutOrStdout(), file, identity, earlier)
		},
	}
	cmd.Flags().StringVar(&file, "from", "", "the exported spec")
	cmd.Flags().StringVar(&identity, "identity", "", "an age identity file that opens the Secrets")
	cmd.Flags().BoolVar(&earlier, "earlier", false, "restore from the spec of an earlier cluster of this name")
	_ = cmd.MarkFlagRequired("from")
	return cmd
}

// restoreSecrets sends a saved spec to the cluster it names, which restores what is missing.
func (o *clusterOptions) restoreSecrets(ctx context.Context, out io.Writer, file, identityFile string, earlier bool) error {
	raw, err := readInput(file)
	if err != nil {
		return err
	}
	spec, err := provisioner.ParseClusterSpec(raw)
	if err != nil {
		return fmt.Errorf("reading the spec: %w", err)
	}
	request := map[string]any{"spec": string(raw), "earlier": earlier}
	if identityFile != "" {
		request["opened"], err = openWithIdentity(raw, identityFile)
		if err != nil {
			return err
		}
	}
	body, err := o.call(ctx, http.MethodPost, clusterAPIPath(spec.Namespace, spec.Name)+"/secrets", request)
	if err != nil {
		return err
	}
	return o.writeBody(out, body)
}

// secretsNote says whether a saved spec holds its Secrets' values.
func secretsNote(state string, count int) string {
	switch state {
	case provisioner.SpecSecretsSealed:
		return fmt.Sprintf("Its %d Secrets are included, sealed with the appliance's recovery key.", count)
	case provisioner.SpecSecretsNone:
		return "It has no Secrets."
	default:
		return fmt.Sprintf("Its %d Secrets are not included. A cluster created from it lacks them.", count)
	}
}

// readInput reads the file the user names, or standard input for "-".
func readInput(file string) ([]byte, error) {
	if file == "-" {
		raw, err := io.ReadAll(os.Stdin)
		if err != nil {
			return nil, fmt.Errorf("reading standard input: %w", err)
		}
		return raw, nil
	}
	raw, err := os.ReadFile(filepath.Clean(file))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", file, err)
	}
	return raw, nil
}

// create makes a cluster from the wizard's request in file, with the host outage grace and the
// node customisation the flags set over it.
func (o *clusterOptions) create(ctx context.Context, out io.Writer, file string, grace *int, custom *nodeCustomFlags) error {
	raw, err := readInput(file)
	if err != nil {
		return err
	}
	req, err := yaml.YAMLToJSON(raw)
	if err != nil {
		return fmt.Errorf("the create request is neither JSON nor YAML: %w", err)
	}
	if grace != nil {
		if req, err = withGrace(req, *grace); err != nil {
			return err
		}
	}
	if custom.any() {
		value, valueErr := custom.value()
		if valueErr != nil {
			return valueErr
		}
		if req, err = mergeNodeCustomisation(req, value); err != nil {
			return err
		}
	}
	return o.created(ctx, out, "/api/clusters", json.RawMessage(req))
}

// createFromSpec makes a cluster from a spec saved by export. The interface checks it as it checks
// the wizard's request, and names first what it would leave out.
func (o *clusterOptions) createFromSpec(cmd *cobra.Command, f *createFlags) error {
	ctx, out := cmd.Context(), cmd.OutOrStdout()
	raw, err := readInput(f.from)
	if err != nil {
		return err
	}
	request := map[string]any{"spec": string(raw), "withoutSecrets": f.withoutSecrets}
	if f.identity != "" {
		opened, openErr := openWithIdentity(raw, f.identity)
		if openErr != nil {
			return openErr
		}
		request["opened"] = opened
	}
	body, err := o.call(ctx, http.MethodPost, "/api/cluster-specs?dryRun="+metav1.DryRunAll, request)
	if err != nil {
		return err
	}
	var check struct {
		Skipped []string `json:"skipped"`
	}
	if err = json.Unmarshal(body, &check); err != nil {
		return fmt.Errorf("reading the interface's answer: %w", err)
	}
	if len(check.Skipped) > 0 {
		for _, name := range check.Skipped {
			_, _ = fmt.Fprintf(out, "not restored: %s\n", name)
		}
		// --without-secrets was this consent before --yes.
		if !f.yes && !f.withoutSecrets && !confirmedWith(cmd.InOrStdin(), out, "Create the cluster without them? [y/N] ") {
			return errors.New("no cluster was created: add --yes to go ahead")
		}
	}
	return o.created(ctx, out, "/api/cluster-specs", request, check.Skipped...)
}

// openWithIdentity opens the spec's Secrets on this machine with an identity file, so that the
// private key never leaves it. A Secret the file's keys cannot open is left for the appliance's own
// key.
func openWithIdentity(spec []byte, identityFile string) ([]map[string]any, error) {
	f, err := os.Open(identityFile) //nolint:gosec // the file the administrator named
	if err != nil {
		return nil, fmt.Errorf("reading the identity file: %w", err)
	}
	defer func() { _ = f.Close() }()
	ids, err := appliance.ParseSpecIdentities(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", identityFile, err)
	}
	secrets, err := provisioner.ParseSpecSecrets(spec)
	if err != nil {
		return nil, fmt.Errorf("reading the spec: %w", err)
	}
	opened := make([]map[string]any, 0, len(secrets))
	for i := range secrets {
		sp := &secrets[i]
		if sp.Sealed == "" {
			continue
		}
		plain, err := appliance.OpenSealedSecret(sp.Sealed, ids...)
		if errors.Is(err, appliance.ErrWrongSpecKey) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("secret %s/%s: %w", sp.Namespace, sp.Name, err)
		}
		// Who holds a key of the spec may open it under any name.
		data, _, err := sp.OpenedData("", plain)
		if err != nil {
			return nil, fmt.Errorf("secret %s/%s: %w", sp.Namespace, sp.Name, err)
		}
		opened = append(opened, map[string]any{"namespace": sp.Namespace, "name": sp.Name, "data": data})
	}
	return opened, nil
}

func (o *clusterOptions) created(ctx context.Context, out io.Writer, path string, request any, shown ...string) error {
	if err := o.creatable(ctx); err != nil {
		return err
	}
	body, err := o.call(ctx, http.MethodPost, path, request)
	if err != nil {
		return err
	}
	o.sayWarnings(body, nil)
	var left struct {
		Skipped []string `json:"skipped"`
	}
	if json.Unmarshal(body, &left) == nil {
		for _, name := range left.Skipped {
			if !slices.Contains(shown, name) {
				_, _ = fmt.Fprintf(out, "not restored: %s\n", name)
			}
		}
	}
	var made listedCluster
	if err = json.Unmarshal(body, &made); err != nil || made.Name == "" {
		_, _ = fmt.Fprintln(out, "cluster created")
		return nil //nolint:nilerr // the cluster was created; only its description did not read.
	}
	_, _ = fmt.Fprintf(out, "cluster %s/%s created\n", made.Namespace, made.Name)
	return o.await(ctx, made.Name, clusterAPIPath(made.Namespace, made.Name), goalCreated)
}

// scaleRequest is the interface's change for scale's flags.
func scaleRequest(controlPlanes *int32, workers []string) (map[string]any, error) {
	req := map[string]any{}
	if controlPlanes != nil {
		req["controlPlaneReplicas"] = *controlPlanes
	}
	if len(workers) > 0 {
		pools := map[string]int32{}
		for _, w := range workers {
			pool, n, ok := strings.Cut(w, "=")
			count, err := strconv.ParseInt(n, 10, 32)
			if !ok || pool == "" || err != nil {
				return nil, fmt.Errorf("--workers %q: give POOL=N, such as workers=3", w)
			}
			pools[pool] = int32(count)
		}
		req["workerPools"] = pools
	}
	if len(req) == 0 {
		return nil, errors.New("give --control-planes, --workers or both")
	}
	return req, nil
}

// timeoutKeys are the names timeouts takes, and the field of the interface's request each sets.
var timeoutKeys = map[string]string{
	"drain": "nodeDrainTimeoutSeconds", "detach": "nodeVolumeDetachTimeoutSeconds", "deletion": "nodeDeletionTimeoutSeconds",
}

// timeoutValues reads "drain=30m,detach=10m" as the interface's timeouts in seconds.
func timeoutValues(spec string) (map[string]int64, error) {
	out := map[string]int64{}
	for part := range strings.SplitSeq(spec, ",") {
		key, value, ok := strings.Cut(part, "=")
		field := timeoutKeys[key]
		if !ok || field == "" {
			return nil, fmt.Errorf("timeouts %q: give drain, detach or deletion as NAME=30m", spec)
		}
		d, err := time.ParseDuration(value)
		if value == "0" {
			d, err = 0, nil
		}
		if err != nil || d < 0 {
			return nil, fmt.Errorf("timeouts %q: %q is not a duration such as 30m, or 0 for never", spec, value)
		}
		// The interface counts whole seconds, where 0 means never.
		if d > 0 && d < time.Second {
			return nil, fmt.Errorf("timeouts %q: %q is under a second. Give at least 1s, or 0 for never", spec, value)
		}
		out[field] = int64(d / time.Second)
	}
	return out, nil
}

// graceFlag is the flag for the cluster variable hostOutageGraceMinutes. The interface and the
// webhook check the value too, so a bad one is refused before a request goes out and again there.
const graceFlag = "host-outage-grace-minutes"

// variablesKey is the field of a request body that holds the cluster's variables.
const variablesKey = "variables"

// requestVariables are the variables of a request body, an empty set put in when it has none.
func requestVariables(req map[string]any) map[string]any {
	vars, ok := req[variablesKey].(map[string]any)
	if !ok {
		vars = map[string]any{}
		req[variablesKey] = vars
	}
	return vars
}

func graceHelp() string {
	return fmt.Sprintf("minutes to wait for a host that is offline or in maintenance before replacing its machines: 0 waits for the host, otherwise %d to %d (default %d)",
		provisioner.MinHostOutageGraceMinutes, provisioner.MaxHostOutageGraceMinutes, provisioner.DefaultHostOutageGraceMinutes)
}

func checkGrace(minutes int) error {
	if minutes != 0 && (minutes < provisioner.MinHostOutageGraceMinutes || minutes > provisioner.MaxHostOutageGraceMinutes) {
		return fmt.Errorf("--%s %d: give 0, or %d to %d", graceFlag, minutes,
			provisioner.MinHostOutageGraceMinutes, provisioner.MaxHostOutageGraceMinutes)
	}
	return nil
}

// withGrace sets the host outage grace in a create request, over the file's own value.
func withGrace(request []byte, minutes int) ([]byte, error) {
	if err := checkGrace(minutes); err != nil {
		return nil, err
	}
	req := map[string]any{}
	if err := json.Unmarshal(request, &req); err != nil {
		return nil, fmt.Errorf("the create request is not an object: %w", err)
	}
	requestVariables(req)[provisioner.HostOutageGraceVariable] = minutes
	out, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("writing the create request: %w", err)
	}
	return out, nil
}

// timeoutsRequest is the interface's change for timeouts' flags.
func timeoutsRequest(controlPlanes string, pools []string) (map[string]any, error) {
	req := map[string]any{}
	if controlPlanes != "" {
		t, err := timeoutValues(controlPlanes)
		if err != nil {
			return nil, err
		}
		req["controlPlaneTimeouts"] = t
	}
	if len(pools) > 0 {
		changes := map[string]any{}
		for _, p := range pools {
			pool, spec, ok := strings.Cut(p, "=")
			if !ok || pool == "" {
				return nil, fmt.Errorf("--pool %q: give POOL=drain=30m, such as workers=drain=30m,detach=10m for the default pool", p)
			}
			t, err := timeoutValues(spec)
			if err != nil {
				return nil, err
			}
			changes[pool] = map[string]any{"timeouts": t}
		}
		req["pools"] = changes
	}
	if len(req) == 0 {
		return nil, errors.New("give --control-planes, --pool or both")
	}
	return req, nil
}

// changeAction is the interface's name for what a change does, by which of its settings it carries.
func changeAction(req map[string]any) string {
	switch paused, ok := req["paused"].(bool); {
	case ok && paused:
		return "pause"
	case ok:
		return "resume"
	}
	return "scale"
}

// actionWords are the actions whose key is not how a person says them.
var actionWords = map[string]string{"backUp": "back up", "etcdSnapshot": "take a snapshot", "etcdRestore": "restore etcd"}

// available refuses an action the interface says cannot start now, with its reason, before anything
// is asked or sent: the same reason the interface shows beside the action. The backups' own view is
// asked as well for the actions Velero's answering decides.
func (o *clusterOptions) available(ctx context.Context, path, action string) error {
	views := []string{path}
	if action == "backUp" || action == actionRestore {
		views = append(views, path+"/backups")
	}
	for _, view := range views {
		body, err := o.call(ctx, http.MethodGet, view, nil)
		if err != nil {
			continue
		}
		var v struct {
			Blocked map[string]struct {
				Why string `json:"why"`
			} `json:"blocked"`
		}
		if json.Unmarshal(body, &v) != nil {
			continue
		}
		if b, blocked := v.Blocked[action]; blocked {
			return fmt.Errorf("cannot %s now: %s", cmp.Or(actionWords[action], action), strings.ToLower(b.Why))
		}
	}
	return nil
}

// creatable refuses a new cluster that the interface says cannot be made now, as it does on its
// create form: the management cluster is busy, no node answers, or no class has a VM template.
func (o *clusterOptions) creatable(ctx context.Context) error {
	body, err := o.call(ctx, http.MethodGet, "/api/classes", nil)
	if err != nil {
		return nil //nolint:nilerr // the create itself reports what the interface refuses.
	}
	var classes []struct {
		Blocked map[string]struct {
			Why string `json:"why"`
		} `json:"blocked"`
	}
	if err = json.Unmarshal(body, &classes); err != nil {
		classes = nil
	}
	if len(classes) == 0 {
		return nil
	}
	why := ""
	for _, class := range classes {
		b, blocked := class.Blocked["create"]
		if !blocked {
			return nil
		}
		why = b.Why
	}
	return fmt.Errorf("cannot create a cluster now: %s", strings.ToLower(why))
}

func (o *clusterOptions) change(ctx context.Context, out io.Writer, name string, req map[string]any) error {
	path, err := o.clusterPath(ctx, name)
	if err != nil {
		return err
	}
	if err = o.available(ctx, path, changeAction(req)); err != nil {
		return err
	}
	paused := false
	if _, resuming := req["paused"]; !resuming && !o.dryRun {
		paused = o.warnIfPaused(ctx, path, name)
	}
	o.renamePools(ctx, path, req)
	if o.dryRun {
		return o.showPlan(ctx, out, path, name, req)
	}
	var said []string
	if paused {
		said = []string{ui.PausedWarning}
	}
	said = o.warnOf(ctx, path, req, said)
	body, err := o.call(ctx, http.MethodPatch, path, req)
	if err != nil {
		return err
	}
	o.sayWarnings(body, said)
	_, _ = fmt.Fprintf(out, "cluster %s changed\n", name)
	if _, held := req["paused"]; held {
		return nil
	}
	if paused {
		_, _ = fmt.Fprintf(out, "It takes effect when cluster %s is resumed\n", name)
		return nil
	}
	return o.await(ctx, name, path, goalChanged)
}

// warnIfPaused says what the interface says of a change to a paused cluster, which Cluster API leaves
// undone until it is resumed, and reports whether it is paused. The change is still made, as in the
// interface.
func (o *clusterOptions) warnIfPaused(ctx context.Context, path, name string) bool {
	body, err := o.call(ctx, http.MethodGet, path, nil)
	if err != nil {
		return false
	}
	var v struct {
		Paused bool `json:"paused"`
	}
	if json.Unmarshal(body, &v) != nil || !v.Paused {
		return false
	}
	_, _ = fmt.Fprintf(o.errOut, "%s Run kubehenge cluster resume %s to resume it.\n", ui.PausedWarning, name)
	return true
}

// warnOf prints what the interface's plan warns of for a change, such as scaling away every
// worker, but for what said already holds, and returns said with what it printed. A plan that cannot
// be read says nothing: the change itself reports what is wrong.
func (o *clusterOptions) warnOf(ctx context.Context, path string, req map[string]any, said []string) []string {
	if _, held := req["paused"]; held {
		return said
	}
	plan, err := o.plan(ctx, path, req)
	if err != nil {
		return said
	}
	return o.printWarnings(plan.Warnings, said)
}

// sayWarnings prints the warnings an answer to a create or a change carries.
func (o *clusterOptions) sayWarnings(body []byte, said []string) {
	var answer struct {
		Warnings []string `json:"warnings"`
	}
	if json.Unmarshal(body, &answer) == nil {
		o.printWarnings(answer.Warnings, said)
	}
}

func (o *clusterOptions) printWarnings(warnings, said []string) []string {
	for _, w := range warnings {
		if !slices.Contains(said, w) {
			_, _ = fmt.Fprintf(o.errOut, "Warning: %s\n", w)
			said = append(said, w)
		}
	}
	return said
}

// poolNames is the pools of a cluster's description, by name and label.
type poolNames struct {
	WorkerPools []poolName `json:"workerPools"`
}

type poolName struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// renamePools turns the pool names in a change into the cluster's own, so that Workers, as the
// interface calls the default pool, and md-0 name the same pool. A name that is a pool's own wins,
// and one that matches none is left for the interface to refuse or, for pool set, to add.
func (o *clusterOptions) renamePools(ctx context.Context, path string, req map[string]any) {
	if req["workerPools"] == nil && req["pools"] == nil {
		return
	}
	body, err := o.call(ctx, http.MethodGet, path, nil)
	if err != nil {
		return
	}
	var view poolNames
	if json.Unmarshal(body, &view) != nil {
		return
	}
	rename := func(key string) string {
		for _, p := range view.WorkerPools {
			if p.Name == key {
				return key
			}
		}
		for _, p := range view.WorkerPools {
			if strings.EqualFold(p.Label, key) {
				return p.Name
			}
		}
		return key
	}
	if m, ok := req["workerPools"].(map[string]int32); ok {
		req["workerPools"] = renamedPools(m, rename)
	}
	if m, ok := req["pools"].(map[string]any); ok {
		req["pools"] = renamedPools(m, rename)
	}
}

func renamedPools[V any](m map[string]V, rename func(string) string) map[string]V {
	out := make(map[string]V, len(m))
	for k, v := range m {
		out[rename(k)] = v
	}
	return out
}

// clusterRemoval is a deletion's request: the cluster's name, and whether its etcd snapshots on the
// backup volume go too.
type clusterRemoval struct {
	Confirm             string `json:"confirm"`
	DeleteEtcdSnapshots bool   `json:"deleteEtcdSnapshots,omitempty"`
}

func (o *clusterOptions) delete(ctx context.Context, out io.Writer, removal clusterRemoval) error {
	path, err := o.clusterPath(ctx, removal.Confirm)
	if err == nil && o.namespace != "" {
		err = o.seen(ctx, removal.Confirm)
	}
	if _, gone := errors.AsType[*noClusterError](err); gone {
		_, _ = fmt.Fprintf(out, "cluster %s is already gone\n", removal.Confirm)
		return nil
	}
	if err != nil {
		return err
	}
	if err = o.available(ctx, path, "delete"); err != nil {
		return err
	}
	if _, err := o.call(ctx, http.MethodDelete, path, removal); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "cluster %s deleting\n", removal.Confirm)
	return o.await(ctx, removal.Confirm, path, goalDeletion)
}

// noClusterError is the refusal of a name no cluster the user sees has.
type noClusterError struct{ name string }

func (e *noClusterError) Error() string { return "no cluster " + e.name }

// seen is nil when the user sees a cluster of that name in --namespace.
func (o *clusterOptions) seen(ctx context.Context, name string) error {
	body, err := o.call(ctx, http.MethodGet, "/api/clusters", nil)
	if err != nil {
		return err
	}
	var clusters []listedCluster
	if err := json.Unmarshal(body, &clusters); err != nil {
		return fmt.Errorf("reading the clusters: %w", err)
	}
	if !slices.ContainsFunc(clusters, func(c listedCluster) bool { return c.Name == name && c.Namespace == o.namespace }) {
		return &noClusterError{name}
	}
	return nil
}

// clusterPath is the interface's path of the cluster named, in --namespace or, without it, the
// only cluster the user sees by that name.
func (o *clusterOptions) clusterPath(ctx context.Context, name string) (string, error) {
	namespace := o.namespace
	if namespace == "" {
		body, err := o.call(ctx, http.MethodGet, "/api/clusters", nil)
		if err != nil {
			return "", err
		}
		var clusters []listedCluster
		if err := json.Unmarshal(body, &clusters); err != nil {
			return "", fmt.Errorf("reading the clusters: %w", err)
		}
		var found []string
		for i := range clusters {
			if clusters[i].Name == name {
				found = append(found, clusters[i].Namespace)
			}
		}
		switch len(found) {
		case 0:
			return "", &noClusterError{name}
		case 1:
			namespace = found[0]
		default:
			return "", fmt.Errorf("clusters named %s are in %s: give --namespace", name, strings.Join(found, ", "))
		}
	}
	return "/api/clusters/" + url.PathEscape(namespace) + "/" + url.PathEscape(name), nil
}

// call sends a request to the interface as the login's user and returns the answer's body, or the
// interface's error.
func (*clusterOptions) call(ctx context.Context, method, path string, body any) ([]byte, error) {
	c, err := openInterface(ctx)
	if err != nil {
		return nil, err
	}
	return c.call(ctx, method, path, body, nil)
}

// open sends a request and returns the answer, its body unread, once it says the request went
// through. The caller closes the body.
func (*clusterOptions) open(ctx context.Context, method, path string, body any) (*http.Response, error) {
	c, err := openInterface(ctx)
	if err != nil {
		return nil, err
	}
	// A download takes as long as the link needs, so only the wait for the answer is bounded.
	if t, ok := c.http.Transport.(*http.Transport); ok {
		t.ResponseHeaderTimeout, c.http.Timeout = c.http.Timeout, 0
	}
	return c.open(ctx, method, path, body)
}

func writeIndented(out io.Writer, body []byte) error {
	var b bytes.Buffer
	if err := json.Indent(&b, body, "", "  "); err != nil {
		return fmt.Errorf("the interface's answer: %w", err)
	}
	b.WriteByte('\n')
	if _, err := b.WriteTo(out); err != nil {
		return fmt.Errorf("writing the answer: %w", err)
	}
	return nil
}
