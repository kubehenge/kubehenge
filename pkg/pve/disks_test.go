package pve

import (
	"net/http"
	"testing"
)

func TestOnHDD(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	disks := []map[string]any{
		{"devpath": "/dev/sda", "type": "hdd", "serial": "HDD1", "by_id_link": "/dev/disk/by-id/ata-Model_HDD1"},
		{"devpath": "/dev/sda3", "type": "partition", "parent": "/dev/sda"},
		{"devpath": "/dev/sdb", "type": "hdd", "serial": "HDD2"},
		{"devpath": "/dev/sdb1", "type": "partition", "parent": "/dev/sdb"},
		{"devpath": "/dev/sdc", "type": "ssd", "serial": "SSD1", "by_id_link": "/dev/disk/by-id/ata-Model_SSD1"},
		{"devpath": "/dev/sdd", "type": "ssd", "serial": "SSD2", "by_id_link": "/dev/disk/by-id/ata-Model_SSD2"},
		{"devpath": "/dev/sde", "type": "hdd", "serial": "S1", "by_id_link": "/dev/disk/by-id/ata-Model_S1"},
		{"devpath": "/dev/sdf", "type": "ssd", "serial": "S1X", "by_id_link": "/dev/disk/by-id/ata-Model_S1X"},
		{"devpath": "/dev/nvme0n1", "type": "nvme", "serial": "N1", "by_id_link": "/dev/disk/by-id/nvme-Model_N1"},
		{"devpath": "/dev/nvme0n1p3", "type": "partition", "parent": "/dev/nvme0n1"},
		{"devpath": "/dev/sdg", "type": "hdd", "serial": "H7", "wwn": "0x5000c500aaaa0001"},
	}
	mux.HandleFunc("GET /api2/json/nodes/pve1/disks/list", func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); q.Get("include-partitions") != "1" || q.Get("skipsmart") != "1" {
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
		leaves := make([]map[string]any, 0, len(devs))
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
	for pool, devs := range map[string][]string{
		"namehdd":     {"sde", "sdg3"},
		"byidprefix":  {"/dev/disk/by-id/ata-Model_S1-part3", "wwn-0x5000c500aaaa0001-part1"},
		"shortid":     {"ata-Model_S1"},
		"nvmepart":    {"nvme0n1p3"},
		"nvmepath":    {"/dev/nvme0n1p3"},
		"wwnlink":     {"/dev/disk/by-id/wwn-0x5000c500aaaa0001-part1"},
		"bareunknown": {"ata-Model_ZZZ-part1"},
	} {
		mux.HandleFunc("GET /api2/json/nodes/pve1/disks/zfs/"+pool, func(w http.ResponseWriter, _ *http.Request) {
			replyData(t, w, zfs(devs...))
		})
	}
	mux.HandleFunc("GET /api2/json/nodes/pve2/disks/lvm", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "permission check failed", http.StatusForbidden)
	})
	a := serveAPI(t, mux)
	for name, c := range map[string]struct {
		node string
		st   Storage
		want bool
	}{
		"lvmthin on hdd":      {"pve1", Storage{Type: "lvmthin", Backing: "hddvg"}, true},
		"lvm of hdd and ssd":  {"pve1", Storage{Type: "lvm", Backing: "mixvg"}, false},
		"zfs mirror of ssd":   {"pve1", Storage{Type: "zfspool", Backing: "ssdpool"}, false},
		"zfs by-id and path":  {"pve1", Storage{Type: "zfspool", Backing: "hddpool"}, true},
		"a device unmatched":  {"pve1", Storage{Type: "zfspool", Backing: "unknownpool"}, false},
		"zfs bare names":      {"pve1", Storage{Type: "zfspool", Backing: "namehdd"}, true},
		"zfs by-id and wwn":   {"pve1", Storage{Type: "zfspool", Backing: "byidprefix"}, true},
		"zfs by-id no prefix": {"pve1", Storage{Type: "zfspool", Backing: "shortid"}, true},
		"zfs nvme partition":  {"pve1", Storage{Type: "zfspool", Backing: "nvmepart"}, false},
		"zfs nvme path":       {"pve1", Storage{Type: "zfspool", Backing: "nvmepath"}, false},
		"zfs wwn link":        {"pve1", Storage{Type: "zfspool", Backing: "wwnlink"}, true},
		"zfs unknown by-id":   {"pve1", Storage{Type: "zfspool", Backing: "bareunknown"}, false},
		"nfs":                 {"pve1", Storage{Type: "nfs"}, false},
		"a refused read":      {"pve2", Storage{Type: "lvmthin", Backing: "hddvg"}, false},
	} {
		if got := a.OnHDD(t.Context(), alice, c.node, c.st.Type, c.st.Backing); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
