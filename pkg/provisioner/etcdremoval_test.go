package provisioner

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

// deleted takes web's snapshots onto the volume, then deletes it with kubectl, with
// DeleteEtcdSnapshotsAnnotation set to answer unless that is empty.
func deleted(t *testing.T, answer string) (*etcdFixture, *fakeVolume, *events.FakeRecorder) {
	t.Helper()
	f := newEtcdFixture(t, withRequest(etcdCluster(`{"enabled":true}`)))
	vol := newFakeVolume()
	f.targets.Volume = vol
	s := f.snapshotter(&fakeEtcd{data: etcdData(4096)}, etcdNow)
	recorder := events.NewFakeRecorder(8)
	s.Events = recorder
	reconcileEtcd(t, s)
	c := f.cluster()
	if !controllerutil.ContainsFinalizer(c, EtcdSnapshotsFinalizer) {
		t.Fatal("the cluster's deletion is not held for its snapshots")
	}
	if answer != "" {
		metav1.SetMetaDataAnnotation(&c.ObjectMeta, DeleteEtcdSnapshotsAnnotation, answer)
		if err := f.kube.Update(context.Background(), c); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.kube.Delete(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	reconcileEtcd(t, s)
	return f, vol, recorder
}

func clusterGone(t *testing.T, f *etcdFixture) bool {
	t.Helper()
	err := f.kube.Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: "web"}, &clusterv1.Cluster{})
	return client.IgnoreNotFound(err) == nil && err != nil
}

// A cluster deleted without the annotation keeps its snapshots on the volume and its backup keys,
// and they show as a removed cluster's.
func TestADeletedClusterKeepsItsSnapshots(t *testing.T) {
	t.Parallel()
	f, vol, _ := deleted(t, "")
	if !clusterGone(t, f) {
		t.Fatal("the deletion was held")
	}
	if got := snapshotsIn(vol.store, volumeFolder); len(got) != 1 {
		t.Fatalf("the volume holds %q", got)
	}
	removed, err := RemovedClusters(context.Background(), f.kube, vol.store, "team-a")
	if err != nil || len(removed) != 1 || removed[0].Name != "web" || len(removed[0].Snapshots) != 1 || !removed[0].Keys {
		t.Fatalf("removed clusters %+v, %v", removed, err)
	}
	n, err := DeleteVolumeSnapshots(context.Background(), vol, "team-a", "web")
	if err != nil || n != 1 || len(vol.store.keys()) != 0 {
		t.Fatalf("deleted %d, left %q: %v", n, vol.store.keys(), err)
	}
}

// With the annotation, as kubectl or GitOps set it, the snapshots go with the cluster.
func TestADeletedClusterTakesItsSnapshotsWhenAsked(t *testing.T) {
	t.Parallel()
	f, vol, recorder := deleted(t, "true")
	if !clusterGone(t, f) {
		t.Fatal("the deletion was held")
	}
	if left := vol.store.keys(); len(left) != 0 {
		t.Fatalf("left %q on the volume", left)
	}
	found := false
	for len(recorder.Events) > 0 {
		found = found || strings.Contains(<-recorder.Events, "EtcdSnapshotsDeleted")
	}
	if !found {
		t.Error("no event says the snapshots were deleted")
	}
	keys := &corev1.Secret{}
	if err := f.kube.Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: BackupKeysSecretName("web")}, keys); err != nil {
		t.Errorf("the backup keys, which bucket backups open with, went: %v", err)
	}
}

// A sleeping volume holds the deletion until it is awake.
func TestADeletionWaitsForTheVolume(t *testing.T) {
	t.Parallel()
	f := newEtcdFixture(t, withRequest(etcdCluster(`{"enabled":true}`)))
	vol := newFakeVolume()
	f.targets.Volume = vol
	s := f.snapshotter(&fakeEtcd{data: etcdData(4096)}, etcdNow)
	reconcileEtcd(t, s)
	c := f.cluster()
	metav1.SetMetaDataAnnotation(&c.ObjectMeta, DeleteEtcdSnapshotsAnnotation, "true")
	if err := f.kube.Update(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if err := f.kube.Delete(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	vol.asleep = true
	if res := reconcileEtcd(t, s); res.RequeueAfter != etcdSnapshotWait || clusterGone(t, f) {
		t.Fatalf("next look in %s, gone %v", res.RequeueAfter, clusterGone(t, f))
	}
	vol.asleep = false
	reconcileEtcd(t, s)
	if !clusterGone(t, f) || len(vol.store.keys()) != 0 {
		t.Fatalf("gone %v, left %q", clusterGone(t, f), vol.store.keys())
	}
}

// A removal that fails holds the deletion and says why on the snapshot condition, which the
// deletion's status quotes.
func TestAFailedSnapshotRemovalIsRecorded(t *testing.T) {
	t.Parallel()
	f := newEtcdFixture(t, withRequest(etcdCluster(`{"enabled":true}`)))
	f.targets.Volume = newFakeVolume()
	s := f.snapshotter(&fakeEtcd{data: etcdData(4096)}, etcdNow)
	reconcileEtcd(t, s)
	c := f.cluster()
	metav1.SetMetaDataAnnotation(&c.ObjectMeta, DeleteEtcdSnapshotsAnnotation, "true")
	if err := f.kube.Update(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if err := f.kube.Delete(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	f.targets.Volume = nil
	if res := reconcileEtcd(t, s); res.RequeueAfter != etcdSnapshotRetry || clusterGone(t, f) {
		t.Fatalf("next look in %s, gone %v", res.RequeueAfter, clusterGone(t, f))
	}
	cond := meta.FindStatusCondition(f.cluster().Status.Conditions, EtcdSnapshotCondition)
	if cond == nil || cond.Reason != EtcdSnapshotsNotDeletedReason || !strings.Contains(cond.Message, "backup volume is not reached") {
		t.Errorf("condition %+v", cond)
	}
}

// The annotation takes "true" alone, checked by the cluster webhook.
func TestValidateDeleteSnapshots(t *testing.T) {
	t.Parallel()
	for value, ok := range map[string]bool{"true": true, "yes": false, "": false} {
		c := etcdCluster(`{"enabled":true}`)
		metav1.SetMetaDataAnnotation(&c.ObjectMeta, DeleteEtcdSnapshotsAnnotation, value)
		if errs := validateDeleteSnapshots(c); (len(errs) == 0) != ok {
			t.Errorf("%q: %v", value, errs)
		}
	}
	if errs := validateDeleteSnapshots(etcdCluster(`{"enabled":true}`)); len(errs) != 0 {
		t.Errorf("without the annotation: %v", errs)
	}
}

// kubectl meets the same check through the cluster webhook.
func TestTheWebhookRefusesADeleteSnapshotsTypo(t *testing.T) {
	t.Parallel()
	hooks, _ := hooksFor(t)
	v := &ClusterValidator{Hooks: hooks}
	c := etcdCluster(`{"enabled":true}`)
	metav1.SetMetaDataAnnotation(&c.ObjectMeta, DeleteEtcdSnapshotsAnnotation, "yes")
	_, err := v.ValidateUpdate(context.Background(), etcdCluster(`{"enabled":true}`), c)
	if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), DeleteEtcdSnapshotsAnnotation) {
		t.Errorf("refusal %v", err)
	}
}

// A removed cluster's snapshots go a month after it was first seen gone, all but its newest. A
// cluster that exists, or exists again, loses none, and a restart loses nothing of the clock.
func TestRemovedClustersKeepOnlyTheirNewestAfterAMonth(t *testing.T) {
	t.Parallel()
	f := newEtcdFixture(t, etcdCluster(`{"enabled":true}`))
	store := newMemStore()
	const old, mid, newest = "20260101T000000Z-v1.37.1.db.age", "20260102T000000Z-v1.37.1.db.age", "20260103T000000Z-v1.37.1.db.age"
	for _, folder := range []string{"clusters/team-a.web/etcd", "clusters/team-a.gone/etcd"} {
		for _, n := range []string{old, mid, newest} {
			store.objects[folder+"/"+n] = &memObject{data: []byte("x")}
			store.objects[folder+"/"+n+EtcdSnapshotInfoSuffix] = &memObject{data: []byte("{}")}
		}
	}
	ctx := context.Background()
	prune := func(at time.Time) {
		t.Helper()
		if _, err := PruneRemovedClusters(ctx, f.kube, store, at); err != nil {
			t.Fatal(err)
		}
	}
	prune(etcdNow)
	prune(etcdNow.Add(removedGrace - time.Hour))
	if got := snapshotsIn(store, "clusters/team-a.gone/etcd"); len(got) != 3 {
		t.Fatalf("a month has not passed, yet %q are left", got)
	}
	prune(etcdNow.Add(removedGrace + time.Hour))
	if got := snapshotsIn(store, "clusters/team-a.gone/etcd"); len(got) != 1 || got[0] != newest {
		t.Fatalf("a removed cluster keeps %q", got)
	}
	if _, ok := store.objects["clusters/team-a.gone/etcd/"+old+EtcdSnapshotInfoSuffix]; ok {
		t.Fatal("a pruned snapshot's record stayed")
	}
	if got := snapshotsIn(store, "clusters/team-a.web/etcd"); len(got) != 3 {
		t.Fatalf("a live cluster keeps %q", got)
	}
}

// A cluster made again under a removed one's name starts its month afresh when it is deleted.
func TestAClusterMadeAgainLosesNoSnapshots(t *testing.T) {
	t.Parallel()
	f := newEtcdFixture(t)
	store := newMemStore()
	for _, n := range []string{"20260101T000000Z-v1.db.age", "20260102T000000Z-v1.db.age"} {
		store.objects["clusters/team-a.web/etcd/"+n] = &memObject{data: []byte("x")}
	}
	ctx := context.Background()
	if _, err := PruneRemovedClusters(ctx, f.kube, store, etcdNow); err != nil {
		t.Fatal(err)
	}
	if err := f.kube.Create(ctx, etcdCluster(`{"enabled":true}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := PruneRemovedClusters(ctx, f.kube, store, etcdNow.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := f.kube.Delete(ctx, f.cluster()); err != nil {
		t.Fatal(err)
	}
	later := etcdNow.Add(2 * removedGrace)
	if n, err := PruneRemovedClusters(ctx, f.kube, store, later); err != nil || n != 0 {
		t.Fatalf("pruned %d on the first sight of the second deletion: %v", n, err)
	}
	if n, err := PruneRemovedClusters(ctx, f.kube, store, later.Add(removedGrace+time.Hour)); err != nil || n != 1 {
		t.Fatalf("pruned %d a month after it: %v", n, err)
	}
}
