package provisioner

import (
	"context"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type PodSecurity struct {
	Admission string `json:"admission,omitempty"`
	Kyverno   string `json:"kyverno,omitempty"`
}

const (
	podSecurityVariable = "podSecurity"
	kyvernoAddon        = "kyverno"
	kyvernoPolicies     = "kyverno-policies"
	kyvernoOff          = "off"

	matchLabelsKey      = "matchLabels"
	matchExpressionsKey = "matchExpressions"

	kyvernoAdmissionReplicas = 2
	kyvernoWorkerPreference  = 100
)

type PodSecurityExempt struct {
	Always       []string `json:"always"`
	Calico       []string `json:"calico"`
	Monitoring   []string `json:"monitoring"`
	Logs         []string `json:"logs"`
	Backups      []string `json:"backups"`
	Istio        []string `json:"istio"`
	MetalLB      []string `json:"metallb"`
	Rancher      []string `json:"rancher"`
	RancherAgent []string `json:"rancherAgent"`
}

func (e *PodSecurityExempt) For(cni string, addons *Addons) []string {
	out := slices.Clone(e.Always)
	for _, by := range []struct {
		on         bool
		namespaces []string
	}{
		{cni == cniCalico, e.Calico},
		{addons.Monitoring.Enabled, e.Monitoring},
		{addons.logsOn(), e.Logs},
		{addons.Backups.Enabled, e.Backups},
		{addons.Istio.Enabled, e.Istio},
		{addons.LoadBalancer.Enabled && addons.LoadBalancer.implementation() == metalLB, e.MetalLB},
		{addons.Rancher.Install, e.Rancher},
		{!addons.Rancher.Install && addons.Rancher.registers(), e.RancherAgent},
	} {
		if !by.on {
			continue
		}
		for _, ns := range by.namespaces {
			if !slices.Contains(out, ns) {
				out = append(out, ns)
			}
		}
	}
	return out
}

func (e *PodSecurityExempt) all() []string {
	var out []string
	for _, namespaces := range [][]string{e.Always, e.Calico, e.Monitoring, e.Logs, e.Backups, e.Istio, e.MetalLB, e.Rancher, e.RancherAgent} {
		for _, ns := range namespaces {
			if !slices.Contains(out, ns) {
				out = append(out, ns)
			}
		}
	}
	return out
}

func (p PodSecurity) kyvernoOn() bool {
	return p.Kyverno != "" && p.Kyverno != kyvernoOff
}

func kyvernoProxy(cluster *clusterv1.Cluster) string {
	return cluster.Name + "-" + kyvernoAddon
}

func kyvernoPoliciesProxy(cluster *clusterv1.Cluster) string {
	return cluster.Name + "-" + kyvernoPolicies
}

func kyvernoValues() map[string]any {
	lease := func() map[string]any { return map[string]any{"leaderElectionRetryPeriod": leaseRetry} }
	admission := map[string]any{appComponent: "admission-controller"}
	return map[string]any{
		"features": map[string]any{
			"policyExceptions": map[string]any{"enabled": true, "namespace": kyvernoAddon},
		},
		"admissionController": map[string]any{
			"replicas":  kyvernoAdmissionReplicas,
			"container": map[string]any{extraArgsKey: lease()},
			"tolerations": []any{map[string]any{
				"key": controlPlaneTaint.Key, "operator": string(corev1.TolerationOpExists), "effect": string(controlPlaneTaint.Effect),
			}},
			"topologySpreadConstraints": []any{map[string]any{
				"maxSkew": 1, "topologyKey": corev1.LabelHostname,
				"whenUnsatisfiable": string(corev1.DoNotSchedule), "labelSelector": map[string]any{matchLabelsKey: admission},
			}},
			"nodeAffinity": map[string]any{"preferredDuringSchedulingIgnoredDuringExecution": []any{map[string]any{
				"weight": kyvernoWorkerPreference,
				"preference": map[string]any{matchExpressionsKey: []any{map[string]any{
					"key": controlPlaneRole, "operator": string(corev1.NodeSelectorOpDoesNotExist),
				}}},
			}}},
		},
		"backgroundController": map[string]any{extraArgsKey: lease()},
		"cleanupController":    map[string]any{extraArgsKey: lease()},
		"reportsController":    map[string]any{extraArgsKey: lease()},
	}
}

func kyvernoPolicyValues(level string, exempt []string) map[string]any {
	return map[string]any{
		"podSecurityStandard":     level,
		"validationFailureAction": "Enforce",
		"failurePolicy":           "Fail",
		"vpolExclude":             map[string]any{"excludeNamespaces": exempt},
	}
}

func (r *Reconciler) policiesWait(ctx context.Context, cluster *clusterv1.Cluster) (string, error) {
	// The Add-on Provider for Helm retries a failed install of policies too late for a slow API server, so they wait for Kyverno's release.
	p := &unstructured.Unstructured{}
	p.SetGroupVersionKind(helmChartProxyGVK)
	err := r.Client.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: kyvernoPoliciesProxy(cluster)}, p)
	switch {
	case err == nil:
		return "", nil
	case !apierrors.IsNotFound(err):
		return "", fmt.Errorf("reading add-on %s: %w", kyvernoPoliciesProxy(cluster), err)
	}
	return r.releaseWait(ctx, cluster, kyvernoProxy(cluster))
}

func (r *Reconciler) removeKyverno(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	if err := r.removeProxies(ctx, cluster, kyvernoPoliciesProxy(cluster)); err != nil {
		return false, err
	}
	policies, err := r.anyProxy(ctx, cluster, kyvernoPoliciesProxy(cluster))
	if policies {
		ctrl.LoggerFrom(ctx).Info("waiting for Kyverno's policies release to be uninstalled before removing Kyverno")
	}
	if err != nil || policies {
		return policies, err
	}
	return false, r.removeProxies(ctx, cluster, kyvernoProxy(cluster))
}
