package ui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

type refusingStore struct {
	*countingStore

	refuse bool
}

func (s *refusingStore) Put(ctx context.Context, key string, r io.Reader, metadata map[string]string) (int64, error) {
	if s.refuse {
		return 0, errors.New("access denied")
	}
	return s.countingStore.Put(ctx, key, r, metadata)
}

func TestSpecsThatCannotBeStoredShowFromTheSecondLook(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a, _, counting := managementWithTarget(t, h)
	store := &refusingStore{countingStore: counting}
	a.OpenStore = func(*provisioner.BackupTarget, map[string][]byte) (provisioner.ObjectStore, error) { return store, nil }
	admin := h.browser()
	admin.signIn("admin@pve")
	dev := h.browser()
	dev.signIn("dev@pve")
	expect(t, dev.do("POST", "/api/clusters", createBody), http.StatusCreated)
	setUpBackups(t, admin)

	stored := map[string]string{}
	look := func() *unstoredSpecs {
		t.Helper()
		h.server.storeSpecsOnce(t.Context(), stored)
		rec := admin.do("GET", "/api/appliance/etcd-backups", "")
		expect(t, rec, http.StatusOK)
		var v managementBackupsView
		if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v.SpecsUnstored
	}
	failTwice := func() {
		t.Helper()
		store.refuse, stored = true, map[string]string{}
		if got := look(); got != nil {
			t.Fatalf("one failed look shows %+v", got)
		}
		got := look()
		if got == nil || !slices.Equal(got.Clusters, []string{"default/web"}) || got.Since.IsZero() {
			t.Fatalf("two failed looks show %+v", got)
		}
		if !strings.Contains(got.Reason, "access denied") {
			t.Fatalf("the reason is %q", got.Reason)
		}
	}

	failTwice()
	store.refuse = false
	if got := look(); got != nil {
		t.Errorf("stored, but still shows %+v", got)
	}

	failTwice()
	cleanWeb(t, h, nil)
	if got := look(); got != nil {
		t.Errorf("the cluster is deleted, but still shows %+v", got)
	}
}
