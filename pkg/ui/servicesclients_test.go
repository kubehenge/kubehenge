package ui

import (
	"net/http"
	"testing"

	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func TestTheServicesPlanListsOtherClustersAndApplyAsksTheController(t *testing.T) {
	t.Parallel()
	c := &clusterv1.Cluster{
		Name: "other", Namespace: "default",
		Spec: clusterv1.ClusterSpec{Topology: clusterv1.Topology{
			ClassRef: clusterv1.ClusterClassRef{Name: "kubehenge-talos", Namespace: "kubehenge-system"},
		}},
	}
	record, secret := servicesObjects()
	h := newHarness(t, record, secret, c)
	a := h.browser()
	a.signIn("admin@pve")

	rec := a.do("GET", "/api/services/plan", "")
	expect(t, rec, http.StatusOK)
	rows := decodeInto[[]servicesPlanRow](t, rec)
	if len(rows) != 1 || rows[0].Name != "other" || !rows[0].Live || rows[0].Registry || rows[0].Why != "" {
		t.Errorf("planned: %s", rec.Body)
	}

	expect(t, a.do("POST", "/api/clusters/default/other/services-apply", ""), http.StatusAccepted)
	if err := h.kube.Get(t.Context(), types.NamespacedName{Namespace: "default", Name: "other"}, c); err != nil {
		t.Fatal(err)
	}
	if c.Annotations[provisioner.ApplyServicesAnnotation] != "true" {
		t.Errorf("annotations: %v", c.Annotations)
	}
}
