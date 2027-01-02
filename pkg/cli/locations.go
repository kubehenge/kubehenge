package cli

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/luthermonson/go-proxmox"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	"github.com/kubehenge/kubehenge/pkg/backupstore"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

type locationBuilder struct {
	o             *controllerOptions
	pools         *provisioner.LocationPools
	mgr           manager.Manager
	hooks         *provisioner.Hooks
	holds         *provisioner.AddressHolds
	remotes       *provisioner.Remotes
	rancherMinors provisioner.KubernetesMinors
}

type locationClients struct {
	cloud *provisioner.Proxmox
	c     *proxmox.Client
	files provisioner.GuestFiles
}

func (b *locationBuilder) build(a provisioner.LocationAccess) (*provisioner.Installation, error) {
	l := a.Location
	cfg := a.Config(a.Token)
	settings := b.o.settings
	settings.Region, settings.Node = l.Spec.Region, ""
	connect := func(token string) (*proxmox.Client, error) { return pve.Connect(a.Config(token)) }
	c, err := pve.Connect(cfg)
	if err != nil {
		return nil, fmt.Errorf("connecting to Proxmox VE: %w", err)
	}
	accounts, err := pve.NewAccounts(cfg)
	if err != nil {
		return nil, fmt.Errorf("connecting to Proxmox VE: %w", err)
	}
	at := locationClients{cloud: &provisioner.Proxmox{Client: c, Accounts: accounts, Settings: settings, ProbeTTL: nodeProbeTTL, Connect: connect}, c: c}
	if b.o.bootLogs {
		at.files = &provisioner.ProxmoxGuestFiles{Client: c}
	}
	url := l.Spec.ClusterURL
	if url == "" {
		url = l.Spec.URL
	}
	endpoint := provisioner.Endpoint{URL: strings.TrimSuffix(url, "/"), CA: l.Spec.CACertificate, Insecure: l.Spec.Insecure, Fallbacks: l.Spec.FallbackURLs}
	sources := *b.o.sources
	sources.Management, sources.Datacenter = slices.Concat(b.o.managementAddrs, l.Spec.ManagementSources), at.cloud
	holds := &provisioner.AddressHolds{
		Client: b.scoped(l.ID), ClassNamespace: b.o.r.ClassNamespace, WorkloadPool: l.Spec.WorkloadPool,
		Proxmox: c, AgentReads: b.o.bootLogs, Events: b.holds.Events, Location: l.ID,
	}
	hooks := *b.hooks
	hooks.Nodes, hooks.Sites, hooks.Bridges, hooks.SecurityGroups, hooks.APIReach = at.cloud, at.cloud, at.cloud, at.cloud, at.cloud
	hooks.Endpoint, hooks.Management = endpoint.URL, &sources
	cluster := b.o.r.AtLocation(at.cloud, l.Spec.WorkloadPool, endpoint)
	cluster.Pools, cluster.PoolsOf = b.pools, l.ID
	inst := &provisioner.Installation{
		Cluster: cluster,
		VMFirewall: &provisioner.VMFirewall{
			Client: b.mgr.GetClient(), Reader: b.mgr.GetAPIReader(), ClassNamespace: b.o.r.ClassNamespace, WorkloadPool: l.Spec.WorkloadPool,
			Proxmox: c, Sources: &sources, Events: b.mgr.GetEventRecorder("kubehenge"), Workload: b.remotes.Workload,
		},
		BootLogs: &provisioner.BootLogReconciler{
			Client: b.mgr.GetClient(), Reader: b.mgr.GetAPIReader(), ClassNamespace: b.o.r.ClassNamespace, Talos: provisioner.DialTalosLogs, Files: at.files,
		},
		Hooks: &hooks, Holds: holds,
	}
	ha := b.o.newHAReconciler(b.mgr, b.scoped(l.ID), at.cloud, l.Spec.WorkloadPool)
	setHA(ha, a, connect)
	inst.HA = ha
	return inst, b.addLoops(inst, l, at, guestsOf(a, connect, c))
}

func setHA(r *provisioner.HAReconciler, a provisioner.LocationAccess, connect func(string) (*proxmox.Client, error)) {
	if !a.Location.Spec.HA {
		return
	}
	token, err := connect(a.HAToken)
	if err != nil {
		r.Off = a.Unusable(provisioner.LocationHAUse, err).Error()
		return
	}
	r.HA = &provisioner.HAJobs{Jobs: provisioner.TokenCalls{Serve: func(ctx context.Context, request []byte) (string, error) {
		return provisioner.ServeHARequest(ctx, token, request)
	}}}
}

//nolint:ireturn // the restorer takes any Guests, NoGuests included
func guestsOf(a provisioner.LocationAccess, connect func(string) (*proxmox.Client, error), c *proxmox.Client) provisioner.Guests {
	if !a.Location.Spec.EtcdRestore {
		return nil
	}
	restore, err := connect(a.RestoreToken)
	if err != nil {
		return provisioner.NoGuests{Why: a.Unusable(provisioner.LocationRestoreUse, err)}
	}
	return &provisioner.JobGuests{Proxmox: c, Jobs: provisioner.TokenCalls{Serve: func(ctx context.Context, request []byte) (string, error) {
		return provisioner.ServeGuestRequest(ctx, restore, request)
	}}}
}

func (b *locationBuilder) scoped(location string) client.Client {
	return provisioner.ScopedClient(b.mgr.GetClient(), location)
}

func (b *locationBuilder) addLoops(inst *provisioner.Installation, l *provisioner.Location, at locationClients, guests provisioner.Guests) error {
	scoped := b.scoped(l.ID)
	kube, err := b.o.backupVolume(b.mgr)
	if err != nil {
		return err
	}
	restorer := b.o.newEtcdRestorer(b.mgr, b.o.clusterTargets(b.mgr, kube), b.remotes)
	restorer.Guests = guests
	inst.EtcdRestore = restorer
	vms := b.o.newVMWatch(b.mgr, scoped, at.c, b.remotes, inst.Holds)
	vms.WorkloadPool, vms.Files = l.Spec.WorkloadPool, at.files
	etcd := b.o.newEtcdWatch(b.mgr, scoped, at.c, b.remotes)
	etcd.Location = l.ID
	upgrader := b.o.newUpgrader(b.mgr, scoped, at.c, b.rancherMinors)
	upgrader.Informers = nil
	placer := b.o.newPlacer(b.mgr, scoped, at.cloud, b.hooks)
	placer.WorkloadPool = l.Spec.WorkloadPool
	inventory := b.o.newVMInventory(b.mgr, scoped, at.c)
	inventory.WorkloadPool, inventory.Location = l.Spec.WorkloadPool, l.ID
	versions := &provisioner.TemplateVersions{
		Client: scoped, ClassNamespace: b.o.r.ClassNamespace, Proxmox: at.c, Interval: templateVersionsInterval,
		Soak: b.o.nodeImageSoak, Now: time.Now, Location: l.ID,
	}
	if b.o.templateRefresh {
		versions.Reader = b.mgr.GetAPIReader()
	}
	inst.Loops = []manager.Runnable{placer, upgrader, versions, vms, etcd, inventory, &provisioner.Reclaimer{
		Client: scoped, ClassNamespace: b.o.r.ClassNamespace, Connect: at.cloud.Connect, Mover: at.cloud, Remotes: b.remotes, Interval: time.Minute,
	}}
	if _, off := guests.(provisioner.NoGuests); guests != nil && !off {
		inst.Loops = append(inst.Loops, &provisioner.RKE2Units{Client: scoped, Reader: b.mgr.GetAPIReader(), ClassNamespace: b.o.r.ClassNamespace, Guests: guests})
	}
	return nil
}

func (o *controllerOptions) newVMWatch(mgr manager.Manager, k client.Client, c *proxmox.Client, remotes *provisioner.Remotes, holds *provisioner.AddressHolds) *provisioner.VMWatch {
	return &provisioner.VMWatch{
		Client: k, Reader: mgr.GetAPIReader(), Cache: mgr.GetCache(), ClassNamespace: o.r.ClassNamespace, WorkloadPool: o.r.WorkloadPool,
		Proxmox: c, Workloads: remotes, Events: mgr.GetEventRecorder("kubehenge"),
		Interval: vmWatchInterval, Holds: holds,
	}
}

func (o *controllerOptions) newEtcdWatch(mgr manager.Manager, k client.Client, c *proxmox.Client, remotes *provisioner.Remotes) *provisioner.EtcdWatch {
	return &provisioner.EtcdWatch{
		Client: k, Reader: mgr.GetAPIReader(), Cache: mgr.GetCache(), ClassNamespace: o.r.ClassNamespace, Proxmox: c, APIs: remotes, Workload: remotes.Workload,
		Talos: provisioner.DialTalos, Events: mgr.GetEventRecorder("kubehenge"), Interval: etcdWatchInterval,
	}
}

func (o *controllerOptions) newVMInventory(mgr manager.Manager, k client.Client, c *proxmox.Client) *provisioner.VMInventory {
	return &provisioner.VMInventory{
		Client: k, Reader: mgr.GetAPIReader(), ClassNamespace: o.r.ClassNamespace, WorkloadPool: o.r.WorkloadPool,
		Proxmox: c, Events: mgr.GetEventRecorder("kubehenge"), Interval: vmInventoryInterval,
	}
}

func (o *controllerOptions) newUpgrader(mgr manager.Manager, k client.Client, c *proxmox.Client, rancherMinors provisioner.KubernetesMinors) *provisioner.Upgrader {
	talosPins := provisioner.DefaultReleasePins().Talos()
	return &provisioner.Upgrader{
		Client:         k,
		Reader:         mgr.GetAPIReader(),
		ClassNamespace: o.r.ClassNamespace,
		Releases: &provisioner.ChannelServer{
			HTTP:      &http.Client{Timeout: time.Minute},
			URLs:      provisioner.DefaultChannelURLs,
			Proxmox:   c,
			Pins:      provisioner.DefaultReleasePins(),
			Store:     &provisioner.PinStore{Reader: mgr.GetAPIReader(), Namespace: o.r.ClassNamespace},
			Checksums: o.releaseChecksums(mgr.GetAPIReader(), nil),
		},
		RancherKubernetes: rancherMinors,
		Interval:          o.upgradeInterval,
		Soak:              o.nodeImageSoak,
		TalosImages:       templates.DefaultSources(talosPins),
		Checker:           &provisioner.IdentityChecker{Reader: mgr.GetAPIReader(), Now: time.Now},
		Events:            mgr.GetEventRecorder("kubehenge"),
		Now:               time.Now,
		Informers:         mgr.GetCache(),
	}
}

func (o *controllerOptions) newPlacer(mgr manager.Manager, k client.Client, cloud *provisioner.Proxmox, hooks *provisioner.Hooks) *provisioner.Placer {
	placer := &provisioner.Placer{
		Client: k, ClassNamespace: o.r.ClassNamespace, Nodes: cloud, Sites: cloud, Interval: placementInterval,
		Events: mgr.GetEventRecorder("kubehenge"), WorkloadPool: o.r.WorkloadPool, Soak: o.nodeImageSoak,
	}
	if hooks.Registrar != nil {
		placer.Workload = hooks.Registrar.Remotes.Workload
	}
	return placer
}

func (o *controllerOptions) newHAReconciler(mgr manager.Manager, k client.Client, cloud *provisioner.Proxmox, workloadPool string) *provisioner.HAReconciler {
	return &provisioner.HAReconciler{
		Client: k, Machines: mgr.GetCache(), ClassNamespace: o.r.ClassNamespace, WorkloadPool: workloadPool,
		Proxmox: cloud.Client, Nodes: cloud, Events: mgr.GetEventRecorder("kubehenge"),
	}
}

func (o *controllerOptions) backupVolume(mgr manager.Manager) (*backupstore.Volume, error) {
	kube, err := kubernetes.NewForConfig(mgr.GetConfig())
	if err != nil {
		return nil, fmt.Errorf("a client for the backup volume: %w", err)
	}
	return &backupstore.Volume{
		Kube: kube, VMs: backupstore.ProxmoxVMs(o.connect),
		Log: slog.New(logr.ToSlogHandler(mgr.GetLogger().WithName("backup-volume"))),
	}, nil
}

func (o *controllerOptions) clusterTargets(mgr manager.Manager, volume *backupstore.Volume) *provisioner.ClusterTargets {
	return &provisioner.ClusterTargets{
		Client: mgr.GetClient(), ClassNamespace: o.r.ClassNamespace, OpenStore: provisioner.OpenTarget,
		CredentialNamespace: o.r.CredentialNamespace,
		Volume:              volume,
	}
}

func (o *controllerOptions) newEtcdRestorer(mgr manager.Manager, targets *provisioner.ClusterTargets, remotes *provisioner.Remotes) *provisioner.EtcdRestorer {
	return &provisioner.EtcdRestorer{
		Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), ClassNamespace: o.r.ClassNamespace, Targets: targets,
		Etcd:  &provisioner.EtcdDialer{Reader: mgr.GetAPIReader(), Remotes: remotes, Talos: provisioner.DialTalos},
		Talos: provisioner.DialTalos, APIs: remotes, Workloads: remotes, ReceiverImage: o.r.VolumeSnapshots.ProxyImage,
		Events: mgr.GetEventRecorder("kubehenge"),
	}
}
