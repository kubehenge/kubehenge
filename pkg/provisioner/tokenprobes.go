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

const PrivRealmAllocateUser = "Realm.AllocateUser"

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

type SecretProbe struct {
	Name      string
	Namespace string
	From      string
	Needs     []Need
}

type TokenProbes struct {
	Reader         client.Reader
	Client         client.Client
	ClassNamespace string
	Places         Places
	Controller     *proxmox.Client
	HA, Restore    TokenRunner
	Secrets        []SecretProbe
	Connect        func(token string) (*proxmox.Client, error)
}

type Places struct {
	WorkloadPool string        `json:"workloadPool"`
	TemplatePool string        `json:"templatePool"`
	ClusterGroup string        `json:"clusterGroup"`
	Storages     []string      `json:"storages"`
	Bridges      []string      `json:"bridges"`
	BootLogs     bool          `json:"bootLogs"`
	Builder      BuilderPlaces `json:"builder"`
}

type BuilderPlaces struct {
	Node    string `json:"node"`
	Storage string `json:"storage"`
	Import  string `json:"import"`
	ISO     string `json:"iso"`
}

func needsOn(path string, privs ...string) []Need {
	out := make([]Need, 0, len(privs))
	for _, p := range privs {
		out = append(out, Need{path, p})
	}
	return out
}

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
	for _, b := range p.Bridges {
		needs = append(needs, needsOn(b, privSDNUse)...)
		if zone, _, _ := strings.Cut(strings.TrimPrefix(b, pathZones), "/"); zone != pve.LocalZone {
			needs = append(needs, needsOn(b, privSDNAudit)...)
			needs = append(needs, needsOn(pathZones+zone, privSDNAudit)...)
		}
	}
	return unique(needs)
}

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

func HANeeds() []Need { return needsOn(pathRoot, privSysAudit, "Sys.Console") }

func RestoreNeeds(p *Places) []Need {
	return needsOn(pathPool+p.WorkloadPool, privVMAudit, "VM.GuestAgent.Unrestricted")
}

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

func (t *TokenProbes) Probes(ctx context.Context) []TokenProbe {
	probes := []TokenProbe{{
		Name: "Controller", Needs: ControllerNeeds(&t.Places), Ask: AskPermissions(t.Controller),
		Grant: func(missing []Need) string { return ControllerGrant(&t.Places, missing) },
	}}
	prefix, prefixed := strings.CutSuffix(t.Places.ClusterGroup, "-clusters")
	user := func(name string) string {
		if !prefixed {
			return ""
		}
		return prefix + name + userRealm
	}
	if t.HA != nil {
		probes = append(probes, TokenProbe{Name: "Proxmox VE HA", User: user("-ha"), Needs: HANeeds(), Ask: AskThroughJob(t.HA)})
	}
	if t.Restore != nil {
		probes = append(probes, TokenProbe{Name: "etcd restore", User: user("-etcd-restore"), Needs: RestoreNeeds(&t.Places), Ask: AskThroughJob(t.Restore)})
	}
	for _, s := range t.Secrets {
		probes = append(probes, t.secretProbe(ctx, s))
	}
	return append(probes, t.clusterProbes(ctx)...)
}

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

func (t *TokenProbes) secretUser(ctx context.Context, s SecretProbe) string {
	secret := &corev1.Secret{}
	if err := t.Reader.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: s.From}, secret); err != nil {
		return ""
	}
	token, err := SecretToken(secret)
	if err != nil {
		return ""
	}
	user, _, _ := strings.Cut(token, "!")
	return user
}

func (t *TokenProbes) secretProbe(ctx context.Context, s SecretProbe) TokenProbe {
	return TokenProbe{Name: s.Name, User: t.secretUser(ctx, s), Needs: s.Needs, Ask: func(ctx context.Context, paths []string) (Permissions, error) {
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

func (t *TokenProbes) remadeAt(ctx context.Context, userID string, created time.Time) (time.Time, bool) {
	var user pveUser
	if t.Controller == nil || t.Controller.Get(ctx, "/access/users/"+url.PathEscape(userID), &user) != nil {
		return time.Time{}, false
	}
	at, ok := tokenMadeAt(user.Comment)
	return at, ok && at.After(created) && userUsable(&user, time.Now())
}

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
