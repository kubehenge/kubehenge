package provisioner

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

func TestChartProxiesCapTheHelmHistory(t *testing.T) {
	t.Parallel()
	cluster := &clusterv1.Cluster{}
	cluster.Name, cluster.Namespace = "web", "default"
	chart := Chart{Name: "cilium", Repository: "https://helm.cilium.io", Version: "1.0.0", Digest: "a"}
	proxies, err := chartProxyObjects(cluster, []chartProxy{{suffix: "cni", release: "cilium", namespace: "kube-system", chart: chart}}, nil)
	if err != nil || len(proxies) != 1 {
		t.Fatalf("%v, %v", proxies, err)
	}
	got, found, err := unstructured.NestedInt64(proxies[0].Object, "spec", "options", "upgrade", "maxHistory")
	if err != nil || !found || got != addonHelmHistory {
		t.Errorf("upgrade.maxHistory is %d (found %v, %v), want %d", got, found, err, addonHelmHistory)
	}
}
