package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	runtimehooksv1 "sigs.k8s.io/cluster-api/api/runtime/hooks/v1alpha1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const OnlineNodesAnnotation = "kubehenge.dev/online-nodes"

const PlacementBlockedAnnotation = "kubehenge.dev/placement-blocked"

const allowedNodesVariable = "allowedNodes"

const storageVariable = "storage"

func placementVariables(c *clusterv1.Cluster) ([]string, string, error) {
	chosen, _, err := optionalVariable[[]string](c, allowedNodesVariable)
	if err != nil {
		return nil, "", err
	}
	storage, _, err := optionalVariable[string](c, storageVariable)
	return chosen, storage, err
}

type Placer struct {
	Client         client.Client
	ClassNamespace string
	Nodes          Nodes
	Sites          SiteSource
	Interval       time.Duration
	Events         events.EventRecorder
	newer          map[string]bool
	growth         map[string]string
	WorkloadPool   string
	Soak           time.Duration
	Workload       func(ctx context.Context, c *clusterv1.Cluster) (r client.Reader, found bool, err error)
	VolumeTimeout  time.Duration
	volumesBusy    atomic.Bool
	volumes        sync.WaitGroup
}

const NodesSkippedCondition = "NodesSkipped"

type skippingNodes interface {
	Unreachable() []NodeFault
}

func (*Placer) NeedLeaderElection() bool { return true }

func (p *Placer) Start(ctx context.Context) error {
	t := time.NewTicker(p.Interval)
	defer t.Stop()
	for {
		p.placeAll(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (p *Placer) placeAll(ctx context.Context) {
	log := ctrl.LoggerFrom(ctx).WithName("placer")
	online, err := p.Nodes.OnlineNodes(ctx)
	if err != nil {
		log.Error(err, "reading the Proxmox VE nodes")
		return
	}
	var sites *Sites
	if p.Sites != nil {
		if sites, err = p.Sites.Sites(ctx); err != nil {
			log.Error(err, "reading the Proxmox VE storages and templates")
			return
		}
	}
	var skipped []NodeFault
	if u, ok := p.Nodes.(skippingNodes); ok {
		skipped = u.Unreachable()
	}
	clusters := &clusterv1.ClusterList{}
	if err := p.Client.List(ctx, clusters, client.UnsafeDisableDeepCopy); err != nil {
		log.Error(err, "listing clusters")
		return
	}
	var jobs []volumeJob
	for i := range clusters.Items {
		c := &clusters.Items[i]
		if ownedAndLive(c, p.ClassNamespace) {
			if job := p.place(ctx, c, online, sites, skipped); job != nil {
				jobs = append(jobs, *job)
			}
		}
	}
	p.startVolumes(ctx, jobs, online, sites)
}

func (p *Placer) place(ctx context.Context, c *clusterv1.Cluster, online []Node, sites *Sites, skipped []NodeFault) *volumeJob {
	log := ctrl.LoggerFrom(ctx).WithName("placer")
	p.markSkipped(ctx, c, skipped)
	p.markVersions(ctx, c, online)
	p.markMTUs(ctx, c, online)
	p.markVMIDRange(ctx, c)
	sites = sites.forCluster(ctx, p.Client, p.Soak, c)
	needs, err := needsOf(c, sites)
	if err != nil {
		log.Error(err, "reading the cluster's node OS", "cluster", client.ObjectKeyFromObject(c))
		return nil
	}
	level := needs.Level
	chosen, storage, err := placementVariables(c)
	if err != nil {
		log.Error(err, "reading the cluster's nodes and storage", "cluster", client.ObjectKeyFromObject(c))
		return nil
	}
	storages, err := clusterStorages(c)
	if err != nil {
		log.Error(err, "reading the cluster's storages", "cluster", client.ObjectKeyFromObject(c))
		return nil
	}
	hosts, _ := nodesToPlace(online, level, nil, storage)
	_, blocked := nodesToPlace(online, level, chosen, storage)
	usable := placeable(online, storage)
	why := map[string]leftOut{}
	if sites != nil {
		hosts, why = hostsWhy(sites, c, usable, level)
	}
	offered, fitted := hosts, hosts
	hosts, short, newer := preferOldest(online, hosts, func(h []string) ([]string, *roomOn) {
		fitted = h
		return fitMemory(ctx, p.Client, p.ClassNamespace, c, usable, h)
	})
	narrowedWhy(online, offered, fitted, hosts, why)
	p.markShort(ctx, c, short)
	if sites != nil {
		reachable := slices.DeleteFunc(nodeNames(usable, chosen), func(n string) bool { return !slices.Contains(offered, n) })
		p.markDisks(ctx, c, sites.Space, reachable)
	}
	if newer {
		p.sayNewer(c, online)
	} else {
		p.clearNewer(c)
	}
	p.record(ctx, c, hosts, refusedForFaults(blocked, hosts, skipped))
	p.unpinStale(ctx, c, pinnable(chosen, hosts))
	return &volumeJob{cluster: c, chosen: chosen, storages: storages, hosts: pinnable(chosen, hosts), leftOut: why}
}

func nodeNames(nodes []Node, chosen []string) []string {
	var names []string
	for _, n := range nodes {
		if len(chosen) == 0 || slices.Contains(chosen, n.Name) {
			names = append(names, n.Name)
		}
	}
	return names
}

func refusedForFaults(blocked string, hosts []string, faults []NodeFault) string {
	if blocked != "" || len(faults) == 0 {
		return blocked
	}
	answering := slices.ContainsFunc(hosts, func(h string) bool {
		return !slices.ContainsFunc(faults, func(f NodeFault) bool { return f.Node == h })
	})
	if answering {
		return ""
	}
	return "No Proxmox VE node can take a new VM: not answering through the cluster: " + faultList(faults)
}

func (p *Placer) record(ctx context.Context, c *clusterv1.Cluster, hosts []string, blocked string) {
	log := ctrl.LoggerFrom(ctx).WithName("placer")
	value := strings.Join(hosts, ",")
	if c.Annotations[OnlineNodesAnnotation] == value && c.Annotations[PlacementBlockedAnnotation] == blocked {
		return
	}
	var blockedValue *string
	if blocked != "" {
		blockedValue = &blocked
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{annotationsKey: map[string]any{
		OnlineNodesAnnotation: value, PlacementBlockedAnnotation: blockedValue,
	}}})
	if err != nil {
		log.Error(err, "encoding the online Proxmox VE nodes", "cluster", client.ObjectKeyFromObject(c))
		return
	}
	target := &clusterv1.Cluster{}
	target.Namespace, target.Name = c.Namespace, c.Name
	if err := p.Client.Patch(ctx, target, client.RawPatch(types.MergePatchType, patch)); err != nil && ctx.Err() == nil {
		log.Error(err, "recording the online Proxmox VE nodes", "cluster", client.ObjectKeyFromObject(c))
	}
}

func (p *Placer) markSkipped(ctx context.Context, c *clusterv1.Cluster, skipped []NodeFault) {
	var cond *metav1.Condition
	have := meta.FindStatusCondition(c.Status.Conditions, NodesSkippedCondition)
	if len(skipped) > 0 {
		cond = &metav1.Condition{
			Status: metav1.ConditionTrue, Reason: "NotReachable",
			Message: "Not answering through the cluster: " + faultList(skipped),
		}
		if have != nil && have.Message == cond.Message {
			return
		}
	} else if have == nil {
		return
	}
	if _, err := markCluster(ctx, p.Client, p.Client, client.ObjectKeyFromObject(c), NodesSkippedCondition, cond); err != nil && !apierrors.IsNotFound(err) && ctx.Err() == nil {
		ctrl.LoggerFrom(ctx).WithName("placer").Error(err, "recording the nodes left out of placement", "cluster", client.ObjectKeyFromObject(c))
	}
}

func placement(chosen, online []string) []string {
	if len(chosen) == 0 {
		return online
	}
	up := slices.DeleteFunc(slices.Clone(chosen), func(n string) bool { return !slices.Contains(online, n) })
	if len(up) == 0 {
		return chosen
	}
	return up
}

func (h *Hooks) GeneratePatches(ctx context.Context, req *runtimehooksv1.GeneratePatchesRequest, resp *runtimehooksv1.GeneratePatchesResponse) {
	resp.Status = runtimehooksv1.ResponseStatusSuccess
	cluster, err := h.requestCluster(ctx, req.Variables)
	if err == nil {
		h, err = h.at(ctx, cluster)
	}
	if err != nil {
		resp.Status, resp.Message = runtimehooksv1.ResponseStatusFailure, err.Error()
		return
	}
	chosen, _, err := optionalVariable[[]string](cluster, allowedNodesVariable)
	if err != nil {
		resp.Status, resp.Message = runtimehooksv1.ResponseStatusFailure, err.Error()
		return
	}
	images := &nodeImages{hooks: h, cluster: cluster}
	for i := range req.Items {
		item := &req.Items[i]
		var patch []byte
		switch {
		case item.HolderReference.Kind == clusterSpecKind && item.HolderReference.FieldPath == "spec.infrastructureRef":
			patch, err = h.placementPatch(ctx, cluster, chosen)
		case kindOf(item) == proxmoxMachineTemplate:
			patch, err = images.patch(ctx, item)
		case talosContractPaths[kindOf(item)] != "":
			patch, err = images.contract(ctx, item)
		case h.Releases != nil:
			patch, err = h.Releases.patch(ctx, item, cluster)
		}
		if err == nil {
			var ops []map[string]any
			if ops, err = h.proxyCredentials(ctx, cluster, item); err == nil {
				patch, err = withOps(patch, ops)
			}
		}
		if err != nil {
			resp.Status, resp.Message = runtimehooksv1.ResponseStatusFailure, err.Error()
			return
		}
		if patch != nil {
			resp.Items = append(resp.Items, runtimehooksv1.GeneratePatchesResponseItem{
				UID: item.UID, PatchType: runtimehooksv1.JSONPatchType, Patch: patch,
			})
		}
	}
}

func (h *Hooks) requestCluster(ctx context.Context, variables []runtimehooksv1.Variable) (*clusterv1.Cluster, error) {
	var key client.ObjectKey
	for _, v := range variables {
		if v.Name != runtimehooksv1.BuiltinsName {
			continue
		}
		var b runtimehooksv1.Builtins
		if err := json.Unmarshal(v.Value.Raw, &b); err != nil {
			return nil, fmt.Errorf("variable %s: %w", runtimehooksv1.BuiltinsName, err)
		}
		if b.Cluster != nil {
			key = client.ObjectKey{Namespace: b.Cluster.Namespace, Name: b.Cluster.Name}
		}
	}
	if key.Name == "" {
		return nil, errors.New("the patch request names no cluster")
	}
	c := &clusterv1.Cluster{}
	if err := h.Reader.Get(ctx, key, c); err != nil {
		return nil, fmt.Errorf("reading cluster %s: %w", key, err)
	}
	return c, nil
}

func (h *Hooks) placementPatch(ctx context.Context, cluster *clusterv1.Cluster, chosen []string) ([]byte, error) {
	online, blocked, err := h.onlineNodes(ctx, cluster, chosen)
	if err != nil {
		return nil, err
	}
	if blocked != "" {
		return nil, errors.New(blocked)
	}
	nodes := placement(chosen, online)
	if len(nodes) == 0 {
		return nil, nil
	}
	patch, err := json.Marshal([]map[string]any{addOp(templateSpec+"/allowedNodes", nodes)})
	if err != nil {
		return nil, fmt.Errorf("patching the nodes: %w", err)
	}
	return patch, nil
}

const jsonPatchAdd = "add"

func addOp(path string, value any) map[string]any {
	return map[string]any{"op": jsonPatchAdd, "path": path, valueKey: value}
}

func (h *Hooks) onlineNodes(ctx context.Context, cluster *clusterv1.Cluster, chosen []string) ([]string, string, error) {
	if value, ok := cluster.Annotations[OnlineNodesAnnotation]; ok {
		blocked := cluster.Annotations[PlacementBlockedAnnotation]
		if value == "" {
			return nil, blocked, nil
		}
		return strings.Split(value, ","), blocked, nil
	}
	if h.Nodes == nil {
		return nil, "", nil
	}
	online, err := h.Nodes.OnlineNodes(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("reading the Proxmox VE nodes: %w", err)
	}
	_, storage, err := placementVariables(cluster)
	if err != nil {
		return nil, "", err
	}
	var sites *Sites
	if h.Sites != nil {
		if sites, err = h.Sites.Sites(ctx); err != nil {
			return nil, "", fmt.Errorf("reading the Proxmox VE storages and templates: %w", err)
		}
	}
	sites = sites.forCluster(ctx, h.Reader, h.Soak, cluster)
	needs, err := needsOf(cluster, sites)
	if err != nil {
		return nil, "", err
	}
	hosts, _ := nodesToPlace(online, needs.Level, nil, storage)
	_, blocked := nodesToPlace(online, needs.Level, chosen, storage)
	usable := placeable(online, storage)
	if sites != nil {
		hosts = sites.Hosts(cluster, usable, needs.Level)
	}
	hosts, _, _ = preferOldest(online, hosts, func(list []string) ([]string, *roomOn) {
		return fitMemory(ctx, h.Reader, h.ClassNamespace, cluster, usable, list)
	})
	return hosts, blocked, nil
}
