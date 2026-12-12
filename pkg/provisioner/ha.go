package provisioner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/luthermonson/go-proxmox"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// HAHook holds a control-plane Machine's deletion until its VM is out of Proxmox VE HA: Proxmox VE
// refuses to destroy a VM that is an HA resource, and capmox destroys VMs without taking them out.
// It waits for no other hook, since the control-plane providers' own hooks wait for it.
const HAHook = clusterv1.PreTerminateDeleteHookAnnotationPrefix + "/kubehenge-ha"

// LocateAnnotation names, on a ProxmoxMachine, the node its VM was last seen on. Changing it has
// capmox reconcile the machine and find a VM that HA moved: capmox destroys a VM on the node it
// recorded, and takes a VM missing from there for one already gone.
const LocateAnnotation = "kubehenge.dev/proxmox-node"

// proxmoxHAVariable lets a cluster opt out of Proxmox VE HA. Unset means it takes part.
const proxmoxHAVariable = "proxmoxHA"

// haFieldOwner writes the hook: RKE2's and k3s's providers drop the managed fields of "manager".
const haFieldOwner = client.FieldOwner("kubehenge-ha")

// proxmoxMachineVersion is the capmox API the ClusterClasses create ProxmoxMachines with.
const proxmoxMachineVersion = "v1alpha2"

// infrastructureGroup is the API group of capmox's objects.
const infrastructureGroup = "infrastructure.cluster.x-k8s.io"

// proxmoxMachineList is an empty list of capmox's ProxmoxMachines to read into.
func proxmoxMachineList() *unstructured.UnstructuredList {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(schema.GroupVersionKind{Group: infrastructureGroup, Version: proxmoxMachineVersion, Kind: "ProxmoxMachineList"})
	return l
}

// ProxmoxMachineVMIDs maps the names of a cluster's ProxmoxMachines to the guest IDs capmox recorded
// on them. A ProxmoxMachine whose VM does not exist yet is left out.
func ProxmoxMachineVMIDs(ctx context.Context, c client.Reader, namespace, cluster string) (map[string]int, error) {
	pms := proxmoxMachineList()
	if err := c.List(ctx, pms, client.InNamespace(namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: cluster}); err != nil {
		return nil, fmt.Errorf("listing the cluster's ProxmoxMachines: %w", err)
	}
	ids := make(map[string]int, len(pms.Items))
	for i := range pms.Items {
		if vmid, found, _ := unstructured.NestedInt64(pms.Items[i].Object, "spec", "virtualMachineID"); found && vmid != 0 {
			ids[pms.Items[i].GetName()] = int(vmid)
		}
	}
	return ids, nil
}

// What Proxmox VE's resource list says of whether a VM runs.
const (
	guestRunning = "running"
	guestStopped = "stopped"
)

// HAComment marks the HA resources and rules of the cluster whose pool is given, and nothing else:
// the controller changes no HA object without it.
func HAComment(pool string) string { return haCommentPrefix + pool }

const haCommentPrefix = "Kubehenge cluster "

// The cluster's rules: keeping its control-plane VMs apart, and on its nodes.
const (
	apartRule = "apart"
	nodesRule = "nodes"
)

// haRuleID names one of the cluster's rules.
func haRuleID(pool, rule string) string {
	sum := sha256.Sum256([]byte(pool))
	return "kubehenge-" + hex.EncodeToString(sum[:8]) + "-" + rule
}

// haCluster is how one cluster takes part in HA: its objects' comment, and whether its
// control-plane VMs are HA resources.
type haCluster struct {
	comment   string
	takesPart bool
}

// HAReconciler has Proxmox VE HA keep each cluster's control-plane VMs on separate nodes, within
// the nodes the cluster may use, and restart them elsewhere when a node fails.
type HAReconciler struct {
	Client client.Client
	// Machines lists control-plane Machines. The manager's cache holds only those.
	Machines       client.Reader
	ClassNamespace string
	WorkloadPool   string
	// Proxmox reads where the VMs run and the storages, with the controller's own token.
	Proxmox *proxmox.Client
	// Nodes tells the online nodes' CPU levels, so that HA never restarts a VM on a node whose CPU
	// its node OS stops on. Nil leaves the CPU out.
	Nodes Nodes
	// HA writes HA resources and rules with the token that holds Sys.Console on /: HAJobs in the
	// controller. Without it the reconciler only takes back the hooks it set, once capmox knows
	// where each VM is.
	HA HAWriter
	// Events tells of an HA object someone else made that Kubehenge leaves alone. Nil tells nothing.
	Events events.EventRecorder

	versions versionCache
}

// HAObjectForeign is the reason of the Warning event for an HA resource or rule that Kubehenge did
// not make and leaves alone.
const HAObjectForeign = "HAObjectForeign"

// HANoNode is the reason of the Warning event when no node qualifies for a cluster's HA rules.
const HANoNode = "HANoNode"

// HARulesPendingCondition is true on a Cluster whose HA rules wait: Proxmox VE refuses them until
// its HA groups are migrated, which takes every node on the new major version, and Kubehenge writes
// none while the nodes run different ones.
const HARulesPendingCondition = "HARulesPending"

// The reasons of HARulesPendingCondition.
const (
	haGroupsNotMigrated = "GroupsNotMigrated"
	haMixedVersions     = "MixedVersions"
)

// haGroupsError is what Proxmox VE answers a rule written while its HA groups are not migrated.
const haGroupsError = "ha groups have not been migrated yet"

// haRulesRetry is how soon a waiting rule is tried again.
const haRulesRetry = 5 * time.Minute

// writeHARules writes the cluster's HA rules, or none while they cannot take effect, and keeps
// HARulesPendingCondition to match. It tells whether they wait.
func writeHARules(ctx context.Context, r *HAReconciler, cluster *clusterv1.Cluster, pool string, s *haState, members, allowed []string, takesPart bool) (bool, error) {
	var cond *metav1.Condition
	switch mixed := takesPart && haVersionsMixed(ctx, r); {
	case mixed:
		cond = &metav1.Condition{
			Status: metav1.ConditionTrue, Reason: haMixedVersions,
			Message: "The Proxmox VE nodes run different major versions. The cluster's HA rules are written once they run one.",
		}
	default:
		err := r.reconcileRules(ctx, cluster, pool, s, members, allowed)
		switch {
		case err == nil:
		case strings.Contains(err.Error(), haGroupsError):
			cond = &metav1.Condition{
				Status: metav1.ConditionTrue, Reason: haGroupsNotMigrated,
				Message: "Proxmox VE has not migrated its HA groups to rules yet. The cluster's HA rule waits for the upgrade to finish.",
			}
		default:
			return false, err
		}
	}
	have := meta.FindStatusCondition(cluster.Status.Conditions, HARulesPendingCondition)
	if cond == nil && have == nil || cond != nil && have != nil && have.Reason == cond.Reason && have.Message == cond.Message {
		return cond != nil, nil
	}
	if _, err := markCluster(ctx, r.Client, r.Client, client.ObjectKeyFromObject(cluster), HARulesPendingCondition, cond); err != nil && !apierrors.IsNotFound(err) {
		return false, fmt.Errorf("marking the cluster's HA rules: %w", err)
	}
	return cond != nil, nil
}

// haVersionsMixed tells whether the Proxmox VE nodes run different major versions. A read that fails
// says no: Proxmox VE's own refusal is the next check.
func haVersionsMixed(ctx context.Context, r *HAReconciler) bool {
	mixed, err := mixedPVE(ctx, r.Proxmox, &r.versions)
	if err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "reading the Proxmox VE versions")
	}
	return mixed
}

// SetupWithManager registers the reconciler for Clusters and their control-plane Machines. HA writes
// each take one turn and wait for a whole Job, so reconciles run one at a time and without a deadline.
func (r *HAReconciler) SetupWithManager(mgr ctrl.Manager) error {
	toCluster := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, o client.Object) []ctrl.Request {
		name := o.GetLabels()[clusterv1.ClusterNameLabel]
		if name == "" {
			return nil
		}
		return []ctrl.Request{{Namespace: o.GetNamespace(), Name: name}}
	})
	err := ctrl.NewControllerManagedBy(mgr).
		For(&clusterv1.Cluster{}, builder.WithPredicates(predicate.Or(
			predicate.GenerationChangedPredicate{},
			predicate.AnnotationChangedPredicate{},
		))).
		Watches(&clusterv1.Machine{}, toCluster, builder.WithPredicates(predicate.NewPredicateFuncs(func(o client.Object) bool {
			_, controlPlane := o.GetLabels()[clusterv1.MachineControlPlaneLabel]
			return controlPlane
		}))).
		Named("proxmox-ha").
		Complete(r)
	if err != nil {
		return fmt.Errorf("setting up the Proxmox VE HA reconciler: %w", err)
	}
	return nil
}

type haResource struct {
	SID     string `json:"sid"`
	Comment string `json:"comment"`
}

type haRuleConfig struct {
	Rule      string  `json:"rule"`
	Type      string  `json:"type"`
	Resources string  `json:"resources"`
	Nodes     string  `json:"nodes"`
	Comment   string  `json:"comment"`
	Strict    pveFlag `json:"strict"`
	Disable   pveFlag `json:"disable"`
	Affinity  string  `json:"affinity"`
}

type haStatus struct {
	ManagerStatus haManagerStatus `json:"manager_status"`
}

type haManagerStatus struct {
	// NodeStatus has every node the HA manager knows, whatever its state: Proxmox VE sizes rules
	// by them.
	NodeStatus map[string]string `json:"node_status"`
}

// haState is what Proxmox VE holds: HA resources by ID, rules by ID, the nodes HA knows, and the
// node each of the token's VMs runs on.
type haState struct {
	resources map[string]haResource
	rules     map[string]haRuleConfig
	nodes     []string
	located   map[int64]string
}

// Reconcile implements reconcile.Reconciler.
func (r *HAReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	cluster := &clusterv1.Cluster{}
	if err := r.Client.Get(ctx, req.NamespacedName, cluster); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("reading cluster %s: %w", req.NamespacedName, err)
	}
	if !Owns(cluster, r.ClassNamespace) {
		return ctrl.Result{}, nil
	}
	names, err := NamesFor(r.WorkloadPool, cluster.Namespace, cluster.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	machines := &clusterv1.MachineList{}
	err = r.Machines.List(ctx, machines, client.InNamespace(cluster.Namespace),
		client.MatchingLabels{clusterv1.ClusterNameLabel: cluster.Name}, client.HasLabels{clusterv1.MachineControlPlaneLabel})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("listing the cluster's control-plane machines: %w", err)
	}
	s, err := r.read(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	takesPart, allowed, err := r.placement(ctx, cluster, s)
	if err != nil {
		return ctrl.Result{}, errors.Join(err, r.releaseDeleting(ctx, machines.Items, s, HAComment(names.Pool)))
	}
	members, waiting, err := r.reconcileMachines(ctx, machines.Items, s, haCluster{comment: HAComment(names.Pool), takesPart: takesPart})
	if err != nil {
		return ctrl.Result{}, err
	}
	if r.HA != nil {
		pending, err := writeHARules(ctx, r, cluster, names.Pool, s, members, allowed, takesPart)
		if err != nil {
			return ctrl.Result{}, err
		}
		if pending && !waiting {
			return ctrl.Result{RequeueAfter: haRulesRetry}, nil
		}
		// Proxmox VE lists the nodes once its HA manager has started, which the first HA resource
		// does. The rule keeping VMs apart can be sized only then.
		waiting = waiting || len(members) > 1 && len(s.nodes) == 0
	}
	if waiting {
		return ctrl.Result{RequeueAfter: waitInterval}, nil
	}
	return ctrl.Result{RequeueAfter: resync}, nil
}

// releaseDeleting lets the deleting machines go of their hook and HA resource, for a reconcile that
// cannot place the cluster: no machine waits on a placement that fails.
func (r *HAReconciler) releaseDeleting(ctx context.Context, machines []clusterv1.Machine, s *haState, comment string) error {
	var errs []error
	for i := range machines {
		if !machines[i].DeletionTimestamp.IsZero() {
			_, err := r.reconcileMachine(ctx, &machines[i], s, haCluster{comment: comment})
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// read gathers what the reconcile decides on, with the controller's own token: its Sys.Audit on /
// reads HA. Without HA it reads only where VMs run.
func (r *HAReconciler) read(ctx context.Context) (*haState, error) {
	s := &haState{resources: map[string]haResource{}, rules: map[string]haRuleConfig{}, located: map[int64]string{}}
	var vms []struct {
		VMID int64  `json:"vmid"`
		Node string `json:"node"`
	}
	if err := pve.ListVMsUncached(ctx, r.Proxmox, &vms); err != nil {
		return nil, fmt.Errorf("listing the VMs: %w", err)
	}
	for _, vm := range vms {
		s.located[vm.VMID] = vm.Node
	}
	if r.HA == nil {
		return s, nil
	}
	var resources []haResource
	if err := r.Proxmox.Get(ctx, "/cluster/ha/resources", &resources); err != nil {
		return nil, fmt.Errorf("listing the HA resources: %w", err)
	}
	for _, res := range resources {
		s.resources[res.SID] = res
	}
	var rules []haRuleConfig
	if err := r.Proxmox.Get(ctx, "/cluster/ha/rules", &rules); err != nil {
		return nil, fmt.Errorf("listing the HA rules: %w", err)
	}
	for _, rule := range rules {
		s.rules[rule.Rule] = rule
	}
	var status haStatus
	if err := r.Proxmox.Get(ctx, "/cluster/ha/status/manager_status", &status); err != nil {
		return nil, fmt.Errorf("reading the HA manager's status: %w", err)
	}
	for n := range status.ManagerStatus.NodeStatus {
		s.nodes = append(s.nodes, n)
	}
	slices.Sort(s.nodes)
	return s, nil
}

// placement tells whether the cluster's control-plane VMs take part in HA, and the nodes HA may
// move them to when that is fewer than all: those the cluster may use that have its storage and a
// CPU its node OS runs on.
func (r *HAReconciler) placement(ctx context.Context, cluster *clusterv1.Cluster, s *haState) (bool, []string, error) {
	if r.HA == nil || !cluster.DeletionTimestamp.IsZero() {
		return false, nil, nil
	}
	opted, set, err := optionalVariable[bool](cluster, proxmoxHAVariable)
	if err != nil || set && !opted {
		return false, nil, err
	}
	name, err := variable[string](cluster, "storage")
	if err != nil {
		return false, nil, err
	}
	list, err := storages(ctx, r.Proxmox)
	if err != nil {
		return false, nil, err
	}
	i := slices.IndexFunc(list, func(c storageConfig) bool { return c.Storage == name })
	if i < 0 {
		return false, nil, fmt.Errorf("storage %s is not visible to the token", name)
	}
	// HA moves and restarts a VM only where its disks are reachable from the other nodes.
	if list[i].Shared == 0 {
		return false, nil, nil
	}
	chosen, _, err := optionalVariable[[]string](cluster, allowedNodesVariable)
	if err != nil {
		return false, nil, err
	}
	below, err := r.nodesBelow(ctx, cluster)
	if err != nil {
		return false, nil, err
	}
	nodes, err := haNodes(s.nodes, chosen, list[i].Nodes, below)
	if err != nil {
		if r.Events != nil {
			r.Events.Eventf(cluster, nil, corev1.EventTypeWarning, HANoNode, "KeepHA", "No HA rules are written: %s.", err)
		}
	}
	return err == nil, nodes, err
}

// nodesBelow are the online nodes whose CPU does not reach the level the cluster's node OS needs.
// A node that is down is not among them: its CPU is unknown until it is back, and the rule follows.
func (r *HAReconciler) nodesBelow(ctx context.Context, cluster *clusterv1.Cluster) ([]string, error) {
	if r.Nodes == nil {
		return nil, nil
	}
	level, err := clusterCPULevel(cluster)
	if err != nil {
		return nil, err
	}
	online, err := r.Nodes.OnlineNodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the Proxmox VE nodes: %w", err)
	}
	var below []string
	for _, n := range online {
		if n.CPULevel < level {
			below = append(below, n.Name)
		}
	}
	return below, nil
}

// haNodes are the nodes HA may run the cluster's VMs on, or nil for every node it knows. It is an
// error that none of the known nodes qualifies, which nil would turn into no limit.
func haNodes(known, chosen []string, storageNodes string, below []string) ([]string, error) {
	var limited []string
	if storageNodes != "" {
		limited = strings.Split(storageNodes, ",")
	}
	nodes := slices.DeleteFunc(slices.Clone(known), func(n string) bool {
		return len(chosen) > 0 && !slices.Contains(chosen, n) || limited != nil && !slices.Contains(limited, n) || slices.Contains(below, n)
	})
	if len(nodes) == 0 && len(known) > 0 {
		return nil, fmt.Errorf("none of the nodes HA knows (%s) is one the cluster may use", strings.Join(known, ", "))
	}
	if len(nodes) == len(known) {
		return nil, nil
	}
	return nodes, nil
}

// reconcileMachines makes each control-plane VM that has joined the cluster an HA resource while
// the cluster takes part, and takes the others out. It returns the HA resources of the cluster,
// and whether a hook waits for capmox to find a VM that HA moved.
func (r *HAReconciler) reconcileMachines(ctx context.Context, machines []clusterv1.Machine, s *haState, hc haCluster) ([]string, bool, error) {
	var members []string
	waiting := false
	seen := map[string]bool{}
	var errs []error
	for i := range machines {
		m := &machines[i]
		got, err := r.reconcileMachine(ctx, m, s, hc)
		if err != nil {
			// The others go on, so that a deleting machine's hook is released though another machine fails.
			errs = append(errs, fmt.Errorf("machine %s: %w", m.Name, err))
		}
		seen[got.sid] = true
		if got.member {
			members = append(members, got.sid)
		}
		waiting = waiting || got.waiting
	}
	// A VM whose machine is gone leaves its HA resource behind only if the controller missed it.
	// A machine that failed has no sid in seen, so a partial view never removes anything.
	for sid, res := range s.resources {
		if len(errs) == 0 && res.Comment == hc.comment && !seen[sid] {
			if err := r.removeResource(ctx, sid); err != nil {
				errs = append(errs, err)
				continue
			}
			s.forget(sid)
		}
	}
	slices.Sort(members)
	return members, waiting, errors.Join(errs...)
}

// machineHA is where one control-plane machine stands: its VM's HA resource, whether that is one
// of the cluster's, and whether the machine's hook waits for capmox to find its VM.
type machineHA struct {
	sid     string
	member  bool
	waiting bool
}

func (r *HAReconciler) reconcileMachine(ctx context.Context, m *clusterv1.Machine, s *haState, hc haCluster) (machineHA, error) {
	pm, vmid, err := r.proxmoxMachine(ctx, m)
	if err != nil {
		return machineHA{}, err
	}
	got := machineHA{sid: "vm:" + strconv.FormatInt(vmid, 10)}
	moved := false
	if pm != nil {
		if moved, err = r.locate(ctx, pm, s.located[vmid]); err != nil {
			return got, err
		}
	}
	res, hasResource := s.resources[got.sid]
	foreign := hasResource && vmid > 0 && res.Comment != hc.comment
	deleting := !m.DeletionTimestamp.IsZero()
	if hc.takesPart && !deleting && vmid > 0 && m.Status.NodeRef.IsDefined() {
		return r.join(ctx, m, s, hc, got)
	}
	if foreign && deleting {
		// Proxmox VE refuses to destroy an HA-managed VM, so the machine stays until the resource is gone.
		r.warnf(m, "A hand-made HA resource holds VM %d, which Proxmox VE will not destroy. Remove the resource to let the machine go.", vmid)
		return got, nil
	}
	if hasResource && vmid > 0 && !foreign {
		if err := r.removeResource(ctx, got.sid); err != nil {
			return got, err
		}
		s.forget(got.sid)
	}
	if moved {
		got.waiting = m.Annotations[HAHook] != ""
		return got, nil
	}
	return got, r.patchHook(ctx, m, "null")
}

// join makes the machine's VM one of the cluster's HA resources, unless a hand-made resource holds it.
func (r *HAReconciler) join(ctx context.Context, m *clusterv1.Machine, s *haState, hc haCluster, got machineHA) (machineHA, error) {
	// The hook first, so that no deletion can reach an HA resource without it.
	if err := r.patchHook(ctx, m, `"kubehenge"`); err != nil {
		return got, err
	}
	if res, ok := s.resources[got.sid]; ok && res.Comment != hc.comment {
		r.warnf(m, "A hand-made HA resource holds this machine's VM, so Kubehenge writes no HA rule for it. Remove the resource or give it the comment %q.", hc.comment)
		return got, nil
	}
	if _, ok := s.resources[got.sid]; !ok {
		if err := r.addResource(ctx, got.sid, hc.comment); err != nil {
			return got, err
		}
		s.resources[got.sid] = haResource{SID: got.sid, Comment: hc.comment}
	}
	got.member = true
	return got, nil
}

func (r *HAReconciler) warnf(obj client.Object, format string, args ...any) {
	if r.Events != nil {
		r.Events.Eventf(obj, nil, corev1.EventTypeWarning, HAObjectForeign, "KeepHA", format, args...)
	}
}

// proxmoxMachine reads the machine's ProxmoxMachine and its VMID, or nil and 0 before it exists.
func (r *HAReconciler) proxmoxMachine(ctx context.Context, m *clusterv1.Machine) (*unstructured.Unstructured, int64, error) {
	return proxmoxMachineOf(ctx, r.Client, m)
}

// proxmoxMachineOf reads a machine's ProxmoxMachine and its VMID, or nil and 0 before it exists.
func proxmoxMachineOf(ctx context.Context, c client.Reader, m *clusterv1.Machine) (*unstructured.Unstructured, int64, error) {
	ref := m.Spec.InfrastructureRef
	if ref.Name == "" {
		return nil, 0, nil
	}
	pm := &unstructured.Unstructured{}
	pm.SetAPIVersion(ref.APIGroup + "/" + proxmoxMachineVersion)
	pm.SetKind(ref.Kind)
	err := c.Get(ctx, client.ObjectKey{Namespace: m.Namespace, Name: ref.Name}, pm)
	if apierrors.IsNotFound(err) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("reading %s %s: %w", ref.Kind, ref.Name, err)
	}
	vmid, _, err := unstructured.NestedInt64(pm.Object, "spec", "virtualMachineID")
	if err != nil {
		return nil, 0, fmt.Errorf("%s %s: %w", ref.Kind, ref.Name, err)
	}
	return pm, vmid, nil
}

// locate has capmox look for the VM again when it runs elsewhere than capmox recorded, and tells
// whether it does.
func (r *HAReconciler) locate(ctx context.Context, pm *unstructured.Unstructured, node string) (bool, error) {
	recorded, _, _ := unstructured.NestedString(pm.Object, "status", "proxmoxNode")
	if node == "" || node == recorded {
		return false, nil
	}
	if pm.GetAnnotations()[LocateAnnotation] == node {
		return true, nil
	}
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:%q}}}`, LocateAnnotation, node)
	if err := r.Client.Patch(ctx, pm, client.RawPatch(types.MergePatchType, patch), haFieldOwner); err != nil {
		return true, fmt.Errorf("marking %s with its VM's node: %w", pm.GetName(), err)
	}
	return true, nil
}

// patchHook sets the hook to value, JSON for its annotation's value or null to remove it.
func (r *HAReconciler) patchHook(ctx context.Context, m *clusterv1.Machine, value string) error {
	if (m.Annotations[HAHook] != "") == (value != "null") {
		return nil
	}
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:%s}}}`, HAHook, value)
	target := &clusterv1.Machine{}
	target.Namespace, target.Name = m.Namespace, m.Name
	if err := r.Client.Patch(ctx, target, client.RawPatch(types.MergePatchType, patch), haFieldOwner); err != nil {
		return fmt.Errorf("setting the Proxmox VE HA hook: %w", err)
	}
	return nil
}

func (r *HAReconciler) addResource(ctx context.Context, sid, comment string) error {
	err := r.HA.Post(ctx, "/cluster/ha/resources", map[string]any{"sid": sid, "state": "started", "comment": comment}, nil)
	if err != nil && !strings.Contains(err.Error(), "already defined") {
		return fmt.Errorf("making %s an HA resource: %w", sid, err)
	}
	return nil
}

// removeResource takes a VM out of HA and out of every rule naming it. The VM keeps running.
func (r *HAReconciler) removeResource(ctx context.Context, sid string) error {
	err := r.HA.Delete(ctx, "/cluster/ha/resources/"+url.PathEscape(sid), nil)
	// Proxmox VE refuses to delete a resource that is gone with "cannot delete service '<sid>', not
	// HA managed!". The HA Job hands its refusal on as text.
	if err != nil && !isMissing(err) && !strings.Contains(err.Error(), "', not HA managed!") {
		return fmt.Errorf("taking %s out of HA: %w", sid, err)
	}
	return nil
}

// reconcileRules keeps the cluster's HA resources on separate nodes and, when it may use fewer
// than all, on its own. Proxmox VE refuses a rule it cannot keep, so the rule keeping VMs apart
// names no more than there are nodes for: during a rolling update the newest stays out of it
// until an old one is gone.
func (r *HAReconciler) reconcileRules(ctx context.Context, cluster *clusterv1.Cluster, pool string, s *haState, members, allowed []string) error {
	apartID, nodesID := haRuleID(pool, apartRule), haRuleID(pool, nodesRule)
	limit := len(s.nodes)
	var onNodes *haRuleConfig
	if allowed != nil && len(members) > 0 {
		onNodes = &haRuleConfig{Rule: nodesID, Type: "node-affinity", Resources: strings.Join(members, ","), Nodes: strings.Join(allowed, ","), Strict: true}
		limit = min(limit, len(allowed))
	}
	current := s.rules[apartID]
	var apart *haRuleConfig
	if chosen := apartResources(members, splitList(current.Resources), limit); len(chosen) > 1 {
		apart = &haRuleConfig{Rule: apartID, Type: "resource-affinity", Resources: strings.Join(chosen, ","), Affinity: "negative"}
	}
	// Proxmox VE checks the rules together: fewer VMs to keep apart go in before fewer nodes, more
	// nodes before more VMs.
	steps := []func() error{
		func() error { return r.applyRule(ctx, cluster, pool, s, nodesID, onNodes) },
		func() error { return r.applyRule(ctx, cluster, pool, s, apartID, apart) },
	}
	if apart == nil || len(splitList(apart.Resources)) < len(splitList(current.Resources)) {
		slices.Reverse(steps)
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

// apartResources picks at most limit of the members, those the rule already names first.
func apartResources(members, current []string, limit int) []string {
	chosen := slices.DeleteFunc(slices.Clone(current), func(sid string) bool { return !slices.Contains(members, sid) })
	for _, sid := range members {
		if !slices.Contains(chosen, sid) {
			chosen = append(chosen, sid)
		}
	}
	chosen = chosen[:min(len(chosen), limit)]
	slices.Sort(chosen)
	return chosen
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	list := strings.Split(s, ",")
	slices.Sort(list)
	return list
}

// applyRule writes the rule as wanted, or removes it when want is nil.
func (r *HAReconciler) applyRule(ctx context.Context, cluster *clusterv1.Cluster, pool string, s *haState, id string, want *haRuleConfig) error {
	have, exists := s.rules[id]
	path := "/cluster/ha/rules/" + id
	if exists && have.Comment != HAComment(pool) {
		r.warnf(cluster, "HA rule %s has a comment that is not Kubehenge's, so Kubehenge leaves it alone. Set its comment to %q, or remove it.", id, HAComment(pool))
		return nil
	}
	switch {
	case want == nil && !exists:
		return nil
	case want == nil:
		if err := r.HA.Delete(ctx, path, nil); err != nil && !isMissing(err) {
			return fmt.Errorf("removing HA rule %s: %w", id, err)
		}
		delete(s.rules, id)
		return nil
	case exists && slices.Equal(splitList(have.Resources), splitList(want.Resources)) && slices.Equal(splitList(have.Nodes), splitList(want.Nodes)) &&
		have.Strict == want.Strict && have.Affinity == want.Affinity && !bool(have.Disable):
		return nil
	}
	params := map[string]any{"type": want.Type, "resources": want.Resources}
	if want.Nodes != "" {
		params["nodes"] = want.Nodes
	}
	if want.Type == "node-affinity" {
		params["strict"] = 1
	} else {
		params["affinity"] = "negative"
	}
	var err error
	if exists {
		params["disable"] = 0
		err = r.HA.Put(ctx, path, params, nil)
	} else {
		params["rule"], params["comment"] = id, HAComment(pool)
		err = r.HA.Post(ctx, "/cluster/ha/rules", params, nil)
	}
	if err != nil {
		return fmt.Errorf("writing HA rule %s: %w", id, err)
	}
	rule := *want
	rule.Comment = HAComment(pool)
	s.rules[id] = rule
	return nil
}

// forget drops a removed HA resource from the rules, and a rule left without resources, as Proxmox
// VE does.
func (s *haState) forget(sid string) {
	for id, rule := range s.rules {
		resources := slices.DeleteFunc(splitList(rule.Resources), func(r string) bool { return r == sid })
		if len(resources) == 0 {
			delete(s.rules, id)
			continue
		}
		rule.Resources = strings.Join(resources, ",")
		s.rules[id] = rule
	}
}
