package ui

import (
	"net/http"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
)

func TestBackupsPastTheFirstPage(t *testing.T) {
	t.Parallel()
	h, v := backupsHarness(t)
	v.settled(t)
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
			page.Items = []unstructured.Unstructured{*backupAt("latest", "default", "InProgress", "2026-10-13T09:00:00Z")}
		}
		return true, page, nil
	})
	b := h.browser()
	b.signIn("dev@pve")
	rec := b.do("GET", "/api/clusters/default/one/backups", "")
	expect(t, rec, http.StatusOK)
	view := backupsViewOf(t, rec.Body.Bytes())
	backupNamed(t, &view, "first")
	backupNamed(t, &view, "latest")
	expect(t, b.do("POST", "/api/clusters/default/one/backups", ""), http.StatusConflict)
}
