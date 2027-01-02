package provisioner

import (
	"strings"
	"testing"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

func mirrorRecord() *ServicesRecord {
	return &ServicesRecord{Address: "192.0.2.10", CA: "ca\n", State: ServicesReady}
}

func sharing(t *testing.T, name string, variables map[string]any) *clusterv1.Cluster {
	t.Helper()
	c := &clusterv1.Cluster{}
	c.Namespace, c.Name = "team", name
	for k, v := range variables {
		if err := putVariable(c, k, v); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func TestServiceMirrorsFor(t *testing.T) {
	on := SharedServices{Registry: true}
	all := len(registryUpstreams)
	for name, tc := range map[string]struct {
		variables map[string]any
		state     string
		want      int
	}{
		"asked":        {map[string]any{SharedServicesVariable: on}, ServicesReady, all},
		"lost":         {map[string]any{SharedServicesVariable: on}, ServicesLost, all},
		"removed":      {map[string]any{SharedServicesVariable: on}, ServicesOff, 0},
		"not asked":    {nil, ServicesReady, 0},
		"switched off": {map[string]any{SharedServicesVariable: SharedServices{}}, ServicesReady, 0},
		"own for all": {map[string]any{
			SharedServicesVariable: on, registryMirrorsVariable: []RegistryMirror{{Registry: "*"}},
		}, ServicesReady, 0},
		"own for one": {map[string]any{
			SharedServicesVariable: on, registryMirrorsVariable: []RegistryMirror{{Registry: "docker.io"}},
		}, ServicesReady, all - 1},
	} {
		record := mirrorRecord()
		record.State = tc.state
		got, err := ServiceMirrorsFor(sharing(t, name, tc.variables), record)
		if err != nil || len(got) != tc.want {
			t.Errorf("%s: %d mirrors, %v; want %d", name, len(got), err, tc.want)
		}
	}
}

func TestTalosWithMirrors(t *testing.T) {
	node := []byte(`version: v1alpha1
machine:
  type: worker
cluster: {}
---
apiVersion: v1alpha1
kind: RegistryMirrorConfig
name: docker.io
endpoints:
  - url: https://mirror.example.com
`)
	certificate := testCABundle(t)
	want := []RegistryMirror{
		{Registry: "docker.io", Endpoints: []string{"https://192.0.2.10:32380/v2/docker.io"}, CABundle: certificate},
		{Registry: "quay.io", Endpoints: []string{"https://192.0.2.10:32380/v2/quay.io"}, CABundle: certificate},
	}
	on, changed, err := talosWithMirrors(node, want)
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	if text := string(on); !strings.Contains(text, "/v2/quay.io") || strings.Contains(text, "/v2/docker.io") ||
		!strings.Contains(text, "mirror.example.com") || !strings.Contains(text, talosTLSKind) {
		t.Fatalf("the cluster's own mirror stays and ours is added beside it:\n%s", text)
	}
	if _, again, err := talosWithMirrors(on, want); err != nil || again {
		t.Fatalf("a node that has the mirrors is left alone: %v %v", again, err)
	}
	off, changed, err := talosWithMirrors(on, nil)
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	if text := string(off); strings.Contains(text, "192.0.2.10") || !strings.Contains(text, "mirror.example.com") {
		t.Fatalf("switching off removes ours alone:\n%s", text)
	}
}
