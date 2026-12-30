package provisioner

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"gomodules.xyz/jsonpatch/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const VolumeNodesAnnotation = "kubehenge.dev/volume-nodes"

const VolumePinAnnotation = "kubehenge.dev/volume-pin"

const VolumesWithoutWorkerCondition = "VolumesWithoutWorker"

const PlaceWorkerPath = "/place-worker"

const (
	reasonNodeGone        = "NodeGone"
	reasonNodeNotAllowed  = "NodeNotAllowed"
	reasonNodeOffline     = "NodeOffline"
	reasonNodeMaintenance = "NodeInMaintenance"
	reasonStorageInactive = "StorageInactive"
	reasonNodeUnavailable = "NodeUnavailable"
	reasonTooFewWorkers   = "TooFewWorkers"
	reasonNoWorker        = "NoWorker"
)

var reasonOrder = []string{
	reasonNodeGone, reasonNodeNotAllowed, reasonNodeOffline, reasonNodeMaintenance, reasonStorageInactive,
	reasonNodeUnavailable, reasonTooFewWorkers, reasonNoWorker,
}

const volumesNamed = 3

const handleFields = 4

const defaultVolumeTimeout = 5 * time.Second

const placerFieldOwner = client.FieldOwner("kubehenge-placer")

func volumesByNode(pvs []corev1.PersistentVolume, storages []string) map[string][]string {
	out := map[string][]string{}
	for i := range pvs {
		pv := &pvs[i]
		if pv.Spec.CSI == nil || pv.Spec.CSI.Driver != csiDriver || pv.Status.Phase != corev1.VolumeBound {
			continue
		}
		if parts := strings.SplitN(pv.Spec.CSI.VolumeHandle, "/", handleFields); len(parts) != handleFields || !slices.Contains(storages, parts[2]) {
			continue
		}
		if node := zoneOf(pv); node != "" {
			out[node] = append(out[node], claimOf(pv))
		}
	}
	return out
}

func zoneOf(pv *corev1.PersistentVolume) string {
	if pv.Spec.NodeAffinity == nil || pv.Spec.NodeAffinity.Required == nil {
		return ""
	}
	zone := ""
	for _, term := range pv.Spec.NodeAffinity.Required.NodeSelectorTerms {
		for _, e := range term.MatchExpressions {
			if e.Key != corev1.LabelTopologyZone || e.Operator != corev1.NodeSelectorOpIn || len(e.Values) != 1 {
				continue
			}
			if zone != "" && zone != e.Values[0] {
				return ""
			}
			zone = e.Values[0]
		}
	}
	return zone
}

func claimOf(pv *corev1.PersistentVolume) string {
	if r := pv.Spec.ClaimRef; r != nil && r.Name != "" {
		return r.Namespace + "/" + r.Name
	}
	return pv.Name
}

type clusterWorkers struct {
	on            map[string][]string
	count         int
	pending       bool
	controlPlanes bool
	placed        []placedWorker
}

func workersOf(ctx context.Context, c client.Reader, cluster *clusterv1.Cluster) (clusterWorkers, error) {
	pms, machines, err := placementMachines(ctx, c, cluster)
	if err != nil {
		return clusterWorkers{}, err
	}
	w := clusterWorkers{on: map[string][]string{}, controlPlanes: !wantsWorkers(cluster), placed: placedWorkers(pms, machines)}
	for i := range pms {
		pm := &pms[i]
		_, controlPlane := pm.GetLabels()[clusterv1.MachineControlPlaneLabel]
		worker := pm.GetLabels()[clusterv1.MachineDeploymentNameLabel] != ""
		runsPods := worker || w.controlPlanes && controlPlane
		if !runsPods || !pm.GetDeletionTimestamp().IsZero() {
			continue
		}
		w.count++
		if node := nodeOf(pm); node != "" {
			w.on[node] = append(w.on[node], pm.GetName())
		} else {
			w.pending = true
		}
	}
	return w, nil
}

func placementMachines(ctx context.Context, c client.Reader, cluster *clusterv1.Cluster) ([]unstructured.Unstructured, []clusterv1.Machine, error) {
	in := []client.ListOption{client.InNamespace(cluster.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: cluster.Name}}
	pms := proxmoxMachineList()
	if err := c.List(ctx, pms, in...); err != nil {
		return nil, nil, fmt.Errorf("listing the cluster's ProxmoxMachines: %w", err)
	}
	machines := &clusterv1.MachineList{}
	if err := c.List(ctx, machines, in...); err != nil {
		return nil, nil, fmt.Errorf("listing the cluster's machines: %w", err)
	}
	return pms.Items, machines.Items, nil
}

type placedWorker struct {
	name, node, pool, set string
	gone, outdated        bool
}

const controlPlanePool = "control-plane"

func placedWorkers(pms []unstructured.Unstructured, machines []clusterv1.Machine) []placedWorker {
	return placedMachines(pms, machines, false)
}

func placedMachines(pms []unstructured.Unstructured, machines []clusterv1.Machine, controlPlanes bool) []placedWorker { //nolint:revive // flag-parameter: which kind of machine to list, not a mode
	byName := map[string]*clusterv1.Machine{}
	for i := range machines {
		byName[machines[i].Spec.InfrastructureRef.Name] = &machines[i]
	}
	var out []placedWorker
	for i := range pms {
		pm := &pms[i]
		l := pm.GetLabels()
		w := placedWorker{
			name: pm.GetName(), node: nodeOf(pm), pool: l[clusterv1.MachineDeploymentNameLabel], set: l[clusterv1.MachineSetNameLabel],
			gone: !pm.GetDeletionTimestamp().IsZero(),
		}
		if _, controlPlane := l[clusterv1.MachineControlPlaneLabel]; controlPlanes && controlPlane {
			w.pool = controlPlanePool
		} else if controlPlanes || w.pool == "" {
			continue
		}
		if m := byName[w.name]; m != nil {
			w.gone = w.gone || !m.DeletionTimestamp.IsZero() || meta.IsStatusConditionFalse(m.Status.Conditions, clusterv1.MachineOwnerRemediatedCondition)
			w.outdated = meta.IsStatusConditionFalse(m.Status.Conditions, clusterv1.MachineUpToDateCondition)
			w.gone = w.gone || controlPlanes && w.outdated
		}
		out = append(out, w)
	}
	return out
}

func coveredNodes(workers []placedWorker, self, pool, set string) map[string]bool {
	covered := map[string]bool{}
	for _, w := range workers {
		samePool := w.pool == pool
		if w.name == self || w.gone || w.node == "" || samePool && w.set != set || !samePool && w.outdated {
			continue
		}
		covered[w.node] = true
	}
	return covered
}

func firstUncovered(volumeNodes, can []string, covered map[string]bool) string {
	for _, n := range volumeNodes {
		if slices.Contains(can, n) && !covered[n] {
			return n
		}
	}
	return ""
}

func pinnable(chosen, hosts []string) []string {
	return slices.DeleteFunc(slices.Clone(hosts), func(n string) bool { return len(chosen) > 0 && !slices.Contains(chosen, n) })
}

func nodeOf(pm *unstructured.Unstructured) string {
	if node, _, _ := unstructured.NestedString(pm.Object, "status", "proxmoxNode"); node != "" {
		return node
	}
	if allowed, _, _ := unstructured.NestedStringSlice(pm.Object, "spec", "allowedNodes"); len(allowed) == 1 {
		return allowed[0]
	}
	return ""
}

type volumeJob struct {
	cluster  *clusterv1.Cluster
	chosen   []string
	storages []string
	hosts    []string
	leftOut  map[string]leftOut
}

type leftOut struct{ why, fix string }

func cpuLeftOut(need int) leftOut {
	return leftOut{why: fmt.Sprintf("whose CPU does not reach x86-64-v%d, which the cluster's VMs need", need)}
}

func narrowedWhy(online []Node, offered, given, hosts []string, why map[string]leftOut) {
	for _, n := range online {
		if !slices.Contains(offered, n.Name) || slices.Contains(hosts, n.Name) {
			continue
		}
		if !slices.Contains(given, n.Name) {
			why[n.Name] = leftOut{
				fmt.Sprintf("which runs Proxmox VE %d while nodes of an older release have room", n.Major),
				fmt.Sprintf("Upgrade the other nodes to Proxmox VE %d.", n.Major),
			}
			continue
		}
		free := "too little free memory"
		if n.MemoryKnown {
			free = NeededGiB(n.FreeMiB) + " of memory free, too little"
		}
		why[n.Name] = leftOut{"which has " + free + " for the cluster's largest machine", "Free memory on the node."}
	}
}

func (p *Placer) startVolumes(ctx context.Context, jobs []volumeJob, online []Node, sites *Sites) {
	if p.Workload == nil || sites == nil || len(jobs) == 0 || !p.volumesBusy.CompareAndSwap(false, true) {
		return
	}
	p.volumes.Go(func() {
		defer p.volumesBusy.Store(false)
		var round sync.WaitGroup
		for _, job := range jobs {
			round.Go(func() { p.markVolumes(ctx, &job, online, sites) })
		}
		round.Wait()
	})
}

func (p *Placer) markVolumes(ctx context.Context, job *volumeJob, online []Node, sites *Sites) {
	c := job.cluster
	log := ctrl.LoggerFrom(ctx).WithName("placer").WithValues("cluster", client.ObjectKeyFromObject(c))
	local := slices.DeleteFunc(slices.Clone(job.storages), func(s string) bool {
		site, known := sites.Storages[s]
		return !known || site.Shared
	})
	var volumes map[string][]string
	if len(local) > 0 {
		if !meta.IsStatusConditionTrue(c.Status.Conditions, clusterv1.ClusterControlPlaneInitializedCondition) {
			return
		}
		var read bool
		if volumes, read = p.readVolumes(ctx, c, local); !read {
			return
		}
	}
	var workers clusterWorkers
	if len(volumes) > 0 {
		var err error
		if workers, err = workersOf(ctx, p.Client, c); err != nil {
			log.Error(err, "reading where the cluster's workers run")
			return
		}
	}
	nodes, cond := volumeReport(&volumeFacts{
		volumes: volumes, local: local, sites: sites.Storages, online: online, chosen: job.chosen, hosts: job.hosts, leftOut: job.leftOut, workers: workers,
	})
	p.recordVolumeNodes(ctx, c, nodes)
	have := meta.FindStatusCondition(c.Status.Conditions, VolumesWithoutWorkerCondition)
	if (cond == nil && have == nil) || (cond != nil && have != nil && have.Reason == cond.Reason && have.Message == cond.Message) {
		return
	}
	if _, err := markCluster(ctx, p.Client, p.Client, client.ObjectKeyFromObject(c), VolumesWithoutWorkerCondition, cond); err != nil && !apierrors.IsNotFound(err) && ctx.Err() == nil {
		log.Error(err, "recording the volumes without a worker")
	}
}

func (p *Placer) readVolumes(ctx context.Context, c *clusterv1.Cluster, storages []string) (map[string][]string, bool) {
	log := ctrl.LoggerFrom(ctx).WithName("placer").WithValues("cluster", client.ObjectKeyFromObject(c))
	timeout := cmp.Or(p.VolumeTimeout, defaultVolumeTimeout)
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	type result struct {
		pvs   []corev1.PersistentVolume
		found bool
		err   error
	}
	done := make(chan result, 1)
	go func() {
		reader, found, err := p.Workload(bounded, c)
		if err != nil || !found {
			done <- result{found: found, err: err}
			return
		}
		pvs := &corev1.PersistentVolumeList{}
		err = reader.List(bounded, pvs)
		done <- result{pvs: pvs.Items, found: true, err: err}
	}()
	select {
	case r := <-done:
		if r.err != nil && ctx.Err() == nil {
			logFailure(log, r.err, "reading the cluster's persistent volumes")
		}
		if r.err != nil || !r.found {
			return nil, false
		}
		return volumesByNode(r.pvs, storages), true
	case <-bounded.Done():
		if ctx.Err() == nil {
			log.Info("the cluster's persistent volumes were not read in time", "timeout", timeout.String())
		}
		return nil, false
	}
}

type volumeFacts struct {
	volumes map[string][]string
	local   []string
	sites   map[string]StorageSite
	online  []Node
	chosen  []string
	hosts   []string
	leftOut map[string]leftOut
	workers clusterWorkers
}

type bareNode struct{ node, reason string }

func volumeReport(f *volumeFacts) ([]string, *metav1.Condition) {
	var nodes []string
	var without []bareNode
	usable := 0
	for _, n := range byVolumes(f.volumes, slices.Collect(maps.Keys(f.volumes))) {
		if !slices.ContainsFunc(f.local, func(s string) bool { return slices.Contains(f.sites[s].Nodes, n) }) {
			without = append(without, bareNode{n, reasonNodeGone})
			continue
		}
		nodes = append(nodes, n)
		if slices.Contains(f.hosts, n) {
			usable++
		}
		if len(f.workers.on[n]) > 0 {
			continue
		}
		without = append(without, bareNode{n, whyNoWorker(f, n)})
	}
	return nodes, withoutCondition(f, nodes, without, usable)
}

func (f *volumeFacts) inactiveOn(node string) string {
	i := slices.IndexFunc(f.online, func(o Node) bool { return o.Name == node })
	for _, s := range f.local {
		if i >= 0 && slices.Contains(f.online[i].InactiveStorages, s) || !slices.Contains(f.sites[s].Active, node) {
			return s
		}
	}
	return ""
}

func whyNoWorker(f *volumeFacts, n string) string {
	i := slices.IndexFunc(f.online, func(o Node) bool { return o.Name == n })
	switch {
	case len(f.chosen) > 0 && !slices.Contains(f.chosen, n):
		return reasonNodeNotAllowed
	case i < 0:
		return reasonNodeOffline
	case f.online[i].Maintenance:
		return reasonNodeMaintenance
	case f.inactiveOn(n) != "":
		return reasonStorageInactive
	case !slices.Contains(f.hosts, n):
		return reasonNodeUnavailable
	}
	return ""
}

func withoutCondition(f *volumeFacts, volumeNodes []string, without []bareNode, usable int) *metav1.Condition {
	sentences := make([]string, 0, len(without))
	reason := ""
	a := newAdviser(f, volumeNodes)
	for _, b := range without {
		r := b.reason
		text := ""
		switch {
		case r == reasonNodeUnavailable:
			text = unavailableSentence(f, b.node)
		case r != "":
		case f.workers.controlPlanes:
			r, text = reasonNoWorker, fmt.Sprintf("%s on node %s, where no control plane runs. Add a worker pool, or move %s with pvecsictl migrate.",
				volumeList(f.volumes[b.node]), b.node, pronoun(f.volumes[b.node]))
		case usable > f.workers.count:
			r = reasonTooFewWorkers
		case f.workers.pending:
			continue
		default:
			r, text = reasonNoWorker, a.advise(b.node)
		}
		if text == "" {
			text = volumeSentence(r, b.node, f.volumes[b.node], f.inactiveOn(b.node), usable, f.workers.count)
		}
		sentences = append(sentences, text)
		if reason == "" || slices.Index(reasonOrder, r) < slices.Index(reasonOrder, reason) {
			reason = r
		}
	}
	if len(sentences) == 0 {
		return nil
	}
	return &metav1.Condition{Status: metav1.ConditionTrue, Reason: reason, Message: strings.Join(sentences, " ")}
}

func unavailableSentence(f *volumeFacts, node string) string {
	claims := f.volumes[node]
	lo := f.leftOut[node]
	if lo.fix == "" {
		lo.fix = "Move " + pronoun(claims) + " with pvecsictl migrate."
	}
	return fmt.Sprintf("%s on node %s, %s. %s", volumeList(claims), node, lo.why, lo.fix)
}

type adviser struct {
	f           *volumeFacts
	volumeNodes []string
	workers     []placedWorker
	settled     bool
	done        int
}

func newAdviser(f *volumeFacts, volumeNodes []string) *adviser {
	workers := slices.Clone(f.workers.placed)
	settled := !slices.ContainsFunc(workers, func(w placedWorker) bool { return w.gone || w.outdated })
	return &adviser{f: f, volumeNodes: volumeNodes, workers: workers, settled: settled}
}

func (a *adviser) advise(node string) string {
	lead := volumeList(a.f.volumes[node]) + " on node " + node + ", which has no worker. "
	then := func(verb string) string {
		if a.done == 0 {
			return verb
		}
		return "After that, " + strings.ToLower(verb)
	}
	if a.done == 0 || a.settled {
		for _, s := range a.spare() {
			if firstUncovered(a.volumeNodes, a.f.hosts, coveredNodes(a.workers, s.name, s.pool, s.set)) != node {
				continue
			}
			text := fmt.Sprintf("%s%s machine %s on node %s, and its replacement goes to %s.", lead, then("Delete"), s.name, s.node, node)
			a.moved(s.name, node)
			return text
		}
	}
	if a.settled {
		a.workers = append(a.workers, placedWorker{name: "new worker on " + node, node: node})
		a.done++
		return fmt.Sprintf("%s%s a worker to a pool, and it goes to %s.", lead, then("Add"), node)
	}
	return lead + "Machine " + a.leaving() + " is on its way out. The fix shows here once it is replaced or gone."
}

func (a *adviser) spare() []placedWorker {
	on := map[string][]placedWorker{}
	for _, w := range a.workers {
		if !w.gone && !w.outdated && w.node != "" {
			on[w.node] = append(on[w.node], w)
		}
	}
	var free, extra []placedWorker
	for _, n := range slices.Sorted(maps.Keys(on)) {
		workers := slices.SortedFunc(slices.Values(on[n]), func(x, y placedWorker) int { return cmp.Compare(x.name, y.name) })
		if len(a.f.volumes[n]) == 0 {
			free = append(free, workers...)
			continue
		}
		extra = append(extra, workers[1:]...)
	}
	return append(free, extra...)
}

func (a *adviser) moved(name, node string) {
	i := slices.IndexFunc(a.workers, func(w placedWorker) bool { return w.name == name })
	a.workers[i].node = node
	a.done++
}

func (a *adviser) leaving() string {
	var names []string
	for _, w := range a.workers {
		if w.gone || w.outdated {
			names = append(names, w.name)
		}
	}
	return slices.Min(names)
}

func pronoun(claims []string) string {
	if len(claims) == 1 {
		return "it"
	}
	return "them"
}

func volumeSentence(reason, node string, claims []string, storage string, usable, workers int) string {
	what := volumeList(claims)
	them, claimsOf := pronoun(claims), "their claims"
	if len(claims) == 1 {
		claimsOf = "its claim"
	}
	switch reason {
	case reasonNodeGone:
		return fmt.Sprintf("%s on node %s, which is not in the Proxmox VE cluster. Restore %s from a backup or delete %s.", what, node, them, claimsOf)
	case reasonNodeNotAllowed:
		return fmt.Sprintf("%s on node %s, which this cluster may not use. Add %s to allowedNodes, or move %s with pvecsictl migrate.", what, node, node, them)
	case reasonNodeOffline:
		return fmt.Sprintf("%s on node %s, which is offline. Bring %s back online.", what, node, node)
	case reasonNodeMaintenance:
		return fmt.Sprintf("%s on node %s, which is in maintenance. Their pods start once %s leaves maintenance.", what, node, node)
	case reasonStorageInactive:
		return fmt.Sprintf("%s on node %s, where storage %s is not active. Activate %s on %s.", what, node, storage, storage, node)
	default:
		return fmt.Sprintf("%s on node %s, which has no worker. Volumes are on %d nodes and the cluster has %d workers, so add workers to a pool.", what, node, usable, workers)
	}
}

func volumeList(claims []string) string {
	sorted := slices.Sorted(slices.Values(claims))
	noun, verb := "Volumes", "are"
	if len(sorted) == 1 {
		noun, verb = "Volume", "is"
	}
	named := sorted[:min(len(sorted), volumesNamed)]
	text := strings.Join(named, ", ")
	if rest := len(sorted) - len(named); rest > 0 {
		text += fmt.Sprintf(" and %d more", rest)
	}
	return noun + " " + text + " " + verb
}

func (p *Placer) recordVolumeNodes(ctx context.Context, c *clusterv1.Cluster, nodes []string) {
	value := strings.Join(nodes, ",")
	current, has := c.Annotations[VolumeNodesAnnotation]
	if current == value && (has || value == "") {
		return
	}
	var set *string
	if value != "" {
		set = &value
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{annotationsKey: map[string]any{VolumeNodesAnnotation: set}}})
	if err != nil {
		return
	}
	target := &clusterv1.Cluster{}
	target.Namespace, target.Name = c.Namespace, c.Name
	if err := p.Client.Patch(ctx, target, client.RawPatch(types.MergePatchType, patch)); err != nil && !apierrors.IsNotFound(err) && ctx.Err() == nil {
		ctrl.LoggerFrom(ctx).WithName("placer").Error(err, "recording the nodes that hold volumes", "cluster", client.ObjectKeyFromObject(c))
	}
}

func (p *Placer) unpinStale(ctx context.Context, c *clusterv1.Cluster, can []string) {
	log := ctrl.LoggerFrom(ctx).WithName("placer").WithValues("cluster", client.ObjectKeyFromObject(c))
	pms := proxmoxMachineList()
	if err := p.Client.List(ctx, pms, client.InNamespace(c.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name}); err != nil {
		if ctx.Err() == nil {
			log.Error(err, "listing the cluster's ProxmoxMachines")
		}
		return
	}
	for i := range pms.Items {
		pm := &pms.Items[i]
		pin := pm.GetAnnotations()[VolumePinAnnotation]
		if pin == "" || slices.Contains(can, pin) || !pm.GetDeletionTimestamp().IsZero() || made(pm) {
			continue
		}
		patch := []byte(`{"metadata":{"annotations":{"` + VolumePinAnnotation + `":null}},"spec":{"allowedNodes":null}}`)
		if err := p.Client.Patch(ctx, pm, client.RawPatch(types.MergePatchType, patch), placerFieldOwner); err != nil && ctx.Err() == nil {
			log.Error(err, "taking the pin off a machine kept to a node it cannot go to", "proxmoxMachine", pm.GetName(), "node", pin)
		}
	}
}

func made(pm *unstructured.Unstructured) bool {
	node, _, _ := unstructured.NestedString(pm.Object, "status", "proxmoxNode")
	vmid, _, _ := unstructured.NestedInt64(pm.Object, "spec", "virtualMachineID")
	return node != "" || vmid != 0
}

type WorkerPlacement struct {
	Reader client.Reader
}

var _ admission.Handler = &WorkerPlacement{}

func (w *WorkerPlacement) Handle(ctx context.Context, req admission.Request) admission.Response { //nolint:gocritic // admission.Handler's signature takes the request by value
	pm := &unstructured.Unstructured{}
	if err := pm.UnmarshalJSON(req.Object.Raw); err != nil {
		return admission.Errored(http.StatusBadRequest, err)
	}
	node, err := w.nodeFor(ctx, pm, req.Namespace)
	if err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "choosing a node with volumes for a new worker", "proxmoxMachine", pm.GetName())
		return admission.Allowed("")
	}
	if node == "" {
		return admission.Allowed("")
	}
	pin := jsonpatch.NewOperation(jsonPatchAdd, "/metadata/annotations", map[string]string{VolumePinAnnotation: node})
	if pm.GetAnnotations() != nil {
		pin = jsonpatch.NewOperation(jsonPatchAdd, "/metadata/annotations/"+strings.ReplaceAll(VolumePinAnnotation, "/", "~1"), node)
	}
	return admission.Patched("", jsonpatch.NewOperation(jsonPatchAdd, "/spec/allowedNodes", []string{node}), pin)
}

func (w *WorkerPlacement) nodeFor(ctx context.Context, pm *unstructured.Unstructured, namespace string) (string, error) {
	labels := pm.GetLabels()
	pool, set, name := labels[clusterv1.MachineDeploymentNameLabel], labels[clusterv1.MachineSetNameLabel], labels[clusterv1.ClusterNameLabel]
	_, controlPlane := labels[clusterv1.MachineControlPlaneLabel]
	if pool == "" && !controlPlane || name == "" {
		return "", nil
	}
	if namespace == "" {
		namespace = pm.GetNamespace()
	}
	c := &clusterv1.Cluster{}
	if err := w.Reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, c); err != nil {
		if apierrors.IsNotFound(err) {
			return "", nil
		}
		return "", fmt.Errorf("reading cluster %s/%s: %w", namespace, name, err)
	}
	controlPlanes := pool == "" && !wantsWorkers(c)
	if pool == "" && !controlPlanes {
		return "", nil
	}
	if controlPlanes {
		pool = controlPlanePool
	}
	recorded, online := c.Annotations[VolumeNodesAnnotation], splitList(c.Annotations[OnlineNodesAnnotation])
	if recorded == "" || len(online) == 0 {
		return "", nil
	}
	volumeNodes := strings.Split(recorded, ",")
	chosen, _, err := optionalVariable[[]string](c, allowedNodesVariable)
	if err != nil {
		return "", err
	}
	can := pinnable(chosen, online)
	if own, _, _ := unstructured.NestedStringSlice(pm.Object, "spec", "allowedNodes"); len(own) > 0 {
		can = slices.DeleteFunc(can, func(n string) bool { return !slices.Contains(own, n) })
	}
	pms, machines, err := placementMachines(ctx, w.Reader, c)
	if err != nil {
		return "", err
	}
	return firstUncovered(volumeNodes, can, coveredNodes(placedMachines(pms, machines, controlPlanes), pm.GetName(), pool, set)), nil
}

func byVolumes(volumes map[string][]string, nodes []string) []string {
	return slices.SortedStableFunc(slices.Values(nodes), func(a, b string) int {
		return cmp.Or(cmp.Compare(len(volumes[b]), len(volumes[a])), cmp.Compare(a, b))
	})
}
