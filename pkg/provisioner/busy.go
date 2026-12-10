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
)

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

// BusyRefusal is the sentence a refusal for the reason why ends in, in the interface's words.
func BusyRefusal(why string) string {
	return strings.TrimSuffix(why, ".") + ". Try again once it has settled"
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

// validateRestoreRequest refuses a request to restore etcd while a node is being upgraded in place:
// the restore would wipe etcd under the upgrade.
func validateRestoreRequest(old, c *clusterv1.Cluster) error {
	asked, ok := c.Annotations[EtcdRestoreAnnotation]
	if !ok || (old != nil && old.Annotations[EtcdRestoreAnnotation] == asked) || c.Annotations[TalosUpgradingAnnotation] == "" {
		return nil
	}
	return invalid(c, field.ErrorList{field.Forbidden(field.NewPath("metadata", "annotations").Key(EtcdRestoreAnnotation), BusyRefusal(TalosUpgradeRunning))})
}
