package ui

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const pushed = "only-for-the-test"

func servicesObjects() (*corev1.ConfigMap, *corev1.Secret) {
	record := &corev1.ConfigMap{
		Namespace: "kubehenge-system", Name: provisioner.ServicesName,
		Data: map[string]string{"cluster": "default/services", "addresses": "10.0.0.5", "ca.crt": "CA", "state": provisioner.ServicesReady},
	}
	secret := &corev1.Secret{
		Namespace: "kubehenge-system", Name: provisioner.ServicesName,
		Data: map[string][]byte{provisioner.ServicesPasswordKey: []byte(pushed)},
	}
	return record, secret
}

func TestTheSharedServicesAreShownAndForgottenOnceTheirClusterIsGone(t *testing.T) {
	t.Parallel()
	record, secret := servicesObjects()
	h := newHarness(t, record, secret)
	logs := &lockedBuffer{}
	h.server.Log = slog.New(slog.NewTextHandler(logs, nil))
	a := h.browser()
	a.signIn("admin@pve")

	rec := a.do("GET", "/api/services", "")
	expect(t, rec, http.StatusOK)
	view := decodeInto[servicesView](t, rec)
	if view.Exists || view.State != provisioner.ServicesLost || view.Registry.Address != "10.0.0.5:32380" || view.CA != "CA" || view.Defaults.Name != "services" {
		t.Errorf("shown: %s", rec.Body)
	}
	if strings.Contains(rec.Body.String(), pushed) {
		t.Errorf("the overview holds the password: %s", rec.Body)
	}

	rec = a.do("GET", "/api/services/push", "")
	expect(t, rec, http.StatusOK)
	var push registryPushView
	if err := json.Unmarshal(rec.Body.Bytes(), &push); err != nil || push.Password != pushed || push.Repository != "10.0.0.5:32380/local" {
		t.Errorf("push settings: %s", rec.Body)
	}
	if rec.Header().Get("Cache-Control") != "no-store" || strings.Contains(logs.String(), pushed) {
		t.Errorf("the password may be kept: %s %s", rec.Header().Get("Cache-Control"), logs)
	}

	dev := h.browser()
	dev.signIn("dev@pve")
	expect(t, dev.do("GET", "/api/services/push", ""), http.StatusForbidden)
	expect(t, dev.do("DELETE", "/api/services", ""), http.StatusForbidden)

	expect(t, a.do("DELETE", "/api/services", ""), http.StatusNoContent)
	expect(t, a.do("GET", "/api/services/push", ""), http.StatusNotFound)
}

func TestTheSharedServicesOfALivingClusterAreKept(t *testing.T) {
	t.Parallel()
	c := &clusterv1.Cluster{
		Name: "services", Namespace: "default",
		Spec: clusterv1.ClusterSpec{Topology: clusterv1.Topology{
			ClassRef:  clusterv1.ClusterClassRef{Name: "kubehenge-talos", Namespace: "kubehenge-system"},
			Variables: []clusterv1.ClusterVariable{{Name: provisioner.ServicesHostVariable}},
		}},
	}
	c.Spec.Topology.Variables[0].Value.Raw = []byte(`{"registry":{"enabled":true}}`)
	record, secret := servicesObjects()
	h := newHarness(t, record, secret, c)
	a := h.browser()
	a.signIn("admin@pve")
	rec := a.do("GET", "/api/services", "")
	expect(t, rec, http.StatusOK)
	view := decodeInto[servicesView](t, rec)
	if !view.Exists || view.State != provisioner.ServicesReady || view.Registry.SizeGiB != provisioner.DefaultRegistryGiB {
		t.Errorf("shown: %s", rec.Body)
	}
	expect(t, a.do("DELETE", "/api/services", ""), http.StatusConflict)
}

func TestAServicesClusterBeingDeletedIsNotForgotten(t *testing.T) {
	t.Parallel()
	c := &clusterv1.Cluster{
		Name: "services", Namespace: "default", Finalizers: []string{clusterv1.ClusterFinalizer}, DeletionTimestamp: new(metav1.Now()),
		Spec: clusterv1.ClusterSpec{Topology: clusterv1.Topology{
			ClassRef:  clusterv1.ClusterClassRef{Name: "kubehenge-talos", Namespace: "kubehenge-system"},
			Variables: []clusterv1.ClusterVariable{{Name: provisioner.ServicesHostVariable}},
		}},
	}
	c.Spec.Topology.Variables[0].Value.Raw = []byte(`{"registry":{"enabled":true}}`)
	record, secret := servicesObjects()
	h := newHarness(t, record, secret, c)
	a := h.browser()
	a.signIn("admin@pve")
	rec := a.do("GET", "/api/services", "")
	expect(t, rec, http.StatusOK)
	if view := decodeInto[servicesView](t, rec); view.State != provisioner.ServicesDeleting {
		t.Errorf("shown: %s", rec.Body)
	}
	expect(t, a.do("DELETE", "/api/services", ""), http.StatusConflict)
	expect(t, a.do("GET", "/api/services/push", ""), http.StatusOK)
}
