//go:build e2e

package provisioner

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/luthermonson/go-proxmox"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

func env(t *testing.T, name, fallback string) string {
	t.Helper()
	if v := os.Getenv(name); v != "" {
		return v
	}
	if fallback == "" {
		t.Fatalf("%s must be set", name)
	}
	return fallback
}

func signIn(t *testing.T, token string) *proxmox.Client {
	t.Helper()
	c, err := pve.Connect(pve.Config{URL: env(t, "KUBEHENGE_PROXMOX_URL", ""), Token: token, CAFile: os.Getenv("KUBEHENGE_PROXMOX_CA")})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

var fileStorages = []string{"dir", "nfs", "cifs", "cephfs", "glusterfs", "btrfs"}

func allocate(t *testing.T, own *proxmox.Client, node, storage, kind string, owner int) string {
	t.Helper()
	name := fmt.Sprintf("vm-%d-e2e-%d", owner, time.Now().UnixNano()%1_000_000)
	if slices.Contains(fileStorages, kind) {
		name += ".raw"
	}
	var volid string
	err := own.Post(context.Background(), fmt.Sprintf("/nodes/%s/storage/%s/content", node, storage),
		map[string]any{"vmid": owner, "filename": name, "size": "1M", "format": "raw"}, &volid)
	if err != nil {
		t.Fatalf("making a volume on node %s storage %s: %v", node, storage, err)
	}
	return volid
}

func removeLeftovers(t *testing.T, p *Proxmox, n Names, held Credentials) {
	t.Helper()
	if _, err := p.Remove(context.Background(), n, held, nil, false); err != nil {
		t.Errorf("removing %s: %v", n.Pool, err)
	}
}

func exists(t *testing.T, admin *proxmox.Client, node, storage, volid string) bool {
	t.Helper()
	var content []struct {
		VolID string `json:"volid"`
	}
	if err := admin.Get(context.Background(), fmt.Sprintf("/nodes/%s/storage/%s/content", node, storage), &content); err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(content, func(c struct {
		VolID string `json:"volid"`
	},
	) bool {
		return c.VolID == volid
	})
}

func TestVolumesEndToEnd(t *testing.T) { //nolint:paralleltest // owns the Proxmox VE host for its run
	ctx := context.Background()
	admin := signIn(t, env(t, "KUBEHENGE_PROXMOX_TOKEN", ""))
	accounts, err := pve.NewAccounts(pve.Config{URL: env(t, "KUBEHENGE_PROXMOX_URL", ""), CAFile: os.Getenv("KUBEHENGE_PROXMOX_CA")})
	if err != nil {
		t.Fatal(err)
	}
	p := &Proxmox{
		Client:   signIn(t, env(t, "KUBEHENGE_E2E_CONTROLLER_TOKEN", "")),
		Accounts: accounts,
		Settings: Settings{
			Group: env(t, "KUBEHENGE_E2E_CLUSTER_GROUP", "kubehenge-clusters"),
			Role:  env(t, "KUBEHENGE_E2E_CLUSTER_ROLE", "kubehenge-cluster-vms"),
		},
	}
	storage := env(t, "KUBEHENGE_E2E_LOCAL_STORAGE", "local")
	n, err := NamesFor(env(t, "KUBEHENGE_E2E_WORKLOAD_POOL", "kubehenge"), "e2e", fmt.Sprintf("volumes-%d", time.Now().Unix()%1_000_000))
	if err != nil {
		t.Fatal(err)
	}

	var all []storageConfig
	if err = admin.Get(ctx, "/storage", &all); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(all, func(s storageConfig) bool { return s.Storage == storage })
	if i < 0 || all[i].Shared != 0 {
		t.Fatalf("storage %s is not local to each node", storage)
	}
	var kind struct {
		Type string `json:"type"`
	}
	if err = admin.Get(ctx, "/storage/"+storage, &kind); err != nil {
		t.Fatal(err)
	}
	var listed []struct {
		Node   string `json:"node"`
		Status string `json:"status"`
	}
	if err = admin.Get(ctx, "/nodes", &listed); err != nil {
		t.Fatal(err)
	}
	var nodes []string
	for _, l := range listed {
		if l.Status == "online" {
			nodes = append(nodes, l.Node)
		}
	}
	slices.Sort(nodes)
	t.Logf("nodes %v, cluster %s", nodes, n.Pool)

	var recorded Credentials
	t.Cleanup(func() { removeLeftovers(t, p, n, recorded) })
	creds, err := p.Ensure(ctx, n, Access{}, Credentials{}, func(c Credentials) error { recorded = c; return nil })
	if err != nil {
		t.Fatal(err)
	}
	own := signIn(t, creds.TokenID+"="+creds.TokenSecret)

	volumes := map[string]string{}
	for _, node := range nodes {
		volumes[node] = allocate(t, own, node, storage, kind.Type, creds.VolumeOwner)
	}

	last := nodes[len(nodes)-1]
	o := &ownerVM{pve: own, mover: p, vmid: creds.VolumeOwner, created: creds.VolumeOwnerNode}
	if err = o.deleteVolume(ctx, volume{node: last, storage: storage, volid: volumes[last], owner: creds.VolumeOwner}); err != nil {
		t.Fatalf("deleting %s through the owner VM: %v", volumes[last], err)
	}
	if exists(t, admin, last, storage, volumes[last]) {
		t.Fatalf("volume %s is still on node %s", volumes[last], last)
	}
	for _, node := range nodes[:len(nodes)-1] {
		if !exists(t, admin, node, storage, volumes[node]) {
			t.Fatalf("volume %s on node %s went too", volumes[node], node)
		}
	}
	at, err := locate(ctx, admin, creds.VolumeOwner, "")
	if err != nil || at != last {
		t.Fatalf("owner VM is on node %q (%v), not %s", at, err, last)
	}

	again, err := p.Ensure(ctx, n, Access{}, creds, func(Credentials) error {
		t.Error("the controller chose a new volume owner")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if again.VolumeOwner != creds.VolumeOwner || again.VolumeOwnerNode != last {
		t.Errorf("volume owner %d on %s, want %d on %s", again.VolumeOwner, again.VolumeOwnerNode, creds.VolumeOwner, last)
	}

	volumes[last] = allocate(t, own, last, storage, kind.Type, creds.VolumeOwner)
	// Straight after creation, Proxmox VE may not list the owner VM in its pool yet.
	if _, err := p.Remove(ctx, n, again, []string{storage}, false); err != nil {
		t.Fatal(err)
	}
	for node, v := range volumes {
		if exists(t, admin, node, storage, v) {
			t.Errorf("volume %s is still on node %s", v, node)
		}
	}
	if at, err := locate(ctx, admin, creds.VolumeOwner, ""); err != nil || at != "" {
		t.Errorf("owner VM %d is still on node %q (%v)", creds.VolumeOwner, at, err)
	}
	var pools []any
	if err := admin.Get(ctx, "/pools?"+url.Values{"poolid": {n.Pool}}.Encode(), &pools); err == nil && len(pools) > 0 {
		t.Errorf("pool %s is still there", n.Pool)
	}
	if err := admin.Get(ctx, "/access/users/"+url.PathEscape(n.User), &map[string]any{}); err == nil {
		t.Errorf("user %s is still there", n.User)
	}
}
