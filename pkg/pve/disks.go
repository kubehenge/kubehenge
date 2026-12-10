package pve

import (
	"context"
	"net/url"
	"regexp"
	"strings"
)

// A disk or partition of GET /nodes/{node}/disks/list?include-partitions=1. Type is hdd, ssd, nvme,
// usb or unknown for a disk, and partition for a partition, whose Parent is its disk's device path.
type diskEntry struct {
	DevPath string `json:"devpath"`
	Type    string `json:"type"`
	Parent  string `json:"parent"`
	Serial  string `json:"serial"`
	WWN     string `json:"wwn"`
	// ByIDLink is the disk's /dev/disk/by-id link of type ata, scsi or nvme, which Proxmox VE sets
	// for a disk only, and without a -partN suffix.
	ByIDLink string `json:"by_id_link"`
}

// deviceTree is the nested answer of the node's LVM and ZFS disk reads. The volume groups and vdevs
// are the inner nodes, and the devices the leaves.
type deviceTree struct {
	Name     string       `json:"name"`
	Children []deviceTree `json:"children"`
}

var (
	byIDPartition = regexp.MustCompile(`-part\d+$`)
	bareDevice    = regexp.MustCompile(`^(?:(?:[shv]d|xvd)[a-z]+\d*|nvme\d+n\d+(?:p\d+)?|mmcblk\d+(?:p\d+)?)$`)
	partSuffix    = regexp.MustCompile(`^(/dev/(?:nvme\d+n\d+|mmcblk\d+))p\d+$|^(/dev/(?:[shv]d|xvd)[a-z]+)\d+$`)
)

// OnHDD tells whether every physical disk under a storage on a node is a hard disk. It needs Sys.Audit
// on /, and is false for a storage type it does not cover, for a read Proxmox VE refuses and for a
// device it cannot match to a disk.
func (a *Accounts) OnHDD(ctx context.Context, t *Ticket, node string, st Storage) bool {
	if st.Backing == "" {
		return false
	}
	var root deviceTree
	var from string
	switch st.Type {
	case "lvm", "lvmthin":
		from = "lvm"
	case "zfspool":
		from = "zfs/" + url.PathEscape(st.Backing)
	default:
		return false
	}
	base := "/nodes/" + url.PathEscape(node) + "/disks/"
	if err := a.get(ctx, t, base+from, &root); err != nil {
		return false
	}
	devices := leafDevices(&root, st.Type != "zfspool", st.Backing)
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

// leafDevices are the /dev paths under the volume group vg, or under the whole tree of a ZFS pool.
func leafDevices(root *deviceTree, lvm bool, vg string) []string {
	var out []string
	var walk func(n *deviceTree)
	walk = func(n *deviceTree) {
		if len(n.Children) == 0 && n.Name != root.Name {
			out = append(out, n.Name)
		}
		for i := range n.Children {
			walk(&n.Children[i])
		}
	}
	if !lvm {
		walk(root)
		return out
	}
	for i := range root.Children {
		if root.Children[i].Name == vg {
			walk(&root.Children[i])
		}
	}
	return out
}

// diskType is the type of the disk a device is or sits on, or "" where none matches. ZFS names a
// device as zpool status -P prints it: a /dev path, or a /dev/disk/by-id link with a -partN suffix
// for a partition. A name without /dev/, as zpool status gives without -P, is read the same way.
// A by-id link is matched whole, on the disk's by_id_link or on wwn-<WWN>.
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
