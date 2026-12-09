package pve

import (
	"net/http"
	"testing"
)

func TestOnHDD(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	disks := []map[string]any{
		{"devpath": "/dev/sda", "type": "hdd", "serial": "HDD1"},
		{"devpath": "/dev/sda3", "type": "partition", "parent": "/dev/sda"},
		{"devpath": "/dev/sdb", "type": "hdd", "serial": "HDD2"},
		{"devpath": "/dev/sdb1", "type": "partition", "parent": "/dev/sdb"},
		{"devpath": "/dev/sdc", "type": "ssd", "serial": "SSD1"},
		{"devpath": "/dev/sdd", "type": "ssd", "serial": "SSD2"},
	}
	mux.HandleFunc("GET /api2/json/nodes/pve1/disks/list", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("include-partitions") != "1" {
			t.Errorf("disks asked for with %s", r.URL.RawQuery)
		}
		replyData(t, w, disks)
	})
	mux.HandleFunc("GET /api2/json/nodes/pve1/disks/lvm", func(w http.ResponseWriter, _ *http.Request) {
		replyData(t, w, map[string]any{"leaf": 0, "children": []map[string]any{
			{"name": "hddvg", "children": []map[string]any{{"name": "/dev/sda3"}, {"name": "/dev/sdb"}}},
			{"name": "mixvg", "children": []map[string]any{{"name": "/dev/sda3"}, {"name": "/dev/sdc"}}},
		}})
	})
	zfs := func(devs ...string) map[string]any {
		leaves := []map[string]any{}
		for _, d := range devs {
			leaves = append(leaves, map[string]any{"name": d})
		}
		return map[string]any{"name": "tank", "children": []map[string]any{{"name": "tank", "children": []map[string]any{{"name": "mirror-0", "children": leaves}}}}}
	}
	mux.HandleFunc("GET /api2/json/nodes/pve1/disks/zfs/ssdpool", func(w http.ResponseWriter, _ *http.Request) {
		replyData(t, w, zfs("/dev/disk/by-id/ata-Model_SSD1-part1", "/dev/disk/by-id/ata-Model_SSD2-part1"))
	})
	mux.HandleFunc("GET /api2/json/nodes/pve1/disks/zfs/unknownpool", func(w http.ResponseWriter, _ *http.Request) {
		replyData(t, w, zfs("/dev/disk/by-id/ata-Model_HDD1-part1", "/dev/disk/by-id/ata-Model_OTHER-part1"))
	})
	mux.HandleFunc("GET /api2/json/nodes/pve1/disks/zfs/hddpool", func(w http.ResponseWriter, _ *http.Request) {
		replyData(t, w, zfs("/dev/disk/by-id/ata-Model_HDD1-part1", "/dev/sdb1"))
	})
	mux.HandleFunc("GET /api2/json/nodes/pve2/disks/lvm", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "permission check failed", http.StatusForbidden)
	})
	a := serveAPI(t, mux)
	for name, c := range map[string]struct {
		node string
		st   Storage
		want bool
	}{
		"lvmthin on hdd":     {"pve1", Storage{Type: "lvmthin", Backing: "hddvg"}, true},
		"lvm of hdd and ssd": {"pve1", Storage{Type: "lvm", Backing: "mixvg"}, false},
		"zfs mirror of ssd":  {"pve1", Storage{Type: "zfspool", Backing: "ssdpool"}, false},
		"zfs by-id and path": {"pve1", Storage{Type: "zfspool", Backing: "hddpool"}, true},
		"a device unmatched": {"pve1", Storage{Type: "zfspool", Backing: "unknownpool"}, false},
		"nfs":                {"pve1", Storage{Type: "nfs"}, false},
		"a refused read":     {"pve2", Storage{Type: "lvmthin", Backing: "hddvg"}, false},
	} {
		if got := a.OnHDD(t.Context(), alice, c.node, c.st); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
