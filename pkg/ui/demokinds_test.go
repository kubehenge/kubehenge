package ui

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Every kind the health reads ask the demo's management API for is served, as a healthy fleet's is,
// so that no page shows "no matches for kind".
func TestDemoServesEveryKindTheHealthReadsUse(t *testing.T) {
	t.Parallel()
	s, _ := newDemo(t)
	for dist, gvk := range demoControlPlanes {
		if _, err := s.Kube.RESTMapper().RESTMapping(schema.GroupKind{Group: gvk.Group, Kind: gvk.Kind}); err != nil {
			t.Errorf("%s's control plane %s: %v", dist, gvk.Kind, err)
		}
	}
	releases := &unstructured.UnstructuredList{}
	releases.SetGroupVersionKind(helmReleaseProxyList)
	if err := s.Kube.List(t.Context(), releases); err != nil || meta.IsNoMatchError(err) {
		t.Errorf("listing the add-on releases: %v", err)
	}
}

// No health or health-adjacent read of any demo cluster answers with a missing kind.
func TestDemoHealthReadsNeverMissAKind(t *testing.T) {
	t.Parallel()
	_, b := newDemo(t)
	b.signIn()
	var clusters []struct {
		Name string `json:"name"`
	}
	decodeDemo(t, b.do("GET", "/api/clusters", ""), &clusters)
	if len(clusters) == 0 {
		t.Fatal("the demo lists no clusters")
	}
	paths := make([]string, 0, 2+7*len(clusters))
	paths = append(paths, "/api/fleet/health", "/api/setup/health")
	for _, c := range clusters {
		base := "/api/clusters/" + demoNamespace + "/" + c.Name
		for _, p := range []string{"", "/health", "/backups", "/etcd-snapshots", "/pod-security-check", "/upgrade-checks", "/activity"} {
			paths = append(paths, base+p)
		}
	}
	for _, path := range paths {
		rec := b.do("GET", path, "")
		if body := rec.Body.String(); strings.Contains(body, "no matches for kind") {
			t.Errorf("%s (%d): %s", path, rec.Code, body)
		}
	}
}
