package provisioner

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// waitingCloud makes a delete wait for storage nfs until force is set, then leaves its volumes.
type waitingCloud struct {
	fakeCloud

	forced []bool
}

func (w *waitingCloud) Remove(ctx context.Context, n Names, held Credentials, storages []string, force bool) ([]string, error) { //nolint:revive // the method of Cloud
	w.forced = append(w.forced, force)
	if !force {
		return nil, &StorageInactiveError{Storage: "nfs"}
	}
	_, _ = w.fakeCloud.Remove(ctx, n, held, storages, force)
	return []string{"the volumes of volume owner VM 4242 on storage nfs"}, nil
}

// machinesGone is a fixture whose machines are gone, so that the delete reaches Proxmox VE.
func machinesGone(t *testing.T, cloud Cloud, edit func(*clusterv1.Cluster)) *deletionFixture {
	t.Helper()
	f := newDeletionFixture(t, cloud, edit)
	f.drop(clusterv1.GroupVersion.WithKind("Machine"), "web-md-0-a")
	return f
}

func TestDeleteSweepsTheStorageOfExtraStorageClasses(t *testing.T) {
	t.Parallel()
	cloud := &fakeCloud{}
	f := machinesGone(t, cloud, func(c *clusterv1.Cluster) {
		c.Spec.Topology.Variables = append(c.Spec.Topology.Variables,
			clusterVariable(t, StorageClassesVariable, []StorageClassSpec{{Name: "fast", Storage: "nvme"}}))
	})
	if _, err := f.r.removeProxmox(context.Background(), f.cluster()); err != nil {
		t.Fatal(err)
	}
	if len(cloud.removedStorages) != 1 || strings.Join(cloud.removedStorages[0], ",") != "local-lvm,nvme" {
		t.Errorf("removed with storages %v; want local-lvm and nvme", cloud.removedStorages)
	}
}

func TestDeleteWaitsForASharedStorageAndGoesOnAfterADay(t *testing.T) {
	t.Parallel()
	cloud := &waitingCloud{}
	f := machinesGone(t, cloud, nil)
	ctx := context.Background()
	waiting, err := f.r.removeProxmox(ctx, f.cluster())
	if err != nil || !waiting {
		t.Fatalf("waiting %v, error %v; want the delete to wait", waiting, err)
	}
	if !strings.Contains(strings.Join(f.drained(), "\n"), "storage nfs is not active on any node, the delete waits for it") {
		t.Error("no event names the storage")
	}
	f.now = f.now.Add(StorageWait - time.Minute)
	if waiting, err = f.r.removeProxmox(ctx, f.cluster()); err != nil || !waiting {
		t.Fatalf("after 23h59m: waiting %v, error %v; want it to wait still", waiting, err)
	}
	f.now = f.now.Add(time.Minute)
	if waiting, err = f.r.removeProxmox(ctx, f.cluster()); err != nil || waiting {
		t.Fatalf("after 24h: waiting %v, error %v; want it to go on", waiting, err)
	}
	if got := strings.Join(f.drained(), "\n"); !strings.Contains(got, "LeftBehind") || !strings.Contains(got, "VM 4242 on storage nfs") {
		t.Errorf("events:\n%s", got)
	}
	if c := f.cluster(); c != nil && slices.Contains(c.Finalizers, Finalizer) {
		t.Error("the finalizer is still there")
	}
	if want := []bool{false, false, true}; len(cloud.forced) != 3 || cloud.forced[0] != want[0] || cloud.forced[1] != want[1] || cloud.forced[2] != want[2] {
		t.Errorf("force per try %v; want %v", cloud.forced, want)
	}
}

func TestRemoveWaitsForASharedStorageInactiveOnEveryNode(t *testing.T) {
	t.Parallel()
	f := removalFixture([]map[string]any{{"storage": "ceph", "content": "images", "shared": 1}},
		map[string][]string{"*/ceph": {"ceph:vm-4242-pvc-3"}})
	f.inactive["a/ceph"], f.inactive["b/ceph"] = true, true
	p := &Proxmox{Client: serve(t, f)}
	_, err := p.Remove(context.Background(), webNames, Credentials{}, []string{"ceph"}, false)
	var wait *StorageInactiveError
	if !errors.As(err, &wait) || wait.Storage != "ceph" {
		t.Fatalf("got %v; want the wait for ceph", err)
	}
	if f.destroyed || len(f.volumes["*/ceph"]) != 1 {
		t.Errorf("destroyed %v, volumes %v: the owner VM went before the storage was back", f.destroyed, f.volumes)
	}
	left, err := p.Remove(context.Background(), webNames, Credentials{}, []string{"ceph"}, true)
	if err != nil || !f.destroyed {
		t.Fatalf("forced: destroyed %v, error %v", f.destroyed, err)
	}
	if len(left) != 1 || !strings.Contains(left[0], "VM 4242") || !strings.Contains(left[0], "ceph") {
		t.Errorf("left behind %v; want the owner and the storage", left)
	}
}

func TestRemoveDoesNotWaitForAStorageGoneFromTheConfig(t *testing.T) {
	t.Parallel()
	f := removalFixture([]map[string]any{{"storage": "local", "content": "images", "shared": 0}}, nil)
	p := &Proxmox{Client: serve(t, f)}
	left, err := p.Remove(context.Background(), webNames, Credentials{}, []string{"local", "nfs"}, false)
	if err != nil || !f.destroyed {
		t.Fatalf("destroyed %v, error %v", f.destroyed, err)
	}
	if len(left) != 1 || !strings.Contains(left[0], "VM 4242") || !strings.Contains(left[0], "nfs") {
		t.Errorf("left behind %v; want the owner and nfs", left)
	}
}
