package pve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/luthermonson/go-proxmox"
	"golang.org/x/sync/singleflight"
)

const (
	// VMListPath is the resource list of every VM, the call the controller's loops share.
	VMListPath = "/cluster/resources?type=vm"
	// vmListTTL is how long a read of the list answers the next callers of the same client.
	vmListTTL = 5 * time.Second
)

// Reader is what reads Proxmox VE's API; *proxmox.Client is one.
type Reader interface {
	Get(ctx context.Context, path string, v any) error
}

// vmLists keeps the last list per client, as a token sees only the VMs its privileges cover.
var vmLists = &vmListCache{byClient: map[*proxmox.Client]vmListed{}, now: time.Now}

type vmListed struct {
	at  time.Time
	raw json.RawMessage
}

type vmListCache struct {
	mu       sync.Mutex
	byClient map[*proxmox.Client]vmListed
	group    singleflight.Group
	now      func() time.Time
}

// ListVMs reads VMListPath into out, from a read that is at most vmListTTL old. Concurrent calls
// share one request. A caller that deletes, destroys, replaces or releases something on the answer
// uses ListVMsUncached. A Reader that is not a *proxmox.Client is read every time.
func ListVMs(ctx context.Context, c Reader, out any) error {
	pc, ok := c.(*proxmox.Client)
	if !ok {
		return c.Get(ctx, VMListPath, out) //nolint:wrapcheck // the caller names the call
	}
	raw, err := vmLists.read(ctx, pc)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out) //nolint:wrapcheck // the caller names the call
}

// ListVMsUncached reads VMListPath from Proxmox VE at once, for what acts on the answer.
func ListVMsUncached(ctx context.Context, c Reader, out any) error {
	return c.Get(ctx, VMListPath, out) //nolint:wrapcheck // the caller names the call
}

// VMDeleted tells whether err, a 403 on reading VM vmid, is for a VM that is gone: Proxmox VE
// looks up such a VM's pool and refuses a token without rights on /.
func VMDeleted(ctx context.Context, c Reader, vmid int, err error) bool {
	if !errors.Is(err, proxmox.ErrNotAuthorized) {
		return false
	}
	var vms []struct {
		VMID int `json:"vmid"`
	}
	if ListVMsUncached(ctx, c, &vms) != nil {
		return false
	}
	for _, vm := range vms {
		if vm.VMID == vmid {
			return false
		}
	}
	return true
}

func (l *vmListCache) read(ctx context.Context, c *proxmox.Client) (json.RawMessage, error) {
	l.mu.Lock()
	kept, ok := l.byClient[c]
	l.mu.Unlock()
	if ok && l.now().Sub(kept.at) < vmListTTL {
		return kept.raw, nil
	}
	// The read outlives the caller that started it, as others wait on it, and has a bound of its own.
	done := l.group.DoChan(fmt.Sprintf("%p", c), func() (any, error) {
		// A read that ended between the check above and this call has just filled the cache.
		l.mu.Lock()
		kept, ok := l.byClient[c]
		l.mu.Unlock()
		if ok && l.now().Sub(kept.at) < vmListTTL {
			return kept.raw, nil
		}
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestTimeout)
		defer cancel()
		var raw json.RawMessage
		if err := c.Get(rctx, VMListPath, &raw); err != nil {
			return nil, err //nolint:wrapcheck // the caller names the call
		}
		now := l.now()
		l.mu.Lock()
		for other, e := range l.byClient {
			if now.Sub(e.at) >= vmListTTL {
				delete(l.byClient, other)
			}
		}
		l.byClient[c] = vmListed{at: now, raw: raw}
		l.mu.Unlock()
		return raw, nil
	})
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("listing the VMs: %w", ctx.Err())
	case r := <-done:
		if r.Err != nil {
			return nil, r.Err
		}
		raw, ok := r.Val.(json.RawMessage)
		if !ok {
			return nil, errors.New("listing the VMs: no list")
		}
		return raw, nil
	}
}
