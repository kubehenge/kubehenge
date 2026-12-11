package ui

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const deleteOne = "/api/clusters/default/one/machines/one-md-0-a"

func poolSize(t *testing.T, h *harness) int32 {
	t.Helper()
	return *storedCluster(t, h, "one").Spec.Topology.Workers.MachineDeployments[0].Replicas
}

func TestDeletingAWorkerAgainIsRefusedAndShrinksThePoolOnce(t *testing.T) {
	t.Parallel()
	worker := workerOf("one", "md-0", "one-md-0-a")
	h := newHarness(t, cluster("default", "one"), worker)
	b := h.browser()
	b.signIn("dev@pve")
	expect(t, b.do("DELETE", deleteOne, ""), http.StatusNoContent)
	rec := b.do("DELETE", deleteOne, "")
	expect(t, rec, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), "already being deleted") {
		t.Errorf("body %s", rec.Body)
	}
	if n := poolSize(t, h); n != 1 {
		t.Errorf("md-0 has %d workers, want 1: one lower, not two", n)
	}
}

// After a restart between the mark and the shrink, the machine is marked and the pool is not.
func TestDeletingAMarkedWorkerIsRefusedWhateverTheStateOfItsPool(t *testing.T) {
	t.Parallel()
	worker := workerOf("one", "md-0", "one-md-0-a")
	worker.Annotations = map[string]string{clusterv1.DeleteMachineAnnotation: ""}
	h := newHarness(t, cluster("default", "one"), worker)
	b := h.browser()
	b.signIn("dev@pve")
	expect(t, b.do("DELETE", deleteOne, ""), http.StatusConflict)
	if n := poolSize(t, h); n != 2 {
		t.Errorf("md-0 has %d workers, want the 2 it had", n)
	}
	if !isMarkedToGo(t, h, worker) {
		t.Error("the mark was taken off a machine another request marked")
	}
}

func TestOfTwoRequestsDeletingAWorkerOnlyTheOneThatMarkedItShrinksThePool(t *testing.T) {
	t.Parallel()
	worker := workerOf("one", "md-0", "one-md-0-a")
	h := newHarness(t, cluster("default", "one"), worker)
	kube, ok := h.kube.(client.WithWatch)
	if !ok {
		t.Fatal("the harness's client does not watch")
	}
	raced := false
	h.server.setKube(interceptor.NewClient(kube, interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if _, isMachine := obj.(*clusterv1.Machine); isMachine && !raced {
				raced = true
				// The other request marks the machine first, and shrinks the pool as its own.
				mark := []byte(`{"metadata":{"annotations":{"` + clusterv1.DeleteMachineAnnotation + `":""}}}`)
				if err := c.Patch(ctx, &clusterv1.Machine{Namespace: obj.GetNamespace(), Name: obj.GetName()}, client.RawPatch(types.MergePatchType, mark)); err != nil {
					t.Error(err)
				}
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	}))
	b := h.browser()
	b.signIn("dev@pve")
	expect(t, b.do("DELETE", deleteOne, ""), http.StatusConflict)
	if n := poolSize(t, h); n != 2 {
		t.Errorf("md-0 has %d workers: the request that lost the mark shrank it", n)
	}
	if !isMarkedToGo(t, h, worker) {
		t.Error("the mark of the request that won was taken off")
	}
}

func TestAClusterBeingDeletedRefusesWhatChangesIt(t *testing.T) {
	t.Parallel()
	objects := backingUp(time.Date(2026, 10, 13, 10, 0, 0, 0, time.UTC))
	one, ok := objects[0].(*clusterv1.Cluster)
	if !ok {
		t.Fatalf("%T, want the cluster", objects[0])
	}
	one.Finalizers = []string{clusterv1.ClusterFinalizer}
	now := metav1.Now()
	one.DeletionTimestamp = &now
	h := newHarness(t, append(objects, workerOf("one", "md-0", "one-md-0-a"))...)
	newVelero(t, h)
	b := h.browser()
	b.signIn("admin@pve")
	const base = "/api/clusters/default/one"
	for _, tc := range []struct{ method, path, body string }{
		{"POST", base + "/backups", ""},
		{"POST", base + "/restores", `{"backup":"kept"}`},
		{"DELETE", base + "/backups/kept", `{"confirm":"kept"}`},
		{"POST", base + "/etcd-snapshots", ""},
		{"POST", base + "/etcd-defrag", ""},
		{"POST", base + "/etcd-restores", "{}"},
		{"POST", base + "/control-plane-recovery", "{}"},
		{"DELETE", base + "/talos-upgrade-failure", ""},
		{"POST", base + "/addon-changes", ""},
		{"POST", base + "/upgrade-checks/accept?version=v1.36.6%2Brke2r1", ""},
		{"POST", base + "/machines/one-md-0-a/boot-log", ""},
		{"PUT", base + "/machines/one-md-0-a/replacement", ""},
		{"DELETE", base + "/machines/one-md-0-a", ""},
		{"PUT", base + "/machines/one-md-0-a/cordon", ""},
		{"POST", base + "/machines/one-md-0-a/reboot", ""},
		{"DELETE", base, `{"confirm":"one"}`},
	} {
		rec := b.do(tc.method, tc.path, tc.body)
		expect(t, rec, http.StatusConflict)
		if !strings.Contains(rec.Body.String(), "Being deleted") {
			t.Errorf("%s %s: %s, want it to say the cluster is being deleted", tc.method, tc.path, rec.Body)
		}
	}
	if _, ok := storedCluster(t, h, "one").Annotations[provisioner.AllowDeletionAnnotation]; ok {
		t.Error("a second deletion wrote its annotation on the cluster")
	}
	if n := poolSize(t, h); n != 2 {
		t.Errorf("md-0 has %d workers, want the 2 it had", n)
	}
}

func TestDeletingAClusterSurvivesControllersUpdatingIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t, cluster("default", "one"))
	updates := busy(h, 2, nil)
	b := h.browser()
	b.signIn("dev@pve")
	expect(t, b.do("DELETE", "/api/clusters/default/one", `{"confirm":"one"}`), http.StatusAccepted)
	if n := updates.writes.Load(); n != 3 {
		t.Errorf("%d writes to the cluster, want 2 conflicts and 1 that lands", n)
	}
}

func TestDeletingAClusterMadeAgainUnderTheNameLeavesTheNewOne(t *testing.T) {
	t.Parallel()
	one := cluster("default", "one")
	one.UID = "first"
	h := newHarness(t, one)
	kube, ok := h.kube.(client.WithWatch)
	if !ok {
		t.Fatal("the harness's client does not watch")
	}
	h.server.setKube(interceptor.NewClient(kube, interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			// Between the confirmation and the deletion, the cluster is deleted and made again.
			if err := c.Delete(ctx, &clusterv1.Cluster{Namespace: obj.GetNamespace(), Name: obj.GetName()}); err != nil {
				t.Error(err)
			}
			again := cluster("default", "one")
			again.UID = "second"
			if err := c.Create(ctx, again); err != nil {
				t.Error(err)
			}
			// The API server refuses a deletion whose UID precondition is another object's.
			var given client.DeleteOptions
			given.ApplyOptions(opts)
			if p := given.Preconditions; p != nil && p.UID != nil && *p.UID != again.UID {
				return apierrors.NewConflict(clusterv1.GroupVersion.WithResource("clusters").GroupResource(), obj.GetName(), errors.New("the UID differs"))
			}
			return c.Delete(ctx, obj, opts...)
		},
	}))
	b := h.browser()
	b.signIn("dev@pve")
	expect(t, b.do("DELETE", "/api/clusters/default/one", `{"confirm":"one"}`), http.StatusConflict)
	if stored := storedCluster(t, h, "one"); stored.UID != "second" || !stored.DeletionTimestamp.IsZero() {
		t.Errorf("the cluster made again was deleted: %+v", stored.ObjectMeta)
	}
}

func TestBackupsRefuseWhatWouldRunBesideARunningOne(t *testing.T) {
	t.Parallel()
	const running, restoring = "velero-scheduled-20261013020000", "velero-scheduled-20261012020000"
	h, v := backupsHarness(t)
	b := h.browser()
	b.signIn("dev@pve")
	for _, tc := range []struct{ method, path, body, says string }{
		{"POST", "/backups", "", "backup " + running + " is still running"},
		{"POST", "/restores", `{"backup":"` + restoring + `"}`, "restore " + restoring + "-a is still running"},
		{"DELETE", "/backups/" + restoring, `{"confirm":"` + restoring + `"}`, "being restored by " + restoring + "-a"},
	} {
		rec := b.do(tc.method, "/api/clusters/default/one"+tc.path, tc.body)
		expect(t, rec, http.StatusConflict)
		if !strings.Contains(rec.Body.String(), tc.says) {
			t.Errorf("%s %s: %s, want it to say %q", tc.method, tc.path, rec.Body, tc.says)
		}
	}
	// Once they have finished, each is accepted, and the restore started is refused a second time.
	v.settled(t)
	expect(t, b.do("POST", "/api/clusters/default/one/restores", `{"backup":"`+restoring+`"}`), http.StatusCreated)
	rec := b.do("POST", "/api/clusters/default/one/restores", `{"backup":"`+restoring+`"}`)
	expect(t, rec, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), "still running") {
		t.Errorf("a restore repeated: %s", rec.Body)
	}
	expect(t, b.do("POST", "/api/clusters/default/one/backups", ""), http.StatusCreated)
	expect(t, b.do("POST", "/api/clusters/default/one/backups", ""), http.StatusConflict)
}

func TestRestoreOfABackupBeingDeletedIsRefused(t *testing.T) {
	t.Parallel()
	h, v := backupsHarness(t)
	v.settled(t)
	b := h.browser()
	b.signIn("dev@pve")
	expect(t, b.do("DELETE", "/api/clusters/default/one/backups/kept", `{"confirm":"kept"}`), http.StatusAccepted)
	rec := b.do("POST", "/api/clusters/default/one/restores", `{"backup":"kept"}`)
	expect(t, rec, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), "being deleted") {
		t.Errorf("body %s", rec.Body)
	}
	restores, err := v.client.Resource(veleroRestores).Namespace(provisioner.VeleroNamespace).List(t.Context(), metav1.ListOptions{})
	if err != nil || len(restores.Items) != 0 {
		t.Errorf("restores %v, %v: want none started", restores.Items, err)
	}
}
