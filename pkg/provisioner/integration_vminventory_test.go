//go:build integration

package provisioner

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/client-go/rest"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// TestIntegrationVMInventoryRecordsAgain holds the inventory to its record with the controller's
// account and a cache of ConfigMaps as narrow as the manager's.
func TestIntegrationVMInventoryRecordsAgain(t *testing.T) { //nolint:paralleltest // starts an API server and ends every child process of the binary after it
	cfg, admin := startAPIConfig(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, clusterv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	as := rest.CopyConfig(cfg)
	as.Impersonate = rest.ImpersonationConfig{
		UserName: "system:serviceaccount:" + classNamespace + ":kubehenge-controller",
		Groups:   []string{"system:serviceaccounts", "system:serviceaccounts:" + classNamespace, "system:authenticated"},
	}
	ofClass, err := labels.NewRequirement(ClassLabel, selection.Exists, nil)
	if err != nil {
		t.Fatal(err)
	}
	cached, err := cache.New(as, cache.Options{Scheme: scheme, ByObject: map[client.Object]cache.ByObject{
		&corev1.ConfigMap{}: {Namespaces: map[string]cache.Config{classNamespace: {}}, Label: labels.NewSelector().Add(*ofClass)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		if serr := cached.Start(ctx); serr != nil {
			t.Error(serr)
		}
	}()
	if !cached.WaitForCacheSync(ctx) {
		t.Fatal("the cache did not start")
	}
	controller, err := client.New(as, client.Options{Scheme: scheme, Cache: &client.CacheOptions{Reader: cached}})
	if err != nil {
		t.Fatal(err)
	}
	live, err := client.New(as, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}

	guests := fakeProxmox{"/cluster/resources?type=vm": "[" + guestIn(300, "stray", inventoryPool) + "]"}
	inventory := &VMInventory{
		Client: controller, Reader: live, ClassNamespace: classNamespace, WorkloadPool: "kubehenge",
		Proxmox: guests, Now: time.Now,
	}
	if err := inventory.Check(ctx); err != nil {
		t.Fatal(err)
	}
	guests["/cluster/resources?type=vm"] = "[" + guestIn(301, "later", inventoryPool) + "]"
	if err := inventory.Check(ctx); err != nil {
		t.Fatalf("looking again: %v", err)
	}
	cm := &corev1.ConfigMap{}
	if err := admin.Get(ctx, client.ObjectKey{Namespace: classNamespace, Name: UnownedVMsName}, cm); err != nil {
		t.Fatal(err)
	}
	got, err := ParseUnownedVMs(cm)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.VMs) != 1 || got.VMs[0].VMID != 301 {
		t.Fatalf("the record lists %v, want VM 301", got.VMs)
	}
}
