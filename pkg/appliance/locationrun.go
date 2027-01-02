package appliance

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

const (
	locationWritingLine  = "Writing the location"
	locationCheckingLine = "Checking it from the management cluster"
)

// ErrLocationSignIn is a run that cannot go on without an administrator of that Proxmox VE.
var ErrLocationSignIn = errors.New("an administrator's sign-in or API token on that Proxmox VE is needed")

// LocationChange is one run on a further Proxmox VE. Without a ticket its accounts stay as they are.
type LocationChange struct {
	Record     *LocationRecord
	Store      *LocationStore
	Ticket     *pve.Ticket
	Passphrase string
}

// ApplyChange makes the accounts where a ticket is given, then writes the location and waits for its check.
func (a *Appliance) ApplyChange(ctx context.Context, j *Job, c *LocationChange) error {
	r := c.Record
	if c.Ticket != nil {
		r.Applied = ""
	}
	if err := a.SaveLocation(r); err != nil {
		return err
	}
	var tokens *LocationTokens
	var err error
	if c.Ticket != nil {
		if tokens, err = a.ApplyLocation(ctx, j, c.Passphrase, r, c.Ticket); err != nil {
			return err
		}
		r.made = true
	}
	j.Add(locationWritingLine)
	if tokens != nil {
		if err = c.Store.WriteTokens(ctx, r.ID, tokens); err != nil {
			return err
		}
	}
	if err = c.Store.Write(ctx, r); err != nil {
		return err
	}
	j.Add(locationCheckingLine)
	if err = c.Store.Await(ctx, r.ID, provisioner.LocationReady); err != nil {
		return fmt.Errorf("the management cluster's check of %s: %w", r.ID, err)
	}
	if tokens != nil {
		return a.LocationApplied(r)
	}
	return nil
}

const guestQEMU = "qemu"

// LocationGuests reads and deletes the templates of a Proxmox VE that is removed.
type LocationGuests interface {
	PoolMembers(ctx context.Context, t *pve.Ticket, pool string) ([]pve.Member, error)
	DeleteVM(ctx context.Context, t *pve.Ticket, node string, vmid int) error
}

// LocationRemoval takes a further Proxmox VE away. Record is nil where the appliance made no accounts there.
type LocationRemoval struct {
	ID         string
	Record     *LocationRecord
	Store      *LocationStore
	Guests     LocationGuests
	Ticket     *pve.Ticket
	Passphrase string
	Templates  bool
}

// NeedsClusterFree refuses a location that clusters are still on, naming them.
func (s *LocationStore) NeedsClusterFree(ctx context.Context, id string) error {
	using, err := s.Clusters(ctx, id)
	if err != nil {
		return err
	}
	if len(using) > 0 {
		return fmt.Errorf("delete its clusters first: %s", strings.Join(using, ", "))
	}
	return nil
}

// HasLocationState reports a location on whose Proxmox VE a run has made something.
func (a *Appliance) HasLocationState(id string) bool {
	_, err := os.Stat(filepath.Join(a.locationDir(id), locationStateFile))
	return err == nil
}

// RemoveLocation removes the accounts, the Secrets, the Location and the record.
func (a *Appliance) RemoveLocation(ctx context.Context, j *Job, c *LocationRemoval) error {
	if err := c.Store.NeedsClusterFree(ctx, c.ID); err != nil {
		return err
	}
	if c.Record != nil && a.HasLocationState(c.ID) {
		if c.Ticket == nil {
			return ErrLocationSignIn
		}
		keep, err := c.clearTemplates(ctx, j)
		if err != nil {
			return err
		}
		if err = a.DestroyLocation(ctx, j, c.Passphrase, c.Record, c.Ticket, keep); err != nil {
			return err
		}
	}
	j.Add(locationWritingLine)
	if err := c.Store.Delete(ctx, c.ID); err != nil {
		return err
	}
	return a.ForgetLocation(c.ID)
}

// clearTemplates deletes the templates when asked and says which pool has to stay for what is left in it.
func (c *LocationRemoval) clearTemplates(ctx context.Context, j *Job) ([]string, error) {
	members, err := c.Guests.PoolMembers(ctx, c.Ticket, c.Record.Spec.TemplatePool)
	if err != nil {
		return nil, fmt.Errorf("reading the templates: %w", err)
	}
	vms := slices.DeleteFunc(members, func(m pve.Member) bool { return m.Type != guestQEMU })
	left := len(vms)
	for i := range vms {
		if !c.Templates || vms[i].Template != 1 {
			continue
		}
		j.Add("Deleting the template " + vms[i].Name)
		if err = c.Guests.DeleteVM(ctx, c.Ticket, vms[i].Node, vms[i].VMID); err != nil {
			return nil, fmt.Errorf("deleting the template %s: %w", vms[i].Name, err)
		}
		left--
	}
	if left == 0 {
		return nil, nil
	}
	j.Add("Keeping the pool " + c.Record.Spec.TemplatePool + " for the VMs in it")
	return []string{LocationTemplatePool}, nil
}
