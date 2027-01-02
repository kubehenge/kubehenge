package plugin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestReachOfNamesWhatAChartPutsIntoACluster(t *testing.T) {
	t.Parallel()
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	packed := tar.NewWriter(gz)
	for name, body := range map[string]string{
		"web/Chart.yaml":  "apiVersion: v2\nname: web\nversion: 1.0.0\n",
		"web/values.yaml": "image: ghcr.io/acme/web\n",
		"web/templates/all.yaml": `apiVersion: apps/v1
kind: DaemonSet
metadata: {name: {{ .Release.Name }}}
spec:
  template:
    spec:
      hostNetwork: true
      containers: [{name: web, image: "{{ .Values.image }}"}]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: web}
roleRef: {kind: ClusterRole, name: cluster-admin}
`,
	} {
		if err := packed.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := packed.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := packed.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index.yaml" {
			_, _ = w.Write([]byte("entries: {web: [{version: 1.0.0, urls: [web.tgz]}]}"))
			return
		}
		_, _ = w.Write(archive.Bytes())
	}))
	t.Cleanup(server.Close)
	c := Chart{Release: "web", Namespace: "web", Repository: server.URL, Chart: "web", Version: fmt.Sprintf("1.0.0@sha256:%x", sha256.Sum256(archive.Bytes()))}

	got, err := ReachOf(context.Background(), &File{Addon: &Addon{Charts: []Chart{c}}})
	if err != nil {
		t.Fatal(err)
	}
	want := Reach{
		Namespaces: []string{"web"}, Roles: []string{"cluster-admin"}, Privileged: []string{"DaemonSet web/web"},
		Hosts: []string{strings.TrimPrefix(server.URL, "http://"), "ghcr.io"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
