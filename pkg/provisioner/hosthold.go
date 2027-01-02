package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/luthermonson/go-proxmox"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

const RemediationHeldCondition = "RemediationHeld"

const (
	HeldNodeOffline        = "NodeOffline"
	HeldNodeMaintenance    = "NodeMaintenance"
	HeldStorageUnavailable = "StorageUnavailable"
	HeldVMMoved            = "VMMoved"
	HeldVMLocked           = "VMLocked"
	HeldVMStopped          = "VMStopped"
	HeldNodeRecovering     = "NodeRecovering"
)

const StorageUnavailableCondition = "StorageUnavailable"

const StorageMissingReason = "Missing"

const StorageUnavailableReason = "Unavailable"

const (
	HoldAnnotation      = "kubehenge.dev/remediation-hold"
	HoldSinceAnnotation = "kubehenge.dev/remediation-hold-since"

	HoldUntilAnnotation = "kubehenge.dev/remediation-hold-until"

	nodeStatusOnline = "online"
	storageAvailable = "available"
	holdClockLayout  = "15:04 MST"
)

var holdReasons = []string{HeldNodeOffline, HeldNodeMaintenance, HeldStorageUnavailable, HeldVMMoved, HeldVMLocked, HeldVMStopped, HeldNodeRecovering}

type machineHold struct {
	reason string
	text   string
}

type pveNodeUse struct {
	Node   string `json:"node"`
	Status string `json:"status"`
}

const haStatusPath = "/cluster/ha/status/manager_status"

type pveHAStatus struct {
	ManagerStatus pveHAManager `json:"manager_status"`
}

type pveHAManager struct {
	NodeStatus map[string]string `json:"node_status"`
}

const (
	haMaintenanceState = "maintenance"
	haGoneState        = "gone"
)

func haNodeSets(ctx context.Context, r proxmoxReader) (map[string]bool, map[string]bool, error) {
	var status pveHAStatus
	if err := r.Get(ctx, haStatusPath, &status); err != nil {
		return nil, nil, fmt.Errorf("reading the HA manager's status: %w", err)
	}
	maintenance, gone := map[string]bool{}, map[string]bool{}
	for node, state := range status.ManagerStatus.NodeStatus {
		switch state {
		case haMaintenanceState:
			maintenance[node] = true
		case haGoneState:
			gone[node] = true
		}
	}
	return maintenance, gone, nil
}

func haMaintenance(ctx context.Context, r proxmoxReader) (map[string]bool, error) {
	maintenance, _, err := haNodeSets(ctx, r)
	return maintenance, err
}

func removedNodes(ctx context.Context, r proxmoxReader, guests map[int64]pveGuest) (map[string]bool, error) {
	var members []pveNodeUse
	if err := r.Get(ctx, pve.ClusterMembersPath, &members); err != nil {
		return nil, fmt.Errorf("reading the cluster's nodes: %w", err)
	}
	if len(members) == 0 {
		return map[string]bool{}, nil
	}
	listed := make(map[string]bool, len(members))
	for _, m := range members {
		listed[m.Node] = true
	}
	removed := map[string]bool{}
	for _, g := range guests {
		if !listed[g.Node] {
			removed[g.Node] = true
		}
	}
	return removed, nil
}

func hostFactsOf(ctx context.Context, r proxmoxReader, guests map[int64]pveGuest, lastErr *string) (map[string]bool, map[string]bool) {
	maintenance, gone, err := haNodeSets(ctx, r)
	if err == nil {
		var removed map[string]bool
		removed, err = removedNodes(ctx, r, guests)
		maps.Copy(gone, removed)
	}
	switch {
	case err == nil:
		*lastErr = ""
	case errors.Is(err, proxmox.ErrNotAuthorized):
		*lastErr = err.Error()
	case err.Error() != *lastErr:
		*lastErr = err.Error()
		ctrl.LoggerFrom(ctx).WithName("ha-status").Error(err, "the HA manager's status or the cluster's nodes are not read")
	}
	return maintenance, gone
}

func downNodes(storage string, storages []pveStorageUse) map[string]bool {
	down := map[string]bool{}
	for _, s := range storages {
		if s.Storage == storage && s.Status != storageAvailable {
			down[s.Node] = true
		}
	}
	return down
}

func holdOf(vm *clusterVM, storage, pool string, look *vmLook) *machineHold {
	g, ok := look.guests[vm.vmid]
	if !ok {
		return nil
	}
	switch status, listed := look.nodes[g.Node]; {
	case listed && status != nodeStatusOnline && look.noQuorum:
		return &machineHold{HeldNodeOffline, "Proxmox VE has no quorum on the node Kubehenge talks to"}
	case listed && status != nodeStatusOnline:
		return &machineHold{HeldNodeOffline, fmt.Sprintf("Proxmox VE node %s is offline", g.Node)}
	case look.maintenance[g.Node]:
		return &machineHold{HeldNodeMaintenance, fmt.Sprintf("Proxmox VE node %s is in maintenance", g.Node)}
	case storage != "" && look.storageDown(storage)[g.Node]:
		return &machineHold{HeldStorageUnavailable, fmt.Sprintf("Storage %s is unavailable on %s", storage, g.Node)}
	case g.Pool != pool:
		return &machineHold{HeldVMMoved, fmt.Sprintf("VM %d left pool %s", vm.vmid, pool)}
	case slices.Contains(transientLocks, g.Lock):
		return &machineHold{HeldVMLocked, fmt.Sprintf("VM %d is locked by %s", vm.vmid, g.Lock)}
	case g.Status == guestStopped:
		return &machineHold{HeldVMStopped, fmt.Sprintf("VM %d is stopped", vm.vmid)}
	}
	return nil
}

func (l *vmLook) storageDown(storage string) map[string]bool {
	return downNodes(storage, l.storages)
}

func storageUnavailableCondition(storage string, vms []clusterVM, look *vmLook, ceiling time.Duration) *metav1.Condition {
	if !slices.ContainsFunc(look.storages, func(s pveStorageUse) bool { return s.Storage == storage }) {
		return &metav1.Condition{
			Status: metav1.ConditionTrue, Reason: StorageMissingReason,
			Message: fmt.Sprintf("Storage %s is not in Proxmox VE. Add it again under the same ID.", storage),
		}
	}
	down := look.storageDown(storage)
	var nodes []string
	for _, vm := range vms {
		g, ok := look.guests[vm.vmid]
		if !ok || !down[g.Node] || slices.Contains(nodes, g.Node) {
			continue
		}
		if status, listed := look.nodes[g.Node]; listed && status != nodeStatusOnline || look.gone[g.Node] {
			continue
		}
		nodes = append(nodes, g.Node)
	}
	if len(nodes) == 0 {
		return nil
	}
	slices.Sort(nodes)
	waits := "while it is gone"
	if ceiling > 0 {
		waits = fmt.Sprintf("for %d minutes", int(ceiling/time.Minute))
	}
	return &metav1.Condition{
		Status: metav1.ConditionTrue, Reason: StorageUnavailableReason,
		Message: fmt.Sprintf("Storage %s is unavailable on %s. Its machines are not replaced %s. Bring the storage back in Proxmox VE.",
			storage, strings.Join(nodes, ", "), waits),
	}
}

func (w *VMWatch) holdMachines(ctx context.Context, vms []clusterVM, storage, pool string, look *vmLook, ceiling time.Duration) (*metav1.Condition, error) {
	now := w.now()
	if look.noQuorum {
		ceiling = 0
	}
	var held []string
	found := map[string]bool{}
	var errs []error
	for _, vm := range vms {
		if look.goneGuest(vm.vmid) {
			errs = append(errs, w.releaseMachine(ctx, vm.m))
			continue
		}
		kept, reason, err := w.holdMachine(ctx, &vm, holdOf(&vm, storage, pool, look), now, ceiling)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if kept == "" {
			continue
		}
		found[reason] = true
		held = append(held, kept)
	}
	if len(held) == 0 {
		return nil, errors.Join(errs...)
	}
	var worst string
	for _, r := range holdReasons {
		if found[r] {
			worst = r
			break
		}
	}
	return &metav1.Condition{
		Status: metav1.ConditionTrue, Reason: worst,
		Message: strings.Join(held, "; "),
	}, errors.Join(errs...)
}

func (l *vmLook) goneGuest(vmid int64) bool {
	g, ok := l.guests[vmid]
	return ok && l.gone[g.Node]
}

func (w *VMWatch) releaseMachine(ctx context.Context, m *clusterv1.Machine) error {
	_, ours := m.Annotations[HoldAnnotation]
	if _, hasSince := m.Annotations[HoldSinceAnnotation]; !ours && !hasSince {
		return nil
	}
	return w.patchHold(ctx, m, map[string]*string{
		clusterv1.MachineSkipRemediationAnnotation: nil, HoldAnnotation: nil, HoldSinceAnnotation: nil, HoldUntilAnnotation: nil,
	})
}

func (w *VMWatch) holdMachine(ctx context.Context, vm *clusterVM, cause *machineHold, now time.Time, ceiling time.Duration) (string, string, error) {
	m := vm.m
	_, ours := m.Annotations[HoldAnnotation]
	sinceText, hasSince := m.Annotations[HoldSinceAnnotation]
	since, _ := time.Parse(time.RFC3339, sinceText)
	_, skipping := m.Annotations[clusterv1.MachineSkipRemediationAnnotation]
	expired := hasSince && ceiling > 0 && now.Sub(since) >= ceiling
	if cause == nil && ours && !hasSince {
		cause = awaitingReady(m)
	}
	switch {
	case cause != nil && skipping && !ours && !hasSince:
		return "", "", nil
	case cause != nil && expired:
		if !skipping && !ours {
			return "", "", nil
		}
		return "", "", w.patchHold(ctx, m, map[string]*string{
			clusterv1.MachineSkipRemediationAnnotation: nil, HoldAnnotation: nil, HoldUntilAnnotation: nil,
		})
	case cause != nil:
		if !hasSince {
			since = now
		}
		if err := w.writeHold(ctx, m, cause.text, since, ceiling); err != nil {
			return "", "", err
		}
		return holdLine(vm.machine, cause.text, since, ceiling), cause.reason, nil
	case ours && !expired && !meta.IsStatusConditionTrue(m.Status.Conditions, clusterv1.MachineNodeReadyCondition):
		return holdLine(vm.machine, "its node is not Ready yet", since, ceiling), HeldNodeRecovering, nil
	case ours || hasSince:
		return "", "", w.patchHold(ctx, m, map[string]*string{
			clusterv1.MachineSkipRemediationAnnotation: nil, HoldAnnotation: nil, HoldSinceAnnotation: nil, HoldUntilAnnotation: nil,
		})
	}
	return "", "", nil
}

func (w *VMWatch) writeHold(ctx context.Context, m *clusterv1.Machine, why string, since time.Time, ceiling time.Duration) error {
	var until *string
	if ceiling > 0 {
		until = new(since.Add(ceiling).UTC().Format(time.RFC3339))
	}
	_, skipping := m.Annotations[clusterv1.MachineSkipRemediationAnnotation]
	_, hasSince := m.Annotations[HoldSinceAnnotation]
	current, hasUntil := m.Annotations[HoldUntilAnnotation]
	if m.Annotations[HoldAnnotation] == why && skipping && hasSince && hasUntil == (until != nil) && (until == nil || current == *until) {
		return nil
	}
	return w.patchHold(ctx, m, map[string]*string{
		clusterv1.MachineSkipRemediationAnnotation: new(""),
		HoldAnnotation:      &why,
		HoldSinceAnnotation: new(since.UTC().Format(time.RFC3339)),
		HoldUntilAnnotation: until,
	})
}

func awaitingReady(m *clusterv1.Machine) *machineHold {
	if meta.IsStatusConditionTrue(m.Status.Conditions, clusterv1.MachineNodeReadyCondition) {
		return nil
	}
	return &machineHold{HeldNodeRecovering, "its node is not Ready yet"}
}

func holdLine(machine, why string, since time.Time, ceiling time.Duration) string {
	if ceiling == 0 {
		return fmt.Sprintf("%s: %s, replacement waits for the host", machine, why)
	}
	return fmt.Sprintf("%s: %s, replacement waits until %s", machine, why, since.Add(ceiling).UTC().Format(holdClockLayout))
}

const HostOutageGraceVariable = "hostOutageGraceMinutes"

const DefaultHostOutageGraceMinutes = 30

const MinHostOutageGraceMinutes = 5

const MaxHostOutageGraceMinutes = 7 * 24 * 60

func validateHostOutageGrace(c *clusterv1.Cluster) field.ErrorList {
	minutes, set, err := optionalVariable[int](c, HostOutageGraceVariable)
	path := field.NewPath("spec", "topology", "variables").Key(HostOutageGraceVariable)
	switch {
	case err != nil:
		return field.ErrorList{field.Invalid(path, HostOutageGraceVariable, "a whole number of minutes")}
	case !set, minutes == 0, minutes >= MinHostOutageGraceMinutes && minutes <= MaxHostOutageGraceMinutes:
		return nil
	}
	return field.ErrorList{field.Invalid(path, minutes, fmt.Sprintf("0 for no ceiling, or %d to %d minutes", MinHostOutageGraceMinutes, MaxHostOutageGraceMinutes))}
}

func hostOutageGrace(c *clusterv1.Cluster) (time.Duration, error) {
	minutes, set, err := optionalVariable[int](c, HostOutageGraceVariable)
	if err != nil {
		return 0, err
	}
	if !set {
		minutes = DefaultHostOutageGraceMinutes
	}
	return time.Duration(minutes) * time.Minute, nil
}

func (w *VMWatch) patchHold(ctx context.Context, m *clusterv1.Machine, annotations map[string]*string) error {
	body, err := json.Marshal(map[string]any{"metadata": map[string]any{annotationsKey: annotations}})
	if err != nil {
		return fmt.Errorf("encoding the hold on machine %s: %w", m.Name, err)
	}
	target := &clusterv1.Machine{}
	target.Namespace, target.Name = m.Namespace, m.Name
	if err := w.Client.Patch(ctx, target, client.RawPatch(types.MergePatchType, body)); err != nil {
		return fmt.Errorf("holding machine %s: %w", m.Name, err)
	}
	return nil
}
