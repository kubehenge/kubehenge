package provisioner

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const berlinToken = "root@pam!t=secret" //nolint:gosec // a made-up token

func locationObject(id, url string, ready *metav1.Condition) *unstructured.Unstructured {
	u := NewLocationObject()
	u.SetNamespace("kubehenge-system")
	u.SetName(id)
	u.Object["spec"] = map[string]any{"url": url, "insecure": true, "storages": []any{"ceph"}, "bridges": []any{"vmbr1"}}
	if ready != nil {
		u.Object["status"] = map[string]any{"conditions": []any{map[string]any{
			"type": LocationReady, "status": string(ready.Status), "reason": "x", "message": ready.Message,
			"lastTransitionTime": "2027-01-01T00:00:00Z",
		}}}
	}
	return u
}

func onLocation(t *testing.T, id, storage, bridge string) *clusterv1.Cluster {
	t.Helper()
	c := onNetwork(t, bridge, 0)
	c = changedVariable(c, "storage", jsonString(t, storage))
	if id != "" {
		c = changedVariable(c, LocationVariable, jsonString(t, id))
	}
	return c
}

func TestAdmissionHoldsAClusterToItsLocation(t *testing.T) {
	t.Parallel()
	ready := &metav1.Condition{Status: metav1.ConditionTrue}
	down := &metav1.Condition{Status: metav1.ConditionFalse, Message: "no route to host"}
	h, _ := hooksFor(t, locationObject("berlin", "https://192.0.2.9:8006", ready), locationObject("paris", "https://192.0.2.10:8006", down))
	v := &ClusterValidator{Hooks: h}
	for _, tc := range []struct{ id, storage, bridge, want string }{
		{"berlin", "ceph", "vmbr1", ""},
		{"rome", "ceph", "vmbr1", "no location rome exists"},
		{"paris", "ceph", "vmbr1", "location paris is not ready: no route to host"},
		{"berlin", "local-lvm", "vmbr1", "Unsupported value: \"local-lvm\""},
		{"berlin", "ceph", "vmbr0", "Unsupported value: \"vmbr0\""},
	} {
		_, err := v.ValidateCreate(t.Context(), onLocation(t, tc.id, tc.storage, tc.bridge))
		got := ""
		if err != nil {
			got = err.Error()
		}
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s %s %s: %q, want %q", tc.id, tc.storage, tc.bridge, got, tc.want)
		}
	}
	for _, move := range [][2]string{{"berlin", ""}, {"", "berlin"}, {"berlin", "paris"}} {
		err := updateOf(t, h, onLocation(t, move[0], "ceph", "vmbr1"), onLocation(t, move[1], "ceph", "vmbr1"))
		if err == nil || !strings.Contains(err.Error(), "cannot change") {
			t.Errorf("moving from %q to %q: %v", move[0], move[1], err)
		}
	}
}

func berlinPVE(t *testing.T) *httptest.Server {
	t.Helper()
	needs := ControllerNeeds(&Places{WorkloadPool: "kubehenge", ClusterGroup: "clusters", Storages: []string{"ceph"}})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data any = map[string]string{"version": "9.1"}
		switch {
		case r.Header.Get("Authorization") != "PVEAPIToken="+berlinToken:
			w.WriteHeader(http.StatusUnauthorized)
		case strings.HasSuffix(r.URL.Path, "/access/permissions"):
			held := map[string]int{}
			for _, n := range needs {
				if n.Path == r.URL.Query().Get("path") {
					held[n.Privilege] = 1
				}
			}
			data = map[string]any{r.URL.Query().Get("path"): held}
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func locationSecret(id, token string) *corev1.Secret {
	return &corev1.Secret{
		Namespace: "kubehenge-system", Name: locationSecretName(id, ""),
		Data: map[string][]byte{LocationTokenKey: []byte(token), LocationCapmoxTokenKey: []byte("capmox@pve!t=relayed")},
	}
}

func keeperOf(t *testing.T, objs ...client.Object) (*LocationKeeper, client.Client) {
	t.Helper()
	relay := &corev1.Secret{
		Namespace: "capmox-system", Name: locationsSecretName,
		Data: map[string][]byte{"local.url": []byte("https://192.0.2.1:8006")},
	}
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(append(objs, relay)...).WithStatusSubresource(NewLocationObject(), &clusterv1.Cluster{}).Build()
	return &LocationKeeper{
		Client: c, Reader: c, Namespace: "kubehenge-system", ClassNamespace: "kubehenge-system",
		CapmoxNamespace: "capmox-system", ClusterGroup: "clusters",
	}, c
}

func relayKeys(t *testing.T, c client.Client) map[string][]byte {
	t.Helper()
	s := &corev1.Secret{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "capmox-system", Name: locationsSecretName}, s); err != nil {
		t.Fatal(err)
	}
	return s.Data
}

func TestAWrongLocationSaysSoAndHarmsNoOther(t *testing.T) {
	t.Parallel()
	srv := berlinPVE(t)
	gone := httptest.NewTLSServer(http.NotFoundHandler())
	gone.Close()
	k, c := keeperOf(t,
		locationObject("berlin", srv.URL, nil), locationSecret("berlin", berlinToken),
		locationObject("paris", srv.URL, nil), locationSecret("paris", "root@pam!t=wrong"),
		locationObject("rome", gone.URL, nil), locationSecret("rome", berlinToken))
	if err := k.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	for id, failed := range map[string]string{"berlin": "", "paris": LocationTokenAccepted, "rome": LocationReachable} {
		l, err := ReadLocation(t.Context(), c, "kubehenge-system", id)
		if err != nil {
			t.Fatal(err)
		}
		if (failed == "") != (l.NotReady() == "") {
			t.Errorf("%s: not ready %q, conditions %+v", id, l.NotReady(), l.Status.Conditions)
		}
		for _, cond := range l.Status.Conditions {
			if cond.Type == failed && cond.Status != metav1.ConditionFalse {
				t.Errorf("%s: %s is %s", id, failed, cond.Status)
			}
		}
	}
	data := relayKeys(t, c)
	if string(data["berlin.url"]) != srv.URL || string(data["berlin.secret"]) != "relayed" || string(data["berlin.token"]) != "capmox@pve!t" {
		t.Errorf("relay %q", data)
	}
	if string(data["local.url"]) != "https://192.0.2.1:8006" {
		t.Errorf("the first one's keys changed: %q", data["local.url"])
	}
}

func TestWithNoLocationNothingIsWritten(t *testing.T) {
	t.Parallel()
	k, c := keeperOf(t)
	if err := k.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if data := relayKeys(t, c); len(data) != 1 {
		t.Errorf("relay %q", data)
	}
}

func TestADeletedLocationWaitsWhileItsAccountsAreKept(t *testing.T) {
	t.Parallel()
	srv := berlinPVE(t)
	made := locationObject("berlin", srv.URL, nil)
	made.SetAnnotations(map[string]string{LocationAccountsAnnotation: "made"})
	token := locationSecret("berlin", berlinToken)
	k, c := keeperOf(t, made, token)
	ctx := t.Context()
	run := func() {
		if err := k.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	run()
	if err := c.Delete(ctx, locationObject("berlin", srv.URL, nil)); err != nil {
		t.Fatal(err)
	}
	run()
	l, err := ReadLocation(ctx, c, "kubehenge-system", "berlin")
	if err != nil {
		t.Fatal(err)
	}
	if cond := meta.FindStatusCondition(l.Status.Conditions, LocationReady); cond == nil || !strings.Contains(cond.Message, "kubehenge location remove berlin") {
		t.Errorf("why it stays is not said: %+v", l.Status.Conditions)
	}
	if err := c.Delete(ctx, token); err != nil {
		t.Fatal(err)
	}
	run()
	if _, err := ReadLocation(ctx, c, "kubehenge-system", "berlin"); err == nil {
		t.Error("the location is still there")
	}
}

func TestADeletedLocationWaitsForItsClusters(t *testing.T) {
	t.Parallel()
	srv := berlinPVE(t)
	using := onLocation(t, "berlin", "ceph", "vmbr1")
	using.Spec.Topology.ClassRef.Namespace = "kubehenge-system"
	k, c := keeperOf(t, locationObject("berlin", srv.URL, nil), locationSecret("berlin", berlinToken), using)
	ctx := t.Context()
	run := func() {
		if err := k.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	run()
	u := locationObject("berlin", srv.URL, nil)
	if err := c.Delete(ctx, u); err != nil {
		t.Fatal(err)
	}
	run()
	l, err := ReadLocation(ctx, c, "kubehenge-system", "berlin")
	if err != nil {
		t.Fatal(err)
	}
	named := false
	for _, cond := range l.Status.Conditions {
		named = named || strings.Contains(cond.Message, "team-a/"+using.Name)
	}
	if !named {
		t.Errorf("the clusters are not named: %+v", l.Status.Conditions)
	}
	if err := c.Delete(ctx, using); err != nil {
		t.Fatal(err)
	}
	run()
	if _, err := ReadLocation(ctx, c, "kubehenge-system", "berlin"); err == nil {
		t.Error("the location is still there")
	}
	if data := relayKeys(t, c); len(data) != 1 {
		t.Errorf("relay %q", data)
	}
}
