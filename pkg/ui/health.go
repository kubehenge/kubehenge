package ui

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

const (
	healthFresh          = 10 * time.Second
	fleetHealthFresh     = 30 * time.Second
	healthDeadline       = 5 * time.Second
	healthListLimit      = 5000
	eventWindow          = time.Hour
	settling             = 2 * time.Minute
	eventsShown          = 200
	podsNeedingAttention = 20
)

const (
	severityError    = "error"
	severityWarning  = "warning"
	severityProgress = "progress"
)

var severities = []string{severityError, severityWarning, severityProgress}

func severityRank(severity string) int { return slices.Index(severities, severity) }

const (
	verdictHealthy     = "healthy"
	verdictChanging    = "changing"
	verdictDegraded    = "degraded"
	verdictUnreachable = "unreachable"
)

const (
	sectionNodes        = "nodes"
	sectionPods         = "pods"
	sectionVolumes      = "volumes"
	sectionAddons       = "addons"
	sectionClusterAPI   = "cluster-api"
	sectionControlPlane = "control-plane"
)

type section[T any] struct {
	Items     []T    `json:"items"`
	Error     string `json:"error,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

type healthView struct {
	Read              time.Time                `json:"read"`
	Verdict           string                   `json:"verdict"`
	Attention         []attentionView          `json:"attention"`
	Workload          string                   `json:"workload,omitempty"`
	Nodes             section[nodeView]        `json:"nodes"`
	Pods              section[podView]         `json:"pods"`
	Volumes           section[volumeView]      `json:"volumes"`
	Addons            section[addonView]       `json:"addons"`
	Pools             section[poolView]        `json:"pools"`
	ControlPlane      controlPlaneView         `json:"controlPlane"`
	ClusterConditions []conditionView          `json:"clusterConditions"`
	HealthChecks      section[healthCheckView] `json:"healthChecks"`
	Events            section[eventView]       `json:"events"`
	Alerts            *section[alertView]      `json:"alerts,omitempty"`
	VMs               string                   `json:"vms,omitempty"`
	Logs              bool                     `json:"logs"`
	ApplianceNode     string                   `json:"applianceNode,omitempty"`

	unreachable bool
	backups     *fleetBackups
}

type attentionView struct {
	Severity    string       `json:"severity"`
	Section     string       `json:"section"`
	What        string       `json:"what"`
	Message     string       `json:"message,omitempty"`
	Since       time.Time    `json:"since,omitzero"`
	Fingerprint string       `json:"fingerprint,omitempty"`
	Pod         *podRef      `json:"pod,omitempty"`
	Machine     string       `json:"machine,omitempty"`
	Accept      string       `json:"accept,omitempty"`
	Docs        string       `json:"docs,omitempty"`
	Command     string       `json:"command,omitempty"`
	Silenced    *silenceView `json:"silenced,omitempty"`
}

type podRef struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Node      string `json:"node,omitempty"`
}

type nodeView struct {
	Name          string       `json:"name"`
	Machine       string       `json:"machine,omitempty"`
	Role          string       `json:"role"`
	Pool          string       `json:"pool,omitempty"`
	Joined        bool         `json:"joined"`
	Ready         bool         `json:"ready"`
	Down          bool         `json:"down,omitempty"`
	Silent        bool         `json:"silent,omitempty"`
	Since         time.Time    `json:"since,omitzero"`
	Message       string       `json:"message,omitempty"`
	Pressure      []string     `json:"pressure,omitempty"`
	Unschedulable bool         `json:"unschedulable,omitempty"`
	Taints        []string     `json:"taints,omitempty"`
	Kubelet       string       `json:"kubelet,omitempty"`
	CPU           *resourceUse `json:"cpu,omitempty"`
	Memory        *resourceUse `json:"memory,omitempty"`
	Pods          int          `json:"pods"`
	VM            *vmView      `json:"vm,omitempty"`
	MemoryUse     *memoryUse   `json:"memoryUse,omitempty"`

	vmName    string
	Leaving   bool         `json:"leaving,omitempty"`
	Silenced  *silenceView `json:"silenced,omitempty"`
	upgrading bool
	folded    bool
}

type memoryUse struct {
	Used   int64  `json:"used"`
	Max    int64  `json:"max"`
	Source string `json:"source"`
}

const (
	memoryFromCluster = "Kubernetes metrics"
	memoryFromVM      = "Proxmox VE"
)

func memoryOf(cluster *memoryUse, vm *vmView) *memoryUse {
	switch {
	case cluster != nil:
		return cluster
	case vm != nil && vm.Status == stepRunning && vm.MaxMem > 0:
		return &memoryUse{Used: vm.Memory, Max: vm.MaxMem, Source: memoryFromVM}
	}
	return nil
}

type resourceUse struct {
	Requested   int64 `json:"requested"`
	Allocatable int64 `json:"allocatable"`
}

type vmView struct {
	ID     int        `json:"id"`
	Node   string     `json:"node"`
	Status string     `json:"status"`
	CPU    float64    `json:"cpu"`
	Cores  float64    `json:"cores"`
	Memory int64      `json:"memory"`
	MaxMem int64      `json:"maxMemory"`
	Uptime int64      `json:"uptime"`
	Load   []*float64 `json:"load,omitempty"`
}

type podView struct {
	Namespace  string    `json:"namespace"`
	Name       string    `json:"name"`
	Node       string    `json:"node,omitempty"`
	Severity   string    `json:"severity"`
	Reason     string    `json:"reason"`
	Message    string    `json:"message,omitempty"`
	Restarts   int32     `json:"restarts"`
	Since      time.Time `json:"since,omitzero"`
	Containers []string  `json:"containers"`
}

type volumeView struct {
	Namespace    string    `json:"namespace"`
	Name         string    `json:"name"`
	StorageClass string    `json:"storageClass,omitempty"`
	Since        time.Time `json:"since"`
}

type addonView struct {
	Name      string    `json:"name"`
	Release   string    `json:"release"`
	Namespace string    `json:"namespace,omitempty"`
	Chart     string    `json:"chart"`
	Version   string    `json:"version,omitempty"`
	Status    string    `json:"status"`
	Revision  int64     `json:"revision,omitempty"`
	Ready     bool      `json:"ready"`
	Message   string    `json:"message,omitempty"`
	Since     time.Time `json:"since,omitzero"`
}

type poolView struct {
	Name           string           `json:"name"`
	Desired        int32            `json:"desired"`
	Ready          int32            `json:"ready"`
	Available      int32            `json:"available"`
	UpToDate       int32            `json:"upToDate"`
	RollingOut     bool             `json:"rollingOut"`
	Message        string           `json:"message,omitempty"`
	Autoscaling    *poolAutoscaling `json:"autoscaling,omitempty"`
	AutoscalerDown string           `json:"autoscalerDown,omitempty"`
}

type controlPlaneView struct {
	Kind       string          `json:"kind,omitempty"`
	Conditions []conditionView `json:"conditions"`
	Error      string          `json:"error,omitempty"`
}

type healthCheckView struct {
	Name        string   `json:"name"`
	Expected    int32    `json:"expected"`
	Healthy     int32    `json:"healthy"`
	Allowed     bool     `json:"allowed"`
	Message     string   `json:"message,omitempty"`
	Remediating []string `json:"remediating,omitempty"`
}

type eventView struct {
	Source  string      `json:"source"`
	Type    string      `json:"type"`
	Reason  string      `json:"reason"`
	Message string      `json:"message"`
	Object  string      `json:"object"`
	Count   int32       `json:"count"`
	First   time.Time   `json:"first,omitzero"`
	Last    time.Time   `json:"last"`
	Action  string      `json:"action,omitempty"`
	Folded  []eventView `json:"folded,omitempty"`
}

const (
	sourceWorkload   = "workload"
	sourceManagement = "management"
)

type attention []attentionView

func (a *attention) add(severity, where, what, message string, since time.Time) {
	*a = append(*a, attentionView{Severity: severity, Section: where, What: what, Message: message, Since: since})
}

func (a *attention) addMachine(machine, severity, what, message string, since time.Time) {
	*a = append(*a, attentionView{Severity: severity, Section: sectionNodes, What: what, Message: message, Since: since, Machine: machine})
}

func (a *attention) sorted() []attentionView {
	out := slices.Clone(*a)
	if out == nil {
		out = []attentionView{}
	}
	slices.SortStableFunc(out, func(x, y attentionView) int {
		return cmp.Or(cmp.Compare(severityRank(x.Severity), severityRank(y.Severity)), x.Since.Compare(y.Since), strings.Compare(x.What, y.What))
	})
	return out
}

func verdict(c *clusterv1.Cluster, unreachable bool, items []attentionView) string {
	worst := len(severities)
	for i := range items {
		if items[i].Section != sectionPods || items[i].Severity == severityProgress {
			worst = min(worst, severityRank(items[i].Severity))
		}
	}
	switch {
	case !c.DeletionTimestamp.IsZero():
		return verdictChanging
	case unreachable:
		return verdictUnreachable
	case worst <= severityRank(severityWarning):
		return verdictDegraded
	case worst == severityRank(severityProgress):
		return verdictChanging
	default:
		return verdictHealthy
	}
}

func problem(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "no answer within " + healthDeadline.String()
	}
	var status apierrors.APIStatus
	if errors.As(err, &status) {
		return status.Status().Message
	}
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		return urlErr.Err.Error()
	}
	return err.Error()
}

func (s *Server) now() time.Time {
	if s.clock != nil {
		return s.clock()
	}
	return time.Now()
}

func (s *Server) clusterHealth(w http.ResponseWriter, r *http.Request, u user) {
	c, access, ok := s.cluster(w, r, u)
	if !ok {
		return
	}
	key := c.Namespace + "/" + c.Name + "/" + string(c.UID)
	shared, err := s.health.get(r.Context(), key, healthFresh, s.now, func(ctx context.Context) healthView {
		return s.readHealth(ctx, u.kube, c, u.namespaces)
	})
	if err != nil {
		return
	}
	v := shared
	v.Nodes.Items = slices.Clone(shared.Nodes.Items)
	v.VMs = s.addVMs(r.Context(), u, c, access.path, v.Nodes.Items)
	v.Attention = slices.Clone(shared.Attention)
	s.addOfflineNodes(r.Context(), u, access.path, &v)
	s.addCrowding(r.Context(), u, c, access.path, &v)
	s.addNodeClocks(r.Context(), u, access.path, &v)
	readSilences(r.Context(), u.kube, c, s.now()).apply(c, &v)
	if slices.ContainsFunc(v.Attention, func(a attentionView) bool { return a.What == tokenTitle(provisioner.TokenCertificate) }) {
		v.ApplianceNode = s.applianceNode(r.Context(), u)
	}
	v.Logs = u.namespaces.has(c.Namespace) && access.held.Has(privKubeconfig) && v.Workload == ""
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) readHealth(ctx context.Context, kube client.Client, c *clusterv1.Cluster, managed managedNamespaces) healthView {
	var m managementRead
	var wl workloadRead
	var wg sync.WaitGroup
	wg.Go(func() { m = readManagement(ctx, kube, c) })
	wg.Go(func() { wl = s.readWorkload(ctx, kube, c, managed) })
	wg.Wait()
	if m.deploymentsErr == nil && m.hasAutoscaledPool() {
		m.autoscalerDown = autoscalerDown(ctx, kube, c, &wl, s.now())
	}
	missing, err := provisioner.StoreMissing(ctx, kube, s.ClassNamespace, c)
	if err != nil {
		s.Log.ErrorContext(ctx, "reading a cluster's health", "cluster", c.Namespace+"/"+c.Name, "what", "the backup store", "error", err)
	}
	m.storeMissing = missing
	for what, err := range m.failures() {
		s.Log.ErrorContext(ctx, "reading a cluster's health", "cluster", c.Namespace+"/"+c.Name, "what", what, "error", err)
	}
	return assemble(c, &m, &wl, s.now())
}

func assemble(c *clusterv1.Cluster, m *managementRead, wl *workloadRead, now time.Time) healthView {
	var a attention
	v := healthView{
		Read:              now,
		Workload:          wl.why(),
		Nodes:             nodesSection(c, m, wl, now, &a),
		Pods:              podsSection(wl, now, &a),
		Volumes:           volumesSection(wl, now, &a),
		Addons:            addonsSection(c, m, now, &a),
		Pools:             poolsSection(m, now, &a),
		ControlPlane:      controlPlaneSection(c, m, now, &a),
		ClusterConditions: clusterConditions(c, m, now),
		HealthChecks:      healthChecksSection(c, m, &a),
		Events:            eventsSection(c, m, wl, now),
	}
	readinessAttention(wl, unstructuredConditionsOf(m.controlPlane), now, &a)
	if wl.monitored {
		alerts := alertsSection(wl, &a)
		v.Alerts = &alerts
	}
	if wl.velero {
		b := backupsOf(c)
		a = append(a, targetsAttention(&b, wl.veleroSchedule, wl.veleroSecond, wl.veleroBackups, now)...)
		v.backups = &fleetBackups{Last: timeAt(wl.veleroSchedule, "status", "lastBackup")}
	}
	if m.storeMissing != "" {
		a = append(a, attentionView{Severity: severityError, Section: sectionBackups, What: "Backup target missing", Message: m.storeMissing})
	}
	watchAttention(c, &a)
	etcdAttention(c, &a)
	etcdSnapshotAttention(c, now, &a)
	pausedAttention(c, now, &a)
	v.Attention = a.sorted()
	v.unreachable = wl.unreachable()
	v.Verdict = verdict(c, v.unreachable, v.Attention)
	return v
}

const vmLoadFresh = time.Minute

const vmLoadAsks = 8

type vmLoadCache struct {
	mu   sync.Mutex
	byVM map[string]vmLoad
}

type vmLoad struct {
	points []*float64
	until  time.Time
}

func (s *Server) addVMs(ctx context.Context, u user, c *clusterv1.Cluster, poolPath string, nodes []nodeView) string {
	members, err := s.Accounts.PoolMembers(ctx, u.ticket, strings.TrimPrefix(poolPath, "/pool/"))
	if errors.Is(err, pve.ErrForbidden) {
		return missingPrivilege(u, privPoolAudit, poolPath) + " to see this cluster's VMs."
	}
	if err != nil {
		s.Log.ErrorContext(ctx, "listing a cluster's VMs", "cluster", c.Namespace+"/"+c.Name, "error", err)
		return "Proxmox VE did not answer."
	}
	vms := s.newVMSet(ctx, u.kube, c, members)
	sem := make(chan struct{}, vmLoadAsks)
	var wg sync.WaitGroup
	for i := range nodes {
		found, ok := vms.of(nodes[i].vmName)
		if !ok {
			continue
		}
		m := &found
		vm := &vmView{ID: m.VMID, Node: m.Node, Status: m.Status, CPU: m.CPU, Cores: m.Cores, Memory: m.Memory, MaxMem: m.MaxMem, Uptime: m.Uptime}
		nodes[i].VM = vm
		nodes[i].MemoryUse = memoryOf(nodes[i].MemoryUse, vm)
		if m.Status != "running" {
			continue
		}
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			vm.Load = s.vmLoad(ctx, u, m)
		})
	}
	wg.Wait()
	return ""
}

func (s *Server) vmLoad(ctx context.Context, u user, m *pve.Member) []*float64 {
	key := u.ticket.Username + "|" + m.Node + "|" + strconv.Itoa(m.VMID)
	now := s.now()
	lc := &s.vmLoads
	lc.mu.Lock()
	kept, ok := lc.byVM[key]
	lc.mu.Unlock()
	if ok && now.Before(kept.until) {
		return kept.points
	}
	rctx, cancel := context.WithTimeout(ctx, healthDeadline)
	defer cancel()
	points, err := s.Accounts.VMLoad(rctx, u.ticket, m.Node, m.VMID)
	if err != nil {
		if !errors.Is(err, pve.ErrForbidden) {
			s.Log.WarnContext(ctx, "reading a VM's load", "vm", m.VMID, "error", err)
		}
		return nil
	}
	load := make([]*float64, len(points))
	for i, p := range points {
		load[i] = p.CPU
	}
	lc.mu.Lock()
	defer lc.mu.Unlock()
	if lc.byVM == nil {
		lc.byVM = map[string]vmLoad{}
	}
	for k, old := range lc.byVM {
		if now.After(old.until) {
			delete(lc.byVM, k)
		}
	}
	lc.byVM[key] = vmLoad{points: load, until: now.Add(vmLoadFresh)}
	return load
}
