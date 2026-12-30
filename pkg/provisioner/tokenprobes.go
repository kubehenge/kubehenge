package provisioner

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/luthermonson/go-proxmox"
	corev1 "k8s.io/api/core/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// PrivRealmAllocateUser is what the controller's token needs on the realm to make cluster users.
const PrivRealmAllocateUser = "Realm.AllocateUser"

// The privileges and paths the tokens are tested for, as Proxmox VE names them.
const (
	privSysAudit       = "Sys.Audit"
	privVMAudit        = "VM.Audit"
	privSDNUse         = "SDN.Use"
	privSDNAudit       = "SDN.Audit"
	pathZones          = "/sdn/zones/"
	privAllocateSpace  = "Datastore.AllocateSpace"
	privDatastoreAudit = "Datastore.Audit"
	pathRoot           = "/"
	pathNodes          = "/nodes"
	pathPool           = "/pool/"
	pathStorage        = "/storage/"
)

// SecretProbe names a Secret that holds a token Kubehenge tests though it does not use it: Cluster
// API's provider and the template builder.
type SecretProbe struct {
	Name      string
	Namespace string
	// From is the Secret's name.
	From  string
	Needs []Need
}

// TokenProbes builds the tests of every Proxmox VE token Kubehenge relies on that exists.
type TokenProbes struct {
	Reader         client.Reader
	Client         client.Client
	ClassNamespace string
	Places         Places
	// Controller is the controller's own client.
	Controller *proxmox.Client
	// HA and Restore run requests in the Jobs that alone hold those tokens, nil where there are none.
	HA, Restore TokenRunner
	Secrets     []SecretProbe
	// Connect signs in with a token, for those read from Secrets.
	Connect func(token string) (*proxmox.Client, error)
}

// Places are the pools, group and storages the tokens hold their privileges on. The management
// cluster's chart sets them from the same values that create the roles, so that a privilege checked
// is a privilege granted.
type Places struct {
	// WorkloadPool is the pool the clusters' pools nest under, and TemplatePool the one the node
	// OS templates are in.
	WorkloadPool string `json:"workloadPool"`
	TemplatePool string `json:"templatePool"`
	// ClusterGroup is the group the clusters' users join.
	ClusterGroup string `json:"clusterGroup"`
	// Storages are those the clusters may use for their disks and volumes.
	Storages []string `json:"storages"`
	// Bridges are the access-control paths of the bridges and VNets the clusters' interfaces may use,
	// such as /sdn/zones/<zone>/<vnet>.
	Bridges []string `json:"bridges"`
	// BootLogs is whether the controller reads nodes' boot logs.
	BootLogs bool `json:"bootLogs"`
	// Builder is where the template builder works.
	Builder BuilderPlaces `json:"builder"`
}

// BuilderPlaces are the node and storages the template builder works on.
type BuilderPlaces struct {
	Node    string `json:"node"`
	Storage string `json:"storage"`
	Import  string `json:"import"`
	ISO     string `json:"iso"`
}

// needsOn lists privs on path, each as a Need.
func needsOn(path string, privs ...string) []Need {
	out := make([]Need, 0, len(privs))
	for _, p := range privs {
		out = append(out, Need{path, p})
	}
	return out
}

// ControllerNeeds are what the controller's token holds, as the management cluster's configuration
// grants them.
func ControllerNeeds(p *Places) []Need {
	pool := []string{"Pool.Allocate", "Pool.Audit", "Permissions.Modify", "VM.Allocate", privVMAudit, "VM.Config.Disk", "VM.Config.Network", "VM.Config.Options", "VM.Migrate"}
	if p.BootLogs {
		pool = append(pool, "VM.GuestAgent.Audit", "VM.GuestAgent.FileRead")
	}
	needs := slices.Concat(
		needsOn(pathRoot, privSysAudit),
		needsOn(pathNodes, privSysAudit),
		needsOn(pathPool+p.WorkloadPool, pool...),
		needsOn("/access/groups/"+p.ClusterGroup, "User.Modify"),
		needsOn("/access/realm/pve", PrivRealmAllocateUser),
	)
	if p.TemplatePool != "" {
		needs = append(needs, needsOn(pathPool+p.TemplatePool, privVMAudit)...)
	}
	for _, s := range p.Storages {
		needs = append(needs, needsOn(pathStorage+s, privAllocateSpace, privDatastoreAudit)...)
	}
	// The interfaces' firewall flag is written through the VM's configuration, which checks access
	// to the bridge.
	for _, b := range p.Bridges {
		needs = append(needs, needsOn(b, privSDNUse)...)
		// A VNet and its zone are listed only to who may audit them.
		if zone, _, _ := strings.Cut(strings.TrimPrefix(b, pathZones), "/"); zone != pve.LocalZone {
			needs = append(needs, needsOn(b, privSDNAudit)...)
			needs = append(needs, needsOn(pathZones+zone, privSDNAudit)...)
		}
	}
	return unique(needs)
}

// ControllerGrant names the role of the management cluster's configuration that holds each missing
// privilege of the controller, its path and the controller's user. It is empty when the clusters'
// group does not tell the names.
func ControllerGrant(p *Places, missing []Need) string {
	prefix, ok := strings.CutSuffix(p.ClusterGroup, "-clusters")
	if !ok {
		return ""
	}
	var grants []string
	for _, n := range missing {
		grant := "role " + prefix + "-" + controllerRole(p, n) + " on " + n.Path
		if !slices.Contains(grants, grant) {
			grants = append(grants, grant)
		}
	}
	return strings.Join(grants, " and ") + " to " + prefix + "-provisioner@pve"
}

// controllerRole is the module's role that holds a privilege of ControllerNeeds, without the
// cluster's name.
func controllerRole(p *Places, n Need) string {
	path := n.Path
	switch {
	case n.Privilege == privSDNAudit:
		return "provisioner-network"
	case path == pathPool+p.WorkloadPool:
		return "provisioner-pools"
	case path == pathPool+p.TemplatePool:
		return "templates-audit"
	case path == "/access/realm/pve":
		return "provisioner-realm"
	case strings.HasPrefix(path, "/access/groups/"):
		return "provisioner-users"
	case strings.HasPrefix(path, pathStorage):
		return "cluster-storage"
	case strings.HasPrefix(path, "/sdn/"):
		return "cluster-api-network"
	}
	return auditRole
}

const auditRole = "audit"

// CapmoxNeeds are what Cluster API's provider holds on the pools and the clusters' storages: the
// privileges its calls need, which the module's cluster_api roles list. Its bootstrap storage and
// bridges are not named in Places and stay untested.
func CapmoxNeeds(p *Places) []Need {
	needs := slices.Concat(
		needsOn(pathRoot, privSysAudit),
		needsOn(pathNodes, privSysAudit),
		needsOn(pathPool+p.WorkloadPool, "VM.Allocate", privVMAudit, "VM.Config.CDROM", "VM.Config.CPU", "VM.Config.Disk", "VM.Config.Memory",
			"VM.Config.Network", "VM.Config.Options", "VM.GuestAgent.Audit", "VM.GuestAgent.Unrestricted", "VM.PowerMgmt"),
	)
	if p.TemplatePool != "" {
		needs = append(needs, needsOn(pathPool+p.TemplatePool, privVMAudit, "VM.Clone")...)
	}
	for _, s := range p.Storages {
		needs = append(needs, needsOn(pathStorage+s, privAllocateSpace)...)
	}
	return needs
}

// TemplateBuilderNeeds are what the template refresh holds.
func TemplateBuilderNeeds(p *Places) []Need {
	b := p.Builder
	needs := slices.Concat(
		needsOn(pathRoot, privSysAudit),
		needsOn(pathNodes, privSysAudit),
		needsOn("/nodes/"+b.Node, "Sys.AccessNetwork", privSysAudit),
		needsOn(pathPool+p.TemplatePool, "Pool.Audit", "VM.Allocate", privVMAudit, "VM.Config.CDROM", "VM.Config.CPU", "VM.Config.Disk", "VM.Config.HWType",
			"VM.Config.Memory", "VM.Config.Network", "VM.Config.Options", "VM.GuestAgent.Unrestricted", "VM.PowerMgmt"),
	)
	for _, s := range []string{b.Import, b.ISO} {
		needs = append(needs, needsOn(pathStorage+s, "Datastore.Allocate", "Datastore.AllocateTemplate", privDatastoreAudit)...)
	}
	return unique(append(needs, needsOn(pathStorage+b.Storage, privAllocateSpace, privDatastoreAudit)...))
}

// HANeeds are what the HA token holds.
func HANeeds() []Need { return needsOn(pathRoot, privSysAudit, "Sys.Console") }

// RestoreNeeds are what the etcd restore token holds on the workload pool.
func RestoreNeeds(p *Places) []Need {
	return needsOn(pathPool+p.WorkloadPool, privVMAudit, "VM.GuestAgent.Unrestricted")
}

// ClusterNeeds are what a cluster's user holds on its pool, and through the clusters' group on the
// nodes and storages, those of Places and the cluster's extra StorageClasses. The cloud controller
// manager and the CSI plugin run as it.
func ClusterNeeds(pool string, p *Places, extra []string) []Need {
	needs := slices.Concat(
		needsOn(pathNodes, privSysAudit),
		needsOn(pathPool+pool, privVMAudit, "VM.Clone", "VM.Config.Disk"),
	)
	for _, s := range unique(slices.Concat(p.Storages, extra)) {
		needs = append(needs, needsOn(pathStorage+s, privAllocateSpace, privDatastoreAudit)...)
	}
	return needs
}

// Probes lists a test for each token that exists. A token whose Secret cannot be read tests as
// unreachable, so that a missing Secret shows as well.
func (t *TokenProbes) Probes(ctx context.Context) []TokenProbe {
	probes := []TokenProbe{{
		Name: "Controller", Needs: ControllerNeeds(&t.Places), Ask: AskPermissions(t.Controller),
		Grant: func(missing []Need) string { return ControllerGrant(&t.Places, missing) },
	}}
	if t.HA != nil {
		probes = append(probes, TokenProbe{Name: "Proxmox VE HA", Needs: HANeeds(), Ask: AskThroughJob(t.HA)})
	}
	if t.Restore != nil {
		probes = append(probes, TokenProbe{Name: "etcd restore", Needs: RestoreNeeds(&t.Places), Ask: AskThroughJob(t.Restore)})
	}
	for _, s := range t.Secrets {
		probes = append(probes, t.secretProbe(s))
	}
	return append(probes, t.clusterProbes(ctx)...)
}

// MarkClusters sets ProxmoxAccessRefusedCondition on the clusters the states are of, and clears it
// where the token works.
func (t *TokenProbes) MarkClusters(ctx context.Context, states []TokenState) error {
	var errs []error
	for i := range states {
		if states[i].Cluster == "" {
			continue
		}
		ns, name, _ := strings.Cut(states[i].Cluster, "/")
		c := &clusterv1.Cluster{}
		if err := t.Reader.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, c); err != nil {
			continue
		}
		errs = append(errs, markClusterAccess(ctx, t.Client, t.Reader, c, &states[i]))
	}
	return errors.Join(errs...)
}

func (t *TokenProbes) secretProbe(s SecretProbe) TokenProbe {
	return TokenProbe{Name: s.Name, Needs: s.Needs, Ask: func(ctx context.Context, paths []string) (Permissions, error) {
		secret := &corev1.Secret{}
		if err := t.Reader.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: s.From}, secret); err != nil {
			return nil, fmt.Errorf("reading Secret %s/%s: %w", s.Namespace, s.From, err)
		}
		token, err := SecretToken(secret)
		if err != nil {
			return nil, err
		}
		c, err := t.Connect(token)
		if err != nil {
			return nil, fmt.Errorf("signing in: %w", err)
		}
		return AskPermissions(c)(ctx, paths)
	}}
}

// remadeAt is when Kubehenge made a cluster's token after the cluster began, for a user that it
// remakes the token of: one enabled and not expired.
func (t *TokenProbes) remadeAt(ctx context.Context, userID string, created time.Time) (time.Time, bool) {
	var user pveUser
	if t.Controller == nil || t.Controller.Get(ctx, "/access/users/"+url.PathEscape(userID), &user) != nil {
		return time.Time{}, false
	}
	at, ok := tokenMadeAt(user.Comment)
	return at, ok && at.After(created) && userUsable(&user, time.Now())
}

// clusterProbes tests the token of each cluster whose credentials the controller has made.
func (t *TokenProbes) clusterProbes(ctx context.Context) []TokenProbe {
	var clusters clusterv1.ClusterList
	if err := t.Client.List(ctx, &clusters); err != nil {
		return nil
	}
	var probes []TokenProbe
	for i := range clusters.Items {
		c := &clusters.Items[i]
		if !ownedAndLive(c, t.ClassNamespace) {
			continue
		}
		names, err := NamesFor(t.Places.WorkloadPool, c.Namespace, c.Name)
		if err != nil {
			continue
		}
		secret := &corev1.Secret{}
		err = t.Reader.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: credentialsSecretName(c)}, secret)
		if err != nil || !isReady(secret) {
			continue
		}
		creds, err := credentialsFrom(secret)
		if err != nil {
			continue
		}
		classes, err := storageClassesOf(c)
		if err != nil {
			continue
		}
		probes = append(probes, TokenProbe{
			Name: "Cluster " + c.Namespace + "/" + c.Name, Cluster: c.Namespace + "/" + c.Name, User: names.User, Needs: ClusterNeeds(names.Pool, &t.Places, storagesOf(classes)),
			Repaired: func(ctx context.Context) (time.Time, bool) {
				return t.remadeAt(ctx, names.User, c.CreationTimestamp.Time)
			},
			Ask: func(ctx context.Context, paths []string) (Permissions, error) {
				pc, err := t.Connect(creds.TokenID + "=" + creds.TokenSecret)
				if err != nil {
					return nil, fmt.Errorf("signing in: %w", err)
				}
				return AskPermissions(pc)(ctx, paths)
			},
		})
	}
	return probes
}
