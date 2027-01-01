package assist

import (
	"reflect"
	"slices"
	"strconv"
	"strings"

	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const (
	workerClass   = "worker"
	workerMachine = "workerMachine"
	workerNodes   = "workerNodes"
)

var marks = map[string]Change{
	clusterv1.PausedAnnotation:                {Action: ActionPause},
	provisioner.SilenceAnnotation:             {Action: ActionSilence},
	provisioner.AutoSilenceAnnotation:         {Action: ActionSilence},
	provisioner.ApplyAddonChangesAnnotation:   {Action: ActionContinue},
	provisioner.TalosUpgradeFailedAnnotation:  {Action: ActionContinue},
	provisioner.AllowDeletionAnnotation:       {Action: ActionDelete, Lost: true},
	provisioner.EtcdDefragRequestAnnotation:   {Action: ActionDefrag},
	provisioner.EtcdSnapshotRequestAnnotation: {Action: ActionSnapshot},
	provisioner.EtcdRestoreAnnotation:         {Action: ActionRestoreEtcd, Lost: true},
	provisioner.BootLogRequestAnnotation:      {Action: "get_boot_log"},
	provisioner.DeleteEtcdSnapshotsAnnotation: {Action: ActionDeleteBackup, Lost: true},
	provisioner.AbandonAnnotation:             {Action: ActionAbandon, Lost: true},
	provisioner.NodeImageRolloutAnnotation:    {Action: ActionRollOut},
	provisioner.AcknowledgedAnnotation:        {Action: ActionTrust, Weaker: true},
}

func (c *classifier) marks(kind string, was, is map[string]string) {
	for _, key := range union(was, is) {
		a, had := was[key]
		b, has := is[key]
		if had == has && a == b {
			continue
		}
		change, ok := marks[key]
		forged := key == provisioner.TalosUpgradeFailedAnnotation && has
		takenBack := key == provisioner.AllowDeletionAnnotation && !has
		switch {
		case !ok && kind == "labels":
			change = Change{Action: ActionSettings}
		case !ok || kind != "annotations" || forged || takenBack:
			change = Change{Action: ActionTrust}
		}
		change.Weaker = change.Weaker && has
		change.Field, change.Old, change.New = kind+"["+key+"]", changedValue, changedValue
		c.changes = append(c.changes, change)
	}
}

func (c *classifier) topology() {
	was, is := &c.before.Spec, &c.after.Spec
	if a, b := was.Topology.Version, is.Topology.Version; a != b {
		c.changes = append(c.changes, Change{Action: ActionUpgrade, Field: keyVersion, Old: a, New: b})
	}
	if a, b := ptr.Deref(was.Paused, false), ptr.Deref(is.Paused, false); a != b {
		old, _ := show(a, offValue)
		now, _ := show(b, offValue)
		c.changes = append(c.changes, Change{Action: ActionPause, Field: keyPaused, Old: old, New: now})
	}
	c.count("controlPlaneReplicas", ptr.Deref(was.Topology.ControlPlane.Replicas, 1), ptr.Deref(is.Topology.ControlPlane.Replicas, 1))
	class := provisioner.NodeTimeouts{
		Drain:        c.class.Spec.ControlPlane.Deletion.NodeDrainTimeoutSeconds,
		VolumeDetach: c.class.Spec.ControlPlane.Deletion.NodeVolumeDetachTimeoutSeconds,
		Deletion:     c.class.Spec.ControlPlane.Deletion.NodeDeletionTimeoutSeconds,
	}
	c.timeouts("controlPlane", class, provisioner.NodeTimeoutsOf(&was.Topology.ControlPlane.Deletion), provisioner.NodeTimeoutsOf(&is.Topology.ControlPlane.Deletion))
}

func (c *classifier) count(field string, was, is int32) {
	change := Change{Action: ActionAdd, Field: field, Old: strconv.Itoa(int(was)), New: strconv.Itoa(int(is))}
	switch {
	case was == is:
		return
	case is < was:
		change.Action, change.Lost = ActionRemove, true
	}
	c.changes = append(c.changes, change)
}

func (c *classifier) timeouts(field string, class, was, is provisioner.NodeTimeouts) {
	for _, t := range []struct {
		name           string
		guard          bool
		class, was, is *int32
	}{
		{"nodeDrainTimeoutSeconds", true, class.Drain, was.Drain, is.Drain},
		{"nodeVolumeDetachTimeoutSeconds", true, class.VolumeDetach, was.VolumeDetach, is.VolumeDetach},
		{"nodeDeletionTimeoutSeconds", false, class.Deletion, was.Deletion, is.Deletion},
	} {
		a, b := ptr.Deref(t.was, ptr.Deref(t.class, 0)), ptr.Deref(t.is, ptr.Deref(t.class, 0))
		if a == b {
			continue
		}
		change := Change{Action: ActionSettings, Field: field + "." + t.name, Old: strconv.Itoa(int(a)), New: strconv.Itoa(int(b))}
		if t.guard && b != 0 && (a == 0 || b < a) {
			change.Action, change.Weaker = ActionTrust, true
		}
		c.changes = append(c.changes, change)
	}
}

func poolsByName(c *clusterv1.Cluster) map[string]*clusterv1.MachineDeploymentTopology {
	out := map[string]*clusterv1.MachineDeploymentTopology{}
	for i := range c.Spec.Topology.Workers.MachineDeployments {
		out[c.Spec.Topology.Workers.MachineDeployments[i].Name] = &c.Spec.Topology.Workers.MachineDeployments[i]
	}
	return out
}

func (c *classifier) pools() {
	was, is := poolsByName(c.before), poolsByName(c.after)
	for _, name := range union(was, is) {
		a, b, field := was[name], is[name], "pools["+name+"]"
		switch {
		case b == nil:
			c.changes = append(c.changes, Change{Action: ActionLossy, Field: field, Old: workers(a), New: noValue, Lost: true})
			continue
		case a == nil:
			c.changes = append(c.changes, Change{Action: ActionSettings, Field: field, Old: noValue, New: workers(b)})
			a = &clusterv1.MachineDeploymentTopology{Class: workerClass, Name: name}
		default:
			c.poolSize(field, a, b)
		}
		c.pool(field, a, b)
	}
}

func workers(md *clusterv1.MachineDeploymentTopology) string {
	if most, ok := bound(md, provisioner.AutoscalerMaxAnnotation); ok {
		least, _ := bound(md, provisioner.AutoscalerMinAnnotation)
		return strconv.Itoa(int(least)) + " to " + strconv.Itoa(int(most))
	}
	return strconv.Itoa(int(ptr.Deref(md.Replicas, 1)))
}

func bound(md *clusterv1.MachineDeploymentTopology, annotation string) (int32, bool) {
	n, err := strconv.ParseInt(md.Metadata.Annotations[annotation], 10, 32)
	return int32(n), err == nil
}

func (c *classifier) poolSize(field string, a, b *clusterv1.MachineDeploymentTopology) {
	most, wasScaled := bound(a, provisioner.AutoscalerMaxAnnotation)
	_, scaled := bound(b, provisioner.AutoscalerMaxAnnotation)
	replicas := ptr.Deref(b.Replicas, 1)
	switch {
	case !wasScaled && !scaled:
		c.count(field+".replicas", ptr.Deref(a.Replicas, 1), replicas)
	case !scaled:
		c.count(field+".replicas", most, replicas)
	}
	if halfBounded(b) {
		return
	}
	for _, limit := range []struct{ name, annotation string }{
		{"min", provisioner.AutoscalerMinAnnotation}, {"max", provisioner.AutoscalerMaxAnnotation},
	} {
		c.bound(field+".autoscaling."+limit.name, limit.annotation, a, b)
	}
}

func halfBounded(md *clusterv1.MachineDeploymentTopology) bool {
	_, least := md.Metadata.Annotations[provisioner.AutoscalerMinAnnotation]
	_, most := md.Metadata.Annotations[provisioner.AutoscalerMaxAnnotation]
	return least != most
}

func (c *classifier) bound(field, annotation string, a, b *clusterv1.MachineDeploymentTopology) {
	old, had := a.Metadata.Annotations[annotation]
	now, has := b.Metadata.Annotations[annotation]
	if had == has && old == now {
		return
	}
	was, ok1 := bound(a, annotation)
	if !had {
		was, ok1 = ptr.Deref(a.Replicas, 1), true
	}
	is, ok2 := bound(b, annotation)
	switch {
	case !has:
		c.changes = append(c.changes, Change{Action: ActionSettings, Field: field, Old: strconv.Itoa(int(was)), New: offValue})
	case !ok1 || !ok2:
		c.changes = append(c.changes, Change{Action: ActionTrust, Field: field, Old: changedValue, New: changedValue})
	case !had && was == is:
		c.changes = append(c.changes, Change{Action: ActionSettings, Field: field, Old: offValue, New: strconv.Itoa(int(is))})
	default:
		c.count(field, was, is)
	}
}

func (c *classifier) pool(field string, a, b *clusterv1.MachineDeploymentTopology) {
	c.overrides(field, a, b)
	var class provisioner.NodeTimeouts
	for i := range c.class.Spec.Workers.MachineDeployments {
		if md := &c.class.Spec.Workers.MachineDeployments[i]; md.Class == b.Class {
			class = provisioner.NodeTimeouts{
				Drain:        md.Deletion.NodeDrainTimeoutSeconds,
				VolumeDetach: md.Deletion.NodeVolumeDetachTimeoutSeconds,
				Deletion:     md.Deletion.NodeDeletionTimeoutSeconds,
			}
		}
	}
	c.timeouts(field, class, provisioner.NodeTimeoutsOfPool(&a.Deletion), provisioner.NodeTimeoutsOfPool(&b.Deletion))
	if x, y := a.Deletion.Order, b.Deletion.Order; x != y {
		c.changes = append(c.changes, Change{Action: ActionSettings, Field: field + ".deletionOrder", Old: string(x), New: string(y)})
	}
	c.rest(field, poolRest(a), poolRest(b))
}

func overridesOf(md *clusterv1.MachineDeploymentTopology) map[string]any {
	out := map[string]any{}
	for _, v := range md.Variables.Overrides {
		out[v.Name] = decode(v.Value.Raw)
	}
	return out
}

func (c *classifier) overrides(field string, a, b *clusterv1.MachineDeploymentTopology) {
	was, is := overridesOf(a), overridesOf(b)
	for _, name := range union(was, is) {
		x, own1 := was[name]
		y, own2 := is[name]
		if name != workerMachine && name != workerNodes {
			if own1 != own2 || !reflect.DeepEqual(x, y) {
				c.changes = append(c.changes, Change{Action: ActionTrust, Field: field + "." + name, Old: changedValue, New: changedValue})
			}
			continue
		}
		old, now := c.was[name], c.is[name]
		if own1 {
			old = fill(name, c.schemas[name], x)
		}
		if own2 {
			now = fill(name, c.schemas[name], y)
		}
		c.diff(name, field+"."+name, c.schemas[name], old, now, nil)
	}
}

func object(v any) map[string]any {
	return as[map[string]any](prune(decode([]byte(jsonOf(v)))))
}

func prune(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	for k, x := range m {
		if x = prune(x); x == nil {
			delete(m, k)
		} else {
			m[k] = x
		}
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

var timeoutFields = []string{"nodeDrainTimeoutSeconds", "nodeVolumeDetachTimeoutSeconds", "nodeDeletionTimeoutSeconds"}

func without(m map[string]any, path string, keys ...string) {
	if path == "" {
		for _, k := range keys {
			delete(m, k)
		}
		return
	}
	head, tail, _ := strings.Cut(path, ".")
	child, ok := m[head].(map[string]any)
	if !ok {
		return
	}
	without(child, tail, keys...)
	if len(child) == 0 {
		delete(m, head)
	}
}

func specRest(c *clusterv1.Cluster) map[string]any {
	m := object(c.Spec)
	without(m, "topology.controlPlane.deletion", timeoutFields...)
	without(m, "topology.controlPlane", "replicas")
	without(m, "topology.workers", "machineDeployments")
	without(m, "topology", keyVersion, "variables")
	without(m, "", keyPaused)
	return m
}

func poolRest(md *clusterv1.MachineDeploymentTopology) map[string]any {
	m := object(md)
	if !halfBounded(md) {
		without(m, "metadata.annotations", provisioner.AutoscalerMinAnnotation, provisioner.AutoscalerMaxAnnotation)
	}
	without(m, "deletion", slices.Concat(timeoutFields, []string{"order"})...)
	without(m, "variables", "overrides")
	without(m, "", "name", "replicas")
	return m
}

func (c *classifier) rest(field string, was, is map[string]any) {
	for _, k := range union(was, is) {
		a, b := was[k], is[k]
		if reflect.DeepEqual(a, b) {
			continue
		}
		x, ok1 := asObject(a)
		y, ok2 := asObject(b)
		if ok1 && ok2 {
			c.rest(field+"."+k, x, y)
			continue
		}
		c.changes = append(c.changes, Change{Action: ActionTrust, Field: field + "." + k, Old: changedValue, New: changedValue})
	}
}
