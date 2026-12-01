package provisioner

import (
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// The interface refuses these changes, so admission has to refuse them too: a cluster applied with
// kubectl or by GitOps is held to the same rules.

func updateOf(t *testing.T, h *Hooks, old, c *clusterv1.Cluster) error {
	t.Helper()
	_, err := (&ClusterValidator{Hooks: h}).ValidateUpdate(t.Context(), old, c)
	return err
}

// changedVariable is a copy of the cluster with the variable set to raw.
func changedVariable(c *clusterv1.Cluster, name, raw string) *clusterv1.Cluster {
	out := c.DeepCopy()
	for i := range out.Spec.Topology.Variables {
		if out.Spec.Topology.Variables[i].Name == name {
			out.Spec.Topology.Variables[i].Value.Raw = []byte(raw)
			return out
		}
	}
	out.Spec.Topology.Variables = append(out.Spec.Topology.Variables, variableOf(name, raw))
	return out
}

func TestAdmissionRefusesAVariableFixedAtCreationToChange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, was, now string }{
		{storageVariable, `"ceph"`, `"tank"`},
		{"controlPlaneEndpoint", `"192.0.2.10"`, `"192.0.2.11"`},
		{etcdSnapshotsVariable, `{"enabled":true}`, `{"enabled":false}`},
		{VMIDRangeVariable, `{"start":1000,"end":1999}`, `{"start":2000,"end":2999}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			old := storedCluster("team-a", "web", "ceph", variableOf("controlPlaneEndpoint", `"192.0.2.10"`))
			h, _ := hooksFor(t, old)
			err := updateOf(t, h, old, changedVariable(old, tc.name, tc.now))
			if err == nil || !strings.Contains(err.Error(), tc.name+" cannot change after the cluster is created") {
				t.Errorf("changing %s from %s to %s: %v", tc.name, tc.was, tc.now, err)
			}
		})
	}
}

func TestAdmissionAdmitsAFixedVariableWrittenAgain(t *testing.T) {
	t.Parallel()
	old := storedCluster("team-a", "web", "ceph", variableOf("controlPlaneEndpoint", `"192.0.2.10"`))
	h, _ := hooksFor(t, old)
	same := changedVariable(changedVariable(old, storageVariable, ` "ceph" `), "controlPlaneEndpoint", `"192.0.2.10"`)
	same = changedVariable(same, "headlamp", `{"enabled":true}`)
	if err := updateOf(t, h, old, same); err != nil {
		t.Errorf("an update that keeps the storage and the endpoint was refused: %v", err)
	}
}

func TestFixedVariableLeftUnsetIsTheClassDefault(t *testing.T) {
	t.Parallel()
	class := &clusterv1.ClusterClass{Spec: clusterv1.ClusterClassSpec{Variables: []clusterv1.ClusterClassVariable{{
		Name: etcdSnapshotsVariable,
		Schema: clusterv1.VariableSchema{OpenAPIV3Schema: clusterv1.JSONSchemaProps{
			Type: "object", Default: &apiextensionsv1.JSON{Raw: []byte(`{"enabled":true}`)},
			Properties: map[string]clusterv1.JSONSchemaProps{"keep": {Type: "integer", Default: &apiextensionsv1.JSON{Raw: []byte(`14`)}}},
		}},
	}}}}
	old := storedCluster("team-a", "web", "ceph")
	if errs := validateFixed(old, changedVariable(old, etcdSnapshotsVariable, `{ "enabled": true, "keep": 14 }`), class); len(errs) > 0 {
		t.Errorf("the class's default stored on a later update was refused: %v", errs)
	}
	if errs := validateFixed(old, changedVariable(old, etcdSnapshotsVariable, `{"enabled":true,"keep":3}`), class); len(errs) == 0 {
		t.Error("a value other than the class's default, set on a cluster that had none, was admitted")
	}
}
