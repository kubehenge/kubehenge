package provisioner

import (
	"fmt"

	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const MaxNodeTimeoutSeconds = 24 * 60 * 60

const DefaultNodeDrainTimeoutSeconds int32 = 60 * 60

var NodeTimeoutRule = fmt.Sprintf("timeouts: 0 for never, or up to %d seconds", MaxNodeTimeoutSeconds)

type NodeTimeouts struct {
	Drain        *int32 `json:"nodeDrainTimeoutSeconds,omitempty"`
	VolumeDetach *int32 `json:"nodeVolumeDetachTimeoutSeconds,omitempty"`
	Deletion     *int32 `json:"nodeDeletionTimeoutSeconds,omitempty"`
}

func NodeTimeoutsOf(d *clusterv1.ControlPlaneTopologyMachineDeletionSpec) NodeTimeouts {
	return NodeTimeouts{Drain: d.NodeDrainTimeoutSeconds, VolumeDetach: d.NodeVolumeDetachTimeoutSeconds, Deletion: d.NodeDeletionTimeoutSeconds}
}

func NodeTimeoutsOfPool(d *clusterv1.MachineDeploymentTopologyMachineDeletionSpec) NodeTimeouts {
	return NodeTimeouts{Drain: d.NodeDrainTimeoutSeconds, VolumeDetach: d.NodeVolumeDetachTimeoutSeconds, Deletion: d.NodeDeletionTimeoutSeconds}
}

func (t NodeTimeouts) SetOn(d *clusterv1.ControlPlaneTopologyMachineDeletionSpec) {
	d.NodeDrainTimeoutSeconds, d.NodeVolumeDetachTimeoutSeconds, d.NodeDeletionTimeoutSeconds = t.Drain, t.VolumeDetach, t.Deletion
}

func (t NodeTimeouts) SetOnPool(d *clusterv1.MachineDeploymentTopologyMachineDeletionSpec) {
	d.NodeDrainTimeoutSeconds, d.NodeVolumeDetachTimeoutSeconds, d.NodeDeletionTimeoutSeconds = t.Drain, t.VolumeDetach, t.Deletion
}

func (t NodeTimeouts) Problem() string {
	if t.errors(nil) != nil {
		return NodeTimeoutRule
	}
	return ""
}

func (t NodeTimeouts) errors(path *field.Path) field.ErrorList {
	var errs field.ErrorList
	for _, f := range []struct {
		name string
		v    *int32
	}{{"nodeDrainTimeoutSeconds", t.Drain}, {"nodeVolumeDetachTimeoutSeconds", t.VolumeDetach}, {"nodeDeletionTimeoutSeconds", t.Deletion}} {
		if f.v != nil && (*f.v < 0 || *f.v > MaxNodeTimeoutSeconds) {
			errs = append(errs, field.Invalid(path.Child(f.name), *f.v, NodeTimeoutRule))
		}
	}
	return errs
}
