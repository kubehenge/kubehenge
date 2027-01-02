//go:build integration

package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/test/integration"
)

func forget(t *testing.T, b *browser, admin client.Client, name string, into *clusterv1.Cluster) {
	t.Helper()
	if err := admin.Get(context.Background(), client.ObjectKey{Namespace: interfaceNamespace, Name: name}, into); err != nil {
		t.Fatal(err)
	}
	expect(t, b.do("DELETE", "/api/clusters/"+interfaceNamespace+"/"+name, fmt.Sprintf(`{"confirm":%q}`, name)), http.StatusAccepted)
}

func TestIntegrationTerraformManifest(t *testing.T) { //nolint:paralleltest // starts an API server and ends every child process of the binary after it
	h, admin := startInterface(t)
	b := h.browser()
	b.signIn("admin@pve")
	for _, class := range []string{"kubehenge-kubeadm", "kubehenge-rke2", "kubehenge-k3s", "kubehenge-talos"} {
		integration.ApplyClassTemplates(t, admin, integration.ClassNamespace, class, "templates.yaml")
		integration.WaitReconciled(t, admin, integration.ClassNamespace, class)
	}
	for i, tc := range []struct{ class, version, extra string }{
		{"kubehenge-kubeadm", "v1.36.5", `"cni":"cilium"`},
		{"kubehenge-rke2", "v1.36.5+rke2r1", ""},
		{"kubehenge-k3s", "v1.36.5+k3s1", ""},
		{"kubehenge-talos", "v1.36.5", `"talosVersion":"v1.14.5"`},
	} {
		short := strings.TrimPrefix(tc.class, "kubehenge-")
		page, made := "page-"+short, "made-"+short
		expect(t, b.do("POST", "/api/clusters", createRequestBody(page, tc.class, tc.version, 10+i, tc.extra)), http.StatusCreated)
		net := 20 + i
		variables := fmt.Sprintf(`[{"name":"controlPlaneEndpoint","value":"10.1.%[1]d.5"},{"name":"storage","value":"local-lvm"},`+
			`{"name":"network","value":{"bridge":"vmbr0","addresses":["10.1.%[1]d.10-10.1.%[1]d.30"],"prefix":24,"gateway":"10.1.%[1]d.1","dnsServers":["10.1.%[1]d.1"]}}`, net)
		if name, value, more := strings.Cut(tc.extra, ":"); more {
			variables += fmt.Sprintf(`,{"name":%s,"value":%s}`, name, value)
		}
		manifest := fmt.Sprintf(`{"apiVersion":"cluster.x-k8s.io/v1beta2","kind":"Cluster","metadata":{"name":%q,"namespace":%q},`+
			`"spec":{"topology":{"classRef":{"name":%q},"version":%q,"controlPlane":{"replicas":1},"workers":{"machineDeployments":[`+
			`{"class":"worker","name":"general","replicas":2},`+
			`{"class":"worker","name":"large","metadata":{"annotations":{"cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size":"1","cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size":"4"}},`+
			`"variables":{"overrides":[{"name":"workerMachine","value":{"cores":8,"memoryMiB":16384,"diskGiB":100}}]}}]},"variables":%s]}}}`,
			made, interfaceNamespace, tc.class, tc.version, variables)
		body, err := json.Marshal(map[string]string{"spec": manifest})
		if err != nil {
			t.Fatal(err)
		}
		want, got := &clusterv1.Cluster{}, &clusterv1.Cluster{}
		forget(t, b, admin, page, want)
		expect(t, b.do("POST", "/api/cluster-specs?dryRun=All", string(body)), http.StatusOK)
		expect(t, b.do("POST", "/api/cluster-specs", string(body)), http.StatusCreated)
		forget(t, b, admin, made, got)
		if !reflect.DeepEqual(plain(t, got.Spec.ClusterNetwork), plain(t, want.Spec.ClusterNetwork)) {
			t.Errorf("%s: network %+v, the page's is %+v", tc.class, got.Spec.ClusterNetwork, want.Spec.ClusterNetwork)
		}
		theirs := map[string]string{}
		for _, v := range want.Spec.Topology.Variables {
			theirs[v.Name] = strings.ReplaceAll(string(v.Value.Raw), fmt.Sprintf("10.1.%d.", 10+i), fmt.Sprintf("10.1.%d.", net))
		}
		for _, v := range got.Spec.Topology.Variables {
			if string(v.Value.Raw) != theirs[v.Name] {
				t.Errorf("%s: %s = %s, the page's is %s", tc.class, v.Name, v.Value.Raw, theirs[v.Name])
			}
			delete(theirs, v.Name)
		}
		if len(theirs) > 0 {
			t.Errorf("%s lacks what the page's has: %v", tc.class, theirs)
		}
		if !reflect.DeepEqual(got.Annotations, want.Annotations) {
			t.Logf("%s: annotations %v, the page's are %v", tc.class, got.Annotations, want.Annotations)
		}
		t.Logf("%s: control plane %+v, the page's %+v", tc.class, got.Spec.Topology.ControlPlane, want.Spec.Topology.ControlPlane)
		t.Logf("%s: pools %+v, the page's %+v", tc.class, got.Spec.Topology.Workers, want.Spec.Topology.Workers)
	}
}
