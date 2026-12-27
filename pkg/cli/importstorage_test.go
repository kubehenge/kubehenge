package cli

import (
	"strings"
	"testing"
)

func TestImportStorageBesideLocal(t *testing.T) {
	t.Parallel()
	storage := func(name, content string) storageResource {
		return storageResource{Storage: name, Node: "pve1", Content: content, Status: "available"}
	}
	local, share, nas := storage("local", "iso,import"), storage("share", "import"), storage("nas", "import")
	for _, c := range []struct {
		name string
		list []storageResource
		want string
	}{
		{"local takes it", []storageResource{share, local}, "local"},
		{"local disabled", []storageResource{share}, "share"},
		{"local without the content", []storageResource{storage("local", "iso"), share}, "share"},
		{"none", []storageResource{storage("local", "iso")}, "local"},
	} {
		if got, err := importStorageOf(c.list, []string{"pve1"}); err != nil || got != c.want {
			t.Errorf("%s: %q, %v; want %s", c.name, got, err, c.want)
		}
	}
	if _, err := importStorageOf([]storageResource{share, nas}, []string{"pve1"}); err == nil || !strings.Contains(err.Error(), "nas, share. Name one with --import-storage") {
		t.Errorf("tie: %v", err)
	}
}
