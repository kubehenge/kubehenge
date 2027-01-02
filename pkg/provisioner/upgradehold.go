package provisioner

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const UpgradeHeldCondition = "UpgradeHeld"

const (
	UpgradeHeldRancherKubernetes = "RancherKubernetes"
	UpgradeHeldRancherElsewhere  = "RancherElsewhere"
	UpgradeHeldTalosUpgrade      = "TalosUpgrade"
)

const (
	rancherHoldRetry = 300
	talosHoldRetry   = 30
)

var upgradeHoldRetry = map[string]int32{
	UpgradeHeldRancherKubernetes: rancherHoldRetry,
	UpgradeHeldRancherElsewhere:  rancherHoldRetry,
	UpgradeHeldTalosUpgrade:      talosHoldRetry,
}

type upgradeHolds struct {
	reader         client.Reader
	classNamespace string
	rancher        RancherRange
}

func (u upgradeHolds) hold(ctx context.Context, cluster *clusterv1.Cluster, version string) (metav1.Condition, bool, error) {
	reason, message, err := u.rancher.hold(ctx, u.reader, u.classNamespace, cluster, version)
	if err != nil {
		return metav1.Condition{}, false, err
	}
	if reason == "" {
		if upgrading := cluster.Annotations[TalosUpgradingAnnotation]; upgrading != "" {
			reason, message = UpgradeHeldTalosUpgrade, "waiting for the Talos upgrade of "+upgrading
		}
	}
	cond := metav1.Condition{Type: UpgradeHeldCondition, Status: metav1.ConditionTrue, Reason: reason, Message: message}
	return cond, reason != "", nil
}

func (f RancherRange) hold(ctx context.Context, reader client.Reader, classNamespace string, cluster *clusterv1.Cluster, version string) (string, string, error) {
	v, err := rancherOf(cluster)
	if err != nil || !v.Install {
		return "", "", err
	}
	if m := f.of(ctx, cluster); m != (KubernetesMinors{}) && !m.Allows(version) {
		return UpgradeHeldRancherKubernetes, m.refusal(version), nil
	}
	clusters := &clusterv1.ClusterList{}
	if err := reader.List(ctx, clusters); err != nil {
		return "", "", fmt.Errorf("listing clusters: %w", err)
	}
	for i := range clusters.Items {
		c := &clusters.Items[i]
		if c.Namespace == cluster.Namespace && c.Name == cluster.Name || !Owns(c, classNamespace) {
			continue
		}
		if other, err := rancherOf(c); err == nil && other.Install {
			return UpgradeHeldRancherElsewhere, fmt.Sprintf("cluster %s/%s already runs Rancher. Only one cluster may run it", c.Namespace, c.Name), nil
		}
	}
	return "", "", nil
}

func (m KubernetesMinors) refusal(version string) string {
	return fmt.Sprintf("for Rancher, choose Kubernetes 1.%d to 1.%d, not %s", m.Min, m.Max, version)
}

func markUpgradeHeld(ctx context.Context, c client.Client, live client.Reader, cluster *clusterv1.Cluster, cond *metav1.Condition) error {
	found := meta.FindStatusCondition(cluster.Status.Conditions, UpgradeHeldCondition)
	switch {
	case cond == nil && found == nil:
		return nil
	case cond != nil && found != nil && found.Status == cond.Status && found.Reason == cond.Reason && found.Message == cond.Message:
		return nil
	}
	_, err := markCluster(ctx, c, live, client.ObjectKeyFromObject(cluster), UpgradeHeldCondition, cond)
	return err
}

func (r *Reconciler) clearUpgradeHeld(ctx context.Context, cluster *clusterv1.Cluster) error {
	if meta.FindStatusCondition(cluster.Status.Conditions, UpgradeHeldCondition) == nil {
		return nil
	}
	holds := upgradeHolds{reader: r.Client, classNamespace: r.ClassNamespace, rancher: r.RancherKubernetes}
	_, held, err := holds.hold(ctx, cluster, cluster.Spec.Topology.Version)
	if err != nil || held {
		return err
	}
	return markUpgradeHeld(ctx, r.Client, r.Reader, cluster, nil)
}
