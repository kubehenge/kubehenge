package provisioner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

type Node struct {
	Name             string
	CPULevel         int
	FreeMiB          int64
	MemoryKnown      bool
	TotalBytes       int64
	Maintenance      bool
	InactiveStorages []string
	Version          string
	Major            int
}

type Nodes interface {
	OnlineNodes(ctx context.Context) ([]Node, error)
}

type templateNeeds struct {
	Level   int
	CPUType string
	NUMA    bool
}

func needsOf(c *clusterv1.Cluster, s *Sites) (templateNeeds, error) {
	level, err := clusterCPULevel(c)
	if err != nil {
		return templateNeeds{}, err
	}
	needs := templateNeeds{Level: level}
	if s == nil {
		return needs, nil
	}
	if cpu, set := templateCPU(s, c); set {
		needs.Level = cpu.level
		if cpu.level > level {
			needs.CPUType = cpu.model
		}
	}
	needs.NUMA = templateNUMA(s, c)
	return needs, nil
}

type NodeFault struct {
	Node   string `json:"node"`
	Reason string `json:"reason"`
}

func (f NodeFault) CertificateFailed() bool {
	return strings.Contains(f.Reason, "certificate verify failed")
}

func (f NodeFault) Title() string {
	if f.CertificateFailed() {
		return f.Node + " certificate not trusted"
	}
	return f.Node + " not answering"
}

func faultList(faults []NodeFault) string {
	parts := make([]string, len(faults))
	for i, f := range faults {
		parts[i] = f.Node + " (" + f.Reason + ")"
	}
	return strings.Join(parts, ", ")
}

var faultInList = regexp.MustCompile(`([^\s,]+) \((.*?)\)(?:, |$)`)

func SkippedNodes(message string) []NodeFault {
	_, list, _ := strings.Cut(message, ": ")
	found := faultInList.FindAllStringSubmatch(list, -1)
	faults := make([]NodeFault, len(found))
	for i, m := range found {
		faults[i] = NodeFault{Node: m[1], Reason: m[2]}
	}
	return faults
}

const nodeProbeTimeout = 10 * time.Second

type nodeProbe struct {
	status pveNodeStatus
	fault  string
	at     time.Time
}

func (p *Proxmox) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *Proxmox) probe(ctx context.Context, node string) (pveNodeStatus, string) {
	if p.ProbeTTL > 0 {
		p.mu.Lock()
		kept, ok := p.probes[node]
		p.mu.Unlock()
		if ok && p.now().Sub(kept.at) < p.ProbeTTL {
			return kept.status, kept.fault
		}
	}
	ask, cancel := context.WithTimeout(ctx, cmp.Or(p.ProbeTimeout, nodeProbeTimeout))
	defer cancel()
	var status pveNodeStatus
	err := p.Client.Get(ask, "/nodes/"+url.PathEscape(node)+"/status", &status)
	var fault string
	if err != nil {
		if ctx.Err() != nil {
			return status, pve.Reason(ctx.Err())
		}
		fault = pve.Reason(err)
	}
	if p.ProbeTTL > 0 {
		p.mu.Lock()
		if p.probes == nil {
			p.probes = map[string]nodeProbe{}
		}
		p.probes[node] = nodeProbe{status: status, fault: fault, at: p.now()}
		p.mu.Unlock()
	}
	return status, fault
}

func (p *Proxmox) OnlineNodes(ctx context.Context) ([]Node, error) {
	var nodes []pveNode
	if err := p.Client.Get(ctx, "/nodes", &nodes); err != nil {
		return nil, fmt.Errorf("listing nodes: %w", err)
	}
	var storages []pveStorageUse
	if err := p.Client.Get(ctx, "/cluster/resources?type=storage", &storages); err != nil {
		return nil, fmt.Errorf("listing storages: %w", err)
	}
	maintenance, _ := haMaintenance(ctx, p.Client)
	var listed []pveNode
	for _, n := range nodes {
		if n.Status == nodeOnline {
			listed = append(listed, n)
		}
	}
	probes := make([]nodeProbe, len(listed))
	var wg sync.WaitGroup
	for i, n := range listed {
		wg.Go(func() { probes[i].status, probes[i].fault = p.probe(ctx, n.Node) })
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("reading the nodes' status: %w", err)
	}
	var online []Node
	var faults []NodeFault
	for i, n := range listed {
		if fault := probes[i].fault; fault != "" {
			ctrl.LoggerFrom(ctx).Info("leaving a node out of placement", "node", n.Node, "reason", fault)
			faults = append(faults, NodeFault{Node: n.Node, Reason: fault})
			continue
		}
		status := probes[i].status
		node := Node{Name: n.Node, CPULevel: templates.CPULevelOf(status.CPUInfo.Flags), Maintenance: maintenance[n.Node]}
		node.Version, node.Major = p.versions.read(ctx, p.Client, n.Node)
		node.FreeMiB, node.MemoryKnown = freeMiB(n, &status.Memory)
		node.TotalBytes = totalBytes(n, &status.Memory)
		for _, s := range storages {
			if s.Node == n.Node && s.Status != storageAvailable && !slices.Contains(node.InactiveStorages, s.Storage) {
				node.InactiveStorages = append(node.InactiveStorages, s.Storage)
			}
		}
		online = append(online, node)
	}
	slices.SortFunc(online, func(a, b Node) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(faults, func(a, b NodeFault) int { return strings.Compare(a.Node, b.Node) })
	names := make([]string, len(online))
	for i, n := range online {
		names[i] = n.Name
	}
	p.versions.keep(names)
	p.mu.Lock()
	p.faults = faults
	for name := range p.probes {
		if !slices.ContainsFunc(listed, func(n pveNode) bool { return n.Node == name }) {
			delete(p.probes, name)
		}
	}
	p.mu.Unlock()
	return online, nil
}

func (p *Proxmox) Unreachable() []NodeFault {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.faults)
}

type pveNodeStatus struct {
	CPUInfo pveCPUInfo `json:"cpuinfo"`
	Memory  pveMemory  `json:"memory"`
}

type pveCPUInfo struct {
	Flags string `json:"flags"`
}

type pveMemory struct {
	Total int64 `json:"total"`
	Used  int64 `json:"used"`
}

func freeMiB(n pveNode, live *pveMemory) (int64, bool) {
	total, used := n.MaxMem, n.Mem
	if live != nil && live.Total > 0 {
		total, used = live.Total, live.Used
	}
	if total <= 0 {
		return 0, false
	}
	return max(0, total-used) / bytesPerMiB, true
}

func totalBytes(n pveNode, live *pveMemory) int64 {
	if live != nil && live.Total > 0 {
		return live.Total
	}
	return max(0, n.MaxMem)
}

func clusterCPULevel(c *clusterv1.Cluster) (int, error) {
	if isTalos(c) {
		return templates.TalosCPULevel(), nil
	}
	o, err := ClusterNodeOS(c)
	if err != nil {
		return 0, err
	}
	return templates.CPULevel(o), nil
}

func nodesFor(online []Node, need int) []string {
	var names []string
	for _, n := range online {
		if n.CPULevel >= need {
			names = append(names, n.Name)
		}
	}
	return names
}

func placeable(online []Node, storage string) []Node {
	return slices.DeleteFunc(slices.Clone(online), func(n Node) bool {
		return n.Maintenance || storage != "" && slices.Contains(n.InactiveStorages, storage)
	})
}

func nodesToPlace(online []Node, level int, chosen []string, storage string) ([]string, string) {
	capable := slices.DeleteFunc(slices.Clone(online), func(n Node) bool {
		return n.CPULevel < level || len(chosen) > 0 && !slices.Contains(chosen, n.Name)
	})
	if len(capable) == 0 {
		return placement(chosen, nodesFor(online, level)), ""
	}
	var names, why []string
	for _, n := range capable {
		switch {
		case n.Maintenance:
			why = append(why, n.Name+" is in maintenance")
		case storage != "" && slices.Contains(n.InactiveStorages, storage):
			why = append(why, "storage "+storage+" is not active on "+n.Name)
		default:
			names = append(names, n.Name)
		}
	}
	if len(names) == 0 {
		return nil, "No Proxmox VE node can take a new VM: " + strings.Join(why, ", ")
	}
	return placement(chosen, names), ""
}

const fipsCNI = "canal"

func checkFIPS(c *clusterv1.Cluster) error {
	dist := templates.Distribution(strings.TrimPrefix(c.Spec.Topology.ClassRef.Name, ClassPrefix))
	if err := templates.FIPSDistribution(dist); err != nil {
		return err //nolint:wrapcheck // says all a person needs
	}
	cni, set, err := optionalVariable[string](c, "cni")
	if err != nil {
		return err
	}
	if dist == templates.RKE2 && set && cni != fipsCNI {
		return fmt.Errorf("FIPS mode needs Canal, RKE2's only FIPS pod network, not %s", cni)
	}
	return nil
}

func (h *Hooks) checkNodeOS(ctx context.Context, reads *pveReads, c *clusterv1.Cluster) error {
	o, err := buildableNodeOS(c)
	if err != nil {
		return err
	}
	if h.Nodes == nil {
		return nil
	}
	online, sites, err := reads.allowedOnline(ctx, c)
	if err != nil {
		return err
	}
	needs, err := needsOf(c, sites)
	if err != nil {
		return err
	}
	if needs.Level <= 1 || (isTalos(c) && needs.CPUType == "") || len(online) == 0 || len(nodesFor(online, needs.Level)) > 0 {
		return nil
	}
	names := make([]string, len(online))
	for i, n := range online {
		names[i] = n.Name
	}
	if needs.CPUType != "" {
		return fmt.Errorf("the templates of %s use CPU type %s, which no allowed node (%s) offers. Build them with another CPU type",
			strings.Join(distributionTags(c, o), " on "), needs.CPUType, strings.Join(names, ", "))
	}
	f, r, _ := templates.ReleaseOf(o)
	return fmt.Errorf("%s %s needs CPU type %s, which no allowed node (%s) offers. Choose another node OS",
		f.Title(), r.Name, templates.CPUTypeOf(&r), strings.Join(names, ", "))
}

func buildableNodeOS(c *clusterv1.Cluster) (templates.NodeOS, error) {
	if isTalos(c) {
		return templates.NodeOS{}, nil
	}
	o, err := ClusterNodeOS(c)
	if err != nil {
		return o, err
	}
	if _, _, err = templates.Available(o); err != nil {
		return o, err //nolint:wrapcheck // says all a person needs
	}
	if o.FIPS {
		return o, checkFIPS(c)
	}
	return o, nil
}

type pveReads struct {
	h       *Hooks
	online  memo[[]Node]
	sites   memo[*Sites]
	skipped bool
}

func (r *pveReads) lookAtSites(ctx context.Context) (*Sites, error) {
	return r.sites.get(func() (*Sites, error) {
		s, err := r.h.Sites.Sites(ctx)
		if err != nil {
			return nil, &pveReadError{fmt.Errorf("reading the Proxmox VE storages and templates: %w", err)}
		}
		return s, nil
	})
}

type memo[T any] struct {
	done  bool
	value T
	err   error
}

func (m *memo[T]) get(read func() (T, error)) (T, error) {
	if !m.done {
		m.value, m.err = read()
		m.done = true
	}
	return m.value, m.err
}

func (h *Hooks) reads() *pveReads { return &pveReads{h: h} }

func (r *pveReads) allowedOnline(ctx context.Context, c *clusterv1.Cluster) ([]Node, *Sites, error) {
	chosen, _, err := optionalVariable[[]string](c, allowedNodesVariable)
	if err != nil {
		return nil, nil, err
	}
	all, err := r.online.get(func() ([]Node, error) {
		nodes, readErr := r.h.Nodes.OnlineNodes(ctx)
		if readErr != nil {
			return nil, &pveReadError{fmt.Errorf("reading the Proxmox VE nodes: %w", readErr)}
		}
		return nodes, nil
	})
	if err != nil {
		return nil, nil, err
	}
	online := slices.Clone(all)
	if len(chosen) > 0 {
		online = slices.DeleteFunc(online, func(n Node) bool { return !slices.Contains(chosen, n.Name) })
	}
	if r.h.Sites == nil {
		return online, nil, nil
	}
	sites, err := r.lookAtSites(ctx)
	if err != nil {
		return nil, nil, err
	}
	return online, sites.forCluster(ctx, r.h.Reader, r.h.Soak, c), nil
}

type pveReadError struct{ err error }

func (e *pveReadError) Error() string { return e.err.Error() }
func (e *pveReadError) Unwrap() error { return e.err }

const defaultAdmissionBudget = 2 * time.Second

func (h *Hooks) admissionContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, cmp.Or(h.AdmissionBudget, defaultAdmissionBudget))
}

func (r *pveReads) admit(ctx context.Context, err error) error {
	if _, ok := errors.AsType[*pveReadError](err); ok {
		r.skipped = true
		ctrl.LoggerFrom(ctx).Info("admitting a cluster without the Proxmox VE checks", "reason", err.Error())
		return nil
	}
	return err
}

func (h *Hooks) checkPlacement(ctx context.Context, r *pveReads, old, c *clusterv1.Cluster) error {
	if h.Nodes == nil || h.Sites == nil {
		return nil
	}
	online, sites, err := r.allowedOnline(ctx, c)
	if err != nil {
		return err
	}
	if old != nil && sites != nil && clusterBridge(old) == clusterBridge(c) && !variableChanged(old, c, allowedNodesVariable) {
		kept := *sites
		kept.SimpleVNets = nil
		sites = &kept
	}
	return sites.Refusal(c, online)
}

func distributionTags(c *clusterv1.Cluster, o templates.NodeOS) []string {
	if isTalos(c) {
		return []string{"Talos"}
	}
	f, r, _ := templates.ReleaseOf(o)
	return []string{strings.ToUpper(string(distributionOf(c))), f.Title() + " " + r.Name}
}

func (h *Hooks) checkNUMA(ctx context.Context, reads *pveReads, c *clusterv1.Cluster, class *clusterv1.ClusterClass) error {
	if h.Sites == nil || class == nil {
		return nil
	}
	sites, err := reads.lookAtSites(ctx)
	if err != nil {
		return err
	}
	needs, err := needsOf(c, sites.forCluster(ctx, h.Reader, h.Soak, c))
	if err != nil || !needs.NUMA {
		return err
	}
	topology := c.Spec.Topology
	if cores, _, err := nodeSize(c, class, "controlPlaneMachine", topology.ControlPlane.Variables.Overrides); err != nil {
		return err
	} else if cores < templates.NUMAMinCores {
		return fmt.Errorf("the templates use NUMA, which needs at least %d cores per machine, and the control plane has %d", templates.NUMAMinCores, cores)
	}
	for i := range topology.Workers.MachineDeployments {
		md := &topology.Workers.MachineDeployments[i]
		cores, _, err := nodeSize(c, class, "workerMachine", md.Variables.Overrides)
		if err != nil {
			return err
		}
		if cores < templates.NUMAMinCores {
			return fmt.Errorf("the templates use NUMA, which needs at least %d cores per machine, and worker pool %s has %d", templates.NUMAMinCores, PoolLabel(md.Name, TopologyPools(c)), cores)
		}
	}
	return nil
}
