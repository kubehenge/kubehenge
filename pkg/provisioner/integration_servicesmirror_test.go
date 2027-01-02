//go:build integration

package provisioner

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestIntegrationConnectingReplacesNothingAndRollsOnceLater(t *testing.T) { //nolint:paralleltest // starts an API server and ends every child process of the binary after it
	api, _ := startClusterAPI(t, "testdata/clusterapi-values.yaml")
	ctx := context.Background()
	admin := api.Client
	controller := asController(t, api.Config, admin.Scheme())
	names := map[string]string{
		"kubeadm": "kubehenge-kubeadm", "rke2": "kubehenge-rke2", "k3s": "kubehenge-k3s", "second": "kubehenge-k3s", "talos": "kubehenge-talos",
	}
	stored := func(name string) *clusterv1.Cluster {
		t.Helper()
		var c clusterv1.Cluster
		if err := admin.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: name}, &c); err != nil {
			t.Fatal(err)
		}
		return &c
	}
	net := 10
	for name, class := range names {
		net++
		if err := admin.Create(ctx, clusterOf(class, name, net, nil)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if err := admin.Create(ctx, clusterOf("kubehenge-talos", "services", 10, nil)); err != nil {
		t.Fatal(err)
	}
	record := &corev1.ConfigMap{
		Namespace: classNamespace, Name: ServicesName,
		Data: map[string]string{
			"cluster": "team-a/services", "addresses": "192.0.2.5", "ca.crt": integrationAuthority(t, "services"), "state": ServicesReady,
		},
	}
	if err := admin.Create(ctx, record); err != nil {
		t.Fatal(err)
	}
	r := &Reconciler{
		Client: controller, Reader: controller, ClassNamespace: classNamespace, Now: time.Now,
		Reach: func(context.Context, *clusterv1.Cluster, string) error { return nil },
	}
	for name := range names {
		asked := stored(name)
		if err := AskForRegistry(asked); err != nil {
			t.Fatal(err)
		}
		if err := admin.Update(ctx, asked); err != nil {
			t.Fatalf("%s: connecting: %v", name, err)
		}
		if name == "talos" {
			continue
		}
		built := stored(name)
		meta.SetStatusCondition(&built.Status.Conditions, metav1.Condition{Type: clusterv1.ClusterControlPlaneInitializedCondition, Status: metav1.ConditionTrue, Reason: "Up"})
		if _, err := r.reconcileServiceMirrors(ctx, built); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := appliedServiceMirrors(stored(name)); len(got) != 0 {
			t.Errorf("%s: connecting alone gave %d mirrors, which replaces the nodes", name, len(got))
		}
		built = stored(name)
		built.Annotations = map[string]string{ApplyServicesAnnotation: "true"}
		if err := admin.Update(ctx, built); err != nil {
			t.Fatal(err)
		}
		built = stored(name)
		for _, condition := range []string{clusterv1.ClusterAvailableCondition, clusterv1.ClusterControlPlaneInitializedCondition} {
			meta.SetStatusCondition(&built.Status.Conditions, metav1.Condition{Type: condition, Status: metav1.ConditionTrue, Reason: "Up"})
		}
		if err := admin.Status().Update(ctx, built); err != nil {
			t.Fatal(err)
		}
		if _, err := r.reconcileServiceMirrors(ctx, built); err != nil {
			t.Fatalf("%s: applying: %v", name, err)
		}
		rolled := stored(name)
		if len(appliedServiceMirrors(rolled)) != len(registryUpstreams) || rolled.Annotations[ApplyServicesAnnotation] != "" {
			t.Errorf("%s: applied %d mirrors, annotations %v, %+v", name, len(appliedServiceMirrors(rolled)), rolled.Annotations, meta.FindStatusCondition(rolled.Status.Conditions, ServicesConnectedCondition))
		}
		// The replacement is over, so the next cluster does not wait for it.
		delete(rolled.Annotations, SiteRollAnnotation)
		if err := admin.Update(ctx, rolled); err != nil {
			t.Fatal(err)
		}
		git := rolled.DeepCopy()
		git.Spec.Topology.Variables = slices.DeleteFunc(git.Spec.Topology.Variables, func(v clusterv1.ClusterVariable) bool {
			return v.Name == SharedServicesVariable || v.Name == ServiceMirrorsVariable
		})
		if err := admin.Update(ctx, git); err != nil {
			t.Fatalf("%s: writing as Git does: %v", name, err)
		}
		after := stored(name)
		if after.Generation != rolled.Generation {
			t.Errorf("%s: a Git write moved the generation from %d to %d: %s", name, rolled.Generation, after.Generation, variablesOf(after))
		}
		after.Spec.Topology.Variables = append(slices.DeleteFunc(after.Spec.Topology.Variables, isVariable(ServiceMirrorsVariable)),
			clusterv1.ClusterVariable{Name: ServiceMirrorsVariable, Value: apiextensionsv1.JSON{Raw: []byte("[]")}})
		if err := admin.Update(ctx, after); err != nil {
			t.Fatalf("%s: emptying the mirrors: %v", name, err)
		}
		if got := appliedServiceMirrors(stored(name)); len(got) != len(registryUpstreams) {
			t.Errorf("%s: a person emptied the mirrors to %d", name, len(got))
		}
	}
}

func variablesOf(c *clusterv1.Cluster) string {
	var said strings.Builder
	for _, v := range c.Spec.Topology.Variables {
		fmt.Fprintf(&said, "%s=%s ", v.Name, v.Value.Raw)
	}
	return said.String()
}
