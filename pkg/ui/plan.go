package ui

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const (
	effectNone         = "none"
	effectScales       = "scales"
	effectControlPlane = "control-plane"
	effectWorkers      = "workers"
	effectAll          = "all"
)

type plannedChange struct {
	Setting string `json:"setting"`
	Effect  string `json:"effect"`
}

type planView struct {
	Cluster  clusterView     `json:"cluster"`
	Changes  []plannedChange `json:"changes"`
	Warnings []string        `json:"warnings,omitempty"`
}

const PausedWarning = "The cluster is paused. This change waits until you resume it."

func planWarnings(after *clusterv1.Cluster, changes []plannedChange) []string {
	var out []string
	if ptr.Deref(after.Spec.Paused, false) {
		out = append(out, PausedWarning)
	}
	if slices.ContainsFunc(changes, func(c plannedChange) bool { return c.Setting == provisioner.NodeCustomisationVariable }) {
		if n, _, err := provisioner.NodeCustomisationOf(after); err == nil {
			if roles := n.ReferenceRoles(); len(roles) > 0 {
				out = append(out, provisioner.NodeCustomisationRolls(roles))
			}
		}
	}
	if r := after.Spec.Topology.ControlPlane.Replicas; r == nil || *r != 1 {
		return out
	}
	if slices.ContainsFunc(changes, func(c plannedChange) bool { return c.Effect == effectControlPlane || c.Effect == effectAll }) {
		out = append(out, provisioner.SingleControlPlaneRoll)
	}
	return out
}

func (s *Server) planCluster(w http.ResponseWriter, r *http.Request, u user) {
	ctx, warned := collectWarnings(r.Context())
	ch, ok := s.writeChange(ctx, w, r, u, func(ctx context.Context, ch *changed) error {
		return u.kube.Update(ctx, ch.c, client.DryRunAll)
	})
	if !ok {
		return
	}
	changes, err := plannedOf(r.Context(), u, ch)
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	warnings := planWarnings(ch.c, changes)
	if provisioner.RemovesEveryWorker(ch.before, ch.c) {
		warnings = append(warnings, provisioner.NoWorkersLeft)
	}
	for _, warning := range *warned {
		if !slices.Contains(warnings, warning) {
			warnings = append(warnings, warning)
		}
	}
	writeJSON(w, http.StatusOK, planView{
		Cluster: s.view(ch.c, ch.access.path, ch.access.held, u.namespaces), Changes: changes, Warnings: warnings,
	})
}

func plannedOf(ctx context.Context, u user, ch *changed) ([]plannedChange, error) {
	class := &clusterv1.ClusterClass{}
	ref := ch.before.Spec.Topology.ClassRef
	if err := u.kube.Get(ctx, client.ObjectKey{Namespace: classNamespace(ref.Namespace, ch.before.Namespace), Name: ref.Name}, class); err != nil {
		return nil, fmt.Errorf("reading the cluster's class %s: %w", ref.Name, err)
	}
	return planned(ch, provisioner.VariableReach(class)), nil
}

func classNamespace(ref, cluster string) string {
	if ref != "" {
		return ref
	}
	return cluster
}

const (
	settingVersion      = "version"
	settingNetwork      = "network"
	routeSetup          = "POST /api/setup"
	routeCreateCluster  = "POST /api/clusters"
	routeCreateFromSpec = "POST /api/cluster-specs"
	settingWorkerPools  = "workerPools"
	settingPools        = "pools"
	settingAutoscaling  = "autoscaling"
)

const switchedOff = "off"

const settingPaused = "paused"

func planned(ch *changed, reach map[string]provisioner.MachineReach) []plannedChange {
	out := []plannedChange{}
	before := ch.before.Spec.Topology
	if v := ch.req.Version; v != nil && *v != before.Version {
		out = append(out, plannedChange{Setting: settingVersion, Effect: effectAll})
	}
	if n := ch.req.ControlPlaneReplicas; n != nil && (before.ControlPlane.Replicas == nil || *n != *before.ControlPlane.Replicas) {
		out = append(out, plannedChange{Setting: "controlPlaneReplicas", Effect: effectScales})
	}
	if p := ch.req.Paused; p != nil && *p != ptr.Deref(ch.before.Spec.Paused, false) {
		out = append(out, plannedChange{Setting: settingPaused, Effect: effectNone})
	}
	if len(ch.req.WorkerPools) > 0 {
		out = append(out, plannedChange{Setting: settingWorkerPools, Effect: effectScales})
	}
	if len(ch.req.Pools) > 0 {
		out = append(out, plannedChange{Setting: settingPools, Effect: poolsEffect(ch.before, ch.req.Pools)})
	}
	if ch.req.ControlPlaneTimeouts != nil {
		out = append(out, plannedChange{Setting: "controlPlaneTimeouts", Effect: effectNone})
	}
	if len(ch.req.Autoscaling) > 0 {
		out = append(out, plannedChange{Setting: settingAutoscaling, Effect: effectNone})
	}
	for _, name := range slices.Sorted(maps.Keys(ch.req.Variables)) {
		if sameJSON(variableValue(ch.before, name), ch.req.Variables[name]) {
			continue
		}
		out = append(out, plannedChange{Setting: name, Effect: effectOf(reach[name])})
	}
	return out
}

func effectOf(m provisioner.MachineReach) string {
	switch {
	case m.ControlPlane && m.Workers:
		return effectAll
	case m.ControlPlane:
		return effectControlPlane
	case m.Workers:
		return effectWorkers
	default:
		return effectNone
	}
}
