package pve

import (
	"context"
	"net/url"
	"regexp"
	"strings"
)

type diskEntry struct {
	DevPath  string `json:"devpath"`
	Type     string `json:"type"`
	Parent   string `json:"parent"`
	Serial   string `json:"serial"`
	WWN      string `json:"wwn"`
	ByIDLink string `json:"by_id_link"`
}

type deviceTree struct {
	Name     string       `json:"name"`
	Children []deviceTree `json:"children"`
}

var (
	byIDPartition = regexp.MustCompile(`-part\d+$`)
	bareDevice    = regexp.MustCompile(`^(?:(?:[shv]d|xvd)[a-z]+\d*|nvme\d+n\d+(?:p\d+)?|mmcblk\d+(?:p\d+)?)$`)
	partSuffix    = regexp.MustCompile(`^(/dev/(?:nvme\d+n\d+|mmcblk\d+))p\d+$|^(/dev/(?:[shv]d|xvd)[a-z]+)\d+$`)
)

func (a *Accounts) OnHDD(ctx context.Context, t *Ticket, node, storageType, backing string) bool {
	if backing == "" {
		return false
	}
	var root deviceTree
	var from string
	switch storageType {
	case storageLVM, storageLVMThin:
		from = "lvm"
	case storageZFSPool:
		from = "zfs/" + url.PathEscape(backing)
	default:
		return false
	}
	base := "/nodes/" + url.PathEscape(node) + "/disks/"
	if err := a.get(ctx, t, base+from, &root); err != nil {
		return false
	}
	tree := &root
	if from == "lvm" {
		tree = volumeGroup(&root, backing)
	}
	var devices []string
	if tree != nil {
		devices = leafDevices(tree)
	}
	var disks []diskEntry
	if len(devices) == 0 || a.get(ctx, t, base+"list?include-partitions=1&skipsmart=1", &disks) != nil {
		return false
	}
	for _, dev := range devices {
		if kind := diskType(disks, dev); kind != "hdd" {
			return false
		}
	}
	return true
}

func volumeGroup(root *deviceTree, vg string) *deviceTree {
	for i := range root.Children {
		if root.Children[i].Name == vg {
			return &root.Children[i]
		}
	}
	return nil
}

func leafDevices(n *deviceTree) []string {
	var out []string
	for i := range n.Children {
		c := &n.Children[i]
		if len(c.Children) == 0 {
			out = append(out, c.Name)
		} else {
			out = append(out, leafDevices(c)...)
		}
	}
	return out
}

// ZFS names a device as zpool status -P prints it: a /dev path, or a by-id link with a -partN suffix
// for a partition.
func diskType(disks []diskEntry, dev string) string {
	if !strings.HasPrefix(dev, "/") {
		if bareDevice.MatchString(dev) {
			dev = "/dev/" + dev
		} else {
			dev = "/dev/disk/by-id/" + dev
		}
	}
	byID, isByID := strings.CutPrefix(dev, "/dev/disk/by-id/")
	if isByID {
		byID = byIDPartition.ReplaceAllString(byID, "")
	}
	whole := partSuffix.ReplaceAllString(dev, "$1$2")
	found := ""
	for i := range disks {
		d := &disks[i]
		if d.Type == "partition" {
			continue
		}
		switch {
		case isByID && (d.ByIDLink != "" && d.ByIDLink == "/dev/disk/by-id/"+byID || d.WWN != "" && byID == "wwn-"+d.WWN):
		case !isByID && (d.DevPath == dev || d.DevPath == whole || partitionOf(disks, dev, d.DevPath)):
		default:
			continue
		}
		if found != "" {
			return ""
		}
		found = d.Type
	}
	return found
}

func partitionOf(disks []diskEntry, dev, parent string) bool {
	for i := range disks {
		if disks[i].Type == "partition" && disks[i].DevPath == dev && disks[i].Parent == parent {
			return true
		}
	}
	return false
}
