package provisioner

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestCapmoxSignsInAtItsClustersLocation(t *testing.T) {
	t.Parallel()
	added := onLocation(t, "berlin", "ceph", "vmbr1")
	for location, c := range map[string]*fake.ClientBuilder{
		"berlin": fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(added),
		"local":  fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(onLocation(t, "", "ceph", "vmbr1")),
	} {
		reader := c.Build()
		pc := &unstructured.Unstructured{}
		pc.SetNamespace(added.Namespace)
		pc.SetName(added.Name)
		pc.SetLabels(map[string]string{"cluster.x-k8s.io/cluster-name": added.Name})
		url, err := (&CapmoxSignIn{Reader: reader}).signInURL(t.Context(), pc)
		if err != nil || url != relayURL+location {
			t.Errorf("%s: %q, %v", location, url, err)
		}
	}
}
