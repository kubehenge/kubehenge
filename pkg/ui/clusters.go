package ui

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/cluster-api/util/annotations"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/redact"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

const (
	privSee        = "VM.Audit"
	privChange     = "VM.Allocate"
	privKubeconfig = "Sys.Modify"
	privConsole    = "VM.Console"
	privPower      = "VM.PowerMgmt"
	privPoolAudit  = "Pool.Audit"
)

const createdBy = "kubehenge.dev/created-by"

const (
	workerClass = "worker"
	workerPool  = provisioner.DefaultPool
)

const (
	controlPlaneMachineVariable = "controlPlaneMachine"
	workerMachineVariable       = "workerMachine"
	workerNodesVariable         = "workerNodes"
	cisVariable                 = "cis"
)

var changeableVariables = map[string]bool{
	"headlamp": true, "monitoring": true, "logs": true, "backups": true, "rancher": true, "podSecurity": true, "istio": true, meshVariable: true, "loadBalancer": true, "upgrades": true, oidcVariable: true, allowedNodesVariable: true, "proxmoxHA": true, provisioner.HostOutageGraceVariable: true, csiVariable: true, ccmVariable: true,
	certificatesVariable: true, gitopsVariable: true, autoscalerVariable: true, egressVariable: true, "namespaceLabels": true,
	etcdVariable:    true,
	"etcdSnapshots": true, "vmIDRange": true,
	provisioner.SecurityGroupsVariable: true, provisioner.FirewallVariable: true,
	provisioner.NodeOSVariable: true, controlPlaneMachineVariable: true, workerMachineVariable: true, workerNodesVariable: true,
	cisVariable:                           true,
	provisioner.NodeCustomisationVariable: true,
	"registryMirrors":                     true, "trustedCAs": true, releaseMirrorVariable: true,
}

const autoUpgraded = "kubehenge.dev/auto-upgraded"

func (s *Server) poolPath(namespace, name string) (string, error) {
	n, err := provisioner.NamesFor(s.WorkloadPool, namespace, name)
	if err != nil {
		return "", fmt.Errorf("cluster %s/%s: %w", namespace, name, err)
	}
	return "/pool/" + n.Pool, nil
}

func (s *Server) workloadPoolPath() string { return "/pool/" + s.WorkloadPool }

type classView struct {
	Name                 string                   `json:"name"`
	Distribution         string                   `json:"distribution"`
	Variables            []classVariable          `json:"variables"`
	Annotations          map[string]string        `json:"annotations,omitempty"`
	Versions             *regexpDescription       `json:"versionFormat"`
	NoTemplate           string                   `json:"noTemplate,omitempty"`
	NodeOSes             []nodeOSChoice           `json:"nodeOSes,omitempty"`
	ControlPlaneTimeouts provisioner.NodeTimeouts `json:"controlPlaneTimeouts"`
	WorkerTimeouts       provisioner.NodeTimeouts `json:"workerTimeouts"`
	ReleaseMirror        string                   `json:"releaseMirror,omitempty"`
	SearchDomains        []string                 `json:"searchDomains,omitempty"`
	RegistryMirrors      []siteMirror             `json:"registryMirrors,omitempty"`
	SiteCA               bool                     `json:"siteCA,omitempty"`
	Blocked              map[string]block         `json:"blocked,omitempty"`
}

type siteMirror struct {
	Registry  string   `json:"registry"`
	Endpoints []string `json:"endpoints"`
}

const releaseMirrorVariable = "releaseMirror"

const siteTimeZoneAnnotation = "kubehenge.dev/time-zone"

type nodeOSChoice struct {
	templates.NodeOSInfo

	NoTemplate string `json:"noTemplate,omitempty"`
}

func nodeOSChoices(c *clusterv1.ClusterClass, dist string) []nodeOSChoice {
	if dist == string(templates.Talos) {
		return nil
	}
	fips := templates.FIPSDistribution(templates.Distribution(dist)) == nil
	var out []nodeOSChoice
	for _, info := range templates.NodeOSes() {
		if info.FIPS && !fips {
			continue
		}
		choice := nodeOSChoice{NodeOSInfo: info}
		if info.Unreleased == "" {
			choice.NoTemplate = provisioner.MissingTemplate(c, dist, "", info.NodeOS)
		}
		out = append(out, choice)
	}
	return out
}

type classVariable struct {
	Name     string                    `json:"name"`
	Required bool                      `json:"required"`
	Schema   clusterv1.JSONSchemaProps `json:"schema"`
}

type regexpDescription struct {
	Pattern string `json:"pattern"`
}

func (s *Server) classes(w http.ResponseWriter, r *http.Request, u user) {
	var list clusterv1.ClusterClassList
	if err := u.kube.List(r.Context(), &list, client.InNamespace(s.ClassNamespace)); err != nil {
		s.kubeError(w, r, err)
		return
	}
	created := s.createBlock(r, u)
	views := []classView{}
	for i := range list.Items {
		c := &list.Items[i]
		if dist, ok := distribution(c.Name); ok {
			seen, err := s.seenAt(r.Context(), c, s.at(r.Context(), u).id())
			if err != nil {
				s.kubeError(w, r, err)
				return
			}
			v := s.classView(seen, dist)
			if created.Why != "" {
				v.Blocked = map[string]block{actionCreate: created}
			}
			views = append(views, v)
		}
	}
	slices.SortFunc(views, func(a, b classView) int { return strings.Compare(a.Name, b.Name) })
	writeJSON(w, http.StatusOK, views)
}

func (s *Server) classView(c *clusterv1.ClusterClass, dist string) classView {
	v := classView{
		Name: c.Name, Distribution: dist, Variables: []classVariable{}, Versions: &regexpDescription{Pattern: provisioner.VersionFormats[templates.Distribution(dist)].String()},
		NoTemplate: provisioner.MissingTemplate(c, dist, "", templates.DefaultNodeOS), NodeOSes: nodeOSChoices(c, dist),
		ControlPlaneTimeouts: classControlPlaneTimeouts(c), WorkerTimeouts: classWorkerTimeouts(c),
	}
	for i := range c.Spec.Variables {
		cv := &c.Spec.Variables[i]
		schema := cv.Schema.OpenAPIV3Schema.DeepCopy()
		v.Variables = append(v.Variables, classVariable{Name: cv.Name, Required: cv.Required != nil && *cv.Required, Schema: *schema})
		if cv.Name == releaseMirrorVariable {
			v.ReleaseMirror = s.PinChecks.DefaultMirror().URL
		}
	}
	s.siteDefaults(&v)
	if why := noUsableTemplate(&v); why != "" {
		v.Blocked = map[string]block{actionCreate: {Why: why, Link: "/administration/templates"}}
	}
	for k, val := range c.Annotations {
		if k == siteTimeZoneAnnotation && provisioner.CheckTimeZone(val) != nil {
			continue
		}
		if strings.HasPrefix(k, "kubehenge.dev/") {
			if v.Annotations == nil {
				v.Annotations = map[string]string{}
			}
			v.Annotations[k] = val
		}
	}
	return v
}

func noUsableTemplate(v *classView) string {
	if len(v.NodeOSes) == 0 {
		if v.NoTemplate != "" {
			return "No VM template yet"
		}
		return ""
	}
	if slices.ContainsFunc(v.NodeOSes, func(o nodeOSChoice) bool { return o.NoTemplate == "" }) {
		return ""
	}
	return "No VM template yet"
}

func (s *Server) siteDefaults(v *classView) {
	if s.Appliance == nil {
		return
	}
	saved := s.Appliance.SavedSettings()
	if saved == nil {
		return
	}
	v.SearchDomains = saved.SearchDomains
	has := func(name string) bool {
		return slices.ContainsFunc(v.Variables, func(cv classVariable) bool { return cv.Name == name })
	}
	if has("registryMirrors") {
		for _, registry := range slices.Sorted(maps.Keys(saved.RegistryMirrors)) {
			v.RegistryMirrors = append(v.RegistryMirrors, siteMirror{Registry: registry, Endpoints: saved.RegistryMirrors[registry]})
		}
	}
	v.SiteCA = saved.SiteCA != "" && has("trustedCAs")
}

func distribution(class string) (string, bool) {
	d, ok := strings.CutPrefix(class, provisioner.ClassPrefix)
	if !ok || provisioner.VersionFormats[templates.Distribution(d)] == nil {
		return "", false
	}
	return d, true
}

type clusterView struct {
	Namespace            string                          `json:"namespace"`
	Name                 string                          `json:"name"`
	Class                string                          `json:"class"`
	Distribution         string                          `json:"distribution"`
	Location             string                          `json:"location,omitempty"`
	Version              string                          `json:"version"`
	Running              string                          `json:"running,omitempty"`
	Created              time.Time                       `json:"created"`
	CreatedBy            string                          `json:"createdBy,omitempty"`
	AutoUpgraded         string                          `json:"autoUpgraded,omitempty"`
	Deleting             bool                            `json:"deleting"`
	AssistantsReadOnly   bool                            `json:"assistantsReadOnly"`
	Paused               bool                            `json:"paused"`
	Phase                string                          `json:"phase"`
	Available            bool                            `json:"available"`
	Conditions           []conditionView                 `json:"conditions"`
	Endpoint             string                          `json:"endpoint,omitempty"`
	Pods                 []string                        `json:"pods,omitempty"`
	Services             []string                        `json:"services,omitempty"`
	ControlPlane         replicasView                    `json:"controlPlane"`
	Workers              replicasView                    `json:"workers"`
	WorkerPools          []workerPoolView                `json:"workerPools"`
	Variables            map[string]json.RawMessage      `json:"variables"`
	Pool                 string                          `json:"pool"`
	Allowed              allowedView                     `json:"allowed"`
	Blocked              map[string]block                `json:"blocked,omitempty"`
	Machines             []machineView                   `json:"machines,omitempty"`
	Silenced             *silenceView                    `json:"silenced,omitempty"`
	Changing             bool                            `json:"changing,omitempty"`
	Hosts                []string                        `json:"hosts,omitempty"`
	Usage                *usageView                      `json:"usage,omitempty"`
	VolumeNodes          []string                        `json:"volumeNodes,omitempty"`
	ControlPlaneTimeouts provisioner.NodeTimeouts        `json:"controlPlaneTimeouts"`
	ControllerError      string                          `json:"controllerError,omitempty"`
	Stalled              string                          `json:"stalled,omitempty"`
	Headlamp             string                          `json:"headlamp,omitempty"`
	WebInterfaces        []webLink                       `json:"webInterfaces,omitempty"`
	Mesh                 []provisioner.MeshPeer          `json:"mesh,omitempty"`
	NodeImage            *nodeImageView                  `json:"nodeImage,omitempty"`
	NodeOS               *templates.NodeOSInfo           `json:"nodeOS,omitempty"`
	GitOps               *gitOpsView                     `json:"gitops,omitempty"`
	Talos                *talosView                      `json:"talos,omitempty"`
	AddonChanges         *provisioner.AddonChangesStatus `json:"addonChanges,omitempty"`
	Etcd                 *etcdView                       `json:"etcd,omitempty"`
	Generation           int64                           `json:"generation"`
	DeletionLoss         string                          `json:"deletionLoss,omitempty"`
	Recovery             *provisioner.EtcdRestoreStatus  `json:"recovery,omitempty"`
	Deletion             *provisioner.DeletionStatus     `json:"deletion,omitempty"`
	DeletedAt            *metav1.Time                    `json:"deletedAt,omitempty"`
}

type talosView struct {
	Version   string `json:"version"`
	Image     string `json:"image,omitempty"`
	Upgrading string `json:"upgrading,omitempty"`
	Upgraded  string `json:"upgraded,omitempty"`
	Failed    string `json:"failed,omitempty"`
	Waiting   string `json:"waiting,omitempty"`
	Held      string `json:"held,omitempty"`
}

func talosViewOf(c *clusterv1.Cluster) *talosView {
	version, _ := provisioner.TalosVersion(c)
	image, _ := provisioner.TalosImage(c)
	return &talosView{
		Version: version, Image: image,
		Upgrading: c.Annotations[provisioner.TalosUpgradingAnnotation],
		Upgraded:  c.Annotations[provisioner.TalosUpgradedAnnotation],
		Failed:    c.Annotations[provisioner.TalosUpgradeFailedAnnotation],
		Waiting:   c.Annotations[provisioner.TalosUpgradeWaitingAnnotation],
		Held:      c.Annotations[provisioner.TalosWaitingAnnotation],
	}
}

func controllerError(c *clusterv1.Cluster) string {
	if cond := meta.FindStatusCondition(c.Status.Conditions, provisioner.KubehengeReadyCondition); cond != nil && cond.Status == metav1.ConditionFalse {
		return cond.Message
	}
	return ""
}

func stalled(c *clusterv1.Cluster) string {
	if cond := meta.FindStatusCondition(c.Status.Conditions, provisioner.MachinesStalledCondition); cond != nil && cond.Status == metav1.ConditionTrue {
		return cond.Message
	}
	return ""
}

type conditionView struct {
	Type     string    `json:"type"`
	Status   string    `json:"status"`
	Reason   string    `json:"reason,omitempty"`
	Message  string    `json:"message,omitempty"`
	Since    time.Time `json:"since"`
	Expected bool      `json:"expected,omitempty"`
}

type replicasView struct {
	Desired   int32 `json:"desired"`
	Ready     int32 `json:"ready"`
	Available int32 `json:"available"`
	UpToDate  int32 `json:"upToDate"`
}

type workerPoolView struct {
	Name        string                   `json:"name"`
	Label       string                   `json:"label"`
	Class       string                   `json:"class"`
	Replicas    int32                    `json:"replicas"`
	Autoscaling *poolAutoscaling         `json:"autoscaling,omitempty"`
	Machine     json.RawMessage          `json:"machine,omitempty"`
	Timeouts    provisioner.NodeTimeouts `json:"timeouts"`
	Nodes       json.RawMessage          `json:"nodes,omitempty"`
}

type allowedView struct {
	Change     bool `json:"change"`
	Kubeconfig bool `json:"kubeconfig"`
}

const (
	controlPlaneRole = "control-plane"
	workerRole       = "worker"
)

type machineView struct {
	State         string           `json:"state"`
	Name          string           `json:"name"`
	Blocked       map[string]block `json:"blocked,omitempty"`
	Silenced      *silenceView     `json:"silenced,omitempty"`
	Node          string           `json:"node,omitempty"`
	ProxmoxNode   string           `json:"proxmoxNode,omitempty"`
	VM            string           `json:"vm,omitempty"`
	VMID          int              `json:"vmid,omitempty"`
	Role          string           `json:"role"`
	Pool          string           `json:"pool,omitempty"`
	Version       string           `json:"version,omitempty"`
	Talos         string           `json:"talos,omitempty"`
	Phase         string           `json:"phase"`
	Ready         bool             `json:"ready"`
	Waiting       string           `json:"waiting,omitempty"`
	Replacing     bool             `json:"replacing,omitempty"`
	Held          string           `json:"held,omitempty"`
	HeldUntil     time.Time        `json:"heldUntil,omitzero"`
	Addresses     []string         `json:"addresses,omitempty"`
	Created       time.Time        `json:"created"`
	Stalled       string           `json:"stalled,omitempty"`
	ForgetRefused string           `json:"forgetRefused,omitempty"`
	Console       string           `json:"console,omitempty"`
	Reboot        bool             `json:"reboot,omitempty"`
	NotReporting  bool             `json:"notReporting,omitempty"`
}

func runningVersion(c *clusterv1.Cluster) string {
	if v := provisioner.RunningVersion(c); v != c.Spec.Topology.Version {
		return v
	}
	return ""
}

func (s *Server) view(c *clusterv1.Cluster, pool string, privs pve.Privileges, managed managedNamespaces) clusterView {
	ours := managed.has(c.Namespace)
	dist, _ := distribution(c.Spec.Topology.ClassRef.Name)
	v := clusterView{
		Namespace:          c.Namespace,
		Name:               c.Name,
		Class:              c.Spec.Topology.ClassRef.Name,
		Distribution:       dist,
		Version:            c.Spec.Topology.Version,
		Generation:         c.Generation,
		DeletionLoss:       provisioner.ServicesDeletionLoss(c),
		Paused:             ptr.Deref(c.Spec.Paused, false),
		Created:            c.CreationTimestamp.Time,
		CreatedBy:          c.Annotations[createdBy],
		AutoUpgraded:       c.Annotations[autoUpgraded],
		Deleting:           !c.DeletionTimestamp.IsZero(),
		AssistantsReadOnly: assist.ReadOnly(c.Annotations),
		Phase:              c.Status.Phase,
		Available:          meta.IsStatusConditionTrue(c.Status.Conditions, clusterv1.AvailableCondition),
		Conditions:         []conditionView{},
		Variables:          map[string]json.RawMessage{},
		Pool:               pool,
		Pods:               c.Spec.ClusterNetwork.Pods.CIDRBlocks,
		Services:           c.Spec.ClusterNetwork.Services.CIDRBlocks,
		Blocked:            clusterBlocks(c, s.now()),
		Allowed:            allowedView{Change: ours && privs.Has(privChange), Kubeconfig: ours && privs.Has(privKubeconfig)},
	}
	if location, err := provisioner.LocationOf(c); err == nil && added(location) {
		v.Location = location
	}
	if nodes := c.Annotations[provisioner.VolumeNodesAnnotation]; nodes != "" {
		v.VolumeNodes = strings.Split(nodes, ",")
	}
	if s.Headlamp != nil && ours {
		v.Headlamp = headlampContext(c.Namespace, c.Name)
	}
	if dist == string(templates.Talos) {
		v.Talos = talosViewOf(c)
	}
	v.AddonChanges = addonChangesOf(c)
	v.Etcd = etcdStatusView(c)
	v.Running = runningVersion(c)
	if e := c.Spec.ControlPlaneEndpoint; e.Host != "" {
		v.Endpoint = e.Host
		if e.Port != 0 {
			v.Endpoint = net.JoinHostPort(e.Host, strconv.Itoa(int(e.Port)))
		}
	}
	for _, cond := range c.Status.Conditions {
		v.Conditions = append(v.Conditions, conditionView{
			Type: cond.Type, Status: string(cond.Status), Reason: cond.Reason, Message: cond.Message, Since: cond.LastTransitionTime.Time,
		})
	}
	v.ControllerError, v.Stalled = controllerError(c), stalled(c)
	if cp := c.Status.ControlPlane; cp != nil {
		v.ControlPlane = replicas(cp.DesiredReplicas, cp.ReadyReplicas, cp.AvailableReplicas, cp.UpToDateReplicas)
	}
	if r := c.Spec.Topology.ControlPlane.Replicas; r != nil {
		v.ControlPlane.Desired = *r
	}
	if ws := c.Status.Workers; ws != nil {
		v.Workers = replicas(ws.DesiredReplicas, ws.ReadyReplicas, ws.AvailableReplicas, ws.UpToDateReplicas)
	}
	v.WorkerPools = workerPoolsOf(c)
	v.ControlPlaneTimeouts = provisioner.NodeTimeoutsOf(&c.Spec.Topology.ControlPlane.Deletion)
	for _, cv := range c.Spec.Topology.Variables {
		v.Variables[cv.Name] = json.RawMessage(cv.Value.Raw)
	}
	v.WebInterfaces = addonLinksOf(v.Variables)
	if provisioner.RefreshesNodes(c) {
		v.NodeOS = nodeOSInfo(c)
	}
	if st, ok := provisioner.EtcdRestoreStatusOf(c); ok && st.Reset {
		v.Recovery = &st
	}
	if !c.DeletionTimestamp.IsZero() {
		st := provisioner.DeletionStatusOf(c)
		v.Deletion, v.DeletedAt = &st, c.DeletionTimestamp
	}
	return v
}

func workerPoolsOf(c *clusterv1.Cluster) []workerPoolView {
	pools := make([]workerPoolView, 0, len(c.Spec.Topology.Workers.MachineDeployments))
	for i := range c.Spec.Topology.Workers.MachineDeployments {
		md := &c.Spec.Topology.Workers.MachineDeployments[i]
		wp := workerPoolView{Name: md.Name, Class: md.Class, Autoscaling: autoscalingOf(md.Metadata.Annotations), Timeouts: provisioner.NodeTimeoutsOfPool(&md.Deletion)}
		if md.Replicas != nil {
			wp.Replicas = *md.Replicas
		}
		if i := poolOverride(md, workerMachineVariable); i >= 0 {
			wp.Machine = json.RawMessage(md.Variables.Overrides[i].Value.Raw)
		}
		if i := poolOverride(md, workerNodesVariable); i >= 0 {
			wp.Nodes = json.RawMessage(md.Variables.Overrides[i].Value.Raw)
		}
		pools = append(pools, wp)
	}
	names := provisioner.TopologyPools(c)
	for i := range pools {
		pools[i].Label = provisioner.PoolLabel(pools[i].Name, names)
	}
	return pools
}

func nodeOSInfo(c *clusterv1.Cluster) *templates.NodeOSInfo {
	o, err := provisioner.ClusterNodeOS(c)
	if err != nil {
		return nil
	}
	for _, info := range templates.NodeOSes() {
		if info.NodeOS == o {
			return &info
		}
	}
	return &templates.NodeOSInfo{NodeOS: o, Title: o.String()}
}

func replicas(desired, ready, available, upToDate *int32) replicasView {
	get := func(p *int32) int32 {
		if p == nil {
			return 0
		}
		return *p
	}
	return replicasView{Desired: get(desired), Ready: get(ready), Available: get(available), UpToDate: get(upToDate)}
}

const k3sControlPlaneKind = "KThreesControlPlane"

func reportsControlPlane(c *clusterv1.Cluster) bool {
	cp := c.Status.ControlPlane
	return c.Spec.ControlPlaneRef.Kind != k3sControlPlaneKind && cp != nil && cp.ReadyReplicas != nil && cp.AvailableReplicas != nil && cp.UpToDateReplicas != nil
}

func unreportedUpToDate(c *clusterv1.Cluster, machines []clusterv1.Machine) bool {
	cond := meta.FindStatusCondition(c.Status.Conditions, clusterv1.ClusterControlPlaneMachinesUpToDateCondition)
	if cond == nil || cond.Status != metav1.ConditionUnknown {
		return false
	}
	found := false
	for i := range machines {
		if _, cp := machines[i].Labels[clusterv1.MachineControlPlaneLabel]; !cp {
			continue
		}
		if meta.FindStatusCondition(machines[i].Status.Conditions, clusterv1.MachineUpToDateCondition) != nil {
			return false
		}
		found = true
	}
	return found
}

func replacedCount(upToDate, desired int32, machines []clusterv1.Machine, counts func(*clusterv1.Machine) bool) int32 {
	if upToDate >= desired {
		return upToDate
	}
	for i := range machines {
		m := &machines[i]
		if counts(m) && m.DeletionTimestamp.IsZero() && meta.IsStatusConditionTrue(m.Status.Conditions, clusterv1.MachineUpToDateCondition) &&
			!meta.IsStatusConditionTrue(m.Status.Conditions, clusterv1.MachineReadyCondition) {
			upToDate--
		}
	}
	return max(upToDate, 0)
}

func needsMachines(c *clusterv1.Cluster) bool {
	rolling := func(r replicasView) bool { return r.UpToDate < r.Desired }
	var workers replicasView
	if ws := c.Status.Workers; ws != nil {
		workers = replicas(ws.DesiredReplicas, ws.ReadyReplicas, ws.AvailableReplicas, ws.UpToDateReplicas)
	}
	if rolling(workers) || reportsControlPlane(c) && rolling(replicas(c.Status.ControlPlane.DesiredReplicas, nil, nil, c.Status.ControlPlane.UpToDateReplicas)) {
		return true
	}
	return !reportsControlPlane(c) || meta.IsStatusConditionPresentAndEqual(c.Status.Conditions, clusterv1.ClusterControlPlaneMachinesUpToDateCondition, metav1.ConditionUnknown)
}

func fillControlPlane(c *clusterv1.Cluster, v *clusterView, machines []clusterv1.Machine) {
	cp := c.Status.ControlPlane
	counted := countControlPlane(c.Spec.Topology.Version, machines)
	unreported := unreportedUpToDate(c, machines)
	recount := unreported || c.Spec.ControlPlaneRef.Kind == k3sControlPlaneKind
	if recount || cp == nil || cp.ReadyReplicas == nil {
		v.ControlPlane.Ready = counted.Ready
	}
	if recount || cp == nil || cp.AvailableReplicas == nil {
		v.ControlPlane.Available = counted.Available
	}
	if recount || cp == nil || cp.UpToDateReplicas == nil {
		v.ControlPlane.UpToDate = counted.UpToDate
	}
	v.ControlPlane.UpToDate = replacedCount(v.ControlPlane.UpToDate, v.ControlPlane.Desired, machines, isControlPlane)
	v.Workers.UpToDate = replacedCount(v.Workers.UpToDate, v.Workers.Desired, machines, func(m *clusterv1.Machine) bool { return !isControlPlane(m) })
	if unreported {
		v.Conditions = slices.DeleteFunc(v.Conditions, func(x conditionView) bool {
			return x.Type == clusterv1.ClusterControlPlaneMachinesUpToDateCondition
		})
	}
}

func countControlPlane(version string, machines []clusterv1.Machine) replicasView {
	var n replicasView
	for i := range machines {
		m := &machines[i]
		if _, isCP := m.Labels[clusterv1.MachineControlPlaneLabel]; !isCP || !m.DeletionTimestamp.IsZero() {
			continue
		}
		if meta.IsStatusConditionTrue(m.Status.Conditions, clusterv1.MachineReadyCondition) {
			n.Ready++
		}
		if meta.IsStatusConditionTrue(m.Status.Conditions, clusterv1.MachineAvailableCondition) {
			n.Available++
		}
		if up := meta.FindStatusCondition(m.Status.Conditions, clusterv1.MachineUpToDateCondition); up != nil {
			if up.Status == metav1.ConditionTrue {
				n.UpToDate++
			}
		} else if m.Spec.Version != "" && m.Spec.Version == version {
			n.UpToDate++
		}
	}
	return n
}

func (s *Server) completed(ctx context.Context, u user, c *clusterv1.Cluster, pool string, privs pve.Privileges) clusterView {
	v := s.view(c, pool, privs, u.namespaces)
	if !needsMachines(c) {
		return v
	}
	var machines clusterv1.MachineList
	if err := u.kube.List(ctx, &machines, client.InNamespace(c.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name}); err != nil {
		s.Log.ErrorContext(ctx, "listing a cluster's Machines", "cluster", c.Namespace+"/"+c.Name, "error", err)
		return v
	}
	fillControlPlane(c, &v, machines.Items)
	return v
}

func (s *Server) listClusters(w http.ResponseWriter, r *http.Request, u user) {
	var list clusterv1.ClusterList
	if err := u.kube.List(r.Context(), &list); err != nil {
		s.kubeError(w, r, err)
		return
	}
	all, err := s.Accounts.AllPrivileges(r.Context(), u.ticket)
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	views, err := s.visibleClusters(r.Context(), u, list.Items, all)
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	if err := s.addMesh(r.Context(), u, list.Items, views, visibleKeys(views)); err != nil {
		s.Log.ErrorContext(r.Context(), "reading the clusters' Cluster Mesh peers", "error", err)
	}
	s.addFootprints(r.Context(), u, views)
	slices.SortFunc(views, func(a, b clusterView) int {
		return cmp.Or(strings.Compare(a.Namespace, b.Namespace), strings.Compare(a.Name, b.Name))
	})
	writeJSON(w, http.StatusOK, views)
}

func (s *Server) addFootprints(ctx context.Context, u user, views []clusterView) {
	if len(views) == 0 {
		return
	}
	seen := map[string]footprints{}
	for i := range views {
		v := &views[i]
		on, ok := seen[v.Location]
		if !ok {
			on = s.footprintsOn(ctx, u, v.Location)
			seen[v.Location] = on
		}
		if on.pools == nil {
			continue
		}
		members := on.pools[on.poolOf(v)]
		for j := range members {
			if node := members[j].Node; node != "" && !slices.Contains(v.Hosts, node) {
				v.Hosts = append(v.Hosts, node)
			}
		}
		slices.Sort(v.Hosts)
		v.Usage = usageOf(members)
	}
}

type footprints struct {
	pools  map[string][]pve.Member
	poolOf func(*clusterView) string
}

func (s *Server) footprintsOn(ctx context.Context, u user, location string) footprints {
	p := s.at(ctx, u)
	poolOf := func(v *clusterView) string { return strings.TrimPrefix(v.Pool, "/pool/") }
	if added(location) {
		var err error
		if p, err = s.placeAt(ctx, location); err != nil {
			s.Log.WarnContext(ctx, "listing the clusters' VMs", "location", location, "error", err)
			return footprints{}
		}
		workload := p.location.Spec.WorkloadPool
		poolOf = func(v *clusterView) string {
			names, err := provisioner.NamesFor(workload, v.Namespace, v.Name)
			if err != nil {
				return ""
			}
			return names.Pool
		}
	}
	pools, err := membersByPool(ctx, p)
	if err != nil {
		s.Log.WarnContext(ctx, "listing the clusters' VMs", "location", location, "error", err)
	}
	return footprints{pools: pools, poolOf: poolOf}
}

const privilegeAsks = 8

type clusterResult struct {
	view clusterView
	ok   bool
	err  error
}

func (s *Server) visibleClusters(ctx context.Context, u user, clusters []clusterv1.Cluster, all map[string]pve.Privileges) ([]clusterView, error) {
	results := make([]clusterResult, len(clusters))
	sem := make(chan struct{}, privilegeAsks)
	var wg sync.WaitGroup
	for i := range clusters {
		c := &clusters[i]
		if !provisioner.Owns(c, s.ClassNamespace) {
			continue
		}
		pool, err := s.clusterPool(c)
		if err != nil {
			continue
		}
		if privs, listed := all[pool]; listed || !inheritedHere(all, pool) {
			if privs.Has(privSee) {
				results[i] = clusterResult{view: s.completed(ctx, u, c, pool, privs), ok: true}
			}
			continue
		}
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = s.askedView(ctx, u, c, pool)
		})
	}
	wg.Wait()
	views := []clusterView{}
	for i := range results {
		if results[i].err != nil {
			return nil, results[i].err
		}
		if results[i].ok {
			views = append(views, results[i].view)
		}
	}
	return views, nil
}

func (s *Server) askedView(ctx context.Context, u user, c *clusterv1.Cluster, pool string) clusterResult {
	privs, err := s.Accounts.Privileges(ctx, u.ticket, pool)
	if err != nil {
		return clusterResult{err: err}
	}
	if !privs.Has(privSee) {
		return clusterResult{}
	}
	return clusterResult{view: s.completed(ctx, u, c, pool, privs), ok: true}
}

func inheritedHere(all map[string]pve.Privileges, path string) bool {
	for p := path; p != "/"; {
		p = parentPath(p)
		if len(all[p]) > 0 {
			return true
		}
	}
	return false
}

func parentPath(p string) string {
	if i := strings.LastIndexByte(p, '/'); i > 0 {
		return p[:i]
	}
	return "/"
}

type poolAccess struct {
	path string
	held pve.Privileges
}

func (s *Server) cluster(w http.ResponseWriter, r *http.Request, u user, privs ...string) (*clusterv1.Cluster, poolAccess, bool) {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	pool, err := s.namedPool(r.Context(), ns, name)
	if err != nil {
		writeError(w, http.StatusNotFound, "no such cluster")
		return nil, poolAccess{}, false
	}
	held, err := s.Accounts.Privileges(r.Context(), u.ticket, pool)
	if err != nil {
		s.proxmoxError(w, r, err)
		return nil, poolAccess{}, false
	}
	c := &clusterv1.Cluster{}
	if !held.Has(privSee) {
		writeError(w, http.StatusNotFound, "no such cluster")
		return nil, poolAccess{}, false
	}
	if err := u.kube.Get(r.Context(), client.ObjectKey{Namespace: ns, Name: name}, c); err != nil || !provisioner.Owns(c, s.ClassNamespace) {
		if err != nil && !apierrors.IsNotFound(err) {
			s.kubeError(w, r, err)
			return nil, poolAccess{}, false
		}
		writeError(w, http.StatusNotFound, "no such cluster")
		return nil, poolAccess{}, false
	}
	for _, p := range privs {
		if !held[p] {
			writeError(w, http.StatusForbidden, fmt.Sprintf("%s needs %s on %s", u.ticket.Username, p, pool))
			return nil, poolAccess{}, false
		}
	}
	if len(privs) > 0 && !u.namespaces.has(c.Namespace) {
		writeError(w, http.StatusForbidden, "this cluster is managed elsewhere. The interface manages "+namespacesPhrase(u.namespaces))
		return nil, poolAccess{}, false
	}
	return c, poolAccess{path: pool, held: held}, true
}

func (s *Server) liveCluster(w http.ResponseWriter, r *http.Request, u user, privs ...string) (*clusterv1.Cluster, bool) {
	c, _, ok := s.cluster(w, r, u, privs...)
	if ok && refuseDeleting(w, c) {
		return nil, false
	}
	return c, ok
}

func refuseDeleting(w http.ResponseWriter, c *clusterv1.Cluster) bool {
	if c.DeletionTimestamp.IsZero() {
		return false
	}
	writeError(w, http.StatusConflict, block{Why: beingDeleted}.refusal())
	return true
}

func (s *Server) addExtras(r *http.Request, u user, c *clusterv1.Cluster, v *clusterView) {
	if err := s.addClusterMesh(r.Context(), u, v); err != nil {
		s.Log.ErrorContext(r.Context(), "reading a cluster's Cluster Mesh peers", "cluster", c.Namespace+"/"+c.Name, "error", err)
	}
	if provisioner.RefreshesNodes(c) {
		image, err := s.nodeImage(r.Context(), u.kube, c, s.now())
		if err != nil {
			s.Log.WarnContext(r.Context(), "reading a cluster's node images", "cluster", c.Namespace+"/"+c.Name, "error", err)
		}
		v.NodeImage = image
	}
	if err := addGitOps(r.Context(), u, v); err != nil {
		s.Log.ErrorContext(r.Context(), "reading a cluster's GitOps keys", "cluster", c.Namespace+"/"+c.Name, "error", err)
	}
}

func (s *Server) getCluster(w http.ResponseWriter, r *http.Request, u user) {
	c, access, ok := s.cluster(w, r, u)
	if !ok {
		return
	}
	v := s.view(c, access.path, access.held, u.namespaces)
	s.addExtras(r, u, c, &v)
	if err := countAutoscaled(r.Context(), u.kube, c, &v); err != nil {
		s.kubeError(w, r, err)
		return
	}
	var machines clusterv1.MachineList
	if err := u.kube.List(r.Context(), &machines, client.InNamespace(c.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name}); err != nil {
		s.kubeError(w, r, err)
		return
	}
	vms, err := s.clusterVMs(r, u, c, access.path)
	if err != nil && !errors.Is(err, pve.ErrForbidden) {
		s.Log.ErrorContext(r.Context(), "listing a cluster's VMs", "cluster", c.Namespace+"/"+c.Name, "error", err)
	}
	fillControlPlane(c, &v, machines.Items)
	if vms != nil {
		v.Usage = usageOf(vms.members)
	}
	v.Machines = s.machineViews(machines.Items, vms, machineAccess{
		console: access.held.Has(privConsole),
		reboot:  access.held.Has(privPower) && u.namespaces.has(c.Namespace),
		talos:   v.Talos != nil,
	})
	sil := silencesOf(c, machines.Items, s.now())
	v.Silenced, v.Changing = sil.cluster, provisioner.ChangeRunning(machines.Items, s.now())
	for i := range v.Machines {
		v.Machines[i].Blocked = machineBlocks(c, v.Machines[i].Role, s.now())
		v.Machines[i].Silenced = sil.machines[v.Machines[i].Name]
	}
	slices.SortFunc(v.Machines, func(a, b machineView) int {
		switch a.Role {
		case b.Role:
			return strings.Compare(a.Name, b.Name)
		case controlPlaneRole:
			return -1
		default:
			return 1
		}
	})
	writeJSON(w, http.StatusOK, v)
}

type machineAccess struct {
	console, reboot, talos bool
}

func (*Server) machineViews(machines []clusterv1.Machine, vms *vmSet, can machineAccess) []machineView {
	found := make([]pve.Member, len(machines))
	matched := make([]bool, len(machines))
	for i := range machines {
		found[i], matched[i] = vms.of(machines[i].Spec.InfrastructureRef.Name)
	}
	views := make([]machineView, 0, len(machines))
	for i := range machines {
		m := &machines[i]
		vm := &found[i]
		mv := machineOf(m, vm.Node)
		mv.VM = vm.Status
		mv.VMID = vm.VMID
		mv.NotReporting = !matched[i] && vms.silent() && m.Status.NodeRef.Name != ""
		if can.console {
			mv.Console = consoleURL(vms.consoleBase(), vm)
		}
		mv.Reboot = can.reboot && vm.VMID != 0
		if can.talos {
			mv.Talos, _ = provisioner.MachineTalos(m)
		}
		views = append(views, mv)
	}
	return views
}

func (s *Server) clusterVMs(r *http.Request, u user, c *clusterv1.Cluster, poolPath string) (*vmSet, error) {
	ctx, err := s.onCluster(r.Context(), c)
	if err != nil {
		return nil, err
	}
	members, err := s.poolMembers(ctx, u, poolPath)
	if err != nil {
		return nil, fmt.Errorf("listing a cluster's VMs: %w", err)
	}
	vms := s.newVMSet(ctx, u.kube, c, members)
	vms.console = s.at(ctx, u).url
	return vms, nil
}

func consoleURL(base string, vm *pve.Member) string {
	u, err := url.Parse(base)
	if base == "" || err != nil || vm.VMID == 0 || vm.Node == "" {
		return ""
	}
	u.Path, u.RawQuery = "/", url.Values{
		"console": {"kvm"}, "novnc": {"1"}, "vmid": {strconv.Itoa(vm.VMID)}, "vmname": {vm.Name}, "node": {vm.Node}, "resize": {switchedOff}, "cmd": {""},
	}.Encode()
	return u.String()
}

type createRequest struct {
	Namespace            string                     `json:"namespace,omitempty"`
	Name                 string                     `json:"name"`
	Class                string                     `json:"class"`
	Version              string                     `json:"version"`
	ControlPlaneReplicas int32                      `json:"controlPlaneReplicas"`
	WorkerReplicas       int32                      `json:"workerReplicas"`
	WorkerAutoscaling    *poolAutoscaling           `json:"workerAutoscaling,omitempty"`
	Variables            map[string]json.RawMessage `json:"variables"`
	ControlPlaneTimeouts *provisioner.NodeTimeouts  `json:"controlPlaneTimeouts,omitempty"`
	WorkerTimeouts       *provisioner.NodeTimeouts  `json:"workerTimeouts,omitempty"`
	Pods                 []string                   `json:"pods,omitempty"`
	Services             []string                   `json:"services,omitempty"`
	BackupKey            map[string]string          `json:"backupKey,omitempty"`
	spec                 *clusterv1.Cluster
	brought              []string
}

type plannedCluster struct {
	class *clusterv1.ClusterClass
	c     *clusterv1.Cluster
	pool  string
	fresh bool
}

func markBrought(c *clusterv1.Cluster, names []string) {
	if len(names) > 0 {
		metav1.SetMetaDataAnnotation(&c.ObjectMeta, provisioner.BroughtSecretsAnnotation, strings.Join(names, ","))
	}
}

func (s *Server) prepareCreate(w http.ResponseWriter, r *http.Request, u user, req *createRequest) (plannedCluster, bool) {
	var none plannedCluster
	if msg := req.invalid(); msg != "" {
		writeError(w, http.StatusUnprocessableEntity, msg)
		return none, false
	}
	location := locationVariableOf(req.Variables)
	ctx, ok := s.onLocation(r.Context(), w, r, u, location)
	if !ok {
		return none, false
	}
	r = r.WithContext(ctx)
	if p := s.at(ctx, u); p.location != nil && p.location.NotReady() != "" {
		writeError(w, http.StatusConflict, capitalised(p.location.NotReady()))
		return none, false
	}
	fresh, ok := s.createNamespace(w, r, req, u)
	if !ok {
		return none, false
	}
	class, ok := s.createClass(w, r, u, req)
	if !ok {
		return none, false
	}
	if !ciliumNameFits(w, req, class) {
		return none, false
	}
	pool, err := s.poolOn(location, req.Namespace, req.Name)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "name: "+err.Error())
		return none, false
	}
	if !s.mayCreate(w, r, u, class, req) {
		return none, false
	}
	c := s.newCluster(u, req)
	if !s.specPoolsAllowed(w, r, u, class, req, c) {
		return none, false
	}
	if !s.machinesFit(w, r, u, class, c) {
		return none, false
	}
	return plannedCluster{class: class, c: c, pool: pool, fresh: fresh}, true
}

func (s *Server) createCluster(w http.ResponseWriter, r *http.Request, u user) {
	s.create(w, r, u, nil)
}

func (s *Server) create(w http.ResponseWriter, r *http.Request, u user, req *createRequest) {
	ctx, cancel := context.WithTimeout(r.Context(), createTimeout)
	defer cancel()
	ctx = context.WithValue(ctx, nodesReadKey{}, &nodesRead{})
	r = r.WithContext(ctx)
	if s.refuseCreate(w, r, u) {
		return
	}
	if req == nil {
		req = &createRequest{}
		if !readObjectJSON(w, r, req) {
			return
		}
	}
	planned, ok := s.prepareCreate(w, r, u, req)
	if !ok {
		return
	}
	c, pool, fresh := planned.c, planned.pool, planned.fresh
	dryRun := r.URL.Query().Get("dryRun") == metav1.DryRunAll
	if fresh && !dryRun && !s.makeNamespace(ctx, w, &u, c.Namespace) {
		return
	}
	key, ok := s.storeKeyAhead(w, r, u, req, pool, c)
	if !ok {
		return
	}
	if dryRun {
		markBrought(c, req.brought)
		s.checkCreate(w, r, u, c)
		return
	}
	s.writeCreate(w, r, u, req, pool, c, key)
}

func (s *Server) writeCreate(w http.ResponseWriter, r *http.Request, u user, req *createRequest, pool string, c *clusterv1.Cluster, key *corev1.Secret) {
	ctx := r.Context()
	warnCtx, warned := collectWarnings(ctx)
	if err := u.kube.Create(warnCtx, c); err != nil {
		s.dropKeyAhead(r, u, key)
		s.kubeError(w, r, err)
		return
	}
	s.ownKeyAhead(r, u, key, c)
	s.Log.InfoContext(ctx, "created cluster", "user", u.ticket.Username, "cluster", req.Namespace+"/"+req.Name, "class", req.Class, "version", req.Version)
	privs, err := s.Accounts.Privileges(ctx, u.ticket, pool)
	if err != nil {
		privs = pve.Privileges{}
	}
	writeJSON(w, http.StatusCreated, writtenCluster{s.view(c, pool, privs, u.namespaces), *warned})
}

func (s *Server) createNamespace(w http.ResponseWriter, r *http.Request, req *createRequest, u user) (bool, bool) {
	ctx := r.Context()
	made, _ := s.madeNamespaces(ctx, u.kube)
	switch {
	case req.Namespace == "":
		req.Namespace = u.namespaces[0]
	case slices.Contains(made, req.Namespace):
		return true, true
	case !u.namespaces.has(req.Namespace):
		why, err := s.newNamespaceRefusal(ctx, u.kube, req.Namespace)
		if err != nil {
			s.kubeError(w, r, err)
			return false, false
		}
		if why != "" {
			writeError(w, http.StatusUnprocessableEntity, "namespace: "+why)
			return false, false
		}
		return true, true
	}
	return false, true
}

func (s *Server) makeNamespace(ctx context.Context, w http.ResponseWriter, u *user, namespace string) bool {
	if err := s.requestNamespace(ctx, u.kube, namespace); err != nil {
		status := http.StatusBadGateway
		if errors.As(err, new(namespaceRefusedError)) {
			status = http.StatusUnprocessableEntity
		}
		writeError(w, status, "namespace: "+err.Error())
		return false
	}
	if !u.namespaces.has(namespace) {
		u.namespaces = append(slices.Clone(u.namespaces), namespace)
	}
	return true
}

func (req *createRequest) invalid() string {
	if !provisioner.ValidClusterName(req.Name) {
		return "name: " + provisioner.ClusterNameRule
	}
	dist, ok := distribution(req.Class)
	if !ok {
		return "distribution: choose RKE2, k3s, kubeadm or Talos"
	}
	if msg := provisioner.VersionRule(templates.Distribution(dist), req.Version); msg != "" {
		return msg
	}
	if !provisioner.ValidControlPlane(req.ControlPlaneReplicas) {
		return provisioner.ControlPlaneRule
	}
	if !provisioner.ValidWorkers(req.WorkerReplicas) {
		return provisioner.WorkersRule
	}
	if a := req.WorkerAutoscaling; a != nil && !a.valid() {
		return autoscalingCounts
	}
	for _, t := range []*provisioner.NodeTimeouts{req.ControlPlaneTimeouts, req.WorkerTimeouts} {
		if t != nil && t.Problem() != "" {
			return t.Problem()
		}
	}
	return ""
}

func (s *Server) createClass(w http.ResponseWriter, r *http.Request, u user, req *createRequest) (*clusterv1.ClusterClass, bool) {
	class := &clusterv1.ClusterClass{}
	if err := u.kube.Get(r.Context(), client.ObjectKey{Namespace: s.ClassNamespace, Name: req.Class}, class); err != nil {
		if apierrors.IsNotFound(err) {
			writeError(w, http.StatusUnprocessableEntity, "distribution: not installed on the management cluster")
			return nil, false
		}
		s.kubeError(w, r, err)
		return nil, false
	}
	defined := map[string]bool{}
	for i := range class.Spec.Variables {
		defined[class.Spec.Variables[i].Name] = true
	}
	for name := range req.Variables {
		if !defined[name] {
			writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf("cluster class %s has no setting %s", req.Class, name))
			return nil, false
		}
	}
	class, err := s.seenAt(r.Context(), class, locationVariableOf(req.Variables))
	if err != nil {
		s.kubeError(w, r, err)
		return nil, false
	}
	dist, _ := distribution(req.Class)
	version := req.Version
	var nodeOS templates.NodeOS
	if dist == string(templates.Talos) {
		if err := json.Unmarshal(req.Variables[provisioner.TalosVersionVariable], &version); err != nil {
			writeError(w, http.StatusUnprocessableEntity, "Talos version: choose a Talos release")
			return nil, false
		}
	} else {
		var err error
		if nodeOS, err = requestNodeOS(req.Variables[provisioner.NodeOSVariable], dist); err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return nil, false
		}
	}
	if missing := provisioner.MissingTemplate(class, dist, version, nodeOS); missing != "" {
		writeError(w, http.StatusConflict, missing)
		return nil, false
	}
	return class, true
}

func requestNodeOS(raw json.RawMessage, dist string) (templates.NodeOS, error) {
	o := templates.DefaultNodeOS
	if raw != nil {
		if err := json.Unmarshal(raw, &o); err != nil {
			return o, fmt.Errorf("node OS: %w", err)
		}
	}
	if _, _, err := templates.Available(o); err != nil {
		return o, fmt.Errorf("node OS: %w", err)
	}
	if o.FIPS {
		if err := templates.FIPSDistribution(templates.Distribution(dist)); err != nil {
			return o, fmt.Errorf("node OS: %w", err)
		}
	}
	return o, nil
}

func (s *Server) mayCreate(w http.ResponseWriter, r *http.Request, u user, class *clusterv1.ClusterClass, req *createRequest) bool {
	location := locationVariableOf(req.Variables)
	ctx, ok := s.onLocation(r.Context(), w, r, u, location)
	r = r.WithContext(ctx)
	if !ok || !s.require(w, r, u, s.poolsOf(location), privChange) {
		return false
	}
	if !s.mayUseStorage(w, r, u, class, req.Variables["storage"]) ||
		!s.mayUseClassStorages(w, r, u, class, req.Variables[provisioner.StorageClassesVariable]) ||
		!s.mayUseNetwork(w, r, u, class, req.Variables["network"]) ||
		!s.mayPlace(w, r, u, req.Variables[allowedNodesVariable], nil) ||
		!s.mayPlaceAutoscaler(w, r, u, req.Variables[autoscalerVariable], nil) {
		return false
	}
	if installsRancher(req.Variables["rancher"]) && !s.allowRancher(w, r, u, client.ObjectKey{Namespace: req.Namespace, Name: req.Name}) {
		return false
	}
	if !s.allowGitOps(w, r, u, s.workloadPoolPath(), req.Variables[gitopsVariable], nil) ||
		!s.allowBackupSources(w, r, u, req.Namespace, req.Variables["backups"], nil) ||
		!s.allowTargetKeys(w, r, u, nil, clusterWith(req.Variables, "backups", "etcdSnapshots")) {
		return false
	}
	raw, ok := req.Variables[oidcVariable]
	certs := req.Variables[certificatesVariable]
	if !ok && !sharesDNS01(certs) {
		return true
	}
	held, err := s.Accounts.Privileges(ctx, u.ticket, s.workloadPoolPath())
	if err != nil {
		s.proxmoxError(w, r, err)
		return false
	}
	if !checkSharedDNS01(w, u, s.workloadPoolPath(), held, certs, nil) {
		return false
	}
	return !ok || checkOIDC(w, u, class, s.workloadPoolPath(), held, raw, nil)
}

func (s *Server) mayUseClassStorages(w http.ResponseWriter, r *http.Request, u user, class *clusterv1.ClusterClass, raw json.RawMessage) bool {
	var classes []provisioner.StorageClassSpec
	if json.Unmarshal(raw, &classes) != nil {
		return true
	}
	for _, c := range classes {
		quoted, err := json.Marshal(c.Storage)
		if err != nil || !s.mayUseStorage(w, r, u, class, quoted) {
			return false
		}
	}
	return true
}

func (s *Server) mayUseStorage(w http.ResponseWriter, r *http.Request, u user, class *clusterv1.ClusterClass, raw json.RawMessage) bool {
	storage, ok := stringVariable(raw)
	if !ok {
		return true
	}
	p := s.at(r.Context(), u)
	allowed := classChoices(class, "storage")
	if p.location != nil {
		allowed = p.location.Spec.Storages
	}
	if (allowed != nil || p.location != nil) && !slices.Contains(allowed, storage) {
		writeError(w, http.StatusUnprocessableEntity, provisioner.StorageNotListed(storage, allowed))
		return false
	}
	if p.location != nil {
		return true
	}
	return s.require(w, r, u, storagePath(storage), privStorage)
}

func (s *Server) mayUseNetwork(w http.ResponseWriter, r *http.Request, u user, class *clusterv1.ClusterClass, raw json.RawMessage) bool {
	bridge, vlan, ok := networkVariable(raw)
	if !ok {
		return true
	}
	p := s.at(r.Context(), u)
	allowed := classChoices(class, "network", "bridge")
	if p.location != nil {
		allowed = p.location.Spec.Bridges
	}
	if (allowed != nil || p.location != nil) && !slices.Contains(allowed, bridge) {
		writeError(w, http.StatusUnprocessableEntity, "bridge: choose "+strings.Join(allowed, ", "))
		return false
	}
	network, err := p.accounts.Network(r.Context(), p.ticket, bridge)
	if err != nil {
		s.proxmoxError(w, r, err)
		return false
	}
	if vlan != "" && network.TagsTraffic() {
		writeError(w, http.StatusUnprocessableEntity, pve.VLANOnTaggedNetwork(bridge))
		return false
	}
	return p.location != nil || s.require(w, r, u, bridgePath(network.Zone, bridge, vlan), privBridge)
}

const allowedNodesVariable = "allowedNodes"

type nodesReadKey struct{}

type nodesRead struct {
	done  bool
	nodes []pve.Node
	err   error
}

func (s *Server) visibleNodes(r *http.Request, u user) ([]pve.Node, error) {
	read, ok := r.Context().Value(nodesReadKey{}).(*nodesRead)
	if !ok {
		read = &nodesRead{}
	}
	if !read.done {
		p := s.at(r.Context(), u)
		read.nodes, read.err = p.accounts.Nodes(r.Context(), p.ticket)
		read.done = true
		if read.err != nil {
			read.err = fmt.Errorf("listing the Proxmox VE nodes: %w", read.err)
		}
	}
	return slices.Clone(read.nodes), read.err
}

func (s *Server) mayPlace(w http.ResponseWriter, r *http.Request, u user, raw, kept json.RawMessage) bool {
	if raw == nil {
		return true
	}
	var old []string
	_ = json.Unmarshal(kept, &old)
	var nodes []string
	if json.Unmarshal(raw, &nodes) != nil {
		nodes = nil
	}
	var visible []pve.Node
	if len(nodes) > 0 {
		var err error
		if visible, err = s.visibleNodes(r, u); err != nil {
			s.proxmoxError(w, r, err)
			return false
		}
	}
	known := func(node string) bool {
		return slices.ContainsFunc(visible, func(n pve.Node) bool { return n.Node == node })
	}
	if msg := provisioner.AllowedNodesRefusal(nodes, old, known); msg != "" {
		writeError(w, http.StatusUnprocessableEntity, msg)
		return false
	}
	return true
}

func (s *Server) newCluster(u user, req *createRequest) *clusterv1.Cluster {
	c := &clusterv1.Cluster{
		Namespace:   req.Namespace,
		Name:        req.Name,
		Annotations: map[string]string{createdBy: u.ticket.Username},
		Spec: clusterv1.ClusterSpec{ClusterNetwork: clusterv1.ClusterNetwork{
			Pods:     clusterv1.NetworkRanges{CIDRBlocks: req.Pods},
			Services: clusterv1.NetworkRanges{CIDRBlocks: req.Services},
		}, Topology: clusterv1.Topology{
			ClassRef:     clusterv1.ClusterClassRef{Name: req.Class, Namespace: s.ClassNamespace},
			Version:      req.Version,
			ControlPlane: clusterv1.ControlPlaneTopology{Replicas: &req.ControlPlaneReplicas},
			Workers: clusterv1.WorkersTopology{MachineDeployments: []clusterv1.MachineDeploymentTopology{
				{Class: workerClass, Name: workerPool, Replicas: &req.WorkerReplicas},
			}},
		}},
	}
	if req.WorkerAutoscaling != nil {
		setAutoscaling(&c.Spec.Topology.Workers.MachineDeployments[0], req.WorkerAutoscaling, 0)
	}
	if t := req.ControlPlaneTimeouts; t != nil {
		t.SetOn(&c.Spec.Topology.ControlPlane.Deletion)
	}
	if t := req.WorkerTimeouts; t != nil {
		t.SetOnPool(&c.Spec.Topology.Workers.MachineDeployments[0].Deletion)
	}
	for _, name := range slices.Sorted(maps.Keys(req.Variables)) {
		c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, clusterv1.ClusterVariable{
			Name: name, Value: apiextensionsv1.JSON{Raw: req.Variables[name]},
		})
	}
	if req.spec != nil {
		keepSpec(c, req.spec)
	}
	return c
}

func (s *Server) allowRancher(w http.ResponseWriter, r *http.Request, u user, key client.ObjectKey) bool {
	if !s.require(w, r, u, s.workloadPoolPath(), privKubeconfig) {
		return false
	}
	var list clusterv1.ClusterList
	if err := u.kube.List(r.Context(), &list); err != nil {
		s.kubeError(w, r, err)
		return false
	}
	if rc := provisioner.RancherCluster(list.Items, s.ClassNamespace); rc != nil && client.ObjectKeyFromObject(rc) != key {
		writeError(w, http.StatusConflict, fmt.Sprintf("Rancher: cluster %s/%s already runs it. Only one cluster may", rc.Namespace, rc.Name))
		return false
	}
	return true
}

func stringVariable(raw json.RawMessage) (string, bool) {
	var v string
	if raw == nil || json.Unmarshal(raw, &v) != nil || v == "" {
		return "", false
	}
	return v, true
}

func networkVariable(raw json.RawMessage) (string, string, bool) {
	var v struct {
		Bridge string `json:"bridge"`
		VLAN   *int   `json:"vlan"`
	}
	if raw == nil || json.Unmarshal(raw, &v) != nil || v.Bridge == "" {
		return "", "", false
	}
	vlan := ""
	if v.VLAN != nil {
		vlan = strconv.Itoa(*v.VLAN)
	}
	return v.Bridge, vlan, true
}

const csiVariable = "csi"

const ccmVariable = "ccm"

func installsRancher(raw json.RawMessage) bool {
	var v struct {
		Install bool `json:"install"`
	}
	return raw != nil && json.Unmarshal(raw, &v) == nil && v.Install
}

type changeRequest struct {
	Version              *string                     `json:"version"`
	ControlPlaneReplicas *int32                      `json:"controlPlaneReplicas"`
	Paused               *bool                       `json:"paused"`
	WorkerPools          map[string]int32            `json:"workerPools"`
	Autoscaling          map[string]*poolAutoscaling `json:"autoscaling"`
	Pools                map[string]*poolChange      `json:"pools"`
	Variables            map[string]json.RawMessage  `json:"variables"`
	ControlPlaneTimeouts *provisioner.NodeTimeouts   `json:"controlPlaneTimeouts"`
	Confirm              string                      `json:"confirm,omitempty"`
}

type changed struct {
	req    changeRequest
	before *clusterv1.Cluster
	c      *clusterv1.Cluster
	access poolAccess
}

func (s *Server) writeChange(ctx context.Context, w http.ResponseWriter, r *http.Request, u user, write func(context.Context, *changed) error) (*changed, bool) {
	var req changeRequest
	if !readObjectJSON(w, r, &req) {
		return nil, false
	}
	var ch *changed
	answered := false
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var ok bool
		if ch, ok = s.prepareChange(w, r, u, &req); !ok {
			answered = true
			return nil
		}
		return write(ctx, ch)
	})
	switch {
	case answered:
		return nil, false
	case err != nil:
		s.kubeError(w, r, err)
		return nil, false
	}
	return ch, true
}

func (s *Server) prepareChange(w http.ResponseWriter, r *http.Request, u user, req *changeRequest) (*changed, bool) {
	c, access, ok := s.cluster(w, r, u, privChange)
	if !ok {
		return nil, false
	}
	if !c.DeletionTimestamp.IsZero() {
		writeError(w, http.StatusConflict, provisioner.ClusterBeingDeleted)
		return nil, false
	}
	if !unchangedSince(w, r, c) {
		return nil, false
	}
	if req.Paused != nil && !*req.Paused && provisioner.RestoreInProgress(c) {
		writeError(w, http.StatusConflict, provisioner.BusyRefusal(provisioner.RestoreRunning))
		return nil, false
	}
	if !onlyPauses(req) && (!onlyVersion(req) || !provisioner.UpgradeStuck(c)) && s.refuseWhileChanging(w, c) {
		return nil, false
	}
	before := c.DeepCopy()
	named := *req
	req = &named
	if msg := namePools(c, req); msg != "" {
		writeError(w, http.StatusUnprocessableEntity, msg)
		return nil, false
	}
	msg, err := applyAutoscaling(r.Context(), u.kube, c, req.Autoscaling)
	if err != nil {
		s.kubeError(w, r, err)
		return nil, false
	}
	if msg == "" {
		msg = applyTopology(c, req)
	}
	if msg == "" {
		msg = applyPools(c, req.Pools)
	}
	if msg == "" {
		msg = applyControlPlaneTimeouts(c, req.ControlPlaneTimeouts)
	}
	if msg != "" {
		writeError(w, http.StatusUnprocessableEntity, msg)
		return nil, false
	}
	if !s.applyVariables(w, r, u, c, access, req.Variables) {
		return nil, false
	}
	return &changed{req: *req, before: before, c: c, access: access}, true
}

const generationHeader = "X-Kubehenge-Generation"

const clusterChanged = "the cluster changed meanwhile. Reload and try again"

func unchangedSince(w http.ResponseWriter, r *http.Request, c *clusterv1.Cluster) bool {
	raw := r.Header.Get(generationHeader)
	if raw == "" {
		return true
	}
	generation, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, generationHeader+" is a number")
		return false
	}
	if generation != c.Generation {
		writeError(w, http.StatusPreconditionFailed, clusterChanged)
		return false
	}
	return true
}

type writtenCluster struct {
	clusterView

	Warnings []string `json:"warnings,omitempty"`
}

func (s *Server) changeCluster(w http.ResponseWriter, r *http.Request, u user) {
	var names, settings []string
	var values []valueChange
	ctx, warned := collectWarnings(r.Context())
	ch, ok := s.writeChange(ctx, w, r, u, func(ctx context.Context, ch *changed) error {
		if provisioner.SwitchesCISOff(ch.before, ch.c) && ch.req.Confirm != ch.c.Name {
			return apierrors.NewBadRequest(fmt.Sprintf("%s Confirm with the cluster's name, %q", provisioner.CISSwitchedOff, ch.c.Name))
		}
		changes, err := plannedOf(ctx, u, ch)
		if err != nil {
			return err
		}
		names, settings, values = names[:0], settings[:0], values[:0]
		for _, change := range changes {
			text, long := changeText(ch, change.Setting)
			names = append(names, camelWords(change.Setting))
			settings = append(settings, text)
			values = append(values, long...)
		}
		if len(changes) > 0 {
			from := ""
			if ch.before != nil && ch.before.Spec.Topology.Version != ch.c.Spec.Topology.Version {
				from = ch.before.Spec.Topology.Version
			}
			recordChange(ch.c, u.ticket.Username, from, s.now(), changes)
		}
		return u.kube.Update(ctx, ch.c)
	})
	if !ok {
		return
	}
	c, access := ch.c, ch.access
	kept, more := boundedValues(values)
	logged := withChangedValues(r.Context(), changedValuesOf{line: strings.Join(settings, ", "), changes: kept, more: more})
	s.Log.InfoContext(logged, "changed cluster", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name, detailSettings, strings.Join(names, ", "))
	writeJSON(w, http.StatusOK, writtenCluster{s.view(c, access.path, access.held, u.namespaces), *warned})
}

func changeText(ch *changed, setting string) (string, []valueChange) {
	name, count := camelWords(setting), ""
	before, after := ch.before.Spec.Topology, ch.c.Spec.Topology
	switch setting {
	case settingVersion:
		return fmt.Sprintf("%s %s to %s", name, before.Version, after.Version), nil
	case "controlPlaneReplicas":
		return fmt.Sprintf("%s %d to %d", name, ptr.Deref(before.ControlPlane.Replicas, 0), ptr.Deref(after.ControlPlane.Replicas, 0)), nil
	case settingWorkerPools, settingPools:
		if was, is := poolReplicas(&before), poolReplicas(&after); was != is {
			count = fmt.Sprintf("workers %d to %d", was, is)
			if setting == settingWorkerPools {
				return count, nil
			}
			if len(ch.req.WorkerPools) > 0 {
				count = ""
			}
		}
	}
	values, long := changedValues(sidesOf(ch.before, setting), sidesOf(ch.c, setting), setting == "nodeCustomisation")
	for i := range long {
		long[i].Name = strings.TrimSpace(name + " " + long[i].Name)
	}
	switch {
	case values != "":
		name += " " + values
	case count != "" && len(long) == 0:
		return count, nil
	}
	if count != "" {
		name = count + ", " + name
	}
	return name, long
}

var classReferences = []string{"clientSecret", "existingSecret", "secret", "tlsSecret"}

type sides struct{ raw, shown map[string]any }

func sidesOf(c *clusterv1.Cluster, setting string) sides {
	v := sides{raw: map[string]any{}, shown: map[string]any{}}
	leaves(v.raw, "", settingValue(c, setting))
	leaves(v.shown, "", shownSetting(setting, settingValue(c, setting)))
	return v
}

func shownSetting(key string, value any) any {
	switch v := value.(type) {
	case map[string]any:
		for k, x := range v {
			field := k
			if name, named := v["name"].(string); named && k == "value" {
				field = name
			}
			v[k] = shownSetting(field, x)
		}
	case []any:
		for i := range v {
			v[i] = shownSetting(key, v[i])
		}
	case string:
		if slices.Contains(classReferences, key) {
			return redact.Text(v)
		}
		return redact.Field(key, v)
	}
	return value
}

func settingValue(c *clusterv1.Cluster, setting string) any {
	var value any
	switch setting {
	case "paused":
		value = ptr.Deref(c.Spec.Paused, false)
	case "controlPlaneTimeouts":
		value = c.Spec.Topology.ControlPlane.Deletion
	case settingAutoscaling, settingWorkerPools, settingPools:
		pools := map[string]any{}
		for i := range c.Spec.Topology.Workers.MachineDeployments {
			md := &c.Spec.Topology.Workers.MachineDeployments[i]
			label := provisioner.PoolLabel(md.Name, provisioner.TopologyPools(c))
			if setting == settingAutoscaling {
				pools[label] = switchedOff
				if a := autoscalingOf(md.Metadata.Annotations); a != nil {
					pools[label] = fmt.Sprintf("%d-%d", a.Min, a.Max)
				}
				continue
			}
			pool := map[string]any{"": md.Deletion}
			for _, v := range md.Variables.Overrides {
				pool[v.Name] = json.RawMessage(v.Value.Raw)
			}
			pools[label] = pool
		}
		value = pools
	default:
		value = variableValue(c, setting)
	}
	var plain any
	raw, err := json.Marshal(value)
	if err != nil || json.Unmarshal(raw, &plain) != nil {
		return nil
	}
	return plain
}

func leaves(into map[string]any, path string, value any) {
	at := func(key string) string {
		if key == "enabled" {
			return path
		}
		return strings.TrimSpace(path + " " + camelWords(key))
	}
	switch v := value.(type) {
	case map[string]any:
		for key, x := range v {
			leaves(into, at(key), x)
		}
	case []any:
		plain := make([]string, 0, len(v))
		for i, x := range v {
			entry, ok := x.(map[string]any)
			if !ok {
				plain = append(plain, fmt.Sprint(x))
				continue
			}
			if key, named := entry["name"].(string); named {
				leaves(into, at(key), entry)
			} else if file, ok := entry["path"].(string); ok {
				leaves(into, strings.TrimSpace(path+" "+file), entry)
			} else {
				leaves(into, at(strconv.Itoa(i+1)), entry)
			}
		}
		if len(plain) > 0 {
			into[path] = strings.Join(plain, " ")
		}
	case nil:
	default:
		into[path] = v
	}
}

const (
	namedValues = 3
	longValue   = 60
	shownBytes  = 2000
	entryBytes  = 16 << 10
)

var userPassword = regexp.MustCompile(`[^\s/:@"']+:[^\s/@"']+@`)

type valueChange struct {
	Name string `json:"name"`
	Was  string `json:"was"`
	Is   string `json:"is"`
	Cut  bool   `json:"cut,omitempty"`
}

func boundedValues(values []valueChange) ([]valueChange, int) {
	size := 0
	for i, v := range values {
		size += len(v.Name) + len(v.Was) + len(v.Is)
		if size > entryBytes {
			return values[:i], len(values) - i
		}
	}
	return values, 0
}

func changedValues(was, is sides, apart bool) (string, []valueChange) {
	all := maps.Clone(was.raw)
	maps.Copy(all, is.raw)
	var texts []string
	var long []valueChange
	for _, path := range slices.Sorted(maps.Keys(all)) {
		a, b := was.raw[path], is.raw[path]
		if a == b {
			continue
		}
		from, to := valueText(a, was.shown[path], b), valueText(b, is.shown[path], a)
		switch {
		case from == "" || to == "" || from == to:
		case !apart && len(texts) < namedValues && short(from) && short(to):
			texts = append(texts, strings.TrimSpace(fmt.Sprintf("%s %s to %s", path, from, to)))
			continue
		default:
			long = append(long, cutChange(path, from, to))
		}
		texts = append(texts, strings.TrimSpace(path+" changed"))
	}
	if more := len(texts) - namedValues; more > 0 {
		texts = append(texts[:namedValues], fmt.Sprintf("%d more", more))
	}
	return strings.Join(texts, " and "), long
}

func short(text string) bool { return len(text) <= longValue && !strings.Contains(text, "\n") }

func cutChange(name, was, is string) valueChange {
	start := 0
	if max(len(was), len(is)) > shownBytes {
		same := 0
		for same < min(len(was), len(is)) && was[same] == is[same] {
			same++
		}
		start = max(strings.LastIndexByte(was[:same], '\n')+1, same-shownBytes/2)
	}
	part := func(s string) string {
		s = s[start:]
		return strings.ToValidUTF8(s[:min(len(s), shownBytes)], "")
	}
	c := valueChange{Name: name, Was: part(was), Is: part(is)}
	c.Cut = c.Was != was || c.Is != is
	return c
}

func valueText(value, shown, other any) string {
	switch v := value.(type) {
	case bool:
		if v {
			return "on"
		}
		return switchedOff
	case nil:
		if _, ok := other.(bool); ok {
			return switchedOff
		}
		return "none"
	}
	text := fmt.Sprint(shown)
	if text == redact.Mark || userPassword.MatchString(strings.ReplaceAll(text, ":"+redact.Mark+"@", "@")) {
		return ""
	}
	return cmp.Or(text, "none")
}

func poolReplicas(t *clusterv1.Topology) int32 {
	total := int32(0)
	for i := range t.Workers.MachineDeployments {
		total += ptr.Deref(t.Workers.MachineDeployments[i].Replicas, 0)
	}
	return total
}

func onlyPauses(req *changeRequest) bool {
	rest := *req
	rest.Paused = nil
	return reflect.DeepEqual(rest, changeRequest{})
}

func onlyVersion(req *changeRequest) bool {
	rest := *req
	rest.Version = nil
	return req.Version != nil && reflect.DeepEqual(rest, changeRequest{})
}

func applyTopology(c *clusterv1.Cluster, req *changeRequest) string {
	if req.Version != nil {
		if msg := checkUpgrade(c, *req.Version); msg != "" {
			return msg
		}
		c.Spec.Topology.Version = *req.Version
	}
	if req.ControlPlaneReplicas != nil {
		if !provisioner.ValidControlPlane(*req.ControlPlaneReplicas) {
			return provisioner.ControlPlaneRule
		}
		c.Spec.Topology.ControlPlane.Replicas = req.ControlPlaneReplicas
	}
	if req.Paused != nil {
		c.Spec.Paused = req.Paused
	}
	for name, n := range req.WorkerPools {
		if !provisioner.ValidWorkers(n) {
			return provisioner.WorkersRule + " in each pool"
		}
		if isAutoscaled(c, name) {
			return "pool " + provisioner.PoolLabel(name, provisioner.TopologyPools(c)) + " is autoscaled. Switch autoscaling off to set its workers"
		}
		if !setWorkerReplicas(c, name, n) {
			return noPool(c, name)
		}
	}
	return ""
}

func checkUpgrade(c *clusterv1.Cluster, version string) string {
	dist, _ := distribution(c.Spec.Topology.ClassRef.Name)
	if msg := provisioner.VersionRule(templates.Distribution(dist), version); msg != "" {
		return msg
	}
	return provisioner.VersionMoveRule(c, version)
}

func setWorkerReplicas(c *clusterv1.Cluster, name string, n int32) bool {
	found := false
	for i := range c.Spec.Topology.Workers.MachineDeployments {
		if md := &c.Spec.Topology.Workers.MachineDeployments[i]; md.Name == name {
			md.Replicas, found = &n, true
		}
	}
	return found
}

func (s *Server) applyVariables(w http.ResponseWriter, r *http.Request, u user, c *clusterv1.Cluster, access poolAccess, vars map[string]json.RawMessage) bool {
	before := c.DeepCopy()
	for name, value := range vars {
		if provisioner.VariableFixed(name) || !changeableVariables[name] {
			writeError(w, http.StatusUnprocessableEntity, provisioner.FixedVariableRefusal(name))
			return false
		}
		if !s.allowVariable(w, r, u, c, access, name, value) {
			return false
		}
		setVariable(c, name, value)
	}
	return s.allowTargetKeys(w, r, u, before, c)
}

func (s *Server) allowTargetKeys(w http.ResponseWriter, r *http.Request, u user, old, c *clusterv1.Cluster) bool {
	targets, err := provisioner.NewTargetKeys(old, c)
	return err != nil || len(targets) == 0 || s.require(w, r, u, "/", setupPrivileges...)
}

func clusterWith(vars map[string]json.RawMessage, names ...string) *clusterv1.Cluster {
	c := &clusterv1.Cluster{}
	for _, name := range names {
		if v := vars[name]; v != nil {
			setVariable(c, name, v)
		}
	}
	return c
}

func (s *Server) allowVariable(w http.ResponseWriter, r *http.Request, u user, c *clusterv1.Cluster, access poolAccess, name string, value json.RawMessage) bool {
	old := variableValue(c, name)
	switch name {
	case "rancher":
		return !installsRancher(value) || installsRancher(old) || s.allowRancher(w, r, u, client.ObjectKeyFromObject(c))
	case "backups":
		return s.allowBackupSources(w, r, u, c.Namespace, value, old)
	case oidcVariable:
		return sameJSON(old, value) || s.allowOIDC(w, r, u, c, access, value, old)
	case gitopsVariable:
		return s.allowGitOps(w, r, u, access.path, value, old)
	case allowedNodesVariable:
		return string(value) == jsonNull || sameJSON(old, value) || s.mayPlace(w, r, u, value, old)
	case certificatesVariable:
		return checkSharedDNS01(w, u, access.path, access.held, value, old)
	case autoscalerVariable:
		return s.mayPlaceAutoscaler(w, r, u, value, old)
	case provisioner.NodeOSVariable:
		return sameJSON(old, value) || s.allowNodeOS(w, r, u, c, value)
	}
	return true
}

func (s *Server) allowNodeOS(w http.ResponseWriter, r *http.Request, u user, c *clusterv1.Cluster, value json.RawMessage) bool {
	dist, _ := distribution(c.Spec.Topology.ClassRef.Name)
	if dist == string(templates.Talos) {
		writeError(w, http.StatusUnprocessableEntity, "node OS: Talos nodes run Talos")
		return false
	}
	nodeOS, err := requestNodeOS(value, dist)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return false
	}
	class := &clusterv1.ClusterClass{}
	if err = u.kube.Get(r.Context(), client.ObjectKey{Namespace: s.ClassNamespace, Name: c.Spec.Topology.ClassRef.Name}, class); err != nil {
		s.kubeError(w, r, err)
		return false
	}
	location, err := provisioner.LocationOf(c)
	if err == nil {
		class, err = s.seenAt(r.Context(), class, location)
	}
	if err != nil {
		s.kubeError(w, r, err)
		return false
	}
	if missing := provisioner.MissingTemplate(class, dist, c.Spec.Topology.Version, nodeOS); missing != "" {
		writeError(w, http.StatusConflict, missing)
		return false
	}
	return true
}

func variableValue(c *clusterv1.Cluster, name string) json.RawMessage {
	var value json.RawMessage
	for i := range c.Spec.Topology.Variables {
		if cv := &c.Spec.Topology.Variables[i]; cv.Name == name {
			value = cv.Value.Raw
		}
	}
	return value
}

func (s *Server) allowOIDC(w http.ResponseWriter, r *http.Request, u user, c *clusterv1.Cluster, access poolAccess, value, old json.RawMessage) bool {
	class := &clusterv1.ClusterClass{}
	if err := u.kube.Get(r.Context(), client.ObjectKey{Namespace: s.ClassNamespace, Name: c.Spec.Topology.ClassRef.Name}, class); err != nil {
		s.kubeError(w, r, err)
		return false
	}
	return checkOIDC(w, u, class, access.path, access.held, value, old)
}

func setVariable(c *clusterv1.Cluster, name string, value json.RawMessage) {
	vars := c.Spec.Topology.Variables[:0:0]
	for _, cv := range c.Spec.Topology.Variables {
		if cv.Name != name {
			vars = append(vars, cv)
		}
	}
	if string(value) != jsonNull {
		vars = append(vars, clusterv1.ClusterVariable{Name: name, Value: apiextensionsv1.JSON{Raw: value}})
	}
	c.Spec.Topology.Variables = vars
}

type confirmRequest struct {
	Confirm             string `json:"confirm"`
	DeleteEtcdSnapshots bool   `json:"deleteEtcdSnapshots,omitempty"`
}

func confirmed(w http.ResponseWriter, c *clusterv1.Cluster, typed string) bool {
	if typed != c.Name {
		writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf("confirm with the cluster's name, %q", c.Name))
		return false
	}
	return true
}

func (s *Server) deleteCluster(w http.ResponseWriter, r *http.Request, u user) {
	c, ok := s.liveCluster(w, r, u, privChange)
	if !ok {
		return
	}
	if s.refuseWhileChanging(w, c) {
		return
	}
	var req confirmRequest
	if !readJSON(w, r, &req) || !confirmed(w, c, req.Confirm) {
		return
	}
	var deleting bool
	var busy string
	var added []string
	ctx := r.Context()
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		fresh := &clusterv1.Cluster{}
		if err := u.kube.Get(ctx, client.ObjectKeyFromObject(c), fresh); err != nil {
			return err //nolint:wrapcheck // kubeError answers as the API server did
		}
		if fresh.UID != c.UID {
			return apierrors.NewConflict(clusterv1.GroupVersion.WithResource("clusters").GroupResource(), c.Name, errors.New("the cluster was made again"))
		}
		if deleting = !fresh.DeletionTimestamp.IsZero(); deleting {
			return nil
		}
		if busy = provisioner.Busy(fresh); busy != "" {
			return nil
		}
		allow := client.MergeFromWithOptions(fresh.DeepCopy(), client.MergeFromWithOptimisticLock{})
		added = liftDeletionGuard(fresh, deletionAnnotations(u.ticket.Username, &req))
		return u.kube.Patch(ctx, fresh, allow)
	})
	switch {
	case apierrors.IsNotFound(err):
		w.WriteHeader(http.StatusAccepted)
		return
	case err != nil:
		s.kubeError(w, r, err)
		return
	case deleting:
		writeError(w, http.StatusConflict, block{Why: beingDeleted}.refusal())
		return
	case busy != "":
		writeError(w, http.StatusConflict, provisioner.BusyRefusal(busy))
		return
	}
	if err := u.kube.Delete(r.Context(), c, client.PropagationPolicy(metav1.DeletePropagationBackground), client.Preconditions{UID: &c.UID}); err != nil && !apierrors.IsNotFound(err) {
		s.withdrawDeletion(ctx, u, c, added)
		s.kubeError(w, r, err)
		return
	}
	s.resumeDeleted(context.WithoutCancel(ctx), u, c)
	s.Log.InfoContext(r.Context(), "deleted cluster", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name)
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) resumeDeleted(ctx context.Context, u user, c *clusterv1.Cluster) {
	fresh := &clusterv1.Cluster{}
	err := u.kube.Get(ctx, client.ObjectKeyFromObject(c), fresh)
	if err == nil && fresh.UID == c.UID && annotations.IsPaused(fresh, fresh) {
		patch := fmt.Appendf(nil, `{"metadata":{"uid":%q,"annotations":{%q:null}},"spec":{"paused":null}}`, c.UID, clusterv1.PausedAnnotation)
		err = u.kube.Patch(ctx, fresh, client.RawPatch(types.MergePatchType, patch))
	}
	if err != nil && !apierrors.IsNotFound(err) {
		s.Log.ErrorContext(ctx, "resuming a deleted cluster", "cluster", c.Namespace+"/"+c.Name, "error", err)
	}
}

func deletionAnnotations(username string, req *confirmRequest) map[string]string {
	set := map[string]string{provisioner.AllowDeletionAnnotation: username}
	if req.DeleteEtcdSnapshots {
		set[provisioner.DeleteEtcdSnapshotsAnnotation] = "true"
	}
	return set
}

func liftDeletionGuard(c *clusterv1.Cluster, set map[string]string) []string {
	var added []string
	for key, value := range set {
		if _, had := c.Annotations[key]; !had {
			added = append(added, key)
		}
		metav1.SetMetaDataAnnotation(&c.ObjectMeta, key, value)
	}
	return added
}

func (s *Server) withdrawDeletion(ctx context.Context, u user, c *clusterv1.Cluster, added []string) {
	if len(added) == 0 {
		return
	}
	was := c.DeepCopy()
	for _, key := range added {
		metav1.SetMetaDataAnnotation(&was.ObjectMeta, key, "")
	}
	if err := u.kube.Patch(ctx, c.DeepCopy(), client.MergeFrom(was)); err != nil && !apierrors.IsNotFound(err) {
		s.Log.ErrorContext(ctx, "taking the deletion annotation off a cluster whose delete was refused", "cluster", c.Namespace+"/"+c.Name, "error", err)
	}
}

func (s *Server) kubeconfig(w http.ResponseWriter, r *http.Request, u user) {
	c, _, ok := s.cluster(w, r, u, privKubeconfig)
	if !ok {
		return
	}
	secret := &corev1.Secret{}
	if err := u.kube.Get(r.Context(), client.ObjectKey{Namespace: c.Namespace, Name: c.Name + "-kubeconfig"}, secret); err != nil {
		if apierrors.IsNotFound(err) {
			writeError(w, http.StatusConflict, "the cluster is not ready yet")
			return
		}
		s.kubeError(w, r, err)
		return
	}
	s.Log.InfoContext(r.Context(), "handed out kubeconfig", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name)
	w.Header().Set("Content-Type", "application/yaml")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", c.Name+".kubeconfig"))
	_, _ = w.Write(secret.Data["value"])
}

func (s *Server) talosconfig(w http.ResponseWriter, r *http.Request, u user) {
	c, _, ok := s.cluster(w, r, u, privKubeconfig)
	if !ok {
		return
	}
	if dist, _ := distribution(c.Spec.Topology.ClassRef.Name); dist != string(templates.Talos) {
		writeError(w, http.StatusNotFound, "only a Talos cluster has a talosconfig")
		return
	}
	secret := &corev1.Secret{}
	if err := u.kube.Get(r.Context(), client.ObjectKey{Namespace: c.Namespace, Name: provisioner.TalosconfigSecret(c.Name)}, secret); err != nil {
		if apierrors.IsNotFound(err) {
			writeError(w, http.StatusConflict, "the cluster has no talosconfig yet")
			return
		}
		s.kubeError(w, r, err)
		return
	}
	s.Log.InfoContext(r.Context(), "handed out talosconfig", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name)
	w.Header().Set("Content-Type", "application/yaml")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", c.Name+".talosconfig"))
	_, _ = w.Write(secret.Data[provisioner.TalosconfigKey])
}

func (s *Server) retryTalosUpgrade(w http.ResponseWriter, r *http.Request, u user) {
	c, ok := s.liveCluster(w, r, u, privChange)
	if !ok {
		return
	}
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:null}}}`, provisioner.TalosUpgradeFailedAnnotation)
	if err := u.kube.Patch(r.Context(), c, client.RawPatch(types.MergePatchType, patch)); err != nil {
		s.kubeError(w, r, err)
		return
	}
	s.Log.InfoContext(r.Context(), "Talos upgrade tried again", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name)
	w.WriteHeader(http.StatusNoContent)
}

func addonChangesOf(c *clusterv1.Cluster) *provisioner.AddonChangesStatus {
	raw, ok := c.Annotations[provisioner.AddonChangesAnnotation]
	if !ok {
		return nil
	}
	var status provisioner.AddonChangesStatus
	if err := json.Unmarshal([]byte(raw), &status); err != nil || len(status.Changes) == 0 {
		return nil
	}
	return &status
}

func (s *Server) applyAddonChanges(w http.ResponseWriter, r *http.Request, u user) {
	c, ok := s.liveCluster(w, r, u, privChange)
	if !ok {
		return
	}
	if s.refuseWhileChanging(w, c) {
		return
	}
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:%q}}}`, provisioner.ApplyAddonChangesAnnotation, s.now().UTC().Format(time.RFC3339))
	if err := u.kube.Patch(r.Context(), c, client.RawPatch(types.MergePatchType, patch)); err != nil {
		s.kubeError(w, r, err)
		return
	}
	s.Log.InfoContext(r.Context(), "add-on changes applied now", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name)
	w.WriteHeader(http.StatusAccepted)
}

func (s *Server) kubeError(w http.ResponseWriter, r *http.Request, err error) {
	var status apierrors.APIStatus
	switch {
	case apierrors.IsNotFound(err):
		writeError(w, http.StatusNotFound, "not found")
	case apierrors.IsAlreadyExists(err):
		writeError(w, http.StatusConflict, "a cluster of that name exists")
	case apierrors.IsConflict(err):
		writeError(w, http.StatusConflict, clusterChanged)
	case apierrors.IsInvalid(err) || apierrors.IsBadRequest(err):
		_ = errors.As(err, &status)
		writeError(w, http.StatusUnprocessableEntity, status.Status().Message)
	default:
		s.Log.ErrorContext(r.Context(), "management cluster request failed", "error", err)
		writeError(w, http.StatusBadGateway, kubeCause(err))
	}
}
