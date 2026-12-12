package provisioner

import (
	"context"
	"strings"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const (
	// RestoreRunning is why a cluster is busy while its etcd is restored.
	RestoreRunning = "An etcd restore is running"
	// TalosUpgradeRunning is why a cluster is busy while a node is upgraded in place.
	TalosUpgradeRunning = "A Talos upgrade is running"
	// UpgradeUnderway is why a cluster takes no etcd restore while a Kubernetes version rolls out.
	UpgradeUnderway = "A Kubernetes upgrade is running"
)

// RestoreBlocker says why an etcd restore cannot start now: a node is being upgraded in place or a
// Kubernetes version is rolling out. It is "" when neither is.
func RestoreBlocker(c *clusterv1.Cluster) string {
	switch {
	case c.Annotations[TalosUpgradingAnnotation] != "":
		return TalosUpgradeRunning
	case UpgradeRunning(c):
		return UpgradeUnderway
	}
	return ""
}

// Busy says why a cluster cannot be deleted, restored or rolled to a new node image now: its etcd is
// being restored or a node is being upgraded in place. It is "" when neither is. The interface and
// the admission webhook both ask it, from the cluster's annotations alone, so a restart loses nothing.
func Busy(c *clusterv1.Cluster) string {
	switch {
	case RestoreInProgress(c):
		return RestoreRunning
	case c.Annotations[TalosUpgradingAnnotation] != "":
		return TalosUpgradeRunning
	}
	return ""
}

// BusyRefusal is the sentence a refusal for the reason why ends in, in the interface's words. It
// names what clears the busy state when it is stale.
func BusyRefusal(why string) string {
	clears := ""
	switch why {
	case RestoreRunning:
		clears = "If none runs, remove the annotation " + EtcdRestoreAnnotation + " from the cluster"
	case TalosUpgradeRunning:
		clears = "If the cluster is paused, unpause it. If none runs, remove the annotation " + TalosUpgradingAnnotation + " from the cluster"
	case UpgradeUnderway:
		clears = "If the cluster is paused, unpause it"
	}
	return strings.TrimSuffix(why, ".") + ". Try again once it ends. " + clears
}

// validateRestoring holds a cluster whose etcd is being restored to what the restore left it: its
// spec does not change and it is not resumed, since a roll started now would run on etcd the restore
// has not finished with. Pausing is allowed, and the controller's own changes pass: it unpauses the
// cluster when the restore ends.
func validateRestoring(ctx context.Context, old, c *clusterv1.Cluster, classNamespace string) error {
	if old == nil || !RestoreInProgress(old) {
		return nil
	}
	if req, err := admission.RequestFromContext(ctx); err == nil && req.UserInfo.Username == "system:serviceaccount:"+classNamespace+":"+controllerAccount {
		return nil
	}
	was, is := old.Spec.DeepCopy(), c.Spec.DeepCopy()
	resumes := ptr.Deref(was.Paused, false) && !ptr.Deref(is.Paused, false)
	// Cluster API writes the control plane endpoint, and pausing is allowed.
	is.Paused, is.ControlPlaneEndpoint = was.Paused, was.ControlPlaneEndpoint
	if resumes || !equality.Semantic.DeepEqual(was, is) {
		return invalid(c, field.ErrorList{field.Forbidden(field.NewPath("spec"), BusyRefusal(RestoreRunning))})
	}
	return nil
}

// validateRestoreRequest refuses a request to restore etcd while an upgrade runs: the restore would
// wipe etcd under it.
func validateRestoreRequest(old, c *clusterv1.Cluster) error {
	asked, ok := c.Annotations[EtcdRestoreAnnotation]
	why := RestoreBlocker(c)
	if !ok || (old != nil && old.Annotations[EtcdRestoreAnnotation] == asked) || why == "" {
		return nil
	}
	return invalid(c, field.ErrorList{field.Forbidden(field.NewPath("metadata", "annotations").Key(EtcdRestoreAnnotation), BusyRefusal(why))})
}
