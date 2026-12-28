//go:build integration

package provisioner

import (
	"context"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// TestIntegrationRestoreIdentityReads holds the restores identity to what a restore reads before it
// starts: an API server without Velero answers not found where the identity may read.
func TestIntegrationRestoreIdentityReads(t *testing.T) { //nolint:paralleltest // starts an API server and ends every child process of the binary after it
	cfg, admin := startAPIConfig(t)
	ctx := context.Background()
	if err := admin.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: VeleroNamespace}}); err != nil {
		t.Fatal(err)
	}
	id := identityOf(IdentityRestores)
	for _, o := range id.ownObjects() {
		o.mutate()
		if err := admin.Create(ctx, o.obj); err != nil {
			t.Fatal(err)
		}
	}
	as := rest.CopyConfig(cfg)
	as.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:" + VeleroNamespace + ":" + id.account()}
	restores, err := dynamic.NewForConfig(as)
	if err != nil {
		t.Fatal(err)
	}
	for _, resource := range []string{"backups", "restores", "deletebackuprequests", "backupstoragelocations"} {
		of := restores.Resource(schema.GroupVersionResource{Group: veleroAPIGroup, Version: "v1", Resource: resource}).Namespace(VeleroNamespace)
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			_, err := of.List(ctx, metav1.ListOptions{})
			if apierrors.IsNotFound(err) {
				break
			}
			if !apierrors.IsForbidden(err) || time.Now().After(deadline) {
				t.Errorf("listing %s: %v", resource, err)
				break
			}
		}
	}
}

// TestIntegrationInterfaceReadsAutoscaler holds the interface's account to the read of an autoscaler's
// Deployment, without which the health page cannot say that none runs.
func TestIntegrationInterfaceReadsAutoscaler(t *testing.T) { //nolint:paralleltest // starts an API server and ends every child process of the binary after it
	cfg, admin := startAPIConfig(t)
	ui, err := client.New(interfaceAccount(cfg), client.Options{Scheme: admin.Scheme()})
	if err != nil {
		t.Fatal(err)
	}
	key := client.ObjectKey{Namespace: DefaultAutoscalerNamespace, Name: "clusters-one"}
	if err := ui.Get(context.Background(), key, &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
		t.Errorf("reading an autoscaler's Deployment: %v", err)
	}
}

// TestIntegrationInterfaceReadsControlPlanes holds the interface's account to the control plane of
// every distribution, in a namespace it does not manage too: it shows such a cluster's health.
func TestIntegrationInterfaceReadsControlPlanes(t *testing.T) { //nolint:paralleltest // starts an API server and ends every child process of the binary after it
	cfg, admin := startAPIConfig(t)
	ui, err := client.New(interfaceAccount(cfg), client.Options{Scheme: admin.Scheme()})
	if err != nil {
		t.Fatal(err)
	}
	for kind, version := range map[string]string{
		"KubeadmControlPlane": "v1beta2", "RKE2ControlPlane": "v1beta2",
		"KThreesControlPlane": "v1beta2", "TalosControlPlane": "v1alpha3",
	} {
		cp := &unstructured.Unstructured{}
		cp.SetGroupVersionKind(schema.GroupVersionKind{Group: "controlplane.cluster.x-k8s.io", Version: version, Kind: kind})
		if err := ui.Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: "one"}, cp); !apierrors.IsNotFound(err) {
			t.Errorf("reading a %s: %v", kind, err)
		}
	}
}

// TestIntegrationInterfaceOffersTemplates holds the interface's account to the offer it writes on the
// ClusterClasses after a template build, and to nothing else of them.
func TestIntegrationInterfaceOffersTemplates(t *testing.T) { //nolint:paralleltest // starts an API server and ends every child process of the binary after it
	cfg, admin := startAPIConfig(t)
	ctx := context.Background()
	ui, err := client.New(interfaceAccount(cfg), client.Options{Scheme: admin.Scheme()})
	if err != nil {
		t.Fatal(err)
	}
	class := &clusterv1.ClusterClass{}
	if err := admin.Get(ctx, client.ObjectKey{Namespace: classNamespace, Name: ClassPrefix + "talos"}, class); err != nil {
		t.Fatal(err)
	}
	patch := func(c client.Client, body string) error {
		return c.Patch(ctx, class.DeepCopy(), client.RawPatch(types.MergePatchType, []byte(body)))
	}

	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		err := patch(ui, `{"metadata":{"annotations":{"probe":"x"}}}`)
		if apierrors.IsInvalid(err) {
			break
		}
		if err != nil && !apierrors.IsForbidden(err) {
			t.Fatalf("an annotation of its own: %v", err)
		}
		if err := patch(admin, `{"metadata":{"annotations":{"probe":null}}}`); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("no policy holds the interface's changes to ClusterClasses after 30 seconds: %v", err)
		}
	}

	offer := &TemplateVersions{Client: ui, ClassNamespace: classNamespace}
	if err := offer.offer(ctx, &poolTemplates{talos: []string{"v1.11.0"}}); err != nil {
		t.Fatalf("offering templates: %v", err)
	}
	for what, body := range map[string]string{
		"changing another annotation": `{"metadata":{"annotations":{"` + SnapshotStoragesAnnotation + `":"x"}}}`,
		"changing a label":            `{"metadata":{"labels":{"kubehenge.dev/probe":"x"}}}`,
		"adding a finalizer":          `{"metadata":{"finalizers":["kubehenge.dev/held"]}}`,
		"changing the spec":           `{"spec":{"variables":null}}`,
	} {
		if err := patch(ui, body); !apierrors.IsInvalid(err) {
			t.Errorf("%s: %v, want refused", what, err)
		}
	}
	if err := patch(admin, `{"metadata":{"annotations":{"probe":"x"}}}`); err != nil {
		t.Errorf("the administrator changing an annotation: %v", err)
	}
}
