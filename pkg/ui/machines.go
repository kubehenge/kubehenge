package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

func machineOf(m *clusterv1.Machine, proxmoxNode string) machineView {
	mv := machineView{
		Name:        m.Name,
		Node:        m.Status.NodeRef.Name,
		ProxmoxNode: proxmoxNode,
		Role:        workerRole,
		Version:     m.Spec.Version,
		Phase:       m.Status.Phase,
		Ready:       meta.IsStatusConditionTrue(m.Status.Conditions, clusterv1.MachineReadyCondition),
		Created:     m.CreationTimestamp.Time,
	}
	if _, cp := m.Labels[clusterv1.MachineControlPlaneLabel]; cp {
		mv.Role = controlPlaneRole
	} else {
		mv.Pool = m.Labels[clusterv1.ClusterTopologyMachineDeploymentNameLabel]
	}
	mv.Waiting = waitingOn(m)
	mv.State, _ = runStateOf(m, time.Time{})
	if _, marked := m.Annotations[clusterv1.RemediateMachineAnnotation]; marked {
		mv.Replacing = true
		if owner := meta.FindStatusCondition(m.Status.Conditions, clusterv1.MachineOwnerRemediatedCondition); owner != nil && owner.Message != "" {
			mv.Waiting = owner.Message
		}
	}
	if why, held := m.Annotations[provisioner.HoldAnnotation]; held {
		mv.Held = why
		if until, err := time.Parse(time.RFC3339, m.Annotations[provisioner.HoldUntilAnnotation]); err == nil {
			mv.HeldUntil = until
		}
	}
	if stalled := meta.FindStatusCondition(m.Status.Conditions, provisioner.MachineDeletionStalledCondition); stalled != nil && !m.DeletionTimestamp.IsZero() {
		mv.Stalled = stalled.Message
	}
	mv.ForgetRefused = m.Annotations[provisioner.ForgetRefusedAnnotation]
	for _, a := range m.Status.Addresses {
		if a.Type == clusterv1.MachineInternalIP || a.Type == clusterv1.MachineExternalIP {
			mv.Addresses = append(mv.Addresses, a.Address)
		}
	}
	return mv
}

func waitingOn(m *clusterv1.Machine) string {
	ready := meta.IsStatusConditionTrue(m.Status.Conditions, clusterv1.MachineReadyCondition)
	waiting := ""
	if c := meta.FindStatusCondition(m.Status.Conditions, clusterv1.MachineReadyCondition); c != nil && !ready {
		waiting = c.Message
	}
	if c := meta.FindStatusCondition(m.Status.Conditions, provisioner.AddressUnavailableCondition); c != nil && c.Status == metav1.ConditionTrue && !ready {
		waiting = c.Message
	}
	if c := meta.FindStatusCondition(m.Status.Conditions, provisioner.FirewallNotWrittenCondition); c != nil && c.Status == metav1.ConditionTrue {
		waiting = c.Message
	}
	return waiting
}

func machineBlocks(c *clusterv1.Cluster, role string, now time.Time) map[string]block {
	b := map[string]block{}
	moving, rolling := changing(c, now)
	paused := ptr.Deref(c.Spec.Paused, false)
	switch {
	case paused:
		b[actionReplace] = block{Why: "Cluster paused", Fix: "Resume the cluster first"}
		b[actionDeleteMachine] = b[actionReplace]
	case rolling:
		moving.Fix = "Try again once it has settled"
		b[actionReplace] = moving
		b[actionDeleteMachine] = moving
	}
	if _, set := b[actionReplace]; !set && role == controlPlaneRole && ptr.Deref(c.Spec.Topology.ControlPlane.Replicas, 1) < provisioner.QuorumSafeReplicas {
		b[actionReplace] = block{
			Why: fmt.Sprintf("Needs %d control-plane nodes", provisioner.QuorumSafeReplicas),
			Fix: "Scale the control plane up first",
		}
	}
	return b
}

func (s *Server) replaceableMachine(w http.ResponseWriter, r *http.Request, u user) (*clusterv1.Cluster, *clusterv1.Machine, bool) {
	c, m, ok := s.liveMachine(w, r, u, privChange)
	if !ok {
		return nil, nil, false
	}
	role := workerRole
	if _, cp := m.Labels[clusterv1.MachineControlPlaneLabel]; cp {
		role = controlPlaneRole
	}
	if b, blocked := machineBlocks(c, role, s.now())[actionReplace]; blocked {
		writeError(w, http.StatusConflict, b.refusal())
		return nil, nil, false
	}
	return c, m, true
}

func (s *Server) replaceMachine(w http.ResponseWriter, r *http.Request, u user) {
	c, m, ok := s.replaceableMachine(w, r, u)
	if !ok {
		return
	}
	s.annotateMachine(w, r, u, c, m, fmt.Appendf(nil, `{"metadata":{"annotations":{%q:""}}}`, clusterv1.RemediateMachineAnnotation))
}

func (s *Server) keepMachine(w http.ResponseWriter, r *http.Request, u user) {
	s.patchMachine(w, r, u, fmt.Appendf(nil, `{"metadata":{"annotations":{%q:null}}}`, clusterv1.RemediateMachineAnnotation))
}

type forgetRequest struct {
	Confirm string `json:"confirm"`
}

func forgetRefusal(m *clusterv1.Machine) string {
	if m.DeletionTimestamp.IsZero() {
		return "The machine is not being deleted."
	}
	return ""
}

func (s *Server) forgetMachine(w http.ResponseWriter, r *http.Request, u user) {
	c, m, ok := s.clusterMachine(w, r, u, privKubeconfig)
	if !ok {
		return
	}
	var req forgetRequest
	if !readJSON(w, r, &req) {
		return
	}
	switch {
	case req.Confirm != m.Name:
		writeError(w, http.StatusUnprocessableEntity, "type the machine's name to confirm")
		return
	case refuse(w, forgetRefusal(m)):
		return
	}
	if err := annotate(r.Context(), u.kube, m, map[string]any{provisioner.ForgetAnnotation: m.Name, provisioner.ForgetRefusedAnnotation: nil}); err != nil {
		s.kubeError(w, r, err)
		return
	}
	s.Log.Info("asked to forget a machine", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name, "machine", m.Name)
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) cordonMachine(w http.ResponseWriter, r *http.Request, u user) {
	s.cordon(w, r, u, true)
}

func (s *Server) uncordonMachine(w http.ResponseWriter, r *http.Request, u user) {
	s.cordon(w, r, u, false)
}

func (s *Server) cordonTarget(ctx context.Context, w http.ResponseWriter, r *http.Request, u user) (*clusterv1.Cluster, *clusterv1.Machine, *Workload) {
	c, m, ok := s.liveMachine(w, r, u, privChange)
	if !ok {
		return nil, nil, nil
	}
	if m.Status.NodeRef.Name == "" {
		writeError(w, http.StatusConflict, "The machine has no node yet.")
		return nil, nil, nil
	}
	wl, ranOut, err := s.reach(ctx, u.kube, c, provisioner.IdentityNodes)
	switch {
	case err != nil:
		s.kubeError(w, r, err)
	case wl == nil && ranOut.IsZero():
		writeError(w, http.StatusConflict, "Node access to this cluster is not set up yet. "+setsUpAccess)
	case wl == nil:
		writeError(w, http.StatusConflict, "Access to the cluster expired. Waiting for it to answer.")
	default:
		return c, m, wl
	}
	return nil, nil, nil
}

func (s *Server) cordon(w http.ResponseWriter, r *http.Request, u user, cordoned bool) {
	ctx, cancel := context.WithTimeout(r.Context(), healthDeadline)
	defer cancel()
	c, m, wl := s.cordonTarget(ctx, w, r, u)
	if wl == nil {
		return
	}
	node := m.Status.NodeRef.Name
	patch := fmt.Appendf(nil, `{"spec":{"unschedulable":%t}}`, cordoned)
	if _, err := wl.Kube.CoreV1().Nodes().Patch(ctx, node, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		if apierrors.IsNotFound(err) {
			writeError(w, http.StatusConflict, "Node "+node+" is not in the cluster.")
			return
		}
		s.Log.Info("a cluster's node request failed", "cluster", c.Namespace+"/"+c.Name, "node", node, "error", err)
		writeError(w, http.StatusBadGateway, "the cluster did not answer")
		return
	}
	s.Log.Info("node cordon set", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name, "node", node, "cordoned", cordoned)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) rebootTarget(w http.ResponseWriter, r *http.Request, u user) (*clusterv1.Cluster, *clusterv1.Machine, *pve.Member) {
	c, m, ok := s.liveMachine(w, r, u, privPower)
	if !ok {
		return nil, nil, nil
	}
	pool, err := s.clusterPool(c)
	if err != nil {
		writeError(w, http.StatusNotFound, "no such cluster")
		return nil, nil, nil
	}
	vms, err := s.clusterVMs(r, u, c, pool)
	if errors.Is(err, pve.ErrForbidden) {
		writeError(w, http.StatusForbidden, missingPrivilege(u, privPoolAudit, pool))
		return nil, nil, nil
	}
	if err != nil {
		s.proxmoxError(w, r, err)
		return nil, nil, nil
	}
	vm, found := vms.of(m.Spec.InfrastructureRef.Name)
	if !found || vm.VMID == 0 || vm.Node == "" {
		writeError(w, http.StatusConflict, "The machine has no VM in the cluster's pool.")
		return nil, nil, nil
	}
	return c, m, &vm
}

func (s *Server) rebootMachine(w http.ResponseWriter, r *http.Request, u user) {
	c, m, vm := s.rebootTarget(w, r, u)
	if vm == nil {
		return
	}
	ctx, err := s.onCluster(r.Context(), c)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	p := s.at(ctx, u)
	if err := p.accounts.RebootVM(ctx, p.ticket, vm.Node, vm.VMID); err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	s.Log.Info("machine rebooted", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name, "machine", m.Name, "vmid", vm.VMID)
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) deletableMachine(w http.ResponseWriter, r *http.Request, u user) (*clusterv1.Cluster, *clusterv1.Machine, bool) {
	c, m, ok := s.liveMachine(w, r, u, privChange)
	if !ok {
		return nil, nil, false
	}
	if b, blocked := machineBlocks(c, workerRole, s.now())[actionDeleteMachine]; blocked {
		writeError(w, http.StatusConflict, b.refusal())
		return nil, nil, false
	}
	if _, msg := deletablePool(c, m.Labels[clusterv1.ClusterTopologyMachineDeploymentNameLabel]); msg != "" {
		writeError(w, http.StatusConflict, msg)
		return nil, nil, false
	}
	if _, marked := m.Annotations[clusterv1.DeleteMachineAnnotation]; marked || !m.DeletionTimestamp.IsZero() {
		writeError(w, http.StatusConflict, machineBeingDeleted)
		return nil, nil, false
	}
	return c, m, true
}

func (s *Server) deleteMachine(w http.ResponseWriter, r *http.Request, u user) {
	c, m, ok := s.deletableMachine(w, r, u)
	if !ok {
		return
	}
	pool := m.Labels[clusterv1.ClusterTopologyMachineDeploymentNameLabel]
	ctx := r.Context()
	won, err := markToDelete(ctx, u.kube, client.ObjectKeyFromObject(m))
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	if !won {
		writeError(w, http.StatusConflict, machineBeingDeleted)
		return
	}
	mark := func(ctx context.Context, v any) error {
		return annotate(ctx, u.kube, m, map[string]any{clusterv1.DeleteMachineAnnotation: v})
	}
	refused, err := shrinkPool(ctx, u.kube, client.ObjectKeyFromObject(c), pool)
	if refused != "" || err != nil {
		if undoErr := mark(ctx, nil); undoErr != nil {
			s.Log.Error("unmarking a machine whose pool did not shrink", "machine", m.Namespace+"/"+m.Name, "error", undoErr)
		}
		if err != nil {
			s.kubeError(w, r, err)
			return
		}
		writeError(w, http.StatusConflict, refused)
		return
	}
	s.Log.Info("machine deleted", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name, "machine", m.Name, "pool", pool)
	w.WriteHeader(http.StatusNoContent)
}

const machineBeingDeleted = "The machine is already being deleted."

func markToDelete(ctx context.Context, kube client.Client, key client.ObjectKey) (bool, error) {
	won := false
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		m := &clusterv1.Machine{}
		if err := kube.Get(ctx, key, m); err != nil {
			return fmt.Errorf("reading the machine: %w", err)
		}
		if _, marked := m.Annotations[clusterv1.DeleteMachineAnnotation]; marked || m.DeletionTimestamp != nil {
			won = false
			return nil
		}
		before := m.DeepCopy()
		metav1.SetMetaDataAnnotation(&m.ObjectMeta, clusterv1.DeleteMachineAnnotation, "")
		if err := kube.Patch(ctx, m, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
			return fmt.Errorf("marking machine %s: %w", key.Name, err)
		}
		won = true
		return nil
	})
	return won, err //nolint:wrapcheck // kubeError answers as the API server did
}

func deletablePool(c *clusterv1.Cluster, pool string) (int, string) {
	i := slices.IndexFunc(c.Spec.Topology.Workers.MachineDeployments, func(md clusterv1.MachineDeploymentTopology) bool { return md.Name == pool })
	switch {
	case pool == "" || i < 0:
		return i, "Only a worker pool's machine can be deleted. Replace a control-plane node instead."
	case isAutoscaled(c, pool):
		return i, "Pool " + provisioner.PoolLabel(pool, provisioner.TopologyPools(c)) + " is autoscaled. Switch autoscaling off to delete a worker."
	}
	return i, ""
}

func shrinkPool(ctx context.Context, kube client.Client, key client.ObjectKey, pool string) (string, error) {
	refused := ""
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		c := &clusterv1.Cluster{}
		if err := kube.Get(ctx, key, c); err != nil {
			return fmt.Errorf("reading the cluster: %w", err)
		}
		i, msg := deletablePool(c, pool)
		if refused = msg; msg != "" {
			return nil
		}
		before := c.DeepCopy()
		md := &c.Spec.Topology.Workers.MachineDeployments[i]
		md.Replicas = new(max(ptr.Deref(md.Replicas, 1)-1, 0))
		if err := kube.Patch(ctx, c, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})); err != nil {
			return fmt.Errorf("shrinking pool %s: %w", pool, err)
		}
		return nil
	})
	return refused, err //nolint:wrapcheck // kubeError answers as the API server did
}

func (s *Server) liveMachine(w http.ResponseWriter, r *http.Request, u user, privs ...string) (*clusterv1.Cluster, *clusterv1.Machine, bool) {
	c, m, ok := s.clusterMachine(w, r, u, privs...)
	if ok && refuseDeleting(w, c) {
		return nil, nil, false
	}
	return c, m, ok
}

func (s *Server) clusterMachine(w http.ResponseWriter, r *http.Request, u user, privs ...string) (*clusterv1.Cluster, *clusterv1.Machine, bool) {
	c, _, ok := s.cluster(w, r, u, privs...)
	if !ok {
		return nil, nil, false
	}
	m := &clusterv1.Machine{}
	err := u.kube.Get(r.Context(), client.ObjectKey{Namespace: c.Namespace, Name: r.PathValue("machine")}, m)
	if err != nil && !apierrors.IsNotFound(err) {
		s.kubeError(w, r, err)
		return nil, nil, false
	}
	if err != nil || m.Labels[clusterv1.ClusterNameLabel] != c.Name {
		writeError(w, http.StatusNotFound, "no such machine")
		return nil, nil, false
	}
	return c, m, true
}

func (s *Server) patchMachine(w http.ResponseWriter, r *http.Request, u user, patch []byte) {
	c, m, ok := s.liveMachine(w, r, u, privChange)
	if !ok {
		return
	}
	s.annotateMachine(w, r, u, c, m, patch)
}

func (s *Server) annotateMachine(w http.ResponseWriter, r *http.Request, u user, c *clusterv1.Cluster, m *clusterv1.Machine, patch []byte) {
	if err := u.kube.Patch(r.Context(), m, client.RawPatch(types.MergePatchType, patch)); err != nil {
		s.kubeError(w, r, err)
		return
	}
	s.Log.Info("machine changed", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name, "machine", m.Name, "patch", string(patch))
	w.WriteHeader(http.StatusNoContent)
}

func annotate(ctx context.Context, kube client.Client, obj client.Object, values map[string]any) error {
	raw, err := json.Marshal(map[string]any{"metadata": map[string]any{annotationsKey: values}})
	if err != nil {
		return fmt.Errorf("encoding the annotations: %w", err)
	}
	return kube.Patch(ctx, obj, client.RawPatch(types.MergePatchType, raw)) //nolint:wrapcheck // kubeError answers as the API server did
}
