package ui

import (
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

func TestPreviewOfDeletingAClusterKeepsBackupsPastTheFirstPage(t *testing.T) {
	t.Parallel()
	h := newHarness(t, backingUp(time.Date(2026, 10, 13, 10, 0, 0, 0, time.UTC))...)
	v := newVelero(t, h)
	v.client.PrependReactor("list", "backups", func(action k8stesting.Action) (bool, runtime.Object, error) {
		list, ok := action.(k8stesting.ListActionImpl)
		if !ok {
			t.Fatalf("list action %T", action)
		}
		page := &unstructured.UnstructuredList{}
		if list.ListOptions.Continue == "" {
			page.Items = []unstructured.Unstructured{*backupAt("first", "default", "Completed", "2026-10-01T02:00:00Z")}
			page.SetContinue("next")
		} else {
			page.Items = []unstructured.Unstructured{*backupAt("latest", "default", "Completed", "2026-10-13T02:00:00Z")}
		}
		return true, page, nil
	})
	var c clusterv1.Cluster
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: "one"}, &c); err != nil {
		t.Fatal(err)
	}
	p := &preview{}
	h.server.previewClusterBackups(t.Context(), previewUser(t, h, "admin@pve"), p, &c)
	if !has(p.Kept, "Backup", "first") || !has(p.Kept, "Backup", "latest") {
		t.Errorf("kept %+v, warnings %+v", p.Kept, p.Warnings)
	}
}
