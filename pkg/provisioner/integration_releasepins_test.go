//go:build integration

package provisioner

import (
	"context"
	"maps"
	"strings"
	"testing"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// TestIntegrationAnUnshippedPatchIsKeptAsItIsAdmitted creates and upgrades clusters on patches no build
// pins, through the chart's webhook and with the controller's own rights.
func TestIntegrationAnUnshippedPatchIsKeptAsItIsAdmitted(t *testing.T) { //nolint:paralleltest // starts an API server and ends every child process of the binary after it
	api, hooks := startClusterAPI(t, "testdata/clusterapi-values.yaml")
	ctx := context.Background()
	controller := asController(t, api.Config, api.Client.Scheme())
	releases, files := newReleaseChecksums(t)
	releases.Store = &PinStore{Reader: controller, Writer: controller, Namespace: classNamespace}
	hooks.Releases = releases
	const first, second, missing = "v1.36.88+k3s1", "v1.36.89+k3s1", "v1.36.90+k3s1"
	maps.Copy(files.files, releaseFiles(k3sRelease, first, k3sListing))
	maps.Copy(files.files, releaseFiles(k3sRelease, second, k3sListing))
	want := ReleasePins{first: files.pin(k3sRelease, first), second: files.pin(k3sRelease, second)}
	stored := func(versions ...string) {
		t.Helper()
		added, err := releases.Store.Added(ctx)
		if err != nil || len(added) != len(versions) {
			t.Fatalf("stored %v, %v, want %v", added, err, versions)
		}
		for _, v := range versions {
			if added[v] != want[v] {
				t.Errorf("stored %v for %s, want %v", added[v], v, want[v])
			}
		}
	}

	refused := clusterOf("kubehenge-k3s", "refused", 7, nil)
	refused.Spec.Topology.Version = missing
	if err := api.Client.Create(ctx, refused); err == nil || !strings.Contains(err.Error(), missing+" has no usable checksum file") {
		t.Fatalf("a release without files: %v", err)
	}
	c := clusterOf("kubehenge-k3s", "prod", 5, nil)
	c.Spec.Topology.Version = first
	// Cluster API asks the control plane before an upgrade, and no controller makes one here.
	c.Annotations = map[string]string{clusterv1.ClusterTopologyUnsafeUpdateVersionAnnotation: ""}
	if err := api.Client.Create(ctx, c.DeepCopy(), client.DryRunAll); err != nil {
		t.Fatalf("a dry run: %v", err)
	}
	stored()
	if err := api.Client.Create(ctx, c); err != nil {
		t.Fatalf("a create: %v", err)
	}
	stored(first)
	base := c.DeepCopy()
	c.Spec.Topology.Version = second
	if err := api.Client.Patch(ctx, c, client.MergeFrom(base)); err != nil {
		t.Fatalf("an upgrade: %v", err)
	}
	stored(first, second)
	clear(files.files)
	for _, version := range []string{first, second} {
		patch, err := releases.patch(ctx, releaseItem(t, "KThreesControlPlaneTemplate", version, version), c)
		if err != nil || !strings.Contains(string(patch), want[version].File+" "+want[version].Script) {
			t.Errorf("%s without its files: %s, %v", version, patch, err)
		}
	}
}
