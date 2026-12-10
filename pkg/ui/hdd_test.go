package ui

import (
	"context"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

type askedHDD struct {
	*fakeAccounts

	asked []string
}

func (a *askedHDD) OnHDD(_ context.Context, _ *pve.Ticket, node string, _ pve.Storage) bool {
	a.asked = append(a.asked, node)
	return true
}

func TestReadHDDsSkipsOfflineNodesAndInactiveStorages(t *testing.T) {
	t.Parallel()
	acc := &askedHDD{}
	s := &Server{Accounts: acc}
	inv := &appliance.Inventory{
		Nodes: []pve.Node{{Node: "up", Online: true}, {Node: "down"}, {Node: "idle", Online: true}},
		Storages: []pve.Storage{
			{Storage: "ds", Node: "up", Active: true},
			{Storage: "ds", Node: "down", Active: true},
			{Storage: "ds", Node: "idle"},
		},
	}
	s.readHDDs(t.Context(), user{}, &appliance.Settings{Nodes: []string{"up", "down", "idle"}, VMDatastore: "ds"}, inv)
	if len(acc.asked) != 1 || acc.asked[0] != "up" || !inv.HDDOnly["up"]["ds"] {
		t.Errorf("asked %v, found %v", acc.asked, inv.HDDOnly)
	}
}
