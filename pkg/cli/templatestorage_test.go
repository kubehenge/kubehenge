package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/luthermonson/go-proxmox"
)

func TestDefaultTemplateStorageIsTheSharedOneWithTheMostRoom(t *testing.T) {
	t.Parallel()
	list := []storageResource{
		{Storage: "local-lvm", Node: "pve1", Content: "images,rootdir", Status: "available", MaxDisk: 900, Disk: 0},
		{Storage: "ceph-small", Node: "pve1", Content: "images", Shared: 1, Status: "available", MaxDisk: 100, Disk: 10},
		{Storage: "ceph-big", Node: "pve1", Content: "images", Shared: 1, Status: "available", MaxDisk: 500, Disk: 100},
		{Storage: "nfs-iso", Node: "pve1", Content: "iso", Shared: 1, Status: "available", MaxDisk: 9000},
		{Storage: "ceph-down", Node: "pve1", Content: "images", Shared: 1, Status: "unknown", MaxDisk: 9000},
		{Storage: "ceph-elsewhere", Node: "pve2", Content: "images", Shared: 1, Status: "available", MaxDisk: 9000},
	}
	got, err := defaultTemplateStorage(list, []string{"pve1"})
	if err != nil || got != "ceph-big" {
		t.Errorf("defaultTemplateStorage = %q, %v; want ceph-big", got, err)
	}
	_, err = defaultTemplateStorage(list[:1], []string{"pve1", "pve2"})
	if err == nil || !strings.Contains(err.Error(), "--storage") {
		t.Errorf("with only node-local storage on two nodes: %v; want a request to name --storage", err)
	}
}

func TestDefaultTemplateStorageOnOneNodeFallsBackToItsOwn(t *testing.T) {
	t.Parallel()
	one := []storageResource{
		{Storage: "local", Node: "pve1", Content: "iso,backup", Status: "available", MaxDisk: 9000},
		{Storage: "local-small", Node: "pve1", Content: "images", Status: "available", MaxDisk: 100},
		{Storage: "local-lvm", Node: "pve1", Content: "images,rootdir", Status: "available", MaxDisk: 900, Disk: 100},
		{Storage: "local-down", Node: "pve1", Content: "images", Status: "unknown", MaxDisk: 9000},
	}
	got, err := defaultTemplateStorage(one, []string{"pve1"})
	if err != nil || got != "local-lvm" {
		t.Errorf("one node, local only = %q, %v; want local-lvm", got, err)
	}
	if note := sharedNote(one, got, []string{"pve1"}); !strings.Contains(note, "only on node pve1") {
		t.Errorf("sharedNote = %q; want the node-local note", note)
	}
	got, err = defaultTemplateStorage(slices.Concat(one, []storageResource{{Storage: "ceph", Node: "pve1", Content: "images", Shared: 1, Status: "available", MaxDisk: 1}}), []string{"pve1"})
	if err != nil || got != "ceph" {
		t.Errorf("one node with shared = %q, %v; want ceph", got, err)
	}
	two := slices.Concat(one, []storageResource{{Storage: "local-lvm", Node: "pve2", Content: "images", Status: "available", MaxDisk: 900}})
	if _, err = defaultTemplateStorage(two, []string{"pve1"}); err == nil {
		t.Error("a two-node cluster with only local storage chose one; want the error")
	}
}

func TestResolveStorageSaysWhenTheStorageIsNotShared(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		body := map[string]any{"data": []storageResource{
			{Storage: "local-lvm", Node: "pve1", Content: "images", Status: "available"},
			{Storage: "ceph", Node: "pve1", Content: "images", Shared: 1, Status: "available", MaxDisk: 10},
		}}
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	c := proxmox.NewClient(srv.URL + "/api2/json")

	chosen, note, err := resolveStorage(t.Context(), c, "local-lvm", []string{"pve1"})
	if err != nil || chosen != "local-lvm" || !strings.Contains(note, "storage local-lvm is not shared") || !strings.Contains(note, "only on node pve1") {
		t.Errorf("resolveStorage(local-lvm) = %q, %q, %v; want a note that clones start on pve1 only", chosen, note, err)
	}
	chosen, note, err = resolveStorage(t.Context(), c, "", []string{"pve1"})
	if err != nil || chosen != "ceph" || note != "" {
		t.Errorf("resolveStorage() = %q, %q, %v; want the shared ceph and no note", chosen, note, err)
	}
}

func TestSplitNodes(t *testing.T) {
	t.Parallel()
	if got := splitNodes(" pve1, pve2 ,,pve3"); strings.Join(got, "|") != "pve1|pve2|pve3" {
		t.Errorf("splitNodes = %q", got)
	}
	if got := splitNodes(" , "); len(got) != 0 {
		t.Errorf("splitNodes of separators = %q", got)
	}
}
