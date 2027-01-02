//go:build integration

package cli

import (
	"context"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/test/integration"
)

func TestIntegrationServicesRecordIsRewrittenThroughTheControllersCache(t *testing.T) {
	t.Parallel()
	api := integration.Start(t, &integration.Options{Namespaces: []string{integration.ClassNamespace}})
	o := &controllerOptions{}
	o.r.ClassNamespace, o.autoscaler.Namespace = integration.ClassNamespace, "kubehenge-autoscaler"
	cacheOptions, clientOptions, err := o.readOptions(&provisioner.Distributions{})
	if err != nil {
		t.Fatal(err)
	}
	cacheOptions.Scheme = integration.Scheme(t)
	cached, err := cache.New(api.Config, cacheOptions)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- cached.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		if stopped := <-done; stopped != nil {
			t.Error(stopped)
		}
	})
	if !cached.WaitForCacheSync(ctx) {
		t.Fatal("the cache did not start")
	}
	clientOptions.Scheme = cacheOptions.Scheme
	clientOptions.Cache.Reader = cached
	c, err := client.New(api.Config, clientOptions)
	if err != nil {
		t.Fatal(err)
	}

	r := &provisioner.Reconciler{Client: c, Reader: api.Client, ClassNamespace: integration.ClassNamespace}
	record := &provisioner.ServicesRecord{Cluster: client.ObjectKey{Namespace: "team-a", Name: "services"}, Address: "192.0.2.10"}
	for _, state := range []string{provisioner.ServicesSettingUp, provisioner.ServicesSettingUp, provisioner.ServicesReady} {
		record.State = state
		if err = r.WriteServicesRecord(ctx, record); err != nil {
			t.Fatalf("writing %q: %v", state, err)
		}
	}
	got, found, err := provisioner.ReadServices(ctx, api.Client, integration.ClassNamespace)
	if err != nil || !found || got.State != provisioner.ServicesReady {
		t.Fatalf("got %+v, found %v, error %v", got, found, err)
	}
}
