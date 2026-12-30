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
	RestoreRunning      = "An etcd restore is running"
	TalosUpgradeRunning = "A Talos upgrade is running"
	UpgradeUnderway     = "A Kubernetes upgrade is running"
)

func RestoreBlocker(c *clusterv1.Cluster) string {
	switch {
	case c.Annotations[TalosUpgradingAnnotation] != "":
		return TalosUpgradeRunning
	case UpgradeRunning(c):
		return UpgradeUnderway
	}
	return ""
}

func Busy(c *clusterv1.Cluster) string {
	switch {
	case RestoreInProgress(c):
		return RestoreRunning
	case c.Annotations[TalosUpgradingAnnotation] != "":
		return TalosUpgradeRunning
	}
	return ""
}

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

func validateRestoring(ctx context.Context, old, c *clusterv1.Cluster, classNamespace string) error {
	if old == nil || !RestoreInProgress(old) {
		return nil
	}
	if req, err := admission.RequestFromContext(ctx); err == nil && req.UserInfo.Username == "system:serviceaccount:"+classNamespace+":"+controllerAccount {
		return nil
	}
	was, is := old.Spec.DeepCopy(), c.Spec.DeepCopy()
	resumes := ptr.Deref(was.Paused, false) && !ptr.Deref(is.Paused, false)
	is.Paused, is.ControlPlaneEndpoint = was.Paused, was.ControlPlaneEndpoint
	if resumes || !equality.Semantic.DeepEqual(was, is) {
		return invalid(c, field.ErrorList{field.Forbidden(field.NewPath("spec"), BusyRefusal(RestoreRunning))})
	}
	return nil
}

func validateRestoreRequest(old, c *clusterv1.Cluster) error {
	asked, ok := c.Annotations[EtcdRestoreAnnotation]
	why := RestoreBlocker(c)
	if !ok || (old != nil && old.Annotations[EtcdRestoreAnnotation] == asked) || why == "" {
		return nil
	}
	return invalid(c, field.ErrorList{field.Forbidden(field.NewPath("metadata", "annotations").Key(EtcdRestoreAnnotation), BusyRefusal(why))})
}
