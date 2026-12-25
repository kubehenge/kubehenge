package provisioner

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// VMsCondition is true on a Cluster while a VM of one of its machines does not run although its
// node joined: paused or stopped by hand, paused by QEMU after a disk error, or crashed.
const VMsCondition = "VMsNotRunning"

// The reasons of VMsCondition, worst first. The condition takes the worst a VM is in.
const (
	VMsIOError  = "IOError"
	VMsPanicked = "Panicked"
	VMsStopped  = "Stopped"
	VMsPaused   = "Paused"
)

// StorageCondition is true on a Cluster while its storage is nearly full on a node it runs on.
const StorageCondition = "StorageNearlyFull"

// The reasons of StorageCondition.
const (
	StorageFull       = "Full"
	StorageNearlyFull = "NearlyFull"
)

const (
	// A storage counts as nearly full from storageWarnPercent and as full from storageFullPercent.
	// QEMU pauses a VM whose disk write finds no space, which thin storage allows to happen.
	storageWarnPercent = 85
	storageFullPercent = 95
	percent            = 100
	gibibyte           = 1 << 30
	// vmStateGrace is how long a VM is out of the running state before it counts: a backup in
	// suspend mode, a migration or a reboot pause or stop it for a moment.
	vmStateGrace = 3 * time.Minute
)

// vmReasons orders VMsCondition's reasons, worst first.
var vmReasons = []string{VMsIOError, VMsPanicked, VMsStopped, VMsPaused}

// vmStateWords says what a VM in each state is, after its name.
var vmStateWords = map[string]string{
	VMsIOError:  "paused: disk error",
	VMsPanicked: "crashed",
	VMsStopped:  "stopped",
	VMsPaused:   "paused",
}

// vmAdvice is what to do about a VM in each state.
var vmAdvice = map[string]string{
	VMsIOError:  "Free space or fix the disk, then resume it in Proxmox VE.",
	VMsPanicked: "Reset it in Proxmox VE, or delete its Machine.",
	VMsStopped:  "Start it in Proxmox VE, or delete its Machine.",
	VMsPaused:   "Resume it in Proxmox VE.",
}

// transientLocks are the locks Proxmox VE holds on a VM while it pauses or stops it on purpose.
var transientLocks = []string{"backup", "migrate", "snapshot", "snapshot-delete", "rollback", "clone", "create", "suspending"}

// MessageHead is a watch's condition message up to its advice: the first sentence, which names
// what is wrong where. Names of machines, nodes and storages hold no ". ".
func MessageHead(message string) string {
	head, _, _ := strings.Cut(message, ". ")
	return strings.TrimSuffix(head, ".")
}

// storageWhy ends StorageCondition's message with why it matters, for kubectl readers.
const storageWhy = " A VM whose disk write finds no space is paused."

// StorageSummary is StorageCondition's message without why it matters: where, how full, what to do.
func StorageSummary(message string) string {
	summary, _, _ := strings.Cut(message, storageWhy)
	return summary
}

// proxmoxReader reads Proxmox VE's API; *proxmox.Client is one.
type proxmoxReader interface {
	Get(ctx context.Context, path string, v any) error
}

// proxmoxEditor reads Proxmox VE's API and changes a VM's configuration; *proxmox.Client is one.
type proxmoxEditor interface {
	proxmoxReader
	Put(ctx context.Context, path string, params, out any) error
}

// VMWatch looks at the VMs of every cluster's machines and the storage each cluster's disks are
// on, with the controller's own token, and says on the Cluster what does not run and what is
// nearly full: VMsCondition and StorageCondition, with an event when each starts and ends.
// It also keeps a VM's name and its node's zone label true to where the VM is (identity.go).
type VMWatch struct {
	Client client.Client
	// Reader reads a cluster past the cache, after a write to it conflicted.
	Reader client.Reader
	// Cache lists Machines and ProxmoxMachines for what only informs, past the API server. Unset, those
	// lists are live.
	Cache          client.Reader
	ClassNamespace string
	// WorkloadPool is the pool the clusters' own pools nest under.
	WorkloadPool string
	Proxmox      proxmoxEditor
	// Workloads reaches the workload clusters, to follow a moved VM with its node's zone label.
	Workloads workloadClients
	Events    events.EventRecorder
	Interval  time.Duration
	Now       func() time.Time
	// Files reads files in the VMs through their guest agents. Set where the controller's token
	// may read them (node_boot_logs), it also has the watch ask a machine's VM for its addresses
	// (watchAddresses).
	Files GuestFiles
	// Holds, when set, is released at every look (addresshold.go).
	Holds *AddressHolds

	// seen is when each VM was first found in the state it is in, while that is not running.
	seen map[int64]vmSeen
	// zoned is the Proxmox VE node each VM's Kubernetes node was last found labelled with.
	zoned map[int64]string
	// reported is the last warning told on a Cluster for each VM and reason, so that a retry that
	// fails the same way says nothing again.
	reported map[reportKey]string
	// addresses is what the address check found for each machine whose node has not joined.
	addresses map[types.NamespacedName]addressLook
	// haErr is the last failure of reading the HA manager's status, so that a failure that goes on
	// is logged once.
	haErr string
}

type vmSeen struct {
	reason string
	since  time.Time
}

// pveGuest is a VM as Proxmox VE's resource list shows it.
type pveGuest struct {
	VMID   int64  `json:"vmid"`
	Name   string `json:"name"`
	Pool   string `json:"pool"`
	Node   string `json:"node"`
	Type   string `json:"type"`
	Status string `json:"status"`
	Lock   string `json:"lock"`
	// Uptime is how long a running guest has run since it last started, in seconds.
	Uptime int64 `json:"uptime"`
}

// pveResource is a guest with the fields only the template check reads, which Template is 1 for a VM template.
type pveResource struct {
	pveGuest

	Tags     string `json:"tags"`
	Template int    `json:"template"`
	// MaxCPU, MaxMem and MaxDisk are the VM's sockets times cores, its memory in bytes and its boot disk in bytes.
	MaxCPU  int64 `json:"maxcpu"`
	MaxMem  int64 `json:"maxmem"`
	MaxDisk int64 `json:"maxdisk"`
}

// pveStorageUse is a storage on one node as Proxmox VE's resource list shows it.
type pveStorageUse struct {
	Storage string `json:"storage"`
	Node    string `json:"node"`
	Status  string `json:"status"`
	Shared  int    `json:"shared"`
	Disk    int64  `json:"disk"`
	MaxDisk int64  `json:"maxdisk"`
}

// vmLook is what one look at Proxmox VE found, shared by every cluster's watch.
type vmLook struct {
	guests   map[int64]pveGuest
	down     map[int64]string
	storages []pveStorageUse
	// nodes is each Proxmox VE node's status, and maintenance the nodes the HA manager has emptied.
	nodes       map[string]string
	maintenance map[string]bool
	// gone is the nodes that have left the cluster for good, which no wait can bring back.
	gone map[string]bool
	// copies are the template lines whose identical tags more than one VM template carries, by line.
	copies []templateCopies
	// hardware is the cores, memory and boot disk of each VM, by VM ID.
	hardware map[int64]vmHardware
	// noQuorum is set while the node Kubehenge talks to has lost quorum. It is read on every look.
	noQuorum bool
}

// NeedLeaderElection implements manager.LeaderElectionRunnable.
func (*VMWatch) NeedLeaderElection() bool { return true }

// Start implements manager.Runnable.
func (w *VMWatch) Start(ctx context.Context) error {
	return every(ctx, w.Interval, func(ctx context.Context) {
		look, err := w.read(ctx)
		if err != nil {
			ctrl.LoggerFrom(ctx).WithName("vm-watch").Error(err, "reading Proxmox VE")
			return
		}
		if w.Holds != nil {
			if err := w.Holds.release(ctx, look.guests); err != nil {
				ctrl.LoggerFrom(ctx).WithName("vm-watch").Error(err, "releasing the address holds")
			}
		}
		eachClusterSerially(ctx, w.Client, w.ClassNamespace, "vm-watch", func(ctx context.Context, c *clusterv1.Cluster) error {
			return w.watch(ctx, c, look)
		})
	})
}

// read lists the VMs and storages the token sees.
func (w *VMWatch) read(ctx context.Context) (*vmLook, error) {
	ctx, cancel := context.WithTimeout(ctx, watchReadTimeout)
	defer cancel()
	var guests []pveResource
	if err := pve.ListVMsUncached(ctx, w.Proxmox, &guests); err != nil {
		return nil, fmt.Errorf("listing the VMs: %w", err)
	}
	look := &vmLook{guests: map[int64]pveGuest{}, hardware: map[int64]vmHardware{}, down: map[int64]string{}}
	if err := w.Proxmox.Get(ctx, "/cluster/resources?type=storage", &look.storages); err != nil {
		return nil, fmt.Errorf("listing the storages: %w", err)
	}
	var nodes []pveNodeUse
	if err := w.Proxmox.Get(ctx, "/cluster/resources?type=node", &nodes); err != nil {
		return nil, fmt.Errorf("listing the nodes: %w", err)
	}
	look.nodes = make(map[string]string, len(nodes))
	for _, n := range nodes {
		look.nodes[n.Node] = n.Status
	}
	for i := range guests {
		if g := &guests[i]; g.Type == qemuType {
			look.guests[g.VMID] = g.pveGuest
			look.hardware[g.VMID] = vmHardware{cpus: g.MaxCPU, memory: g.MaxMem, disk: g.MaxDisk}
		}
	}
	look.copies = templateCopiesOf(guests)
	look.noQuorum = noQuorum(ctx, w.Proxmox)
	look.maintenance, look.gone = hostFactsOf(ctx, w.Proxmox, look.guests, &w.haErr)
	w.settle(look)
	w.forgetGone(look)
	return look, nil
}

// settle keeps the states VMs have been in for vmStateGrace in look.down.
func (w *VMWatch) settle(look *vmLook) {
	if w.seen == nil {
		w.seen = map[int64]vmSeen{}
	}
	now := w.now()
	for vmid := range w.seen {
		if _, ok := look.guests[vmid]; !ok {
			delete(w.seen, vmid)
		}
	}
	for vmid, g := range look.guests {
		reason := vmStateOf(&g)
		if reason == "" {
			delete(w.seen, vmid)
			continue
		}
		s, ok := w.seen[vmid]
		if !ok || s.reason != reason {
			s = vmSeen{reason: reason, since: now}
			w.seen[vmid] = s
		}
		if now.Sub(s.since) >= vmStateGrace {
			look.down[vmid] = reason
		}
	}
}

// vmStateOf is the reason a VM counts as not running, "" while it runs or is only passing
// through a state on purpose. The resource list gives a started VM's state as QEMU reports it,
// "paused" or "io-error" rather than "running"; "unknown" is a VM whose node is offline, which
// Cluster API sees from the node.
func vmStateOf(g *pveGuest) string {
	if slices.Contains(transientLocks, g.Lock) {
		return ""
	}
	switch g.Status {
	case guestStopped:
		return VMsStopped
	case "io-error":
		return VMsIOError
	case "guest-panicked", "internal-error":
		return VMsPanicked
	case "paused", "suspended":
		return VMsPaused
	default:
		return ""
	}
}

func (w *VMWatch) watch(ctx context.Context, c *clusterv1.Cluster, look *vmLook) error {
	// A cluster being deleted is released too, or its deletion would wait on a node that is gone.
	lostErr := w.settleDeletingMachines(ctx, c, look)
	if !c.DeletionTimestamp.IsZero() || RestoreInProgress(c) {
		return lostErr
	}
	vms, err := w.clusterVMs(ctx, c)
	if err != nil {
		return errors.Join(lostErr, err)
	}
	names, namesErr := NamesFor(w.WorkloadPool, c.Namespace, c.Name)
	ceiling, graceErr := hostOutageGrace(c)
	if namesErr != nil || graceErr != nil {
		return errors.Join(lostErr, namesErr, graceErr)
	}
	vmsDown := vmsCondition(vms, look, ceiling, w.now())
	if vmsDown != nil {
		vmsDown.Message += w.missingBridges(ctx, vms, look)
	}
	vmsErr := errors.Join(
		lostErr,
		w.keepIdentity(ctx, c, vms, look),
		w.mark(ctx, c, VMsCondition, vmsDown, "VMsRunning", "every VM of the cluster runs"),
		w.mark(ctx, c, VMLeftPoolCondition, vmLeftPoolCondition(vms, names.Pool, look), "VMBackInPool", "every VM of the cluster is back in its pool"),
		w.mark(ctx, c, VMDriftCondition, vmDriftCondition(vms, look), "VMMatchesSettings", "every VM of the cluster has the hardware its settings give"),
		w.mark(ctx, c, TemplateDuplicateCondition, templateDuplicateCondition(c, look), "TemplateUnique", "no VM template copies another's tags"),
	)
	// Last, since a guest agent that does not answer can use up the round's deadline.
	return errors.Join(w.watchHeld(ctx, c, vms, names.Pool, look, ceiling, vmsErr), w.watchAddresses(ctx, c, look))
}

// watchHeld holds the machines of a lost host and marks the storage conditions.
func (w *VMWatch) watchHeld(ctx context.Context, c *clusterv1.Cluster, vms []clusterVM, pool string, look *vmLook, ceiling time.Duration, vmsErr error) error {
	storage, _, err := optionalVariable[string](c, "storage")
	held, holdErr := w.holdMachines(ctx, vms, storage, pool, look, ceiling)
	errs := errors.Join(vmsErr, err, holdErr,
		w.mark(ctx, c, RemediationHeldCondition, held, "RemediationReleased", "replacement of the cluster's machines is no longer held"))
	storages, storagesErr := clusterStorages(c)
	errs = errors.Join(errs, storagesErr)
	if storagesErr == nil {
		errs = errors.Join(errs, w.mark(ctx, c, StorageCondition, storagesCondition(storages, vms, look), "StorageFreed",
			fmt.Sprintf("storage %s is below %d%% full", strings.Join(storages, " and "), storageWarnPercent)))
	}
	if err != nil || storage == "" {
		return errs
	}
	return errors.Join(errs,
		w.mark(ctx, c, StorageUnavailableCondition, storageUnavailableCondition(storage, vms, look, ceiling), "StorageAvailable",
			fmt.Sprintf("storage %s is available again", storage)))
}

// clusterVM is the VM of a machine whose node joined, so that its VM ran once.
type clusterVM struct {
	machine string
	vmid    int64
	// vmName is the name capmox gave the VM, which its node took as host name.
	vmName string
	// node is the machine's Kubernetes node.
	node string
	// providerID is the ProxmoxMachine's, proxmox://<SMBIOS UUID of its VM>.
	providerID string
	m          *clusterv1.Machine
	// spec is the hardware the machine's ProxmoxMachine asks for.
	spec *vmSpec
}

// clusterVMs lists the VMs of the cluster's machines that joined and are not being deleted.
func (w *VMWatch) clusterVMs(ctx context.Context, c *clusterv1.Cluster) ([]clusterVM, error) {
	machines, err := clusterMachines(ctx, readOnly(w.Cache, w.Client), c)
	if err != nil {
		return nil, err
	}
	pms := proxmoxMachineList()
	if err := readOnly(w.Cache, w.Client).List(ctx, pms, client.InNamespace(c.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name}); err != nil {
		return nil, fmt.Errorf("listing the cluster's ProxmoxMachines: %w", err)
	}
	ids := map[string]int64{}
	providerIDs := map[string]string{}
	specs := map[string]*vmSpec{}
	for i := range pms.Items {
		if vmid, found, _ := unstructured.NestedInt64(pms.Items[i].Object, "spec", "virtualMachineID"); found {
			ids[pms.Items[i].GetName()] = vmid
			providerIDs[pms.Items[i].GetName()], _, _ = unstructured.NestedString(pms.Items[i].Object, "spec", "providerID")
			specs[pms.Items[i].GetName()] = vmSpecOf(&pms.Items[i])
		}
	}
	var vms []clusterVM
	for i := range machines {
		m := &machines[i]
		vmid, ok := ids[m.Spec.InfrastructureRef.Name]
		if !ok || m.Status.NodeRef.Name == "" {
			continue
		}
		vms = append(vms, clusterVM{
			machine: m.Name, vmid: vmid, vmName: m.Status.NodeRef.Name, node: m.Status.NodeRef.Name,
			providerID: providerIDs[m.Spec.InfrastructureRef.Name], m: m, spec: specs[m.Spec.InfrastructureRef.Name],
		})
	}
	slices.SortFunc(vms, func(a, b clusterVM) int { return int(a.vmid - b.vmid) })
	return vms, nil
}

// vmsCondition says which of the cluster's VMs do not run, nil when all do.
// A stopped VM's machine is held for ceiling from when the hold began, so its entry says when the
// machine is replaced unless the VM starts.
func vmsCondition(vms []clusterVM, look *vmLook, ceiling time.Duration, now time.Time) *metav1.Condition {
	var down []string
	found := map[string]bool{}
	for _, vm := range vms {
		reason, ok := look.down[vm.vmid]
		if !ok {
			continue
		}
		found[reason] = true
		entry := fmt.Sprintf("%s (VM %d on %s) %s", vm.machine, vm.vmid, look.guests[vm.vmid].Node, vmStateWords[reason])
		if reason == VMsStopped {
			entry += replacementNote(vm.m, ceiling, now)
		}
		down = append(down, entry)
	}
	if len(down) == 0 {
		return nil
	}
	var worst string
	advice := make([]string, 0, len(found))
	for _, reason := range vmReasons {
		if found[reason] {
			if worst == "" {
				worst = reason
			}
			advice = append(advice, vmAdvice[reason])
		}
	}
	return &metav1.Condition{
		Status: metav1.ConditionTrue, Reason: worst,
		Message: strings.Join(down, "; ") + ". " + strings.Join(advice, " "),
	}
}

// missingBridges names the bridge of each stopped VM's first network device that its node no longer
// has, as sentences to follow the condition's message. It reads Proxmox VE afresh, and what it cannot
// read it leaves out.
func (w *VMWatch) missingBridges(ctx context.Context, vms []clusterVM, look *vmLook) string {
	ctx, cancel := context.WithTimeout(ctx, watchReadTimeout)
	defer cancel()
	have := map[string][]string{}
	var out strings.Builder
	for _, vm := range vms {
		g := look.guests[vm.vmid]
		if look.down[vm.vmid] != VMsStopped || look.nodes[g.Node] != nodeOnline {
			continue
		}
		var config map[string]any
		if err := w.Proxmox.Get(ctx, fmt.Sprintf("/nodes/%s/qemu/%d/config", url.PathEscape(g.Node), vm.vmid), &config); err != nil {
			continue
		}
		bridge := bridgeOf(fmt.Sprint(config["net0"]))
		if bridge == "" {
			continue
		}
		if _, read := have[g.Node]; !read {
			var ifaces []pve.NetworkIface
			if err := w.Proxmox.Get(ctx, "/nodes/"+url.PathEscape(g.Node)+"/network?type=any_bridge", &ifaces); err != nil {
				continue
			}
			have[g.Node] = []string{}
			for _, i := range ifaces {
				have[g.Node] = append(have[g.Node], i.Iface)
			}
		}
		if !slices.Contains(have[g.Node], bridge) {
			fmt.Fprintf(&out, " Bridge %s of VM %d is missing on %s. Add it there, or give the VM another bridge.", bridge, vm.vmid, g.Node)
		}
	}
	return out.String()
}

// bridgeOf is the bridge a network device setting such as "virtio=AA:BB,bridge=vmbr0,tag=5" names.
func bridgeOf(net string) string {
	for field := range strings.SplitSeq(net, ",") {
		if bridge, ok := strings.CutPrefix(field, "bridge="); ok {
			return bridge
		}
	}
	return ""
}

// storagesCondition is the storageCondition of each of the cluster's storages in one condition, as
// full as its fullest.
func storagesCondition(storages []string, vms []clusterVM, look *vmLook) *metav1.Condition {
	var out *metav1.Condition
	var parts []string
	for _, s := range storages {
		c := storageCondition(s, vms, look)
		if c == nil {
			continue
		}
		parts = append(parts, StorageSummary(c.Message))
		if out == nil || c.Reason == StorageFull {
			out = c
		}
	}
	if out == nil {
		return nil
	}
	merged := *out
	merged.Message = strings.Join(parts, " ") + storageWhy
	return &merged
}

// storageCondition says on which nodes the cluster's storage is nearly full: those its VMs run on,
// or every node when none runs yet. A shared storage is named once.
func storageCondition(storage string, vms []clusterVM, look *vmLook) *metav1.Condition {
	var nodes []string
	for _, vm := range vms {
		if g, ok := look.guests[vm.vmid]; ok && !slices.Contains(nodes, g.Node) {
			nodes = append(nodes, g.Node)
		}
	}
	var full []string
	worst := 0
	for _, s := range look.storages {
		if s.Storage != storage || s.Status != "available" || s.MaxDisk <= 0 || len(nodes) > 0 && !slices.Contains(nodes, s.Node) {
			continue
		}
		used := int(s.Disk * percent / s.MaxDisk)
		if used < storageWarnPercent {
			continue
		}
		worst = max(worst, used)
		where := " on " + s.Node
		if s.Shared != 0 {
			where = ""
		}
		entry := fmt.Sprintf("%d%% full%s (%d of %d GiB)", used, where, s.Disk/gibibyte, s.MaxDisk/gibibyte)
		if s.Shared != 0 && len(full) > 0 {
			continue
		}
		full = append(full, entry)
	}
	if len(full) == 0 {
		return nil
	}
	reason := StorageNearlyFull
	if worst >= storageFullPercent {
		reason = StorageFull
	}
	return &metav1.Condition{
		Status: metav1.ConditionTrue, Reason: reason,
		Message: fmt.Sprintf("Storage %s is %s. Free space or add capacity.%s", storage, strings.Join(full, ", "), storageWhy),
	}
}

// mark sets one of the watch's conditions, with an event when it starts, worsens or ends.
func (w *VMWatch) mark(ctx context.Context, c *clusterv1.Cluster, condType string, cond *metav1.Condition, endReason, endNote string) error {
	if cond == nil && meta.FindStatusCondition(c.Status.Conditions, condType) == nil {
		return nil
	}
	before, err := markCluster(ctx, w.Client, w.Reader, client.ObjectKeyFromObject(c), condType, cond)
	if err != nil || w.Events == nil {
		return err
	}
	switch {
	case newlyMarked(before, cond):
		w.Events.Eventf(c, nil, corev1.EventTypeWarning, condType, "WatchVMs", "%s", shorten(cond.Message, watchEventMax))
	case before != nil && cond == nil:
		w.Events.Eventf(c, nil, corev1.EventTypeNormal, endReason, "WatchVMs", "%s", endNote)
	}
	return nil
}

func (w *VMWatch) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}
