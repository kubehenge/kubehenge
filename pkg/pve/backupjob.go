package pve

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

type BackupJob struct {
	Enabled *flag  `json:"enabled"`
	Node    string `json:"node"`
	All     flag   `json:"all"`
	VMID    string `json:"vmid"`
	Exclude string `json:"exclude"`
	Pool    string `json:"pool"`
}

func JobsCover(jobs []BackupJob, vmid int, node, pool string) bool {
	id := strconv.Itoa(vmid)
	for _, j := range jobs {
		if j.Enabled != nil && !*j.Enabled || j.Node != "" && j.Node != node {
			continue
		}
		switch {
		case bool(j.All) && !slices.Contains(strings.Split(j.Exclude, ","), id):
			return true
		case slices.Contains(strings.Split(j.VMID, ","), id):
			return true
		case j.Pool != "" && j.Pool == pool:
			return true
		}
	}
	return false
}

type BackupStorage struct {
	Storage string `json:"storage"`
	Type    string `json:"type"`
	Shared  flag   `json:"shared"`
	Active  flag   `json:"active"`
	Avail   number `json:"avail"`
	Nodes   string `json:"nodes"`
}

func (s BackupStorage) OffNode() bool { return s.Type == "pbs" || bool(s.Shared) }

func BestBackupStorage(list []BackupStorage) string {
	const (
		rankPBS = iota
		rankShared
		rankLocal
	)
	rank := func(s BackupStorage) int {
		switch {
		case s.Type == "pbs":
			return rankPBS
		case bool(s.Shared):
			return rankShared
		default:
			return rankLocal
		}
	}
	var active []BackupStorage
	for _, s := range list {
		if s.Active {
			active = append(active, s)
		}
	}
	if len(active) == 0 {
		return ""
	}
	return slices.MinFunc(active, func(a, b BackupStorage) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(min(len(a.Nodes), 1), min(len(b.Nodes), 1)), cmp.Compare(b.Avail, a.Avail))
	}).Storage
}

const ApplianceBackupComment = "Kubehenge appliance"

func ApplianceBackupJob(vmid int, storage string) url.Values {
	return url.Values{
		"vmid": {strconv.Itoa(vmid)}, "storage": {storage}, "schedule": {"02:30"}, "mode": {"snapshot"},
		"prune-backups": {"keep-daily=7,keep-weekly=4"}, "comment": {ApplianceBackupComment}, "enabled": {"1"},
	}
}

var ErrNoBackupStorage = errors.New("no storage of the node takes backups")

func (a *Accounts) guestPlace(ctx context.Context, t *Ticket, vmid int) (string, string, error) {
	var guests []listedGuest
	if err := a.get(ctx, t, "/cluster/resources?type=vm", &guests); err != nil {
		return "", "", err
	}
	i := slices.IndexFunc(guests, func(g listedGuest) bool { return g.VMID == vmid })
	if i < 0 {
		return "", "", fmt.Errorf("guest %d is not among those %s sees", vmid, t.Username)
	}
	return guests[i].Node, guests[i].Pool, nil
}

func (a *Accounts) GuestNode(ctx context.Context, t *Ticket, vmid int) (string, error) {
	node, _, err := a.guestPlace(ctx, t, vmid)
	return node, err
}

func (a *Accounts) AddApplianceBackup(ctx context.Context, t *Ticket, vmid int) (string, error) {
	node, pool, err := a.guestPlace(ctx, t, vmid)
	if err != nil {
		return "", err
	}
	var jobs []BackupJob
	if err = a.get(ctx, t, "/cluster/backup", &jobs); err != nil {
		return "", err
	}
	if JobsCover(jobs, vmid, node, pool) {
		return "", nil
	}
	var storages []BackupStorage
	if err = a.get(ctx, t, "/nodes/"+url.PathEscape(node)+"/storage?content=backup&enabled=1", &storages); err != nil {
		return "", err
	}
	var configured []struct {
		Storage string `json:"storage"`
		Nodes   string `json:"nodes"`
	}
	if a.get(ctx, t, "/storage", &configured) == nil {
		for _, c := range configured {
			for i := range storages {
				if storages[i].Storage == c.Storage {
					storages[i].Nodes = c.Nodes
				}
			}
		}
	}
	storage := BestBackupStorage(storages)
	if storage == "" {
		return "", ErrNoBackupStorage
	}
	if err = a.send(ctx, t, http.MethodPost, "/cluster/backup", ApplianceBackupJob(vmid, storage), nil); err != nil {
		return "", fmt.Errorf("adding the backup job: %w", err)
	}
	return storage, nil
}
