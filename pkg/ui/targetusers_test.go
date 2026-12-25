package ui

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

func TestABackupTargetInUseIsKept(t *testing.T) {
	t.Parallel()
	with := func(name, variable, value string) *clusterv1.Cluster {
		c := cluster("default", name)
		c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, clusterv1.ClusterVariable{Name: variable, Value: apiextensionsv1.JSON{Raw: []byte(value)}})
		return c
	}
	h, b := preflightHarness(t)
	for _, c := range []*clusterv1.Cluster{
		with("velero", "backups", `{"enabled":true,"target":"offsite"}`),
		with("etcd", "etcdSnapshots", `{"enabled":true,"target":"offsite"}`),
		with("off", "backups", `{"enabled":false,"target":"spare"}`),
	} {
		if err := h.kube.Create(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(h.server.Appliance.Dir, "management")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	saved := `{"backupTargets":[{"name":"offsite","endpoint":"https://s3.example","bucket":"a"},{"name":"spare","endpoint":"https://s3.example","bucket":"b"}]}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := b.do("POST", "/api/setup", preflightApply)
	expect(t, rec, http.StatusConflict)
	if body := rec.Body.String(); !strings.Contains(body, "offsite is used by default/etcd, default/velero.") || strings.Contains(body, "spare") {
		t.Errorf("refusal = %s", body)
	}
}
