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

const VMsCondition = "VMsNotRunning"

const (
	VMsIOError  = "IOError"
	VMsPanicked = "Panicked"
	VMsStopped  = "Stopped"
	VMsPaused   = "Paused"
)

const StorageCondition = "StorageNearlyFull"

const (
	StorageFull       = "Full"
	StorageNearlyFull = "NearlyFull"
)

const (
	storageWarnPercent = 85
	storageFullPercent = 95
	percent            = 100
	gibibyte           = 1 << 30
	vmStateGrace       = 3 * time.Minute
)

var vmReasons = []string{VMsIOError, VMsPanicked, VMsStopped, VMsPaused}

var vmStateWords = map[string]string{
	VMsIOError:  "paused: disk error",
	VMsPanicked: "crashed",
	VMsStopped:  "stopped",
	VMsPaused:   "paused",
}

var vmAdvice = map[string]string{
	VMsIOError:  "Free space or fix the disk, then resume it in Proxmox VE.",
	VMsPanicked: "Reset it in Proxmox VE, or delete its Machine.",
	VMsStopped:  "Start it in Proxmox VE, or delete its Machine.",
	VMsPaused:   "Resume it in Proxmox VE.",
}

var transientLocks = []string{"backup", "migrate", "snapshot", "snapshot-delete", "rollback", "clone", "create", "suspending"}

func MessageHead(message string) string {
	head, _, _ := strings.Cut(message, ". ")
	return strings.TrimSuffix(head, ".")
}

const storageWhy = " A VM whose disk write finds no space is paused."

func StorageSummary(message string) string {
	summary, _, _ := strings.Cut(message, storageWhy)
	return summary
}

type proxmoxReader interface {
	Get(ctx context.Context, path string, v any) error
}

type proxmoxEditor interface {
	proxmoxReader
	Put(ctx context.Context, path string, params, out any) error
}

type VMWatch struct {
	Client         client.Client
	Reader         client.Reader
	Cache          client.Reader
	ClassNamespace string
	WorkloadPool   string
	Proxmox        proxmoxEditor
	Workloads      workloadClients
	Events         events.EventRecorder
	Interval       time.Duration
	Now            func() time.Time
	Files          GuestFiles
	Holds          *AddressHolds

	seen      map[int64]vmSeen
	zoned     map[int64]string
	reported  map[reportKey]string
	addresses map[types.NamespacedName]addressLook
	haErr     string
}

type vmSeen struct {
	reason string
	since  time.Time
}

type pveGuest struct {
	VMID   int64  `json:"vmid"`
	Name   string `json:"name"`
	Pool   string `json:"pool"`
	Node   string `json:"node"`
	Type   string `json:"type"`
	Status string `json:"status"`
	Lock   string `json:"lock"`
	Uptime int64  `json:"uptime"`
}

type pveResource struct {
	pveGuest

	Tags     string `json:"tags"`
	Template int    `json:"template"`
	MaxCPU   int64  `json:"maxcpu"`
	MaxMem   int64  `json:"maxmem"`
	MaxDisk  int64  `json:"maxdisk"`
}

type pveStorageUse struct {
	Storage string `json:"storage"`
	Node    string `json:"node"`
	Status  string `json:"status"`
	Shared  int    `json:"shared"`
	Disk    int64  `json:"disk"`
	MaxDisk int64  `json:"maxdisk"`
}

type vmLook struct {
	guests      map[int64]pveGuest
	down        map[int64]string
	storages    []pveStorageUse
	nodes       map[string]string
	maintenance map[string]bool
	gone        map[string]bool
	copies      []templateCopies
	hardware    map[int64]vmHardware
	noQuorum    bool
}

func (*VMWatch) NeedLeaderElection() bool { return true }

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
	lostErr := w.settleDeletingMachines(ctx, c, look)
	if !c.DeletionTimestamp.IsZero() || RestoreInProgress(c) {
		if LocationAway(c) == "" {
			return lostErr
		}
		// This read came after the location's return: nothing waits for it any more.
		return errors.Join(lostErr, w.mark(ctx, c, RemediationHeldCondition, nil, "RemediationReleased", "the location is reachable again"))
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
	return errors.Join(w.watchHeld(ctx, c, vms, names.Pool, look, ceiling, vmsErr), w.watchAddresses(ctx, c, look))
}

func (w *VMWatch) watchHeld(ctx context.Context, c *clusterv1.Cluster, vms []clusterVM, pool string, look *vmLook, ceiling time.Duration, vmsErr error) error {
	storage, _, err := optionalVariable[string](c, "storage")
	awaiting, awaitingErr := w.heldWithoutVM(ctx, c, vms)
	held, holdErr := w.holdMachines(ctx, slices.Concat(vms, awaiting), storage, pool, look, ceiling)
	errs := errors.Join(vmsErr, err, awaitingErr, holdErr,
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

type clusterVM struct {
	machine    string
	vmid       int64
	vmName     string
	node       string
	providerID string
	m          *clusterv1.Machine
	spec       *vmSpec
}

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

func (w *VMWatch) heldWithoutVM(ctx context.Context, c *clusterv1.Cluster, vms []clusterVM) ([]clusterVM, error) {
	machines, err := clusterMachines(ctx, readOnly(w.Cache, w.Client), c)
	if err != nil {
		return nil, err
	}
	var out []clusterVM
	for i := range machines {
		m := &machines[i]
		if _, ours := m.Annotations[HoldAnnotation]; ours && !slices.ContainsFunc(vms, func(vm clusterVM) bool { return vm.machine == m.Name }) {
			out = append(out, clusterVM{machine: m.Name, m: m})
		}
	}
	return out, nil
}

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

func bridgeOf(net string) string {
	for field := range strings.SplitSeq(net, ",") {
		if bridge, ok := strings.CutPrefix(field, "bridge="); ok {
			return bridge
		}
	}
	return ""
}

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
