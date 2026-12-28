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

// The privileges on a cluster's pool, as Proxmox VE uses them for VMs: seeing it, changing it
// (create, scale, upgrade, add-ons, delete), taking its admin kubeconfig, and opening its VMs'
// consoles and rebooting them.
const (
	privSee        = "VM.Audit"
	privChange     = "VM.Allocate"
	privKubeconfig = "Sys.Modify"
	privConsole    = "VM.Console"
	privPower      = "VM.PowerMgmt"
	// privPoolAudit lets Proxmox VE list a pool's guests. Without it a cluster's VMs, nodes and
	// console links do not show.
	privPoolAudit = "Pool.Audit"
)

// createdBy records which Proxmox VE user created a cluster through the interface.
const createdBy = "kubehenge.dev/created-by"

// workerClass is the class of every worker pool, and workerPool names the one clusters created
// here start with.
const (
	workerClass = "worker"
	workerPool  = provisioner.DefaultPool
)

// The variables that size machines: the control planes', and the workers' of every pool that does
// not set its own.
const (
	controlPlaneMachineVariable = "controlPlaneMachine"
	workerMachineVariable       = "workerMachine"
	// workerNodesVariable holds the labels and taints of the workers, as the cluster's default and
	// as a pool's own.
	workerNodesVariable = "workerNodes"
	// cisVariable hardens the cluster to the CIS benchmark.
	cisVariable = "cis"
)

// Variables a cluster may change after creation. The others describe where its VMs live.
var changeableVariables = map[string]bool{
	"headlamp": true, "monitoring": true, "logs": true, "backups": true, "rancher": true, "podSecurity": true, "istio": true, meshVariable: true, "loadBalancer": true, "upgrades": true, oidcVariable: true, allowedNodesVariable: true, "proxmoxHA": true, provisioner.HostOutageGraceVariable: true, csiVariable: true, ccmVariable: true,
	certificatesVariable: true, gitopsVariable: true, autoscalerVariable: true, egressVariable: true, "namespaceLabels": true,
	etcdVariable: true,
	// A new snapshot schedule or target is read at the next one. A new VM ID range replaces the nodes, one at a time.
	"etcdSnapshots": true, "vmIDRange": true,
	// A new firewall or new security groups reach the running nodes' VM firewalls in place.
	provisioner.SecurityGroupsVariable: true, provisioner.FirewallVariable: true,
	// A new node OS rolls every node onto its template, as a node image refresh does. A new size
	// rolls the machines it sizes. New labels or taints roll the workers, and CIS hardening switched
	// on rolls every node (the class refuses it switched off).
	provisioner.NodeOSVariable: true, controlPlaneMachineVariable: true, workerMachineVariable: true, workerNodesVariable: true,
	cisVariable: true,
	// Files, commands, arguments and audit settings reach the nodes' bootstrap, so a change replaces
	// every node it reaches.
	provisioner.NodeCustomisationVariable: true,
	// A registry mirror, a trusted authority or a release mirror is in the nodes' boot script, so a
	// change replaces every node, one at a time.
	"registryMirrors": true, "trustedCAs": true, releaseMirrorVariable: true,
}

// autoUpgraded is where Kubehenge's controller records the last automatic upgrade.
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
	Name         string             `json:"name"`
	Distribution string             `json:"distribution"`
	Variables    []classVariable    `json:"variables"`
	Annotations  map[string]string  `json:"annotations,omitempty"`
	Versions     *regexpDescription `json:"versionFormat"`
	// NoTemplate says why no cluster of the class on the default node OS can be built yet.
	NoTemplate string `json:"noTemplate,omitempty"`
	// NodeOSes are the operating systems the class's nodes may run, but for Talos's.
	NodeOSes []nodeOSChoice `json:"nodeOSes,omitempty"`
	// ControlPlaneTimeouts and WorkerTimeouts are the waits the class gives a node's drain, volume
	// detach and Node deletion when a machine is removed, where a cluster sets none of its own.
	ControlPlaneTimeouts provisioner.NodeTimeouts `json:"controlPlaneTimeouts"`
	WorkerTimeouts       provisioner.NodeTimeouts `json:"workerTimeouts"`
	// ReleaseMirror is the management cluster's release mirror, which the class's nodes download
	// from unless a cluster names its own. Empty for GitHub, or for a class without the variable.
	ReleaseMirror string `json:"releaseMirror,omitempty"`
	// SearchDomains and RegistryMirrors are the appliance's site settings, which a new cluster starts
	// from. SiteCA says the nodes of a cluster that sets no trustedCAs trust the site CA.
	SearchDomains   []string     `json:"searchDomains,omitempty"`
	RegistryMirrors []siteMirror `json:"registryMirrors,omitempty"`
	SiteCA          bool         `json:"siteCA,omitempty"`
	// Blocked says that no cluster of the class can be created now (templateBlock).
	Blocked map[string]block `json:"blocked,omitempty"`
}

// siteMirror is a registry mirror of the appliance's settings, as a cluster's registryMirrors variable holds it.
type siteMirror struct {
	Registry  string   `json:"registry"`
	Endpoints []string `json:"endpoints"`
}

// releaseMirrorVariable is the variable of a cluster's own release mirror.
const releaseMirrorVariable = "releaseMirror"

// siteTimeZoneAnnotation on a class names the site time zone.
const siteTimeZoneAnnotation = "kubehenge.dev/time-zone"

// nodeOSChoice is a node OS a cluster may run, and why none can be built on it yet.
type nodeOSChoice struct {
	templates.NodeOSInfo

	NoTemplate string `json:"noTemplate,omitempty"`
}

// nodeOSChoices are the node OSes of every family, those not released yet among them, so that the
// wizard can say why they cannot be chosen. FIPS mode is among them only for a distribution that
// has it.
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
	Name     string                          `json:"name"`
	Required bool                            `json:"required"`
	Schema   apiextensionsv1.JSONSchemaProps `json:"schema"`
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
			v := s.classView(r.Context(), c, dist)
			if created.Why != "" {
				v.Blocked = map[string]block{actionCreate: created}
			}
			views = append(views, v)
		}
	}
	slices.SortFunc(views, func(a, b classView) int { return strings.Compare(a.Name, b.Name) })
	writeJSON(w, http.StatusOK, views)
}

func (s *Server) classView(ctx context.Context, c *clusterv1.ClusterClass, dist string) classView {
	v := classView{
		Name: c.Name, Distribution: dist, Variables: []classVariable{}, Versions: &regexpDescription{Pattern: provisioner.VersionFormats[templates.Distribution(dist)].String()},
		NoTemplate: provisioner.MissingTemplate(c, dist, "", templates.DefaultNodeOS), NodeOSes: nodeOSChoices(c, dist),
		ControlPlaneTimeouts: classControlPlaneTimeouts(c), WorkerTimeouts: classWorkerTimeouts(c),
	}
	for i := range c.Spec.Variables {
		cv := &c.Spec.Variables[i]
		var schema apiextensionsv1.JSONSchemaProps
		raw, err := json.Marshal(cv.Schema.OpenAPIV3Schema)
		if err == nil {
			err = json.Unmarshal(raw, &schema)
		}
		if err != nil {
			s.Log.ErrorContext(ctx, "class variable schema", "class", c.Name, "variable", cv.Name, "error", err)
			continue
		}
		v.Variables = append(v.Variables, classVariable{Name: cv.Name, Required: cv.Required != nil && *cv.Required, Schema: schema})
		if cv.Name == releaseMirrorVariable {
			v.ReleaseMirror = s.PinChecks.DefaultMirror().URL
		}
	}
	s.siteDefaults(&v)
	if why := noUsableTemplate(&v); why != "" {
		v.Blocked = map[string]block{actionCreate: {Why: why, Link: "/administration/templates"}}
	}
	for k, val := range c.Annotations {
		// A site time zone the controller cannot read leaves schedules in UTC, so the interface is not
		// given it either.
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

// noUsableTemplate is why no cluster of a class can be built yet: none of the node OSes it offers, or
// the class itself, has a VM template. It is empty when one has.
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

// siteDefaults gives the class view the appliance's search domains, and the registry mirrors and site
// CA where the class has the variables that take them.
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

// distribution is the distribution one of Kubehenge's classes builds, by its name.
func distribution(class string) (string, bool) {
	d, ok := strings.CutPrefix(class, provisioner.ClassPrefix)
	if !ok || provisioner.VersionFormats[templates.Distribution(d)] == nil {
		return "", false
	}
	return d, true
}

type clusterView struct {
	Namespace    string `json:"namespace"`
	Name         string `json:"name"`
	Class        string `json:"class"`
	Distribution string `json:"distribution"`
	Version      string `json:"version"`
	// Running is the version the cluster runs now, while it upgrades to Version.
	Running      string    `json:"running,omitempty"`
	Created      time.Time `json:"created"`
	CreatedBy    string    `json:"createdBy,omitempty"`
	AutoUpgraded string    `json:"autoUpgraded,omitempty"`
	Deleting     bool      `json:"deleting"`
	// AssistantsReadOnly is whether assistants only read the cluster.
	AssistantsReadOnly bool `json:"assistantsReadOnly"`
	// Paused is whether Cluster API has stopped reconciling the cluster, so that nothing upgrades,
	// renews certificates or replaces machines.
	Paused       bool                       `json:"paused"`
	Phase        string                     `json:"phase"`
	Available    bool                       `json:"available"`
	Conditions   []conditionView            `json:"conditions"`
	Endpoint     string                     `json:"endpoint,omitempty"`
	Pods         []string                   `json:"pods,omitempty"`
	Services     []string                   `json:"services,omitempty"`
	ControlPlane replicasView               `json:"controlPlane"`
	Workers      replicasView               `json:"workers"`
	WorkerPools  []workerPoolView           `json:"workerPools"`
	Variables    map[string]json.RawMessage `json:"variables"`
	Pool         string                     `json:"pool"`
	Allowed      allowedView                `json:"allowed"`
	// Blocked are the actions that cannot start now, each with why (clusterBlocks).
	Blocked  map[string]block `json:"blocked,omitempty"`
	Machines []machineView    `json:"machines,omitempty"`
	// Silenced is set while the cluster is silenced as a whole.
	Silenced *silenceView `json:"silenced,omitempty"`
	// Changing tells a change run is under way, which a silence may last for.
	Changing bool `json:"changing,omitempty"`
	// Hosts are the Proxmox VE nodes the cluster's VMs run on now, for the fleet list.
	Hosts []string `json:"hosts,omitempty"`
	// Usage is what the cluster's VMs use, absent where Proxmox VE does not tell.
	Usage *usageView `json:"usage,omitempty"`
	// VolumeNodes are the Proxmox VE nodes that hold the cluster's volumes on storage local to each
	// node, each of which needs a worker for its volumes' pods to start.
	VolumeNodes []string `json:"volumeNodes,omitempty"`
	// ControlPlaneTimeouts are the control planes' own waits for a removed machine's node, where
	// they do not take the class's.
	ControlPlaneTimeouts provisioner.NodeTimeouts `json:"controlPlaneTimeouts"`
	// ControllerError is the error Kubehenge's controller last met reconciling the cluster, until
	// a reconcile succeeds, from the Cluster's own condition, which kubectl shows the same.
	ControllerError string `json:"controllerError,omitempty"`
	// Stalled is the worst the cluster's machines report while they have stopped coming, from
	// the Cluster's own condition.
	Stalled string `json:"stalled,omitempty"`
	// Headlamp names the cluster in the shared Headlamp, which offers the interface's namespace.
	Headlamp string `json:"headlamp,omitempty"`
	// WebInterfaces are the add-ons' web interfaces served at a host name.
	WebInterfaces []webLink `json:"webInterfaces,omitempty"`
	// Mesh is how each peer stands that the cluster lists for Cluster Mesh, while it is on.
	Mesh []provisioner.MeshPeer `json:"mesh,omitempty"`
	// NodeImage is which template builds the nodes run and when they next move, but for Talos.
	NodeImage *nodeImageView `json:"nodeImage,omitempty"`
	// NodeOS is what the nodes run, but for Talos.
	NodeOS *templates.NodeOSInfo `json:"nodeOS,omitempty"`
	// GitOps is the deploy key and the repository host's keys the controller made for the cluster.
	GitOps *gitOpsView `json:"gitops,omitempty"`
	// Talos is how a Talos cluster's nodes stand with its Talos release.
	Talos *talosView `json:"talos,omitempty"`
	// AddonChanges are the add-on changes that wait for the cluster's upgrade window.
	AddonChanges *provisioner.AddonChangesStatus `json:"addonChanges,omitempty"`
	// Etcd is what the controller last read of the cluster's etcd members.
	Etcd *etcdView `json:"etcd,omitempty"`
	// Generation counts the changes to the cluster's spec. A change made against it carries it back
	// (generationHeader).
	Generation int64 `json:"generation"`
	// Recovery is the last recovery of the control plane from a stalled roll, or the one running.
	Recovery *provisioner.EtcdRestoreStatus `json:"recovery,omitempty"`
	// Deletion is what the cluster's deletion waits on, while it is being deleted, since DeletedAt.
	Deletion  *provisioner.DeletionStatus `json:"deletion,omitempty"`
	DeletedAt *metav1.Time                `json:"deletedAt,omitempty"`
}

// talosView is how a Talos cluster's nodes are upgraded in place to its Talos release.
type talosView struct {
	// Version is the release the nodes are upgraded to.
	Version string `json:"version"`
	// Image is the release new machines boot first, before their upgrade.
	Image string `json:"image,omitempty"`
	// Upgrading names the node being upgraded and to which release, Upgraded the last that was,
	// Failed the one that failed and why, which holds the rest until it is tried again.
	Upgrading string `json:"upgrading,omitempty"`
	Upgraded  string `json:"upgraded,omitempty"`
	Failed    string `json:"failed,omitempty"`
	// Waiting says why the next control-plane node waits: its reboot would cost etcd its quorum.
	Waiting string `json:"waiting,omitempty"`
	// Held says what holds the node under way before its reboot: pods a disruption budget keeps,
	// or StatefulSets short of ready replicas.
	Held string `json:"held,omitempty"`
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

// controllerError is the error Kubehenge's controller reports on a cluster, or "".
func controllerError(c *clusterv1.Cluster) string {
	if cond := meta.FindStatusCondition(c.Status.Conditions, provisioner.KubehengeReadyCondition); cond != nil && cond.Status == metav1.ConditionFalse {
		return cond.Message
	}
	return ""
}

// stalled is what the controller reports of a cluster whose machines stopped coming, or "".
func stalled(c *clusterv1.Cluster) string {
	if cond := meta.FindStatusCondition(c.Status.Conditions, provisioner.MachinesStalledCondition); cond != nil && cond.Status == metav1.ConditionTrue {
		return cond.Message
	}
	return ""
}

type conditionView struct {
	Type    string    `json:"type"`
	Status  string    `json:"status"`
	Reason  string    `json:"reason,omitempty"`
	Message string    `json:"message,omitempty"`
	Since   time.Time `json:"since"`
	// Expected tells a change under way explains it, so it is no fault.
	Expected bool `json:"expected,omitempty"`
}

type replicasView struct {
	Desired   int32 `json:"desired"`
	Ready     int32 `json:"ready"`
	Available int32 `json:"available"`
	UpToDate  int32 `json:"upToDate"`
}

type workerPoolView struct {
	Name string `json:"name"`
	// Label is the name the interface shows, such as Workers for the default pool.
	Label    string `json:"label"`
	Class    string `json:"class"`
	Replicas int32  `json:"replicas"`
	// Autoscaling is set for a pool the cluster autoscaler sizes, whose replicas are then the
	// workers its MachineDeployment asks for at the moment.
	Autoscaling *poolAutoscaling `json:"autoscaling,omitempty"`
	// Machine is the pool's own size, where it does not take the cluster's workerMachine.
	Machine json.RawMessage `json:"machine,omitempty"`
	// Timeouts are the pool's own waits for a removed machine's node, where it does not take the
	// class's.
	Timeouts provisioner.NodeTimeouts `json:"timeouts"`
	// Nodes is the pool's own labels and taints, where it does not take the cluster's workerNodes.
	Nodes json.RawMessage `json:"nodes,omitempty"`
}

type allowedView struct {
	Change     bool `json:"change"`
	Kubeconfig bool `json:"kubeconfig"`
}

// A machine's role: a control plane's, or a worker's for every other one.
const (
	controlPlaneRole = "control-plane"
	workerRole       = "worker"
)

type machineView struct {
	State string `json:"state"`
	Name  string `json:"name"`
	// Blocked holds the actions on the machine that cannot start now, each with its reason.
	Blocked map[string]block `json:"blocked,omitempty"`
	// Silenced is set while the machine's node is silenced, by itself or with its cluster.
	Silenced *silenceView `json:"silenced,omitempty"`
	Node     string       `json:"node,omitempty"`
	// ProxmoxNode is the Proxmox VE node its VM runs on, where the user may see the VM.
	ProxmoxNode string `json:"proxmoxNode,omitempty"`
	// VM is the state Proxmox VE gives the VM (running, stopped), where the user may see it.
	VM   string `json:"vm,omitempty"`
	VMID int    `json:"vmid,omitempty"`
	Role string `json:"role"`
	// Pool is the worker pool a worker belongs to.
	Pool    string `json:"pool,omitempty"`
	Version string `json:"version,omitempty"`
	// Talos is the Talos release a Talos cluster's node runs, as its kubelet reports it.
	Talos string `json:"talos,omitempty"`
	Phase string `json:"phase"`
	Ready bool   `json:"ready"`
	// Waiting is what keeps a machine that is not ready from it, as Cluster API sums it up.
	Waiting string `json:"waiting,omitempty"`
	// Replacing is set while the machine is marked for its health check to replace.
	Replacing bool `json:"replacing,omitempty"`
	// Held says why Kubehenge keeps Cluster API from replacing the machine for now, such as a
	// Proxmox VE node that reboots. HeldUntil is when the hold ends whatever the node does.
	Held      string    `json:"held,omitempty"`
	HeldUntil time.Time `json:"heldUntil,omitzero"`
	Addresses []string  `json:"addresses,omitempty"`
	Created   time.Time `json:"created"`
	// Stalled says why a machine that has been deleting for long cannot finish. Forgetting asks
	// Kubehenge to let go of it without destroying its VM, and ForgetRefused is why the last ask failed.
	Stalled       string `json:"stalled,omitempty"`
	ForgetRefused string `json:"forgetRefused,omitempty"`
	// Console opens the VM's console in Proxmox VE's web interface, for a user who may use it.
	Console string `json:"console,omitempty"`
	// Reboot tells whether the user may reboot the machine's VM.
	Reboot bool `json:"reboot,omitempty"`
	// NotReporting is set when the machine's VM is not among those Proxmox VE lists with a name,
	// because its node dropped out of the statistics.
	NotReporting bool `json:"notReporting,omitempty"`
}

// view describes a cluster to a user with privs on its pool. The interface changes clusters only in
// the namespaces it manages, so elsewhere nothing is allowed whatever the privileges.
// runningVersion is the version a cluster runs while it is not the one its spec asks for.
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
	// What the spec asks for is what the cluster is to have, so that a plan shows the change it makes
	// before the status follows.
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

// workerPoolsOf describes a cluster's worker pools.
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

// nodeOSInfo describes the node OS a cluster's nodes run, or nil when its variable cannot be read.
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

// The k3s provider leaves a zero figure out, so Cluster API keeps the last one it saw.
const k3sControlPlaneKind = "KThreesControlPlane"

// reportsControlPlane tells whether the control plane's figures of its machines can be used.
func reportsControlPlane(c *clusterv1.Cluster) bool {
	cp := c.Status.ControlPlane
	return c.Spec.ControlPlaneRef.Kind != k3sControlPlaneKind && cp != nil && cp.ReadyReplicas != nil && cp.AvailableReplicas != nil && cp.UpToDateReplicas != nil
}

// unreportedUpToDate tells whether the Cluster's ControlPlaneMachinesUpToDate is Unknown because no
// control-plane Machine carries UpToDate, which says nothing of the cluster.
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

// replacedCount is how many of a rollout's desired machines are new and ready, as a run counts
// them: Cluster API's up-to-date count has the new ones still on their way up too.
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

// needsMachines tells whether the view of c is to be completed from its Machines.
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

// fillControlPlane completes v from the cluster's control-plane Machines, which Cluster API gives
// Ready and Available for every provider: a figure the control plane leaves out is counted from
// them, and the Unknown of ControlPlaneMachinesUpToDate that only says no Machine reports UpToDate
// is left out. A provider whose Machines report no UpToDate keeps to the older contract, for which
// Cluster API writes 0 available rather than leaving the figure out, so all three are counted.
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

// countControlPlane counts the control-plane Machines that are ready, available and up to date. A
// Machine with no UpToDate condition is up to date when it runs version.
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

// completed is s.view with what the control plane leaves out read from the cluster's Machines.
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
	// One question for every cluster at once. A cluster's pool is asked about on its own only where
	// the answer cannot tell (inheritedHere).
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
	// The peers' standing is an addition to the clusters, which show without it.
	if err := s.addMesh(r.Context(), u, list.Items, views, visibleKeys(views)); err != nil {
		s.Log.ErrorContext(r.Context(), "reading the clusters' Cluster Mesh peers", "error", err)
	}
	s.addFootprints(r.Context(), u, views)
	slices.SortFunc(views, func(a, b clusterView) int {
		return cmp.Or(strings.Compare(a.Namespace, b.Namespace), strings.Compare(a.Name, b.Name))
	})
	writeJSON(w, http.StatusOK, views)
}

// addFootprints tells, on each view, the Proxmox VE nodes its pool's VMs run on and what they use, from one
// read for every cluster. It is an addition, so the clusters show without it.
func (s *Server) addFootprints(ctx context.Context, u user, views []clusterView) {
	if len(views) == 0 {
		return
	}
	vms, err := s.Accounts.VMs(ctx, u.ticket)
	if err != nil {
		s.Log.WarnContext(ctx, "listing the clusters' VMs", "error", err)
		return
	}
	pools := map[string][]pve.Member{}
	for i := range vms {
		pools[vms[i].Pool] = append(pools[vms[i].Pool], vms[i])
	}
	for i := range views {
		v := &views[i]
		members := pools[strings.TrimPrefix(v.Pool, "/pool/")]
		for j := range members {
			if node := members[j].Node; node != "" && !slices.Contains(v.Hosts, node) {
				v.Hosts = append(v.Hosts, node)
			}
		}
		slices.Sort(v.Hosts)
		v.Usage = usageOf(members)
	}
}

// privilegeAsks is how many pools' privileges are asked about at once.
const privilegeAsks = 8

type clusterResult struct {
	view clusterView
	ok   bool
	err  error
}

// visibleClusters describes the clusters the user may see, by the privileges in all or, where
// those cannot tell. It asks about each pool.
func (s *Server) visibleClusters(ctx context.Context, u user, clusters []clusterv1.Cluster, all map[string]pve.Privileges) ([]clusterView, error) {
	results := make([]clusterResult, len(clusters))
	sem := make(chan struct{}, privilegeAsks)
	var wg sync.WaitGroup
	for i := range clusters {
		c := &clusters[i]
		if !provisioner.Owns(c, s.ClassNamespace) {
			continue
		}
		pool, err := s.poolPath(c.Namespace, c.Name)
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

// inheritedHere tells whether path, missing from all, may still hold privileges inherited from
// above. Proxmox VE lists every path with an ACL entry where the user holds anything, so a missing
// path holds nothing, unless it has no ACL entry of its own (a pool the controller has not yet
// given its cluster's user) and the user holds something on a path above it.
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

// poolAccess is a cluster's pool and the user's privileges on it.
type poolAccess struct {
	path string
	held pve.Privileges
}

// cluster finds the request's cluster and checks the user's privileges on its pool. A cluster the
// user may not see is answered as not found, so its existence is not given away.
func (s *Server) cluster(w http.ResponseWriter, r *http.Request, u user, privs ...string) (*clusterv1.Cluster, poolAccess, bool) {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	pool, err := s.poolPath(ns, name)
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

// liveCluster is cluster for a handler that changes the cluster: one being deleted is refused, as
// its view blocks those actions.
func (s *Server) liveCluster(w http.ResponseWriter, r *http.Request, u user, privs ...string) (*clusterv1.Cluster, bool) {
	c, _, ok := s.cluster(w, r, u, privs...)
	if ok && refuseDeleting(w, c) {
		return nil, false
	}
	return c, ok
}

// refuseDeleting answers a request to change a cluster that is being deleted.
func refuseDeleting(w http.ResponseWriter, c *clusterv1.Cluster) bool {
	if c.DeletionTimestamp.IsZero() {
		return false
	}
	writeError(w, http.StatusConflict, block{Why: beingDeleted}.refusal())
	return true
}

// addExtras adds what the cluster's page shows beside the cluster itself: its Cluster Mesh peers,
// its node images and its GitOps keys. Each is an addition, so the cluster shows without the ones
// that cannot be read.
func (s *Server) addExtras(r *http.Request, u user, c *clusterv1.Cluster, v *clusterView) {
	if err := s.addClusterMesh(r.Context(), u, v); err != nil {
		s.Log.ErrorContext(r.Context(), "reading a cluster's Cluster Mesh peers", "cluster", c.Namespace+"/"+c.Name, "error", err)
	}
	// Talos clusters have no node images, their template being their release's image.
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

// machineAccess is what the user may do with the machines' VMs.
type machineAccess struct {
	console, reboot, talos bool
}

// machineViews describes the machines, each on the Proxmox VE node its VM runs on now. A machine
// whose VM Proxmox VE does not tell shows without a node, or as not reporting where a VM is listed
// that no machine claims: the machines are the page's subject, the nodes an addition.
func (s *Server) machineViews(machines []clusterv1.Machine, vms *vmSet, can machineAccess) []machineView {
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
			mv.Console = consoleURL(s.ProxmoxURL, vm)
		}
		mv.Reboot = can.reboot && vm.VMID != 0
		if can.talos {
			mv.Talos, _ = provisioner.MachineTalos(m)
		}
		views = append(views, mv)
	}
	return views
}

// clusterVMs finds the cluster's VMs, which the Proxmox VE provider names after their machines'
// infrastructure.
func (s *Server) clusterVMs(r *http.Request, u user, c *clusterv1.Cluster, poolPath string) (*vmSet, error) {
	members, err := s.Accounts.PoolMembers(r.Context(), u.ticket, strings.TrimPrefix(poolPath, "/pool/"))
	if err != nil {
		return nil, fmt.Errorf("listing a cluster's VMs: %w", err)
	}
	return s.newVMSet(r.Context(), u.kube, c, members), nil
}

// consoleURL is where Proxmox VE's web interface at base opens the VM's console, as its own
// Console button does. Empty without a base or a VM.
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
	// Namespace is one of those the interface manages. Unset, its first.
	Namespace            string `json:"namespace,omitempty"`
	Name                 string `json:"name"`
	Class                string `json:"class"`
	Version              string `json:"version"`
	ControlPlaneReplicas int32  `json:"controlPlaneReplicas"`
	WorkerReplicas       int32  `json:"workerReplicas"`
	// WorkerAutoscaling has the cluster autoscaler size the worker pool in place of WorkerReplicas.
	WorkerAutoscaling *poolAutoscaling           `json:"workerAutoscaling,omitempty"`
	Variables         map[string]json.RawMessage `json:"variables"`
	// ControlPlaneTimeouts and WorkerTimeouts set the waits for a removed machine's node of the
	// control planes and of the first worker pool, in place of the class's.
	ControlPlaneTimeouts *provisioner.NodeTimeouts `json:"controlPlaneTimeouts,omitempty"`
	WorkerTimeouts       *provisioner.NodeTimeouts `json:"workerTimeouts,omitempty"`
	// Pods and Services are the cluster's own ranges. Unset, the controller's admission chooses ones
	// clear of the nodes' network (provisioner.ClusterDefaulter).
	Pods     []string `json:"pods,omitempty"`
	Services []string `json:"services,omitempty"`
	// BackupKey is the cluster's own access key for its backup target. It is stored before the
	// cluster, which then owns it.
	BackupKey map[string]string `json:"backupKey,omitempty"`
	// spec is set only by a create from an exported spec.
	spec *clusterv1.Cluster
	// brought names the Secrets that spec's file holds, which a dry run counts as there.
	brought []string
}

// plannedCluster is a create request that passed its checks.
type plannedCluster struct {
	class *clusterv1.ClusterClass
	c     *clusterv1.Cluster
	pool  string
	// fresh says that the namespace is made for it.
	fresh bool
}

// markBrought has a dry run count the Secrets a spec's file holds as there.
func markBrought(c *clusterv1.Cluster, names []string) {
	if len(names) > 0 {
		metav1.SetMetaDataAnnotation(&c.ObjectMeta, provisioner.BroughtSecretsAnnotation, strings.Join(names, ","))
	}
}

// prepareCreate runs the checks of a create request and builds its cluster.
func (s *Server) prepareCreate(w http.ResponseWriter, r *http.Request, u user, req *createRequest) (plannedCluster, bool) {
	var none plannedCluster
	if msg := req.invalid(); msg != "" {
		writeError(w, http.StatusUnprocessableEntity, msg)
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
	pool, err := s.poolPath(req.Namespace, req.Name)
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

// create checks a create request, the body's when req is nil, and makes its cluster.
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

// writeCreate makes a checked request's cluster and answers with it.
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

// createNamespace fills in the namespace of a create request, the interface's first unless one is
// named. A namespace the interface does not manage yet is a new one, made once everything else is
// checked (makeNamespace), so long as its name may be.
func (s *Server) createNamespace(w http.ResponseWriter, r *http.Request, req *createRequest, u user) (bool, bool) {
	ctx := r.Context()
	// A namespace made on request is asked for again each time, as the controller puts back what was
	// deleted since. The chart's own are not.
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

// makeNamespace has the controller make a new namespace and manages it for the rest of the request.
func (s *Server) makeNamespace(ctx context.Context, w http.ResponseWriter, u *user, namespace string) bool {
	if err := s.requestNamespace(ctx, u.kube, namespace); err != nil {
		// Only a refusal is for the user to fix. The rest is for another try.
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

// invalid says what is wrong with a create request on its own, before anything is looked up, or
// returns "".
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

// createClass fetches the class a create request names and checks that it defines every variable
// the request sets, or answers the request.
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
	// A cluster made without its template would wait for ever for its first VM.
	dist, _ := distribution(req.Class)
	version := req.Version
	var nodeOS templates.NodeOS
	if dist == string(templates.Talos) {
		// A Talos template is a Talos release's, whatever Kubernetes version runs on it, and Talos
		// is its own OS: the class has no nodeOS variable to set.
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

// requestNodeOS is the node OS a request's nodeOS variable names, the default where it names none,
// once Kubehenge builds templates of it for the distribution.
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

// mayCreate makes the checks Proxmox VE makes of a user creating a VM in the workload pool, on that
// storage and that bridge, since the interface creates the VMs with its own account, and those of
// the add-ons that need more. It answers the request when one fails.
func (s *Server) mayCreate(w http.ResponseWriter, r *http.Request, u user, class *clusterv1.ClusterClass, req *createRequest) bool {
	if !s.require(w, r, u, s.workloadPoolPath(), privChange) ||
		!s.mayUseStorage(w, r, u, class, req.Variables["storage"]) ||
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
	held, err := s.Accounts.Privileges(r.Context(), u.ticket, s.workloadPoolPath())
	if err != nil {
		s.proxmoxError(w, r, err)
		return false
	}
	if !checkSharedDNS01(w, u, s.workloadPoolPath(), held, certs, nil) {
		return false
	}
	return !ok || checkOIDC(w, u, class, s.workloadPoolPath(), held, raw, nil)
}

// mayUseClassStorages holds the storages of a cluster's extra StorageClasses to the rules of its own.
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
	if allowed := classChoices(class, "storage"); allowed != nil && !slices.Contains(allowed, storage) {
		writeError(w, http.StatusUnprocessableEntity, provisioner.StorageNotListed(storage, allowed))
		return false
	}
	return s.require(w, r, u, storagePath(storage), privStorage)
}

func (s *Server) mayUseNetwork(w http.ResponseWriter, r *http.Request, u user, class *clusterv1.ClusterClass, raw json.RawMessage) bool {
	bridge, vlan, ok := networkVariable(raw)
	if !ok {
		return true
	}
	if allowed := classChoices(class, "network", "bridge"); allowed != nil && !slices.Contains(allowed, bridge) {
		writeError(w, http.StatusUnprocessableEntity, "bridge: choose "+strings.Join(allowed, ", "))
		return false
	}
	network, err := s.Accounts.Network(r.Context(), u.ticket, bridge)
	if err != nil {
		s.proxmoxError(w, r, err)
		return false
	}
	if vlan != "" && network.TagsTraffic() {
		writeError(w, http.StatusUnprocessableEntity, pve.VLANOnTaggedNetwork(bridge))
		return false
	}
	return s.require(w, r, u, bridgePath(network.Zone, bridge, vlan), privBridge)
}

// allowedNodesVariable keeps a cluster's VMs to some of the Proxmox VE nodes.
const allowedNodesVariable = "allowedNodes"

// nodesReadKey holds, in a request's context, the one read of the nodes its checks share. A read
// can wait on a node that does not answer, and a create's checks run against one deadline.
type nodesReadKey struct{}

type nodesRead struct {
	done  bool
	nodes []pve.Node
	err   error
}

// visibleNodes lists the nodes the user sees, once per request where the request holds a nodesRead.
// Each caller gets its own copy to narrow.
func (s *Server) visibleNodes(r *http.Request, u user) ([]pve.Node, error) {
	read, ok := r.Context().Value(nodesReadKey{}).(*nodesRead)
	if !ok {
		read = &nodesRead{}
	}
	if !read.done {
		read.nodes, read.err = s.Accounts.Nodes(r.Context(), u.ticket)
		read.done = true
		if read.err != nil {
			read.err = fmt.Errorf("listing the Proxmox VE nodes: %w", read.err)
		}
	}
	return slices.Clone(read.nodes), read.err
}

// mayPlace checks the nodes a cluster's VMs are kept to: none twice, and each one the user sees or
// one of kept, those the cluster already has, which the user may keep without seeing.
func (s *Server) mayPlace(w http.ResponseWriter, r *http.Request, u user, raw, kept json.RawMessage) bool {
	if raw == nil {
		return true
	}
	var old []string
	// Without a list of nodes there are none to keep.
	_ = json.Unmarshal(kept, &old)
	var nodes []string
	if json.Unmarshal(raw, &nodes) != nil {
		nodes = nil
	}
	var visible []pve.Node
	// An empty list is refused without asking Proxmox VE which nodes there are.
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

// allowRancher checks the right to install Rancher into the cluster key, and that no other cluster
// runs it. Rancher gets the admin kubeconfig of every cluster that registers with it, so installing
// it needs what taking all of their kubeconfigs would: Sys.Modify on the workload pool.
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

// networkVariable reads the bridge and the VLAN ("" for none) of a network variable.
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

// csiVariable configures a cluster's CSI plugin. Its volumeSnapshots takes no right of the user's
// own: the controller copies only the cluster's own volumes onto its storage, where the cluster's
// token may take the room anyway.
const csiVariable = "csi"

// ccmVariable configures a cluster's cloud controller manager. Its haGroups gives the cluster's
// token Sys.Audit on / for the HA group labels. That reads the Proxmox VE cluster's configuration
// and nothing of its guests, so it takes no right of the user's own: Kubehenge's administrator
// decides whether clusters may hold it.
const ccmVariable = "ccm"

func installsRancher(raw json.RawMessage) bool {
	var v struct {
		Install bool `json:"install"`
	}
	return raw != nil && json.Unmarshal(raw, &v) == nil && v.Install
}

type changeRequest struct {
	Version              *string `json:"version"`
	ControlPlaneReplicas *int32  `json:"controlPlaneReplicas"`
	// Paused stops Cluster API reconciling the cluster, or resumes it.
	Paused *bool `json:"paused"`
	// WorkerPools sets the replicas of worker pools by name.
	WorkerPools map[string]int32 `json:"workerPools"`
	// Autoscaling switches the cluster autoscaler on for worker pools by name, or off with null.
	Autoscaling map[string]*poolAutoscaling `json:"autoscaling"`
	// Pools adds, changes and removes worker pools by name.
	Pools     map[string]*poolChange     `json:"pools"`
	Variables map[string]json.RawMessage `json:"variables"`
	// ControlPlaneTimeouts sets the control planes' waits for a removed machine's node. It replaces
	// all three, and a timeout it leaves out is the class's.
	ControlPlaneTimeouts *provisioner.NodeTimeouts `json:"controlPlaneTimeouts"`
	// Confirm names the cluster, which switching CIS hardening off takes.
	Confirm string `json:"confirm,omitempty"`
}

// changed is a change read and checked, applied to the cluster in memory, with the cluster as it was.
type changed struct {
	req    changeRequest
	before *clusterv1.Cluster
	c      *clusterv1.Cluster
	access poolAccess
}

// writeChange reads the request's change once. It then applies it to a fresh read of the cluster
// and hands the result to write. A conflict of that write means a controller updated the cluster's
// status, metadata or annotations meanwhile, so the whole preparation runs again from a new read,
// every check included. Another user's change to the spec fails the generation check then, and the
// request is answered as such. It tells whether write succeeded. Otherwise the request is answered.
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

// prepareChange applies a change to a fresh read of the cluster in memory, or answers the request
// with what is wrong with it.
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
	// The restore pauses the cluster until it is done, so a resume would let a roll start on etcd it is still restoring.
	if req.Paused != nil && !*req.Paused && provisioner.RestoreInProgress(c) {
		writeError(w, http.StatusConflict, provisioner.BusyRefusal(provisioner.RestoreRunning))
		return nil, false
	}
	// Pausing is how a cluster that is rolling out is stopped, so it is the one change that waits for nothing.
	// A stuck upgrade is the other change that waits for nothing: its version may be fixed or taken back.
	if !onlyPauses(req) && (!onlyVersion(req) || !provisioner.UpgradeStuck(c)) && s.refuseWhileChanging(w, c) {
		return nil, false
	}
	before := c.DeepCopy()
	// The names stand for the pools of this read, which a retry after a conflict reads afresh.
	named := *req
	req = &named
	if msg := namePools(c, req); msg != "" {
		writeError(w, http.StatusUnprocessableEntity, msg)
		return nil, false
	}
	// Autoscaling goes first, so that a change switching a pool's off may also fix its workers.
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

// generationHeader carries the generation of the cluster a change was made against, in the
// canonical form Go reads header names in.
const generationHeader = "X-Kubehenge-Generation"

// clusterChanged answers a change made against a cluster someone has changed since.
const clusterChanged = "the cluster changed meanwhile. Reload and try again"

// unchangedSince tells whether the cluster's spec is still the one the change was made against, as
// the request's generation says, and answers it when not. A change sets whole values, of a
// variable say, from what its user was shown, so without this the second of two users editing
// at once would undo the first's change unseen. The generation stands for the spec alone, which
// Cluster API's status updates leave as it is. The update itself is then made against the version
// just read, so nothing slips in between. A request without the header is checked against nothing.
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

// writtenCluster answers a create or a change: the cluster, and what the API server warned of.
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
	// The log line, which the journal and a support bundle hold, names the settings only.
	logged := withChangedValues(r.Context(), changedValuesOf{line: strings.Join(settings, ", "), changes: kept, more: more})
	s.Log.InfoContext(logged, "changed cluster", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name, detailSettings, strings.Join(names, ", "))
	writeJSON(w, http.StatusOK, writtenCluster{s.view(c, access.path, access.held, u.namespaces), *warned})
}

// changeText names a changed setting for the activity log, with its old and new values where they
// hold no secret. Those too long for the line come apart from it.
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
			// The workerPools setting of the same change says it already.
			if len(ch.req.WorkerPools) > 0 {
				count = ""
			}
		}
	}
	// What a person writes in free text stands apart from the line, however short.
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

// classReferences are the class's fields named like a secret that hold a Secret's name or a choice.
var classReferences = []string{"clientSecret", "existingSecret", "secret", "tlsSecret"}

// sides are a setting's single values, as they are and as they may be shown.
type sides struct{ raw, shown map[string]any }

func sidesOf(c *clusterv1.Cluster, setting string) sides {
	v := sides{raw: map[string]any{}, shown: map[string]any{}}
	leaves(v.raw, "", settingValue(c, setting))
	leaves(v.shown, "", shownSetting(setting, settingValue(c, setting)))
	return v
}

// shownSetting takes the secrets out of a setting's value, in place, by the key each text stands
// under. A node's argument carries its name beside its value.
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

// settingValue is a setting of the cluster as plain JSON values.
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

// leaves lays out a value's single values under the words that lead to each. A list's entries go
// by their name, their path or their place.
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
	// longValue is the longest value the entry's own line takes.
	longValue = 60
	// shownBytes bounds each side of a value an entry keeps, entryBytes all of its values.
	shownBytes = 2000
	entryBytes = 16 << 10
)

// userPassword is a user name and password that redaction left in an address.
var userPassword = regexp.MustCompile(`[^\s/:@"']+:[^\s/@"']+@`)

// valueChange is a value too long for the entry's line, as it was and is.
type valueChange struct {
	Name string `json:"name"`
	Was  string `json:"was"`
	Is   string `json:"is"`
	Cut  bool   `json:"cut,omitempty"`
}

// boundedValues keeps the values that fit in one entry, and counts the others.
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

// changedValues says what each value that differs was and is. With apart set, no value goes on the
// line.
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

// cutChange keeps at most shownBytes of each side, from near where the two first differ.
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

// valueText is a value as the log shows it, or "" for one that is secret or may be: a field that
// names one, or an address with a password. A switch that is missing is off.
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

// onlyPauses tells whether a change asks for nothing but pausing or resuming.
func onlyPauses(req *changeRequest) bool {
	rest := *req
	rest.Paused = nil
	return reflect.DeepEqual(rest, changeRequest{})
}

// onlyVersion tells whether a change asks for nothing but a version.
func onlyVersion(req *changeRequest) bool {
	rest := *req
	rest.Version = nil
	return req.Version != nil && reflect.DeepEqual(rest, changeRequest{})
}

// applyTopology sets the version and the replicas a change asks for, or says what is wrong with
// them.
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

// checkUpgrade says what is wrong with moving the cluster to version, or returns "".
func checkUpgrade(c *clusterv1.Cluster, version string) string {
	dist, _ := distribution(c.Spec.Topology.ClassRef.Name)
	if msg := provisioner.VersionRule(templates.Distribution(dist), version); msg != "" {
		return msg
	}
	return provisioner.VersionMoveRule(c, version)
}

// setWorkerReplicas sets the replicas of the worker pool name. It tells whether the cluster has it.
func setWorkerReplicas(c *clusterv1.Cluster, name string, n int32) bool {
	found := false
	for i := range c.Spec.Topology.Workers.MachineDeployments {
		if md := &c.Spec.Topology.Workers.MachineDeployments[i]; md.Name == name {
			md.Replicas, found = &n, true
		}
	}
	return found
}

// applyVariables sets the variables a change asks for. It checks the rights each needs. It answers
// the request when one fails.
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

// allowTargetKeys checks that a change which has a backup target's key put into a cluster comes
// from someone who may store that key.
func (s *Server) allowTargetKeys(w http.ResponseWriter, r *http.Request, u user, old, c *clusterv1.Cluster) bool {
	// A variable that cannot be read is refused by the webhook.
	targets, err := provisioner.NewTargetKeys(old, c)
	return err != nil || len(targets) == 0 || s.require(w, r, u, "/", setupPrivileges...)
}

// clusterWith is a cluster holding only the named variables of vars.
func clusterWith(vars map[string]json.RawMessage, names ...string) *clusterv1.Cluster {
	c := &clusterv1.Cluster{}
	for _, name := range names {
		if v := vars[name]; v != nil {
			setVariable(c, name, v)
		}
	}
	return c
}

// allowVariable checks the rights a change of the cluster's variable name to value needs: those of
// what it switches on or changes, never of what it keeps. It answers the request when they fail.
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

// allowNodeOS checks that a cluster can move its nodes to the node OS value: a template of it at
// the cluster's version must be there, or the rollout would wait for ever for its first VM.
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
	if err := u.kube.Get(r.Context(), client.ObjectKey{Namespace: s.ClassNamespace, Name: c.Spec.Topology.ClassRef.Name}, class); err != nil {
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

// allowOIDC checks a change of the cluster's oidc variable from old to value against its class.
func (s *Server) allowOIDC(w http.ResponseWriter, r *http.Request, u user, c *clusterv1.Cluster, access poolAccess, value, old json.RawMessage) bool {
	class := &clusterv1.ClusterClass{}
	if err := u.kube.Get(r.Context(), client.ObjectKey{Namespace: s.ClassNamespace, Name: c.Spec.Topology.ClassRef.Name}, class); err != nil {
		s.kubeError(w, r, err)
		return false
	}
	return checkOIDC(w, u, class, access.path, access.held, value, old)
}

// setVariable replaces a topology variable, or removes it for a JSON null.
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

// confirmRequest names the cluster a request that cannot be undone is for, as its user typed it.
type confirmRequest struct {
	Confirm string `json:"confirm"`
	// DeleteEtcdSnapshots has a deletion take the cluster's snapshots on the backup volume too.
	DeleteEtcdSnapshots bool `json:"deleteEtcdSnapshots,omitempty"`
}

// confirmed tells whether a request that cannot be undone names the cluster it is for, and answers
// it when not. The interface has its user type the name. Asking for it here as well holds a script,
// or a page that reached the session's CSRF token, to the same step.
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
	// The typed name confirms the deletion as the annotation does for kubectl, so the chart's
	// deletion guard is lifted here rather than asked of the user again.
	// The cluster the user confirmed is the one deleted: a controller's write is read again, while
	// one that is another cluster of the name, or already going, is not touched.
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

// resumeDeleted resumes a cluster whose delete was accepted, as Cluster API deletes nothing of a
// paused one. It runs after the delete, so nothing is built in between. A failure is only logged:
// the deletion's status then says how to resume it.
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

// deletionAnnotations are what lets a cluster be deleted, and what the request asks to go with it.
func deletionAnnotations(username string, req *confirmRequest) map[string]string {
	set := map[string]string{provisioner.AllowDeletionAnnotation: username}
	if req.DeleteEtcdSnapshots {
		set[provisioner.DeleteEtcdSnapshotsAnnotation] = "true"
	}
	return set
}

// liftDeletionGuard sets the annotations that let c be deleted, and returns those that were not there.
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

// withdrawDeletion takes off the annotations that deleteCluster added, as the delete was refused: left
// on, they would let a later delete of the cluster by kubectl skip the guard.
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

// talosconfig hands out a Talos cluster's talosconfig, which signs in to its nodes' Talos API as
// os:admin, to those its kubeconfig goes to: either is the whole cluster.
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

// retryTalosUpgrade takes back the failure that holds a Talos cluster's node upgrades, so that the
// controller tries again.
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

// addonChangesOf reads the add-on changes that wait for the cluster's window, nil when none do.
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

// applyAddonChanges asks the controller to apply the add-on changes that wait for the cluster's
// window now, as a security fix needs.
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

// kubeError answers with what the management cluster refused. Validation messages are the user's
// to read, an admission policy's refusal among them, which the API server answers as Invalid.
// Anything else is logged and kept vague: a Forbidden is the interface's own account lacking a
// right, which only the deployment can fix.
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
		// Both predicates hold only for an error that carries an APIStatus.
		_ = errors.As(err, &status)
		writeError(w, http.StatusUnprocessableEntity, status.Status().Message)
	default:
		s.Log.ErrorContext(r.Context(), "management cluster request failed", "error", err)
		writeError(w, http.StatusBadGateway, kubeCause(err))
	}
}
