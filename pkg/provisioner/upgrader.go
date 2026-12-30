package provisioner

import "slices"

type UpgraderPlaces struct {
	ManagementPool              string
	VMDatastore, ImageDatastore string
	Network                     string
	TokenGroup                  string
	Nodes                       []string
}

const (
	UpgraderAuditRole  = "KubehengeUpgraderAudit"
	UpgraderRole       = "KubehengeUpgrader"
	UpgraderImagesRole = "KubehengeUpgraderImages"
	UpgraderTokensRole = "KubehengeUpgraderTokens"
	UpgraderStartRole  = "KubehengeUpgraderStartOrder"
)

var UpgraderRoles = map[string][]string{
	UpgraderAuditRole: {"Datastore.Audit", "Pool.Audit", "SDN.Audit", "Sys.Audit", "VM.Audit"},
	UpgraderRole: {
		"Datastore.AllocateSpace", "SDN.Use", "Sys.AccessNetwork", "VM.Allocate", "VM.Audit", "VM.Config.CPU",
		"VM.Config.Cloudinit", "VM.Config.Disk", "VM.Config.HWType", "VM.Config.Memory", "VM.Config.Network",
		"VM.Config.Options", "VM.PowerMgmt",
	},
	UpgraderImagesRole: {"Datastore.Allocate", "Datastore.AllocateSpace", "Datastore.AllocateTemplate"},
	UpgraderTokensRole: {"User.Modify"},
	// The start order of a node VM made anew, which Proxmox VE lets only Sys.Modify on / set.
	// Granted on / without propagation, so it reaches no node, storage or VM.
	UpgraderStartRole: {"Sys.Modify"},
}

type Grant struct {
	Path      string
	Role      string
	Propagate bool
}

func UpgraderGrants(p *UpgraderPlaces) []Grant {
	grants := []Grant{{pathRoot, UpgraderAuditRole, true}, {pathRoot, UpgraderStartRole, false}}
	for _, g := range []Grant{
		{pathPool + p.ManagementPool, UpgraderRole, true},
		{pathStorage + p.VMDatastore, UpgraderRole, false},
		{p.Network, UpgraderRole, true},
		{pathNodes, UpgraderRole, true},
		{pathStorage + p.ImageDatastore, UpgraderImagesRole, false},
		{"/access/groups/" + p.TokenGroup, UpgraderTokensRole, false},
	} {
		if audit := (Grant{g.Path, UpgraderAuditRole, g.Propagate}); !slices.Contains(grants, audit) {
			grants = append(grants, audit)
		}
		grants = append(grants, g)
	}
	return grants
}

func UpgraderNeeds(p *UpgraderPlaces) []Need {
	pool := pathPool + p.ManagementPool
	needs := slices.Concat(
		needsOn(pathRoot, "Sys.Modify"),
		needsOn("/access", privSysAudit),
		needsOn("/access/groups/"+p.TokenGroup, "User.Modify"),
		needsOn(pool, "Pool.Audit", "VM.Allocate", privVMAudit, "VM.PowerMgmt", "VM.Config.CPU", "VM.Config.Cloudinit",
			"VM.Config.Disk", "VM.Config.HWType", "VM.Config.Memory", "VM.Config.Network", "VM.Config.Options"),
		needsOn(pathStorage+p.VMDatastore, privAllocateSpace),
		needsOn(pathStorage+p.ImageDatastore, "Datastore.Allocate", privAllocateSpace, "Datastore.AllocateTemplate"),
		needsOn(p.Network, "SDN.Audit", "SDN.Use"),
	)
	for _, n := range p.Nodes {
		needs = append(needs, needsOn(pathNodes+"/"+n, "Sys.AccessNetwork")...)
	}
	return needs
}
