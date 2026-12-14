package csiproxy

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// A kubectl delete of a copy's record waits until the volume is deleted, and the translation of the
// copy's name goes on meanwhile.
func TestDeletedRecordWaitsForTheVolumeToBeDeleted(t *testing.T) {
	t.Parallel()
	pve := newFakePVE()
	pve.volumes["pve1/local-zfs"] = append(pve.volumes["pve1/local-zfs"], "local-zfs:vm-300-disk-0")
	pve.configs[300]["unused0"] = "local-zfs:vm-300-disk-0"
	rec := doneRecord("local-zfs", "vm-4242-snap-1", "local-zfs:vm-300-disk-0", 300)
	h := newHarness(t, pve, rec)

	if err := h.kube.Delete(t.Context(), rec.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	copies, err := Copies(t.Context(), h.kube)
	if err != nil || copies["local-zfs:vm-4242-snap-1"] == nil {
		t.Fatalf("a deleted record no longer reads: %v %v", copies, err)
	}
	if status, a := h.call(t, http.MethodDelete, "/nodes/pve1/storage/local-zfs/content/vm-4242-snap-1", nil); status != http.StatusOK {
		t.Fatalf("answered %d %v", status, a.Errors)
	}
	err = h.kube.Get(t.Context(), client.ObjectKeyFromObject(rec), &corev1.ConfigMap{})
	if !apierrors.IsNotFound(err) {
		t.Errorf("the record is still there after the volume was deleted: %v", err)
	}
	if pve.has("pve1/local-zfs", "local-zfs:vm-300-disk-0") || !pve.has("pve2/local-zfs", "local-zfs:vm-4242-pvc-2") {
		t.Errorf("volumes %v", pve.volumes)
	}
}

// A copy that did not happen leaves no record, finalizer or not.
func TestForgottenCopyDropsItsRecordWithTheFinalizer(t *testing.T) {
	t.Parallel()
	pve := newFakePVE()
	pve.failImport = true
	h := newHarness(t, pve)
	h.copyVolume(t, "pve1", "local-zfs", "vm-4242-pvc-1", "vm-4242-snap-1")
	list := &corev1.ConfigMapList{}
	if err := h.kube.List(t.Context(), list, client.InNamespace(Namespace)); err != nil || len(list.Items) != 0 {
		t.Errorf("records %v %v", list.Items, err)
	}
}

func TestCopiesLogsAMalformedRecord(t *testing.T) {
	t.Parallel()
	bad := &corev1.ConfigMap{Data: map[string]string{keyHolder: "x"}}
	bad.Namespace, bad.Name, bad.Labels = Namespace, "copy-broken", map[string]string{CopyLabel: ""}
	var logged strings.Builder
	log := funcr.New(func(prefix, args string) {
		logged.WriteString(prefix)
		logged.WriteString(args)
		logged.WriteString("\n")
	}, funcr.Options{})
	ctx := logr.NewContext(context.Background(), log)
	if _, err := Copies(ctx, fake.NewClientBuilder().WithObjects(bad).Build()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logged.String(), "copy-broken") {
		t.Errorf("log %q", logged.String())
	}
}
