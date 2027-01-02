package cli

import (
	"testing"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func TestALocationBuildsWithItsOwnTokenAndBuilder(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	location := provisioner.NewLocationObject()
	location.SetNamespace("kubehenge-system")
	location.SetName("berlin")
	location.Object["spec"] = map[string]any{
		"url": "https://192.0.2.9:8006", "templatePool": "berlin-templates",
		"templateBuilder": map[string]any{"node": "pve9", "storage": "ceph", "importStorage": "imports", "isoStorage": "isos"},
	}
	secret := &corev1.Secret{
		Namespace: "kubehenge-system", Name: provisioner.SecretOfLocation("berlin", provisioner.LocationBuilderUse),
		Data: map[string][]byte{provisioner.LocationTokenKey: []byte("kubehenge@pve!builder=abc")},
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(location, secret).Build()
	var flags builderFlags
	cmd := &cobra.Command{}
	flags.add(cmd)
	if err := cmd.Flags().Set("storage", "local-lvm"); err != nil {
		t.Fatal(err)
	}
	conn, err := connectLocation(cmd, kube, "kubehenge-system", "berlin", "")
	if err != nil {
		t.Fatal(err)
	}
	b := flags.builder
	if conn.Token != "kubehenge@pve!builder=abc" || b.Node != "pve9" || b.Storage != "local-lvm" || b.ImportStorage != "imports" || b.ISOStorage != "isos" {
		t.Errorf("token %q, builder %+v", conn.Token, b)
	}
	if _, err = connectLocation(cmd, kube, "kubehenge-system", "rome", ""); err == nil {
		t.Error("an unknown location connects")
	}
}
