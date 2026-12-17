package provisioner

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const (
	AddonsWaitingCondition         = "AddonsWaiting"
	AddonsWaitingForCertManager    = "WaitingForCertManager"
	AddonsWaitingGatewayAPIMissing = "GatewayAPIMissing"
	AddonsWaitingVolumeMissing     = "VolumeMissing"
	AddonsWaitingReason            = "Waiting"
	AddonsWaitingCredentialMissing = "CredentialMissing" //nolint:gosec // a condition's reason, not a credential

	clusterAPIWait = "the cluster's API"
	gatewayAPIWait = "the cluster's Gateway API definitions"

	gatewayAPIOverdue = 10 * time.Minute

	certManagerUnreadWait = "waits until the cluster can be read for a cert-manager of its own"
)

// certManagerUsers names the charts that make cert-manager objects, which Helm cannot install
// before the cluster serves their kinds.
func certManagerUsers(cluster *clusterv1.Cluster) []string {
	return []string{rancherProxy(cluster), monitoringProxy(cluster), lokiProxy(cluster), alloyProxy(cluster), alloyNodeProxy(cluster)}
}

func (r *Reconciler) certManagerWaits(ctx context.Context, cluster *clusterv1.Cluster, name string, addons *Addons) (bool, error) {
	if addons.clusterCertManager {
		return false, nil
	}
	installed, err := r.anyProxy(ctx, cluster, name)
	if err != nil || installed && !addons.certManagerUnread {
		return false, err
	}
	ready, err := r.proxyReady(ctx, cluster, certManagerProxy(cluster))
	if err != nil || ready {
		return false, err
	}
	addons.certManagerWaiting = append(addons.certManagerWaiting, strings.TrimPrefix(name, cluster.Name+"-"))
	return true, nil
}

type addonWait struct {
	addon, reason, line string
}

func chartWait(addon, what string) addonWait {
	return addonWait{addon: addon, reason: AddonsWaitingReason, line: addon + " waits for " + what}
}

func (r *Reconciler) releaseWait(ctx context.Context, cluster *clusterv1.Cluster, proxy string) (string, error) {
	ready, err := r.proxyReady(ctx, cluster, proxy)
	if err != nil || ready {
		return "", err
	}
	return addonOf(cluster, proxy) + " to be deployed", nil
}

func addonOf(cluster *clusterv1.Cluster, proxy string) string {
	return strings.TrimPrefix(proxy, cluster.Name+"-")
}

func (r *Reconciler) recordAddonsWaiting(ctx context.Context, cluster *clusterv1.Cluster, addons *Addons, volumes []string) ([]addonConflict, error) {
	conflicts, users := addons.conflicts, andJoined(addons.certManagerWaiting)
	var waits []addonWait
	switch held := addons.certManagerConflict; {
	case held.message != "" && users != "":
		held.message += ". Until then " + users + " wait"
		conflicts = append(conflicts, held)
	case held.message != "":
		conflicts = append(conflicts, held)
	case users != "":
		reason, why, err := r.certManagerHeldBy(ctx, cluster, addons)
		if err != nil {
			return nil, err
		}
		waits = append(waits, addonWait{addon: certManagerAddon, reason: reason, line: users + " wait for cert-manager" + why})
	case addons.certManagerUnread:
		waits = append(waits, addonWait{addon: certManagerAddon, reason: AddonsWaitingForCertManager, line: "cert-manager " + certManagerUnreadWait})
	}
	for _, w := range addons.waits {
		if w.addon != certManagerAddon || users == "" {
			waits = append(waits, w)
		}
	}
	for _, v := range volumes {
		waits = append(waits, addonWait{reason: AddonsWaitingVolumeMissing, line: v})
	}
	var cond *metav1.Condition
	if len(waits) > 0 {
		lines := make([]string, len(waits))
		for i, w := range waits {
			lines[i] = w.line
		}
		cond = &metav1.Condition{Type: AddonsWaitingCondition, Status: metav1.ConditionTrue, Reason: waits[0].reason, Message: strings.Join(lines, ". ")}
	}
	wrote, err := keepCondition(ctx, r.Client, r.Reader, cluster, AddonsWaitingCondition, cond)
	if err == nil && wrote && cond != nil && r.Events != nil {
		r.Events.Eventf(cluster, nil, corev1.EventTypeWarning, AddonsWaitingCondition, "InstallAddon", "%s", clip(cond.Message, eventNoteMax))
	}
	return conflicts, err
}

func andJoined(names []string) string {
	last := len(names) - 1
	if last <= 0 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:last], ", ") + " and " + names[last]
}

func (r *Reconciler) certManagerHeldBy(ctx context.Context, cluster *clusterv1.Cluster, addons *Addons) (string, string, error) {
	if _, has := cluster.Annotations[gatewayAPIAnnotation]; has {
		if addons.certManagerUnread {
			return AddonsWaitingForCertManager, ", which " + certManagerUnreadWait, nil
		}
		return AddonsWaitingForCertManager, " to be deployed", nil
	}
	const gatewayWait = ", which waits for " + gatewayAPIWait
	charts, has := chartsOf(distributionOf(cluster))
	initialised := meta.FindStatusCondition(cluster.Status.Conditions, clusterv1.ClusterControlPlaneInitializedCondition)
	if !has || initialised == nil || initialised.Status != metav1.ConditionTrue || r.now().Sub(initialised.LastTransitionTime.Time) < gatewayAPIOverdue {
		return AddonsWaitingForCertManager, gatewayWait, nil
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return AddonsWaitingForCertManager, gatewayWait, err
	}
	deployed, err := helmReleaseDeployed(ctx, workload.client, metav1.NamespaceSystem, charts.traefikCRD)
	switch {
	case unreachable(err):
		r.Remotes.forget(cluster)
		return AddonsWaitingForCertManager, gatewayWait, nil
	case err != nil:
		return "", "", fmt.Errorf("reading the cluster's %s release: %w", charts.traefikCRD, err)
	case !deployed:
		return AddonsWaitingGatewayAPIMissing, fmt.Sprintf("%s: %s has not deployed in %d minutes. Check the HelmChart %s and the Job helm-install-%s in kube-system",
			gatewayWait, charts.traefikCRD, int(gatewayAPIOverdue.Minutes()), charts.traefikCRD, charts.traefikCRD), nil
	}
	return AddonsWaitingGatewayAPIMissing, fmt.Sprintf("%s: %s is deployed, yet none were recorded in %d minutes", gatewayWait, charts.traefikCRD, int(gatewayAPIOverdue.Minutes())), nil
}

// A switch between the two changes the release's values, so the Add-on Provider for Helm applies it
// again and brings back the objects the other one's removal took with its definitions.
const (
	certManagerServedBy = "kubehenge.dev/cert-manager"
	servedByKubehenge   = "kubehenge"
	servedByCluster     = "cluster"
	labelsKey           = "labels"
)

func servedBy() map[string]any {
	return map[string]any{certManagerServedBy: servedByKubehenge}
}

func servedByClusterCertManager(p *unstructured.Unstructured) {
	spec, ok := p.Object["spec"].(map[string]any)
	if !ok {
		return
	}
	values, ok := spec["valuesTemplate"].(string)
	if !ok {
		return
	}
	spec["valuesTemplate"] = strings.ReplaceAll(values, certManagerServedBy+": "+servedByKubehenge, certManagerServedBy+": "+servedByCluster)
}
