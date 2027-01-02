//go:build integration

package provisioner

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestIntegrationPluginObjectsAndFiles(t *testing.T) { //nolint:paralleltest // starts an API server and ends every child process of the binary after it
	cfg, admin := startAPIConfig(t)
	ctx := context.Background()
	impersonated := rest.CopyConfig(cfg)
	impersonated.Impersonate = rest.ImpersonationConfig{
		UserName: "system:serviceaccount:" + classNamespace + ":kubehenge-controller",
		Groups:   []string{"system:serviceaccounts", "system:serviceaccounts:" + classNamespace, "system:authenticated"},
	}
	controller, err := client.New(impersonated, client.Options{Scheme: admin.Scheme()})
	if err != nil {
		t.Fatal(err)
	}
	p := &Plugins{
		R:   &Reconciler{Client: controller, Reader: admin, ClassNamespace: classNamespace},
		Dir: "../../charts/kubehenge/plugins", Kubehenge: "0.9.0",
	}
	if err = p.Pass(ctx); err != nil {
		t.Fatalf("the controller cannot make and fill a Plugin: %v", err)
	}
	const name = "kubehenge.headlamp"
	obj, err := ReadPlugin(ctx, admin, classNamespace, name)
	if err != nil {
		t.Fatal(err)
	}
	if obj.Status.Version == "" {
		t.Fatal("no version in the status")
	}

	version := obj.Status.Version
	obj.Status.Version = "9.9.9"
	if err = SavePlugin(ctx, admin, obj); err != nil {
		t.Fatal(err)
	}
	if obj, err = ReadPlugin(ctx, admin, classNamespace, name); err != nil || obj.Status.Version != version {
		t.Errorf("a write of the object changed its status to %q: %v", obj.Status.Version, err)
	}
	obj.Spec.Version = "latest"
	if err = SavePlugin(ctx, admin, obj); !apierrors.IsInvalid(err) {
		t.Errorf("spec.version latest: %v", err)
	}

	files := &corev1.ConfigMapList{}
	err = admin.List(ctx, files, client.InNamespace(classNamespace), client.HasLabels{pluginFileLabel})
	if err != nil || len(files.Items) != len(PluginNames()) {
		t.Fatalf("stored files: %d, want one of each plugin, %v", len(files.Items), err)
	}
	err = admin.List(ctx, files, client.InNamespace(classNamespace), client.MatchingLabels{pluginFileLabel: name})
	if err != nil || len(files.Items) != 1 {
		t.Fatalf("stored files of %s: %d, %v", name, len(files.Items), err)
	}
	stored := &files.Items[0]
	changed := stored.DeepCopy()
	changed.Data[pluginFileKey] = "other"
	if err = admin.Update(ctx, changed); !apierrors.IsInvalid(err) {
		t.Errorf("a stored plugin file changes: %v", err)
	}

	other := &corev1.ConfigMap{Namespace: classNamespace, Name: "not-a-plugin-file"}
	if err = admin.Create(ctx, other); err != nil {
		t.Fatal(err)
	}
	// The admission policy takes a moment to be enforced.
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		err = controller.Delete(ctx, other.DeepCopy(), client.DryRunAll)
		if err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the controller deletes a ConfigMap that is no plugin file")
		}
	}
	if !apierrors.IsForbidden(err) && !apierrors.IsInvalid(err) {
		t.Errorf("deleting another ConfigMap: %v", err)
	}
	if err = controller.Delete(ctx, stored); err != nil {
		t.Errorf("the controller cannot delete a plugin file: %v", err)
	}
	kept, err := obj.unstructured()
	if err != nil {
		t.Fatal(err)
	}
	if err = controller.Delete(ctx, kept); !apierrors.IsForbidden(err) {
		t.Errorf("the controller deletes a Plugin: %v", err)
	}
}
