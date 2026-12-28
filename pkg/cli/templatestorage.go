package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/luthermonson/go-proxmox"
)

const (
	localStorage     = "local"
	storageAvailable = "available"
)

// storageResource is a storage on one node as Proxmox VE's resource list shows it.
type storageResource struct {
	Storage string `json:"storage"`
	Node    string `json:"node"`
	Content string `json:"content"`
	Shared  int    `json:"shared"`
	Status  string `json:"status"`
	Disk    int64  `json:"disk"`
	MaxDisk int64  `json:"maxdisk"`
}

func (s *storageResource) takes(content string) bool {
	return slices.Contains(strings.Split(s.Content, ","), content)
}

// mostRoom is the storage with the most room that takes disk images on one of the nodes, among
// the ones the filter keeps.
func mostRoom(list []storageResource, nodes []string, keep func(storageResource) bool) string {
	free := map[string]int64{}
	for _, s := range list {
		if !keep(s) || s.Status != storageAvailable || !s.takes("images") || !slices.Contains(nodes, s.Node) {
			continue
		}
		free[s.Storage] = max(free[s.Storage], s.MaxDisk-s.Disk)
	}
	best, room := "", int64(-1)
	for name, f := range free {
		if f > room || f == room && name < best {
			best, room = name, f
		}
	}
	return best
}

// defaultTemplateStorage is the shared storage with the most room that takes disk images on one of
// the nodes. Without one, a template on a one-node cluster takes that node's own storage with the
// most room, since it is cloned there only. Otherwise the build asks for a storage to be named.
func defaultTemplateStorage(list []storageResource, nodes []string) (string, error) {
	if best := mostRoom(list, nodes, func(s storageResource) bool { return s.Shared != 0 }); best != "" {
		return best, nil
	}
	clusterNodes := map[string]bool{}
	for _, s := range list {
		clusterNodes[s.Node] = true
	}
	if len(nodes) == 1 && len(clusterNodes) <= 1 {
		if best := mostRoom(list, nodes, func(s storageResource) bool { return s.Shared == 0 }); best != "" {
			return best, nil
		}
	}
	return "", errors.New("no shared storage takes disk images on " + strings.Join(nodes, ", ") +
		". Name the storage with --storage, and keep in mind that a template on node-local storage can be cloned on its own node only")
}

// sharedNote says, for a storage that is not shared, what that means for the template, or "".
func sharedNote(list []storageResource, storage string, nodes []string) string {
	i := slices.IndexFunc(list, func(s storageResource) bool { return s.Storage == storage })
	if i < 0 || list[i].Shared != 0 {
		return ""
	}
	return fmt.Sprintf("storage %s is not shared, so clones of this template can start only on node %s. "+
		"Use shared storage to let clusters run on every node", storage, strings.Join(nodes, ", "))
}

// importStorageOf is "local" where it takes imports on one of the nodes, else the only storage that
// does. With none it stays "local", for the build's pre-flight to refuse.
func importStorageOf(list []storageResource, nodes []string) (string, error) {
	var names []string
	for _, s := range list {
		if slices.Contains(nodes, s.Node) && s.Status == storageAvailable && slices.Contains(strings.Split(s.Content, ","), "import") {
			names = append(names, s.Storage)
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	switch {
	case len(names) == 0 || slices.Contains(names, localStorage):
		return localStorage, nil
	case len(names) == 1:
		return names[0], nil
	}
	return "", fmt.Errorf("several storages take the import content type: %s. Name one with --import-storage", strings.Join(names, ", "))
}

// resolveImportStorage fills in the storage for the downloaded image when none was given.
func resolveImportStorage(ctx context.Context, c *proxmox.Client, storage string, nodes []string) (string, error) {
	if storage != "" {
		return storage, nil
	}
	var list []storageResource
	if err := c.Get(ctx, "/cluster/resources?type=storage", &list); err != nil {
		return localStorage, nil //nolint:nilerr // The build's pre-flight reads the node's storages itself and reports what is wrong.
	}
	return importStorageOf(list, nodes)
}

// resolveStorage fills in the builder's storage when none was given, and returns a note when the
// storage is not shared.
func resolveStorage(ctx context.Context, c *proxmox.Client, storage string, nodes []string) (string, string, error) {
	var list []storageResource
	if err := c.Get(ctx, "/cluster/resources?type=storage", &list); err != nil {
		if storage != "" {
			return storage, "", nil
		}
		return "", "", fmt.Errorf("listing the storages to choose one for the template: %w. Name the storage with --storage", err)
	}
	if storage == "" {
		var err error
		if storage, err = defaultTemplateStorage(list, nodes); err != nil {
			return "", "", err
		}
	}
	return storage, sharedNote(list, storage, nodes[:1]), nil
}
