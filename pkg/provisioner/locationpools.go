package provisioner

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"path"
	"strings"
)

// LocationPools are the empty pools on the first installation that rights to a further one come from.
type LocationPools struct {
	Proxmox      *Proxmox
	WorkloadPool string
}

func (p *LocationPools) location(id string) string {
	return p.WorkloadPool + "/" + id
}

// LocationPool is the pool on the first Proxmox VE that stands for a cluster's pool on an added one.
func LocationPool(workloadPool, id, pool string) string {
	at := &LocationPools{WorkloadPool: workloadPool}
	return cmp.Or(at.cluster(id, pool), at.location(id))
}

// Proxmox VE allows three pool levels, so a nested workload pool has none per cluster.
func (p *LocationPools) cluster(id, pool string) string {
	if strings.Contains(p.WorkloadPool, "/") {
		return ""
	}
	return p.location(id) + "/" + path.Base(pool)
}

func (p *LocationPools) ensure(ctx context.Context, pools ...string) error {
	for _, pool := range pools {
		if pool == "" {
			continue
		}
		info, err := p.Proxmox.poolDetails(ctx, pool)
		if err != nil {
			return err
		}
		if info.Found {
			continue
		}
		err = p.Proxmox.Client.Post(ctx, "/pools", map[string]any{"poolid": pool, "comment": poolComment}, nil)
		if err != nil && !isExisting(err) {
			return fmt.Errorf("creating pool %s: %w", pool, err)
		}
	}
	return nil
}

func (p *LocationPools) drop(ctx context.Context, pool string) error {
	if pool == "" {
		return nil
	}
	info, err := p.Proxmox.poolDetails(ctx, pool)
	if err != nil || !info.Found || len(info.Members) > 0 {
		return err
	}
	if err := p.Proxmox.Client.Delete(ctx, "/pools?"+url.Values{"poolid": {pool}}.Encode(), nil); err != nil && !isMissing(err) {
		return fmt.Errorf("deleting pool %s: %w", pool, err)
	}
	return nil
}
