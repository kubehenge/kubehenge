package ui

import (
	"maps"
	"net/http"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
	holder := &clusterv1.Cluster{
		Name: "services", Namespace: "default",
		Spec: clusterv1.ClusterSpec{Topology: clusterv1.Topology{
			ClassRef:  clusterv1.ClusterClassRef{Name: "kubehenge-talos", Namespace: "kubehenge-system"},
			Variables: []clusterv1.ClusterVariable{{Name: provisioner.ServicesHostVariable, Value: apiextensionsv1.JSON{Raw: []byte(`{}`)}}},
		}},
	}
	record, secret := servicesObjects()
	h := newHarness(t, record, secret, holder, c)
	a := h.browser()
	a.signIn("admin@pve")

	rec := a.do("GET", "/api/services/plan", "")
	expect(t, rec, http.StatusOK)
	rows := decodeInto[[]servicesPlanRow](t, rec)
	if len(rows) != 1 || rows[0].Name != "other" || !rows[0].Live || rows[0].Registry || len(rows[0].Ticks) != 1 || rows[0].Ticks[0].Why != "" || !rows[0].Ticks[0].Start {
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

func TestAPlanTickSaysWhyItIsOff(t *testing.T) {
	t.Parallel()
	own := &clusterv1.Cluster{Spec: clusterv1.ClusterSpec{Topology: clusterv1.Topology{Variables: []clusterv1.ClusterVariable{
		{Name: gitopsVariable, Value: apiextensionsv1.JSON{Raw: []byte(`{"enabled":true,"repository":{"url":"https://git.example/a"}}`)}},
		{Name: backupsVariable, Value: apiextensionsv1.JSON{Raw: []byte(`{"enabled":true,"target":"nas"}`)}},
	}}}}
	meta.SetStatusCondition(&own.Status.Conditions, metav1.Condition{Type: provisioner.OwnApplicationsCondition, Status: metav1.ConditionTrue, Reason: "OwnApplications"})
	offers := &planOffers{record: &provisioner.ServicesRecord{Metrics: "ready"}, argoCD: true, store: true}
	why := map[string]string{}
	for _, tick := range planServices(offers, own, nil).Ticks {
		why[tick.Service] = tick.Why
	}
	want := map[string]string{"registry": "No registry is running", "metrics": "", "argocd": "Has its own Argo CD Applications", "backups": "Backs up elsewhere"}
	if !maps.Equal(why, want) {
		t.Errorf("why: %v", why)
	}
}
