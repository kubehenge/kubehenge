package ui

import (
	"context"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

type vmSet struct {
	members []pve.Member
	byID    map[int]pve.Member
	byName  map[string]pve.Member
	ids     map[string]int
	unnamed int
	claimed map[int]bool
	console string
}

func (v *vmSet) consoleBase() string {
	if v == nil {
		return ""
	}
	return v.console
}

func (s *Server) newVMSet(ctx context.Context, kube client.Reader, c *clusterv1.Cluster, members []pve.Member) *vmSet {
	v := &vmSet{members: members, byID: make(map[int]pve.Member, len(members)), byName: make(map[string]pve.Member, len(members)), claimed: map[int]bool{}}
	for i := range members {
		m := members[i]
		if m.VMID != 0 {
			v.byID[m.VMID] = m
		}
		if m.Name != "" {
			v.byName[m.Name] = m
		} else if m.VMID != 0 {
			v.unnamed++
		}
	}
	if kube == nil {
		return v
	}
	ids, err := provisioner.ProxmoxMachineVMIDs(ctx, kube, c.Namespace, c.Name)
	if err != nil {
		s.Log.WarnContext(ctx, "reading a cluster's VM IDs", "cluster", c.Namespace+"/"+c.Name, "error", err)
	}
	v.ids = ids
	return v
}

func (v *vmSet) of(infra string) (pve.Member, bool) {
	if v == nil || infra == "" {
		return pve.Member{}, false
	}
	if id, recorded := v.ids[infra]; recorded {
		m, ok := v.byID[id]
		if !ok {
			return pve.Member{}, false
		}
		if m.Name == "" {
			v.claimed[m.VMID] = true
			m.Name = infra
		}
		return m, true
	}
	m, ok := v.byName[infra]
	return m, ok
}

func (v *vmSet) silent() bool {
	return v != nil && v.unnamed > len(v.claimed)
}
