package provisioner

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

type Istio struct {
	Enabled bool `json:"enabled"`
}

const (
	istioAddon     = "istio"
	istioNamespace = "istio-system"
	// istio-cni and ztunnel reach into the nodes' network namespaces, which only Pod Security's privileged level allows.
	istioNodeNamespace = "istio-node"
	istioDataplaneMode = "istio.io/dataplane-mode"
	istioRedirection   = "ambient.istio.io/redirection"
)

const (
	istioBase    = "istio-base"
	istiod       = "istiod"
	istioCNI     = "istio-cni"
	istioZtunnel = "ztunnel"
)

func istioProxies(cluster *clusterv1.Cluster) []string {
	return []string{cluster.Name + "-" + istioBase, cluster.Name + "-" + istiod, cluster.Name + "-" + istioCNI, cluster.Name + "-" + istioZtunnel}
}

func istioCharts(charts *Charts, distribution templates.Distribution, cni CNI) []chartProxy {
	restricted := runtimeDefault()
	ambient := func(values map[string]any) map[string]any {
		values["profile"] = "ambient"
		return values
	}
	cniValues := ambient(map[string]any{seLinuxKey: hostSELinux()})
	if distribution == templates.K3s && cni.Name == "" {
		cniValues["global"] = map[string]any{"platform": "k3s"}
	}
	return []chartProxy{
		{istioBase, istioBase, istioNamespace, charts.IstioBase, map[string]any{}},
		{istiod, istiod, istioNamespace, charts.Istio, ambient(map[string]any{
			"pilot": map[string]any{
				"trustedZtunnelNamespace": istioNodeNamespace,
				seccompProfileKey:         restricted,
				"resources":               map[string]any{requestsKey: map[string]any{cpuKey: "100m", memoryKey: "256Mi"}},
			},
			"gateways": map[string]any{seccompProfileKey: restricted},
		})},
		{istioCNI, istioCNI, istioNodeNamespace, charts.IstioCNI, cniValues},
		{istioZtunnel, istioZtunnel, istioNodeNamespace, charts.IstioZtunnel, ambient(map[string]any{
			seLinuxKey:  hostSELinux(),
			"resources": map[string]any{requestsKey: map[string]any{cpuKey: "200m", memoryKey: "128Mi"}},
		})},
	}
}

// A pod still enrolled once ztunnel has gone keeps its traffic redirected to a proxy that no longer runs.
func (r *Reconciler) removeIstio(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	proxies := istioProxies(cluster)
	installed, err := r.anyProxy(ctx, cluster, proxies...)
	if err != nil || !installed {
		return false, err
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return true, err
	}
	redirected, err := unenrol(ctx, workload.client)
	if err != nil {
		r.Remotes.forget(cluster)
		return false, err
	}
	if redirected {
		return true, nil
	}
	return false, r.removeProxies(ctx, cluster, proxies...)
}

func unenrol(ctx context.Context, workload client.Client) (bool, error) {
	unlabel := client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"labels":{"`+istioDataplaneMode+`":null}}}`))
	for _, kind := range []string{"Namespace", "Pod"} {
		list := &metav1.PartialObjectMetadataList{}
		list.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind(kind + "List"))
		if err := workload.List(ctx, list, client.HasLabels{istioDataplaneMode}); err != nil {
			return false, fmt.Errorf("listing what is enrolled in the mesh: %w", err)
		}
		for i := range list.Items {
			o := &list.Items[i]
			o.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind(kind))
			if err := client.IgnoreNotFound(workload.Patch(ctx, o, unlabel)); err != nil {
				return false, fmt.Errorf("taking %s %s out of the mesh: %w", kind, client.ObjectKeyFromObject(o), err)
			}
		}
	}
	pods := &metav1.PartialObjectMetadataList{}
	pods.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("PodList"))
	if err := workload.List(ctx, pods); err != nil {
		return false, fmt.Errorf("listing the pods: %w", err)
	}
	for i := range pods.Items {
		if pods.Items[i].Annotations[istioRedirection] == "enabled" {
			return true, nil
		}
	}
	return false, nil
}
