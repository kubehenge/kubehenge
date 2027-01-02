package ui

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

//go:embed demo-fleet.json
var demoFleetJSON []byte

const (
	demoPool           = "kubehenge"
	demoClassNamespace = "kubehenge-system"
	demoNamespace      = provisioner.InterfaceNamespace
	demoGiB            = 1 << 30
	demoControlPlane   = "controlplane.cluster.x-k8s.io"
	statusKey          = "status"
	phaseKey           = "phase"
)

var (
	demoHelmReleaseProxy = schema.GroupVersionKind{Group: addonsGroup, Version: addonsVersion, Kind: "HelmReleaseProxy"}
	demoHelmChartProxy   = schema.GroupVersionKind{Group: addonsGroup, Version: addonsVersion, Kind: chartProxyKind}
	demoControlPlanes    = map[templates.Distribution]schema.GroupVersionKind{
		templates.Kubeadm: {Group: demoControlPlane, Version: clusterv1.GroupVersion.Version, Kind: "KubeadmControlPlane"},
		templates.RKE2:    {Group: demoControlPlane, Version: clusterv1.GroupVersion.Version, Kind: "RKE2ControlPlane"},
		templates.K3s:     {Group: demoControlPlane, Version: clusterv1.GroupVersion.Version, Kind: "KThreesControlPlane"},
		templates.Talos:   {Group: demoControlPlane, Version: "v1beta1", Kind: "TalosControlPlane"},
	}
	demoVeleroKinds = map[schema.GroupVersionResource]string{
		veleroBackups: "BackupList", veleroRestores: "RestoreList", veleroSchedule: "ScheduleList",
		veleroLocation: "BackupStorageLocationList", veleroVolumes: "PodVolumeRestoreList",
		veleroDeletions: "DeleteBackupRequestList", veleroDownloads: "DownloadRequestList",
		veleroSaved: "PodVolumeBackupList",
	}
)

type demoData struct {
	ProxmoxNodes     []string                   `json:"proxmoxNodes"`
	VMStatus         string                     `json:"vmStatus"`
	Settings         map[string]json.RawMessage `json:"settings"`
	NodeOS           json.RawMessage            `json:"nodeOS"`
	AddOns           map[string]demoAddOnData   `json:"addOns"`
	BackupTargets    json.RawMessage            `json:"backupTargets"`
	Clusters         []demoCluster              `json:"clusters"`
	KubeadmTemplates []string                   `json:"kubeadmTemplates"`
	Management       json.RawMessage            `json:"management"`
	TemplateBuilds   []demoTemplateLine         `json:"templateBuilds"`
	ReleasePins      []demoPin                  `json:"releasePins"`
	Activity         []demoActivityLine         `json:"activity"`
}

type demoTemplateLine struct {
	Distribution      templates.Distribution `json:"distribution"`
	KubernetesVersion string                 `json:"kubernetesVersion"`
	Builds            []demoBuild            `json:"builds"`
}

type demoBuild struct {
	AgoDays int  `json:"agoDays"`
	Older   bool `json:"older"`
}

type demoPin struct {
	Version string `json:"version"`
	By      string `json:"by"`
	AgoDays int    `json:"agoDays"`
}

type demoAddOnData struct {
	Chart     string          `json:"chart"`
	Namespace string          `json:"namespace"`
	Version   string          `json:"version"`
	Value     json.RawMessage `json:"value"`
}

type demoCluster struct {
	Name                   string                    `json:"name"`
	Distribution           templates.Distribution    `json:"distribution"`
	Version                string                    `json:"version"`
	ControlPlanes          int32                     `json:"controlPlanes"`
	Workers                int32                     `json:"workers"`
	Subnet                 int                       `json:"subnet"`
	AgeDays                int                       `json:"ageDays"`
	AddOns                 []string                  `json:"addOns"`
	Crashing               string                    `json:"crashing"`
	LackingMemory          string                    `json:"lackingMemory"`
	EtcdFsyncMs            int                       `json:"etcdFsyncMs"`
	ProxmoxVersions        string                    `json:"proxmoxVersions"`
	NodeMTUs               string                    `json:"nodeMTUs"`
	HARulesPending         string                    `json:"haRulesPending"`
	Upgrade                *demoUpgrade              `json:"upgrade"`
	AddonChanges           []provisioner.AddonChange `json:"addonChanges"`
	WorkerNodes            json.RawMessage           `json:"workerNodes,omitempty"`
	NodeCustomisation      json.RawMessage           `json:"nodeCustomisation,omitempty"`
	DriftTaint             string                    `json:"driftTaint"`
	Held                   bool                      `json:"held"`
	SilencedNode           bool                      `json:"silencedNode"`
	AvoidSkewedNode        bool                      `json:"avoidSkewedNode"`
	OnUnreachableNode      bool                      `json:"onUnreachableNode"`
	Unsynced               bool                      `json:"unsynced"`
	Paused                 bool                      `json:"paused"`
	EtcdSnapshotAgoMinutes int                       `json:"etcdSnapshotAgoMinutes"`
	Conditions             []demoNote                `json:"conditions"`
	TalosHold              *demoTalosHold            `json:"talosHold"`
	QuorumLost             bool                      `json:"quorumLost"`
	VMsMissing             bool                      `json:"vmsMissing"`
}

type demoTalosHold struct {
	To           string `json:"to"`
	SinceMinutes int    `json:"sinceMinutes"`
	Pod          string `json:"pod"`
	Budget       string `json:"budget"`
}

func (h *demoTalosHold) held(node string) string {
	return fmt.Sprintf("Draining %s: Pod %s: cannot evict pod as it would violate the pod's disruption budget. The disruption budget %s needs 2 healthy pods and has 2 currently",
		node, h.Pod, h.Budget)
}

type demoNote struct {
	Type     string `json:"type"`
	Reason   string `json:"reason"`
	Message  string `json:"message"`
	AgoHours int    `json:"agoHours"`
}

const demoCertificateDays = 12

const demoUnsyncedAddress = "192.0.2.250"

type demoUpgrade struct {
	From   string          `json:"from"`
	Change []plannedChange `json:"change"`
}

type demoActivityLine struct {
	AgoMinutes int               `json:"agoMinutes"`
	User       string            `json:"user"`
	What       string            `json:"what"`
	Cluster    string            `json:"cluster"`
	Details    map[string]string `json:"details"`
}

type demoFleet struct {
	data          demoData
	now           time.Time
	clock         func() time.Time
	objects       []client.Object
	workloads     map[string]*Workload
	members       map[string][]pve.Member
	activity      []activityEntry
	templates     []pve.Member
	builds, older provisioner.NodeImageBuilds
}

func newDemoFleet(now time.Time, raw []byte) (*demoFleet, error) {
	f := &demoFleet{now: now, workloads: map[string]*Workload{}, members: map[string][]pve.Member{}}
	if err := json.Unmarshal(raw, &f.data); err != nil {
		return nil, fmt.Errorf("the demo's fleet: %w", err)
	}
	if err := f.templateLines(); err != nil {
		return nil, err
	}
	classes, err := f.classes()
	if err != nil {
		return nil, err
	}
	f.objects = append(f.objects, classes...)
	f.objects = append(f.objects, f.settingsObjects()...)
	headlamp, err := demoPlugin(now)
	if err != nil {
		return nil, err
	}
	f.objects = append(f.objects, headlamp, &corev1.Secret{
		Namespace: demoNamespace, Name: provisioner.TargetKeySecretName("offsite"), Type: provisioner.CredentialType,
		Labels: map[string]string{provisioner.CredentialLabel: backupPurpose, provisioner.BackupTargetLabel: "offsite"},
		Data:   map[string][]byte{"accessKeyID": []byte("demo"), "secretAccessKey": []byte("demo")},
	})
	vmid := 101
	for i := range f.data.Clusters {
		if err := f.add(&f.data.Clusters[i], &vmid); err != nil {
			return nil, err
		}
	}
	reach, reachErr := f.proxmoxReach()
	if reachErr != nil {
		return nil, reachErr
	}
	f.objects = append(f.objects, reach)
	health, healthErr := f.etcdHealth()
	if healthErr != nil {
		return nil, healthErr
	}
	f.objects = append(f.objects, health...)
	for _, l := range f.data.Activity {
		e := activityEntry{At: now.Add(-time.Duration(l.AgoMinutes) * time.Minute), User: l.User, What: l.What, Details: l.Details}
		if l.Cluster != "" {
			e.Cluster = clusterKey(demoNamespace, l.Cluster)
		}
		f.activity = append(f.activity, e)
	}
	return f, nil
}

const demoQuorumLostVMs = 2

func (f *demoFleet) vmStatus(d *demoCluster, m *clusterv1.Machine, i int) string {
	if d.QuorumLost && isControlPlane(m) && i < demoQuorumLostVMs {
		return "stopped"
	}
	return f.data.VMStatus
}

func demoControllers() []client.Object {
	controllers := []struct {
		namespace, name string
		replicas        int32
	}{
		{demoClassNamespace, "kubehenge-controller", 2},
		{"capi-system", "capi-controller-manager", 1},
		{"capmox-system", "capmox-controller-manager", 1},
	}
	objects := make([]client.Object, 0, len(controllers))
	for i := range controllers {
		c := &controllers[i]
		objects = append(objects, &appsv1.Deployment{
			Namespace: c.namespace, Name: c.name,
			Spec:   appsv1.DeploymentSpec{Replicas: &c.replicas},
			Status: appsv1.DeploymentStatus{Replicas: c.replicas, ReadyReplicas: c.replicas, AvailableReplicas: c.replicas},
		})
	}
	return objects
}

func (f *demoFleet) managementSettings() ([]byte, error) {
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(f.data.Management, &settings); err != nil {
		return nil, fmt.Errorf("the demo's appliance settings: %w", err)
	}
	settings["backupTargets"] = f.data.BackupTargets
	raw, err := json.Marshal(settings)
	if err != nil {
		return nil, fmt.Errorf("the demo's appliance settings: %w", err)
	}
	return raw, nil
}

func (f *demoFleet) etcdHealth() ([]client.Object, error) {
	var objects []client.Object
	hosts := f.managementHosts()
	for i := range hosts {
		name := "kubehenge-cp-" + strconv.Itoa(i)
		node := demoNode(&clusterv1.Machine{
			Name: name, Labels: map[string]string{clusterv1.MachineControlPlaneLabel: ""}, CreationTimestamp: metav1.NewTime(f.now.AddDate(0, 0, -240)),
			Spec:   clusterv1.MachineSpec{Version: "v1.37.1"},
			Status: clusterv1.MachineStatus{NodeRef: clusterv1.MachineNodeReference{Name: name}},
		})
		node.Status.NodeInfo.OSImage = "Talos (" + templates.DefaultTalosVersion + ")"
		f.members[managementPool] = append(f.members[managementPool], pve.Member{
			VMID: 100 + i, Node: hosts[i], Type: memberQEMU, Name: name,
			Status: vmRunning, CPU: 0.11 + float64(i)/20, Cores: 4, Memory: int64(3+i) * demoGiB, MaxMem: 8 * demoGiB, MaxDisk: 40 * demoGiB,
		})
		pod := demoPod(metav1.NamespaceSystem, "kube-apiserver-"+name, name, f.now.AddDate(0, 0, -30), "250m", "512Mi")
		objects = append(objects, node, pod)
	}
	objects = append(objects, demoControllers()...)
	record := provisioner.EtcdHealth{Checked: f.now, Nodes: hosts, Clusters: []provisioner.EtcdSet{}}
	for i := range f.data.Clusters {
		d := &f.data.Clusters[i]
		set := provisioner.EtcdSet{Cluster: clusterKey(demoNamespace, d.Name)}
		for j := range d.ControlPlanes {
			m := provisioner.EtcdMemberHealth{
				Machine: fmt.Sprintf("%s-%s-%s", d.Name, controlPlaneRole, demoSuffix(d.Name, controlPlaneRole, int(j))),
				Node:    f.data.ProxmoxNodes[int(j)%len(f.data.ProxmoxNodes)], Healthy: true,
			}
			if d.QuorumLost && int(j) < demoQuorumLostVMs {
				m.Healthy, m.Reason = false, "its VM is stopped"
			}
			set.Members = append(set.Members, m)
		}
		record.Clusters = append(record.Clusters, set)
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return nil, fmt.Errorf("the demo's etcd health: %w", err)
	}
	return append(objects, &corev1.ConfigMap{
		Namespace: demoClassNamespace, Name: provisioner.EtcdHealthName,
		Data: map[string]string{provisioner.EtcdHealthKey: string(raw)},
	}), nil
}

func (f *demoFleet) addHealthChecks(d *demoCluster) {
	for _, check := range []struct {
		role  string
		count int32
	}{{controlPlaneRole, d.ControlPlanes}, {workerPool, d.Workers}} {
		if check.count == 0 {
			continue
		}
		f.objects = append(f.objects, &clusterv1.MachineHealthCheck{
			Namespace: demoNamespace, Name: d.Name + "-" + check.role, Labels: map[string]string{clusterv1.ClusterNameLabel: d.Name},
			Status: clusterv1.MachineHealthCheckStatus{ExpectedMachines: new(check.count), CurrentHealthy: new(check.count)},
		})
	}
}

const demoEtcdLook = provisioner.EtcdHealthStale / 3

func refreshEtcdHealth(ctx context.Context, kube client.Client, now time.Time) error {
	cm := &corev1.ConfigMap{}
	if err := kube.Get(ctx, client.ObjectKey{Namespace: demoClassNamespace, Name: provisioner.EtcdHealthName}, cm); err != nil {
		return fmt.Errorf("the demo's etcd health: %w", err)
	}
	record, err := provisioner.ParseEtcdHealth(cm)
	if err != nil {
		return fmt.Errorf("the demo's etcd health: %w", err)
	}
	record.Checked = now
	raw, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("the demo's etcd health: %w", err)
	}
	cm.Data[provisioner.EtcdHealthKey] = string(raw)
	if err = kube.Update(ctx, cm); err != nil {
		return fmt.Errorf("the demo's etcd health: %w", err)
	}
	return nil
}

func (f *demoFleet) managementHosts() []string {
	var saved struct {
		Nodes []string `json:"nodes"`
	}
	if json.Unmarshal(f.data.Management, &saved) != nil || len(saved.Nodes) == 0 {
		return f.data.ProxmoxNodes
	}
	return saved.Nodes
}

func (f *demoFleet) unreachable() provisioner.NodeFault {
	nodes := f.data.ProxmoxNodes
	return provisioner.NodeFault{Node: nodes[min(2, len(nodes)-1)], Reason: "HTTP 596: certificate verify failed"}
}

func (f *demoFleet) proxmoxReach() (*corev1.ConfigMap, error) {
	tokens := []provisioner.TokenState{
		{Name: "Controller", Problem: provisioner.TokenPrivileges, Missing: []provisioner.Need{{Path: "/access/realm/pve", Privilege: provisioner.PrivRealmAllocateUser}}},
		{Name: "Template builder", OK: true},
	}
	tokens[0].Grant = provisioner.ControllerGrant(&provisioner.Places{ClusterGroup: "kubehenge-clusters"}, tokens[0].Missing)
	if i := slices.IndexFunc(f.data.Clusters, func(d demoCluster) bool { return d.Name == "legacy" }); i >= 0 {
		name := f.data.Clusters[i].Name
		tokens = append(tokens, provisioner.TokenState{
			Name: "Cluster " + demoNamespace + "/" + name, Cluster: demoNamespace + "/" + name,
			Problem: provisioner.TokenCertificate, Error: "x509: certificate signed by unknown authority",
		})
	}
	raw, err := json.Marshal(provisioner.Reachability{OK: true, Tokens: tokens, Unreachable: []provisioner.NodeFault{f.unreachable()}, Checked: f.now})
	if err != nil {
		return nil, fmt.Errorf("the demo's Proxmox VE reachability: %w", err)
	}
	return &corev1.ConfigMap{
		Namespace: demoClassNamespace, Name: provisioner.ProxmoxReachName,
		Data: map[string]string{provisioner.ProxmoxReachKey: string(raw)},
	}, nil
}

func (f *demoFleet) classes() ([]client.Object, error) {
	var classes []clusterv1.ClusterClass
	if err := json.Unmarshal(demoClassesJSON, &classes); err != nil {
		return nil, fmt.Errorf("the demo's ClusterClasses: %w", err)
	}
	nodeOS := templates.DefaultNodeOS.String()
	kubeadm, err := json.Marshal(map[string][]string{nodeOS: f.data.KubeadmTemplates})
	if err != nil {
		return nil, fmt.Errorf("the demo's kubeadm templates: %w", err)
	}
	var storage string
	if err = json.Unmarshal(f.data.Settings["storage"], &storage); err != nil {
		return nil, fmt.Errorf("the demo's storage: %w", err)
	}
	builds, err := f.builds.Encode()
	if err != nil {
		return nil, fmt.Errorf("the demo's template builds: %w", err)
	}
	older, err := f.older.Encode()
	if err != nil {
		return nil, fmt.Errorf("the demo's older template builds: %w", err)
	}
	objects := make([]client.Object, 0, len(classes))
	for i := range classes {
		c := &classes[i]
		if c.Annotations == nil {
			c.Annotations = map[string]string{}
		}
		c.Annotations[siteTimeZoneAnnotation] = "Europe/Zurich"
		switch templates.Distribution(strings.TrimPrefix(c.Name, provisioner.ClassPrefix)) {
		case templates.Kubeadm:
			c.Annotations[provisioner.KubeadmVersionsAnnotation] = string(kubeadm)
			c.Annotations[provisioner.NodeImageBuildsAnnotation], c.Annotations[provisioner.NodeImageOlderAnnotation] = builds, older
		case templates.Talos:
			c.Annotations[provisioner.TalosTemplatesAnnotation] = templates.DefaultTalosVersion
		case templates.RKE2:
			fips := templates.DefaultNodeOS
			fips.FIPS = true
			c.Annotations[provisioner.NodeOSTemplatesAnnotation] = nodeOS + "," + fips.String()
			c.Annotations[provisioner.NodeImageBuildsAnnotation], c.Annotations[provisioner.NodeImageOlderAnnotation] = builds, older
		case templates.K3s:
			c.Annotations[provisioner.NodeOSTemplatesAnnotation] = nodeOS
			c.Annotations[provisioner.NodeImageBuildsAnnotation], c.Annotations[provisioner.NodeImageOlderAnnotation] = builds, older
		}
		c.Annotations[provisioner.SnapshotStoragesAnnotation] = storage
		c.Annotations[provisioner.BackupTargetsAnnotation] = string(f.data.BackupTargets)
		objects = append(objects, c)
	}
	return objects, nil
}

const demoTemplateVMID = 9000

func (f *demoFleet) templateLines() error {
	f.builds, f.older = provisioner.NodeImageBuilds{}, provisioner.NodeImageBuilds{}
	vmid := demoTemplateVMID
	add := func(t *templates.Template) {
		f.templates = append(f.templates, pve.Member{
			VMID: vmid, Node: f.data.ProxmoxNodes[vmid%len(f.data.ProxmoxNodes)], Type: memberQEMU, Name: t.Name, Template: 1, Tags: strings.Join(t.Tags, ";"),
			Notes: templates.Notes("", templates.DefaultHardware("x86-64-v2-AES"), nil),
		})
		vmid++
	}
	for _, l := range f.data.TemplateBuilds {
		line, err := templates.Plan(&templates.Request{Distribution: l.Distribution, KubernetesVersion: l.KubernetesVersion})
		if err != nil {
			return fmt.Errorf("the demo's template line %s: %w", l.Distribution, err)
		}
		if len(l.Builds) == 0 {
			add(&line)
			continue
		}
		for _, b := range l.Builds {
			_, finished := f.lastRefresh()
			at := finished.AddDate(0, 0, -b.AgoDays).Truncate(time.Minute)
			build, err := line.Build(at)
			if err != nil {
				return fmt.Errorf("the demo's template line %s: %w", l.Distribution, err)
			}
			add(&build)
			recorded := f.builds
			if b.Older {
				recorded = f.older
			}
			key := templates.LineKey(build.Tags)
			recorded[key] = append(recorded[key], at)
		}
	}
	return nil
}

const demoZone = "Europe/Zurich"

func demoLocation() *time.Location {
	loc, err := time.LoadLocation(demoZone)
	if err != nil {
		return time.UTC
	}
	return loc
}

func (f *demoFleet) lastRefresh() (time.Time, time.Time) {
	loc := demoLocation()
	now := f.now.In(loc)
	started := time.Date(now.Year(), now.Month(), now.Day()-int(now.Weekday()), 1, 0, 0, 0, loc)
	finished := started.Add(41 * time.Minute)
	if finished.After(now) {
		started = started.AddDate(0, 0, -7)
		finished = started.Add(41 * time.Minute)
	}
	return started, finished
}

func (f *demoFleet) settingsObjects() []client.Object {
	now := f.now.UTC()
	started, finished := f.lastRefresh()
	refresh := &corev1.ConfigMap{Data: map[string]string{
		provisioner.RefreshWeekday: "Sun", provisioner.RefreshTime: "01:00", provisioner.RefreshTimeZone: demoZone,
		provisioner.RefreshSoakHours: "24", provisioner.RefreshCreatorBuilds: "false",
		provisioner.RefreshState: runSucceeded, provisioner.RefreshTrigger: "schedule",
		provisioner.RefreshStarted:  started.Format(time.RFC3339),
		provisioner.RefreshFinished: finished.Format(time.RFC3339),
		provisioner.RefreshLines:    "rke2-almalinux-10, k3s-almalinux-10, kubeadm-v1.37.1-almalinux-10, kubeadm-v1.36.5-almalinux-10",
	}}
	refresh.Namespace, refresh.Name = demoClassNamespace, provisioner.TemplateRefreshName
	var pins strings.Builder
	for _, p := range f.data.ReleasePins {
		file, script := demoDigest(p.Version, "checksums"), demoDigest(p.Version, "install.sh")
		at := now.AddDate(0, 0, -p.AgoDays).Truncate(time.Minute)
		fmt.Fprintf(&pins, "%s %s %s # added by %s at %s\n", p.Version, file, script, p.By, at.Format(time.RFC3339))
	}
	pinned := &corev1.ConfigMap{Data: map[string]string{"pins": pins.String()}}
	pinned.Namespace, pinned.Name = demoClassNamespace, provisioner.ReleasePinsName
	return []client.Object{refresh, pinned}
}

func demoDigest(version, file string) string {
	sum := sha256.Sum256([]byte(version + " " + file))
	return hex.EncodeToString(sum[:])
}

func (f *demoFleet) markLast(d *demoCluster, m *clusterv1.Machine, node string) {
	if d.Held {
		m.Annotations = map[string]string{
			clusterv1.MachineSkipRemediationAnnotation: "",
			provisioner.HoldAnnotation:                 "Proxmox VE node " + node + " is in maintenance",
			provisioner.HoldSinceAnnotation:            f.now.Add(-7 * time.Minute).Format(time.RFC3339),
			provisioner.HoldUntilAnnotation:            f.now.Add(23 * time.Minute).Format(time.RFC3339),
		}
	}
	if d.SilencedNode {
		if m.Annotations == nil {
			m.Annotations = map[string]string{}
		}
		m.Annotations[provisioner.SilenceAnnotation] = f.now.Add(3 * time.Hour).UTC().Format(time.RFC3339)
	}
}

func (f *demoFleet) addOns(d *demoCluster, created time.Time) {
	for _, a := range d.AddOns {
		f.objects = append(f.objects, demoAddOn(d, a, f.data.AddOns[a], created))
		if a == demoPluginAddon {
			f.objects = append(f.objects, demoPluginRelease(d, a))
		}
	}
}

func (f *demoFleet) add(d *demoCluster, vmid *int) error {
	created := f.now.AddDate(0, 0, -d.AgeDays)
	c := f.cluster(d, created)
	names, err := provisioner.NamesFor(demoPool, c.Namespace, c.Name)
	if err != nil {
		return fmt.Errorf("the demo's cluster %s: %w", d.Name, err)
	}
	f.objects = append(f.objects, c, demoControlPlaneObject(d, created), f.workerPool(d, created))
	var machines []*clusterv1.Machine
	for i := range d.ControlPlanes {
		machines = append(machines, f.machine(d, controlPlaneRole, int(i), created))
	}
	for i := range d.Workers {
		machines = append(machines, f.machine(d, workerPool, int(i), created))
	}
	f.addHealthChecks(d)
	server := fmt.Sprintf("https://10.20.%d.10:6443", d.Subnet)
	for _, id := range []provisioner.Identity{provisioner.IdentityHealth, provisioner.IdentityLogs, provisioner.IdentityAlerts, provisioner.IdentityBackups, provisioner.IdentityNodes} {
		f.objects = append(f.objects, f.identity(d.Name, id, server))
	}
	if d.Distribution == templates.Talos {
		f.objects = append(f.objects, &corev1.Secret{
			Namespace: demoNamespace, Name: provisioner.TalosconfigSecret(d.Name),
			Data: map[string][]byte{provisioner.TalosconfigKey: []byte("demo")},
		})
	}
	f.objects = append(f.objects, &corev1.Secret{
		Namespace: demoNamespace, Name: d.Name + "-kubeconfig",
		Data: map[string][]byte{"value": fmt.Appendf(nil, "apiVersion: v1\nkind: Config\nclusters:\n- name: %[1]s\n  cluster:\n    server: https://192.0.2.%[2]d:6443\ncontexts:\n- name: %[1]s\n  context:\n    cluster: %[1]s\n    user: admin\ncurrent-context: %[1]s\nusers:\n- name: admin\n  user:\n    token: demo\n", d.Name, d.Subnet)},
	})
	f.addOns(d, created)
	if slices.Contains(d.AddOns, "backups") {
		f.objects = append(f.objects, &corev1.Secret{
			Namespace: demoNamespace, Name: provisioner.CredentialName(d.Name, backupPurpose), Type: provisioner.CredentialType,
			Labels:      map[string]string{provisioner.CredentialLabel: backupPurpose},
			Annotations: map[string]string{provisioner.CredentialSetBy: "demo@pve", provisioner.CredentialSetAt: created.Format(time.RFC3339)},
			Data:        map[string][]byte{"value": []byte("demo")},
		})
	}
	if d.NodeCustomisation != nil {
		var n provisioner.NodeCustomisation
		if err := json.Unmarshal(d.NodeCustomisation, &n); err != nil {
			return fmt.Errorf("the demo's node customisation of %s: %w", d.Name, err)
		}
		f.objects = append(f.objects, demoReferences(&n)...)
	}
	nodes := f.data.ProxmoxNodes
	hosts := slices.DeleteFunc(slices.Clone(nodes), func(n string) bool {
		return d.AvoidSkewedNode && n == f.skewedNode() || !d.OnUnreachableNode && n == f.unreachable().Node
	})
	for i, m := range machines {
		if i == len(machines)-1 {
			f.markLast(d, m, nodes[i%len(nodes)])
		}
		f.objects = append(f.objects, m)
		mem := int64(8) * demoGiB
		if !isControlPlane(m) {
			mem = 16 * demoGiB
		}
		f.members[names.Pool] = append(f.members[names.Pool], pve.Member{
			VMID: *vmid, Node: hosts[i%len(hosts)], Type: memberQEMU, Name: m.Spec.InfrastructureRef.Name,
			Status: f.vmStatus(d, m, i), CPU: 0.08 + float64((*vmid*7)%23)/100, Cores: 4, Memory: mem * int64(40+(*vmid*13)%35) / 100, MaxMem: mem,
			Uptime: int64(f.now.Sub(m.CreationTimestamp.Time).Seconds()),
		})
		*vmid++
	}
	if h := d.TalosHold; h != nil {
		f.objects = append(f.objects, &corev1.Event{
			Namespace: c.Namespace, Name: d.Name + ".talos-drain-blocked",
			InvolvedObject: corev1.ObjectReference{Kind: "Cluster", Namespace: c.Namespace, Name: c.Name},
			Type:           corev1.EventTypeWarning, Reason: "TalosDrainBlocked",
			Message:       fmt.Sprintf("node %s is held while it drains: %s", machines[0].Name, strings.TrimPrefix(h.held(machines[0].Name), "Draining "+machines[0].Name+": ")),
			LastTimestamp: metav1.NewTime(f.now.Add(-time.Duration(h.SinceMinutes-1) * time.Minute)),
		})
	}
	f.objects = append(f.objects, f.settlingEvents(c, d, machines)...)
	f.rolloutEvents(d, c, machines)
	f.workloads[server] = f.workload(d, machines)
	return nil
}

func (f *demoFleet) rolloutEvents(d *demoCluster, c *clusterv1.Cluster, machines []*clusterv1.Machine) {
	if d.Upgrade == nil {
		return
	}
	var workers []*clusterv1.Machine
	for _, m := range machines {
		if !isControlPlane(m) {
			workers = append(workers, m)
		}
	}
	if len(workers) < 2 {
		return
	}
	event := func(m *clusterv1.Machine, reason, message string, count int32, first, last time.Duration) {
		f.objects = append(f.objects, &corev1.Event{
			Namespace: c.Namespace, Name: m.Name + "." + strings.ToLower(reason),
			InvolvedObject: corev1.ObjectReference{Kind: "Machine", Namespace: c.Namespace, Name: m.Name},
			Type:           corev1.EventTypeNormal, Reason: reason, Message: message, Count: count,
			FirstTimestamp: metav1.NewTime(f.now.Add(-first)), LastTimestamp: metav1.NewTime(f.now.Add(-last)),
		})
	}
	event(workers[0], "WaitingForNode", "Waiting for the node to join", 6, 100*time.Second, 10*time.Second)
	event(workers[1], "DrainingNode", "Draining the node before deleting it", 3, 2*time.Minute, 20*time.Second)
}

func isControlPlane(m *clusterv1.Machine) bool {
	_, ok := m.Labels[clusterv1.MachineControlPlaneLabel]
	return ok
}

func (f *demoFleet) clusterVariables(d *demoCluster) []clusterv1.ClusterVariable {
	vars := map[string]json.RawMessage{
		"controlPlaneEndpoint": json.RawMessage(fmt.Sprintf(`"10.20.%d.10"`, d.Subnet)),
		settingNetwork: json.RawMessage(fmt.Sprintf(
			`{"bridge":"vmbr0","addresses":["10.20.%[1]d.11-10.20.%[1]d.60"],"prefix":24,"gateway":"10.20.%[1]d.1","dnsServers":["10.20.0.53"]}`, d.Subnet)),
	}
	maps.Copy(vars, f.data.Settings)
	vars[etcdVariable] = json.RawMessage(fmt.Sprintf(`{"quotaGiB":%d}`, provisioner.DefaultEtcdQuotaGiB))
	vars["etcdSnapshots"] = json.RawMessage(`{"enabled":true,"schedule":"0 */12 * * *","keep":14}`)
	if d.Distribution == templates.Talos {
		vars[provisioner.TalosVersionVariable] = json.RawMessage(`"` + templates.DefaultTalosVersion + `"`)
	} else {
		vars[provisioner.NodeOSVariable] = f.data.NodeOS
	}
	for _, a := range d.AddOns {
		vars[a] = f.data.AddOns[a].Value
	}
	if d.WorkerNodes != nil {
		vars[workerNodesVariable] = d.WorkerNodes
	}
	if d.NodeCustomisation != nil {
		vars[provisioner.NodeCustomisationVariable] = d.NodeCustomisation
	}
	out := make([]clusterv1.ClusterVariable, 0, len(vars))
	for _, name := range slices.Sorted(maps.Keys(vars)) {
		out = append(out, clusterv1.ClusterVariable{Name: name, Value: apiextensionsv1.JSON{Raw: vars[name]}})
	}
	return out
}

func (f *demoFleet) heldConditions(d *demoCluster) []metav1.Condition {
	var out []metav1.Condition
	if d.Held {
		since := f.now.Add(-7 * time.Minute)
		out = append(out, metav1.Condition{
			Type: provisioner.RemediationHeldCondition, Status: metav1.ConditionTrue, Reason: provisioner.HeldNodeMaintenance, LastTransitionTime: metav1.NewTime(since),
			Message: fmt.Sprintf("%s-%s-%s: Proxmox VE node %s is in maintenance, replacement waits until %s",
				d.Name, workerPool, demoSuffix(d.Name, workerPool, int(d.Workers-1)), f.data.ProxmoxNodes[int(d.ControlPlanes+d.Workers-1)%len(f.data.ProxmoxNodes)],
				since.Add(30*time.Minute).UTC().Format("15:04 MST")),
		})
	}
	sample := strings.NewReplacer(
		"{machine}", fmt.Sprintf("%s-%s-%s", d.Name, controlPlaneRole, demoSuffix(d.Name, controlPlaneRole, 0)),
		"{soon}", f.now.AddDate(0, 0, demoCertificateDays).UTC().Format(time.DateOnly),
	)
	for _, n := range d.Conditions {
		out = append(out, metav1.Condition{
			Type: n.Type, Status: metav1.ConditionTrue, Reason: n.Reason, Message: sample.Replace(n.Message),
			LastTransitionTime: metav1.NewTime(f.now.Add(-time.Duration(n.AgoHours) * time.Hour)),
		})
	}
	if d.HARulesPending != "" {
		out = append(out, metav1.Condition{
			Type: provisioner.HARulesPendingCondition, Status: metav1.ConditionTrue, Reason: "MixedVersions",
			Message: d.HARulesPending, LastTransitionTime: metav1.NewTime(f.now.Add(-40 * time.Minute)),
		})
	}
	if d.LackingMemory != "" {
		out = append(out, metav1.Condition{
			Type: provisioner.NodesLackMemoryCondition, Status: metav1.ConditionTrue, Reason: "NoRoom",
			Message: d.LackingMemory, LastTransitionTime: metav1.NewTime(f.now.Add(-25 * time.Minute)),
		})
	}
	return out
}

func (f *demoFleet) cluster(d *demoCluster, created time.Time) *clusterv1.Cluster {
	cp, workers := d.ControlPlanes, d.Workers
	pods, services := "10.42.0.0/16", "10.43.0.0/16"
	if d.Distribution == templates.Kubeadm || d.Distribution == templates.Talos {
		pods, services = "10.244.0.0/16", "10.96.0.0/12"
	}
	c := &clusterv1.Cluster{
		Namespace: demoNamespace, Name: d.Name, UID: types.UID("demo-" + d.Name), Generation: 4,
		CreationTimestamp: metav1.NewTime(created), Annotations: map[string]string{createdBy: demoUser},
		Spec: clusterv1.ClusterSpec{
			ClusterNetwork:       clusterv1.ClusterNetwork{Pods: clusterv1.NetworkRanges{CIDRBlocks: []string{pods}}, Services: clusterv1.NetworkRanges{CIDRBlocks: []string{services}}},
			ControlPlaneEndpoint: clusterv1.APIEndpoint{Host: fmt.Sprintf("10.20.%d.10", d.Subnet), Port: 6443},
			ControlPlaneRef: clusterv1.ContractVersionedObjectReference{
				APIGroup: demoControlPlanes[d.Distribution].Group, Kind: demoControlPlanes[d.Distribution].Kind, Name: d.Name + "-control-plane",
			},
			Topology: clusterv1.Topology{
				ClassRef:     clusterv1.ClusterClassRef{Name: provisioner.ClassPrefix + string(d.Distribution), Namespace: demoClassNamespace},
				Version:      d.Version,
				ControlPlane: clusterv1.ControlPlaneTopology{Replicas: &cp},
				Workers:      clusterv1.WorkersTopology{MachineDeployments: []clusterv1.MachineDeploymentTopology{{Class: workerClass, Name: workerPool, Replicas: &workers}}},
				Variables:    f.clusterVariables(d),
			},
		},
	}
	c.Annotations[provisioner.EtcdStatusAnnotation] = f.etcdStatus(d)
	taken := f.now.Add(-time.Duration(d.EtcdSnapshotAgoMinutes) * time.Minute)
	if d.EtcdSnapshotAgoMinutes > 0 {
		c.Annotations[provisioner.EtcdSnapshotAnnotation] = fmt.Sprintf(`{"name":"etcd-%s.db.age","time":%q}`, taken.UTC().Format("20060102T150405Z"), taken.UTC().Format(time.RFC3339))
	}
	since := metav1.NewTime(created.Add(9 * time.Minute))
	upToDateCP, upToDateWorkers, readyWorkers := cp, workers, workers
	reconciled := metav1.Condition{
		Type: clusterv1.ClusterTopologyReconciledCondition, Status: metav1.ConditionTrue, Reason: clusterv1.ClusterTopologyReconcileSucceededReason, LastTransitionTime: since,
	}
	if u := d.Upgrade; u != nil {
		started := f.now.Add(-14 * time.Minute)
		upToDateWorkers, readyWorkers = workers-1, workers-1
		reconciled = metav1.Condition{
			Type: clusterv1.ClusterTopologyReconciledCondition, Status: metav1.ConditionFalse, Reason: clusterv1.ClusterTopologyReconciledClusterUpgradingReason,
			Message: "Cluster is upgrading to " + d.Version, LastTransitionTime: metav1.NewTime(started),
		}
		raw, _ := json.Marshal(changeRecord{By: demoUser, From: u.From, At: started, Settings: u.Change}) //nolint:errchkjson // strings and a time
		c.Annotations[changeAnnotation] = string(raw)
		c.Generation++
	}
	if d.ProxmoxVersions != "" {
		c.Annotations[provisioner.ProxmoxVersionsAnnotation] = d.ProxmoxVersions
	}
	if d.NodeMTUs != "" {
		c.Annotations[provisioner.NodeMTUsAnnotation] = d.NodeMTUs
	}
	if h := d.TalosHold; h != nil {
		node := fmt.Sprintf("%s-%s-%s", d.Name, controlPlaneRole, demoSuffix(d.Name, controlPlaneRole, 0))
		since := f.now.Add(-time.Duration(h.SinceMinutes) * time.Minute).UTC().Format(time.RFC3339)
		c.Annotations[provisioner.TalosUpgradingAnnotation] = fmt.Sprintf("%s to %s since %s", node, h.To, since)
		c.Annotations[provisioner.TalosWaitingAnnotation] = h.held(node)
	}
	conditions := []metav1.Condition{
		{Type: clusterv1.AvailableCondition, Status: metav1.ConditionTrue, Reason: clusterv1.AvailableReason, LastTransitionTime: since},
		{Type: clusterv1.ClusterControlPlaneInitializedCondition, Status: metav1.ConditionTrue, Reason: clusterv1.ClusterControlPlaneInitializedReason, LastTransitionTime: since},
		{Type: provisioner.KubehengeReadyCondition, Status: metav1.ConditionTrue, Reason: clusterv1.ReadyReason, LastTransitionTime: since},
		reconciled,
	}
	if d.EtcdSnapshotAgoMinutes > 0 {
		conditions = append(conditions, metav1.Condition{
			Type: provisioner.EtcdSnapshotCondition, Status: metav1.ConditionTrue, Reason: "Taken", LastTransitionTime: metav1.NewTime(taken),
		})
	}
	if d.VMsMissing {
		conditions = append(conditions, metav1.Condition{
			Type: provisioner.VMsMissingCondition, Status: metav1.ConditionTrue, Reason: provisioner.VMsMissingReason,
			Message: provisioner.VMsMissingMessage(int(d.ControlPlanes + d.Workers)), LastTransitionTime: since,
		})
	}
	var cpVersions, workerVersions []clusterv1.StatusVersion
	if u := d.Upgrade; u != nil {
		cpVersions = []clusterv1.StatusVersion{{Version: d.Version, Replicas: cp}}
		workerVersions = []clusterv1.StatusVersion{{Version: u.From, Replicas: workers - 1}, {Version: d.Version, Replicas: 1}}
	}
	c.Status = clusterv1.ClusterStatus{
		Phase:              string(clusterv1.ClusterPhaseProvisioned),
		ObservedGeneration: c.Generation,
		Initialization:     clusterv1.ClusterInitializationStatus{InfrastructureProvisioned: new(true), ControlPlaneInitialized: new(true)},
		Conditions:         conditions,
		ControlPlane: &clusterv1.ClusterControlPlaneStatus{
			DesiredReplicas: &cp, Replicas: &cp, ReadyReplicas: &cp, AvailableReplicas: &cp, UpToDateReplicas: &upToDateCP,
			Versions: cpVersions,
		},
		Workers: &clusterv1.WorkersStatus{
			DesiredReplicas: &workers, Replicas: &workers, ReadyReplicas: &readyWorkers, AvailableReplicas: &readyWorkers, UpToDateReplicas: &upToDateWorkers,
			Versions: workerVersions,
		},
	}
	c.Status.Conditions = append(c.Status.Conditions, f.heldConditions(d)...)
	if d.Paused {
		c.Spec.Paused = new(true)
	}
	f.waitForWindow(c, d.AddonChanges)
	f.etcdTrouble(c, d, since)
	return c
}

func (f *demoFleet) etcdTrouble(c *clusterv1.Cluster, d *demoCluster, since metav1.Time) {
	if d.QuorumLost {
		since := f.now.Add(-14 * time.Minute)
		lost := d.ControlPlanes - demoQuorumLostVMs
		c.Status.Conditions = append(c.Status.Conditions, metav1.Condition{
			Type: provisioner.QuorumLostCondition, Status: metav1.ConditionTrue, Reason: provisioner.QuorumLostReason, LastTransitionTime: metav1.NewTime(since),
			Message: fmt.Sprintf("%d of %d control-plane machines have a running VM, and etcd needs %d. The API has been silent for 10m0s or more.",
				lost, d.ControlPlanes, d.ControlPlanes/2+1),
		})
		c.Status.ControlPlane.ReadyReplicas, c.Status.ControlPlane.AvailableReplicas = &lost, new(int32)
	}
	if d.EtcdFsyncMs > 0 {
		members := make([]provisioner.MemberFsync, 0, d.ControlPlanes)
		for i := range d.ControlPlanes {
			members = append(members, provisioner.MemberFsync{
				Member: fmt.Sprintf("%s-%s-%s", d.Name, controlPlaneRole, demoSuffix(d.Name, controlPlaneRole, int(i))), P99: time.Duration(d.EtcdFsyncMs) * time.Millisecond, Syncs: demoFsyncs,
			})
		}
		if cond := provisioner.EtcdLatencyConditionOf(members); cond != nil {
			cond.Type, cond.LastTransitionTime = provisioner.EtcdLatencyCondition, since
			c.Status.Conditions = append(c.Status.Conditions, *cond)
		}
	}
}

func (f *demoFleet) waitForWindow(c *clusterv1.Cluster, changes []provisioner.AddonChange) {
	if len(changes) == 0 {
		return
	}
	now := f.now.In(demoLocation())
	opens := time.Date(now.Year(), now.Month(), now.Day()+(int(time.Saturday)-int(now.Weekday())+7)%7, 2, 0, 0, 0, demoLocation())
	if !opens.After(now) {
		opens = opens.AddDate(0, 0, 7)
	}
	opens = opens.UTC()
	raw, _ := json.Marshal(provisioner.AddonChangesStatus{Opens: opens, Changes: changes}) //nolint:errchkjson // strings and a time
	c.Annotations[provisioner.AddonChangesAnnotation] = string(raw)
	c.Status.Conditions = append(c.Status.Conditions, metav1.Condition{
		Type: provisioner.AddonChangesPendingCondition, Status: metav1.ConditionTrue, Reason: provisioner.AddonChangesWaiting,
		Message: "Add-on changes wait for the upgrade window, which opens " + opens.Format(time.RFC3339), LastTransitionTime: metav1.NewTime(f.now.Add(-2 * time.Hour)),
	})
}

const demoFsyncs = 48000

func demoCondition(kind, reason string, at time.Time) map[string]any {
	return map[string]any{"type": kind, statusKey: string(metav1.ConditionTrue), "reason": reason, "lastTransitionTime": at.Format(time.RFC3339)}
}

func demoControlPlaneObject(d *demoCluster, created time.Time) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(demoControlPlanes[d.Distribution])
	u.SetNamespace(demoNamespace)
	u.SetName(d.Name + "-control-plane")
	u.SetLabels(map[string]string{clusterv1.ClusterNameLabel: d.Name})
	at := created.Add(9 * time.Minute)
	u.Object[statusKey] = map[string]any{"conditions": []any{
		demoCondition(clusterv1.AvailableCondition, clusterv1.AvailableReason, at),
		demoCondition(clusterv1.ReadyCondition, clusterv1.ReadyReason, at),
	}}
	return u
}

func (f *demoFleet) workerPool(d *demoCluster, created time.Time) *clusterv1.MachineDeployment {
	replicas := d.Workers
	upToDate, ready := replicas, replicas
	conditions := []metav1.Condition{{
		Type: clusterv1.AvailableCondition, Status: metav1.ConditionTrue, Reason: clusterv1.MachineDeploymentAvailableReason, LastTransitionTime: metav1.NewTime(created),
	}}
	if d.Upgrade != nil {
		upToDate--
		ready--
		conditions = append(conditions, metav1.Condition{
			Type: clusterv1.MachineDeploymentRollingOutCondition, Status: metav1.ConditionTrue, Reason: clusterv1.MachineDeploymentRollingOutReason,
			Message: fmt.Sprintf("Rolling out %d not up-to-date replicas\n* Version %s is required", replicas-upToDate, d.Version), LastTransitionTime: metav1.NewTime(f.now.Add(-6 * time.Minute)),
		})
	}
	return &clusterv1.MachineDeployment{
		Namespace: demoNamespace, Name: d.Name + "-" + workerPool, CreationTimestamp: metav1.NewTime(created),
		Labels: map[string]string{clusterv1.ClusterNameLabel: d.Name, clusterv1.ClusterTopologyMachineDeploymentNameLabel: workerPool},
		Spec:   clusterv1.MachineDeploymentSpec{ClusterName: d.Name, Replicas: &replicas},
		Status: clusterv1.MachineDeploymentStatus{
			Replicas: &replicas, ReadyReplicas: &ready, AvailableReplicas: &ready, UpToDateReplicas: &upToDate, Conditions: conditions,
		},
	}
}

func (f *demoFleet) etcdStatus(d *demoCluster) string {
	status := provisioner.EtcdStatus{At: f.now.Add(-4 * time.Minute), QuotaBytes: provisioner.DefaultEtcdQuotaGiB * demoGiB}
	for i := range d.ControlPlanes {
		size := int64(90+30*i) << 20
		status.Members = append(status.Members, provisioner.EtcdMember{
			Name:   fmt.Sprintf("%s-%s-%s", d.Name, controlPlaneRole, demoSuffix(d.Name, controlPlaneRole, int(i))),
			Leader: i == 0, DBSize: size, DBSizeInUse: size * 3 / 4,
		})
	}
	raw, _ := json.Marshal(status) //nolint:errchkjson // numbers, strings and a time
	return string(raw)
}

func (f *demoFleet) machine(d *demoCluster, role string, i int, created time.Time) *clusterv1.Machine {
	labels := map[string]string{clusterv1.ClusterNameLabel: d.Name}
	host := 21 + i
	controlPlane := role == controlPlaneRole
	if controlPlane {
		host = 11 + i
		labels[clusterv1.MachineControlPlaneLabel] = ""
	} else {
		labels[clusterv1.ClusterTopologyMachineDeploymentNameLabel] = role
		labels[clusterv1.MachineDeploymentNameLabel] = d.Name + "-" + role
	}
	name := fmt.Sprintf("%s-%s-%s", d.Name, role, demoSuffix(d.Name, role, i))
	version, born := d.Version, created.Add(time.Duration(3+i)*time.Minute)
	if d.Upgrade != nil {
		switch {
		case controlPlane:
			born = f.now.Add(-11 * time.Minute)
		case i == 0:
			born = f.now.Add(-5 * time.Minute)
		default:
			version = d.Upgrade.From
		}
	}
	var nodeInfo *corev1.NodeSystemInfo
	if d.Distribution == templates.Talos {
		nodeInfo = &corev1.NodeSystemInfo{OSImage: "Talos (" + templates.DefaultTalosVersion + ")"}
	}
	m := &clusterv1.Machine{
		Namespace: demoNamespace, Name: name, Labels: labels, CreationTimestamp: metav1.NewTime(born),
		Spec: clusterv1.MachineSpec{
			ClusterName: d.Name, Version: version,
			InfrastructureRef: clusterv1.ContractVersionedObjectReference{APIGroup: "infrastructure.cluster.x-k8s.io", Kind: "ProxmoxMachine", Name: name},
		},
		Status: clusterv1.MachineStatus{
			Phase:     string(clusterv1.MachinePhaseRunning),
			NodeRef:   clusterv1.MachineNodeReference{Name: name},
			NodeInfo:  nodeInfo,
			Addresses: clusterv1.MachineAddresses{{Type: clusterv1.MachineInternalIP, Address: fmt.Sprintf("10.20.%d.%d", d.Subnet, host)}},
			Conditions: []metav1.Condition{{
				Type: clusterv1.MachineReadyCondition, Status: metav1.ConditionTrue, Reason: clusterv1.MachineReadyReason, LastTransitionTime: metav1.NewTime(born.Add(4 * time.Minute)),
			}, {
				Type: clusterv1.MachineAvailableCondition, Status: metav1.ConditionTrue, Reason: clusterv1.MachineAvailableReason, LastTransitionTime: metav1.NewTime(born.Add(4 * time.Minute)),
			}},
		},
	}
	if d.Upgrade != nil && !controlPlane {
		f.midRollout(m, i)
	}
	return m
}

func (f *demoFleet) midRollout(m *clusterv1.Machine, i int) {
	switch i {
	case 0:
		m.CreationTimestamp = metav1.NewTime(f.now.Add(-2 * time.Minute))
		m.Status.Phase, m.Status.NodeRef = string(clusterv1.MachinePhaseProvisioned), clusterv1.MachineNodeReference{}
		m.Status.Conditions = []metav1.Condition{
			{Type: clusterv1.MachineReadyCondition, Status: metav1.ConditionFalse, Reason: "NotReady", Message: "Waiting for the node to join", LastTransitionTime: m.CreationTimestamp},
			{Type: clusterv1.MachineInfrastructureReadyCondition, Status: metav1.ConditionTrue, Reason: clusterv1.ReadyReason, LastTransitionTime: metav1.NewTime(f.now.Add(-time.Minute))},
			{Type: clusterv1.MachineUpToDateCondition, Status: metav1.ConditionTrue, Reason: clusterv1.ReadyReason, LastTransitionTime: m.CreationTimestamp},
		}
	case 1:
		m.Finalizers = []string{clusterv1.MachineFinalizer}
		m.DeletionTimestamp = new(metav1.NewTime(f.now.Add(-3 * time.Minute)))
		m.Status.Phase = string(clusterv1.MachinePhaseDeleting)
		m.Status.Deletion = &clusterv1.MachineDeletionStatus{NodeDrainStartTime: metav1.NewTime(f.now.Add(-2 * time.Minute))}
		m.Spec.Deletion.NodeDrainTimeoutSeconds = new(provisioner.DefaultNodeDrainTimeoutSeconds)
		m.Status.Conditions = append(m.Status.Conditions, metav1.Condition{
			Type: clusterv1.MachineDeletingCondition, Status: metav1.ConditionTrue, Reason: clusterv1.MachineDeletingDrainingNodeReason,
			Message: "Drain not completed yet (started at " + m.Status.Deletion.NodeDrainStartTime.UTC().Format(time.RFC3339) + "):\n" +
				"* Pod shop/checkout-6d9f7c-4kq2z, shop/checkout-6d9f7c-9xw7m: cannot evict pod as it would violate the pod's disruption budget. " +
				"The disruption budget checkout needs 2 healthy pods and has 2 currently", LastTransitionTime: *m.DeletionTimestamp,
		})
	}
}

func demoSuffix(parts ...any) string {
	const (
		letters     = "bcdfghjklmnpqrstvwxz2456789"
		offsetBasis = 2166136261
		prime       = 16777619
		length      = 5
	)
	h := uint32(offsetBasis)
	for _, b := range fmt.Append(nil, parts...) {
		h = (h ^ uint32(b)) * prime
	}
	out := make([]byte, length)
	for i := range out {
		out[i] = letters[h%uint32(len(letters))]
		h = h/uint32(len(letters)) + prime
	}
	return string(out)
}

func (f *demoFleet) identity(cluster string, id provisioner.Identity, server string) *corev1.Secret {
	return &corev1.Secret{
		Namespace: demoNamespace, Name: provisioner.IdentitySecretName(cluster, id),
		Annotations: map[string]string{provisioner.IdentityExpiresAnnotation: f.now.Add(24 * time.Hour).Format(time.RFC3339)},
		Data:        map[string][]byte{provisioner.IdentityServerKey: []byte(server), provisioner.IdentityCAKey: []byte("demo"), provisioner.IdentityTokenKey: []byte("demo")},
	}
}

func demoReferences(n *provisioner.NodeCustomisation) []client.Object {
	secret := func(name, key string) client.Object {
		return &corev1.Secret{Namespace: demoNamespace, Name: name, Data: map[string][]byte{key: []byte("demo")}}
	}
	var out []client.Object
	for _, f := range n.Files {
		if f.Secret != nil {
			out = append(out, secret(f.Secret.Name, f.Secret.Key))
		}
	}
	if w := n.AuditWebhook; w != nil {
		key := w.Key
		if key == "" {
			key = provisioner.IdentityKubeconfigKey
		}
		out = append(out, secret(w.Secret, key))
	}
	if p := n.AuditPolicy; p != nil && p.ConfigMap != "" {
		out = append(out, &corev1.ConfigMap{Namespace: demoNamespace, Name: p.ConfigMap, Data: map[string]string{
			"policy.yaml": "apiVersion: audit.k8s.io/v1\nkind: Policy\nrules:\n  - level: Metadata\n",
		}})
	}
	return out
}

const demoPluginAddon, demoPluginVersion = "headlamp", "1.0.0"

func demoPlugin(now time.Time) (*unstructured.Unstructured, error) {
	checked := metav1.NewTime(now.Add(-2 * time.Hour).Truncate(time.Minute))
	p := provisioner.Plugin{
		Metadata: metav1.ObjectMeta{Namespace: demoClassNamespace, Name: provisioner.OfficialPlugin(demoPluginAddon)},
		Status:   provisioner.PluginStatus{Version: demoPluginVersion, Checked: &checked, Read: &checked},
	}
	object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&p)
	if err != nil {
		return nil, fmt.Errorf("the demo's plugin: %w", err)
	}
	u := &unstructured.Unstructured{Object: object}
	u.SetGroupVersionKind(provisioner.PluginGVK)
	return u, nil
}

func demoPluginRelease(d *demoCluster, addon string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(demoHelmChartProxy)
	u.SetNamespace(demoNamespace)
	u.SetName(d.Name + "-" + addon)
	u.SetAnnotations(map[string]string{"kubehenge.dev/plugin-version": demoPluginVersion})
	return u
}

func demoAddOn(d *demoCluster, name string, a demoAddOnData, created time.Time) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(demoHelmReleaseProxy)
	u.SetNamespace(demoNamespace)
	u.SetName(fmt.Sprintf("%s-%s-%s", d.Name, name, demoSuffix(d.Name, name)))
	u.SetLabels(map[string]string{clusterv1.ClusterNameLabel: d.Name})
	u.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: demoHelmChartProxy.GroupVersion().String(), Kind: chartProxyKind, Name: d.Name + "-" + name, UID: types.UID("demo")}})
	u.Object["spec"] = map[string]any{"releaseName": name, "releaseNamespace": a.Namespace, "chartName": a.Chart, "version": a.Version}
	u.Object[statusKey] = map[string]any{
		statusKey: "deployed", "revision": int64(3),
		"conditions": []any{demoCondition(clusterv1.ReadyCondition, clusterv1.ReadyReason, created.Add(12*time.Minute))},
	}
	return u
}

func (f *demoFleet) workload(d *demoCluster, machines []*clusterv1.Machine) *Workload {
	objects := make([]runtime.Object, 0, 4*len(machines))
	leased := make([]string, 0, len(machines))
	var pool provisioner.NodeSettings
	if d.WorkerNodes != nil {
		_ = json.Unmarshal(d.WorkerNodes, &pool)
	}
	for i, m := range machines {
		if m.Status.NodeRef.Name == "" {
			continue
		}
		node := demoNode(m)
		if d.Unsynced && i == len(machines)-1 {
			node.Status.Addresses[0].Address = demoUnsyncedAddress
		}
		if !isControlPlane(m) {
			drift := ""
			if i == len(machines)-1 {
				drift = d.DriftTaint
			}
			setPoolNodes(node, pool, drift)
		}
		objects = append(objects, node)
		leased = append(leased, node.Name)
		objects = append(objects, demoNodePods(d.Name, m, i)...)
	}
	objects = append(objects, f.settlingWarnings(d, machines)...)
	alerts, planted := "[]", map[string][]string{}
	if d.Crashing != "" {
		objects, alerts = f.crashing(d, machines[len(machines)-1].Name, objects)
		planted[crashNamespace+"/"+crashingPod(d)] = []string{
			`level=info msg="invoice worker starting"`,
			`level=info msg="connecting to the database" host=invoices-db.billing.svc port=5432`,
			`level=fatal msg="cannot reach the database" error="lookup invoices-db.billing.svc: no such host"`,
		}
	}
	velero := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), demoVeleroKinds, f.velero(d)...)
	f.finishingBackups(velero)
	objects = append(objects, demoThinWebhook()...)
	return &Workload{
		Kube:    f.renewingLeases(kubefake.NewClientset(objects...), leased),
		Metrics: demoDeprecatedAPIs,
		Dynamic: velero,
		planted: planted,
		Readyz: func(context.Context) (string, error) {
			return "[+]ping ok\n[+]log ok\n[+]etcd ok\n[+]etcd-readiness ok\n[+]informer-sync ok\nreadyz check passed\n", nil
		},
		Alerts: func(context.Context) ([]byte, error) { return []byte(alerts), nil },
	}
}

func demoNodePods(cluster string, m *clusterv1.Machine, i int) []runtime.Object {
	ns, apps := "apps", []string{"api", "frontend", "cache"}
	if isControlPlane(m) {
		ns, apps = "kube-system", []string{metricsServer}
	}
	pods := make([]runtime.Object, 0, len(apps))
	for j, app := range apps {
		name := fmt.Sprintf("%s-%s", app, demoSuffix(cluster, m.Name, j))
		pod := demoPod(ns, name, m.Name, m.CreationTimestamp.Time, "500m", fmt.Sprintf("%dMi", 512*(1+(i+j)%3)))
		pod.Labels = map[string]string{"k8s-app": app}
		pods = append(pods, pod)
	}
	return pods
}

func (f *demoFleet) settlingWarnings(d *demoCluster, machines []*clusterv1.Machine) []runtime.Object {
	if d.Upgrade == nil {
		return nil
	}
	control := machines[slices.IndexFunc(machines, isControlPlane)]
	joined := control
	warn := func(kind, namespace, name, reason, message string, ago time.Duration, count int32) *corev1.Event {
		return &corev1.Event{
			Namespace: namespace, Name: strings.ToLower(fmt.Sprintf("%s-%s.%s.%d", kind, name, reason, int(ago.Seconds()))),
			InvolvedObject: corev1.ObjectReference{Kind: kind, Namespace: namespace, Name: name},
			Type:           corev1.EventTypeWarning, Reason: reason, Message: message, Count: count,
			LastTimestamp: metav1.NewTime(f.now.Add(-ago)),
		}
	}
	api := "api-" + demoSuffix(d.Name, joined.Name, 0)
	metrics := metricsServer + "-" + demoSuffix(d.Name, control.Name, 0)
	const noNodename = "plugin type=\"cilium\" failed (add): stat /var/run/cilium/nodename: no such file or directory"
	return []runtime.Object{
		warn("Pod", "apps", api, "FailedCreatePodSandBox", "Failed to create pod sandbox: rpc error: "+noNodename, 3*time.Minute, 14),
		warn("Pod", "apps", api, "FailedMount", "MountVolume.SetUp failed: object \"apps\"/\"api-config\" not registered", 3*time.Minute, 4),
		warn("Node", "", joined.Name, "NetworkNotReady", "network is not ready: container runtime network not ready: cni plugin not ready", 150*time.Second, 9),
		warn("Node", "", joined.Name, "InvalidDiskCapacity", "invalid capacity 0 on image filesystem", 3*time.Minute, 1),
		warn("Pod", "kube-system", metrics, "Unhealthy", "Startup probe failed: HTTP probe failed with statuscode: 500", 7*time.Minute, 6),
		warn("HorizontalPodAutoscaler", "apps", "api", "FailedGetResourceMetric", "failed to get cpu usage: unable to get metrics for resource cpu: no metrics returned from resource metrics API", 7*time.Minute, 30),
		warn("Service", "apps", "api", "FailedToUpdateEndpointSlices", "Error updating Endpoint Slices for Service apps/api: failed to update api-x2k7d EndpointSlice: Node "+d.Name+"-md-0-old Not Found", 4*time.Minute, 6),
		warn("Pod", "kube-system", metrics, "Unhealthy", "Readiness probe failed: HTTP probe failed with statuscode: 500", 30*time.Second, 80),
	}
}

func (f *demoFleet) settlingEvents(c *clusterv1.Cluster, d *demoCluster, machines []*clusterv1.Machine) []client.Object {
	if d.Upgrade == nil {
		return nil
	}
	var joined *clusterv1.Machine
	for _, m := range machines {
		if !isControlPlane(m) {
			joined = m
			break
		}
	}
	event := func(kind, name, reason, message, eventType string, ago time.Duration, count int32) *corev1.Event {
		return &corev1.Event{
			Namespace: c.Namespace, Name: strings.ToLower(d.Name + "." + reason + "." + name),
			InvolvedObject: corev1.ObjectReference{Kind: kind, Namespace: c.Namespace, Name: name},
			Type:           eventType, Reason: reason, Message: message, Count: count,
			LastTimestamp: metav1.NewTime(f.now.Add(-ago)),
		}
	}
	return []client.Object{
		event("Cluster", c.Name, "ControlPlaneUnhealthy",
			"Waiting for control plane to pass preflight checks to continue reconciliation: [machine "+joined.Name+" does not have a node: condition is unknown (Waiting for node to be provisioned)]",
			corev1.EventTypeWarning, 2*time.Minute, 25),
	}
}

func (f *demoFleet) renewingLeases(kube *kubefake.Clientset, nodes []string) *kubefake.Clientset {
	kube.PrependReactor("list", "leases", func(k8stesting.Action) (bool, runtime.Object, error) {
		list := &coordinationv1.LeaseList{}
		for _, name := range nodes {
			list.Items = append(list.Items, *demoLease(name, f.current()))
		}
		return true, list, nil
	})
	return kube
}

const crashNamespace = "billing"

func crashingPod(d *demoCluster) string { return d.Crashing + "-" + demoSuffix(d.Crashing) }

func (f *demoFleet) crashing(d *demoCluster, worker string, objects []runtime.Object) ([]runtime.Object, string) {
	const namespace, restarts = crashNamespace, 14
	pod := demoPod(namespace, crashingPod(d), worker, f.now.Add(-50*time.Minute), "250m", "256Mi")
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(f.now.Add(-48 * time.Minute))}}
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name: pod.Spec.Containers[0].Name, RestartCount: restarts,
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: crashLoop, Message: "back-off 5m0s restarting failed container"}},
	}}
	objects = append(objects, pod, &corev1.Event{
		Namespace: namespace, Name: pod.Name + ".backoff",
		InvolvedObject: corev1.ObjectReference{Kind: podKind, Namespace: namespace, Name: pod.Name},
		Type:           corev1.EventTypeWarning, Reason: "BackOff", Message: "Back-off restarting failed container " + pod.Spec.Containers[0].Name, Count: restarts,
		LastTimestamp: metav1.NewTime(f.now.Add(-3 * time.Minute)),
	})
	raw, _ := json.Marshal([]map[string]any{{ //nolint:errchkjson // strings only
		"labels": map[string]string{
			"alertname": "KubePodCrashLooping", "severity": "warning", "namespace": namespace,
			"pod": pod.Name, "container": pod.Spec.Containers[0].Name,
		},
		"annotations": map[string]string{
			"summary":     "Pod is crash looping.",
			"description": "Pod " + namespace + "/" + pod.Name + " (" + pod.Spec.Containers[0].Name + `) is in waiting state (reason: "CrashLoopBackOff") on cluster .`,
		},
		"startsAt": f.now.Add(-35 * time.Minute).Format(time.RFC3339),
	}})
	return objects, string(raw)
}

func demoNode(m *clusterv1.Machine) *corev1.Node {
	labels := map[string]string{corev1.LabelHostname: m.Name}
	mem := "15Gi"
	if isControlPlane(m) {
		labels["node-role.kubernetes.io/control-plane"] = ""
		mem = "7Gi"
	}
	since := metav1.NewTime(m.CreationTimestamp.Add(3 * time.Minute))
	return &corev1.Node{
		Name: m.Status.NodeRef.Name, Labels: labels, CreationTimestamp: since,
		Status: corev1.NodeStatus{
			Addresses:   []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "192.0.2.10"}},
			NodeInfo:    corev1.NodeSystemInfo{KubeletVersion: m.Spec.Version},
			Allocatable: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4"), corev1.ResourceMemory: resource.MustParse(mem)},
			Conditions: []corev1.NodeCondition{
				{Type: corev1.NodeReady, Status: corev1.ConditionTrue, LastTransitionTime: since},
				{Type: corev1.NodeMemoryPressure, Status: corev1.ConditionFalse, LastTransitionTime: since},
				{Type: corev1.NodeDiskPressure, Status: corev1.ConditionFalse, LastTransitionTime: since},
				{Type: corev1.NodePIDPressure, Status: corev1.ConditionFalse, LastTransitionTime: since},
			},
		},
	}
}

func setPoolNodes(node *corev1.Node, pool provisioner.NodeSettings, driftTaint string) {
	for _, l := range pool.Labels {
		node.Labels[l.Key] = l.Value
	}
	node.Spec.Taints = pool.CoreTaints()
	if driftTaint != "" {
		node.Spec.Taints = append(node.Spec.Taints, corev1.Taint{Key: driftTaint, Effect: corev1.TaintEffectNoSchedule})
	}
}

func demoLease(node string, now time.Time) *coordinationv1.Lease {
	renewed, written := metav1.NewMicroTime(now), metav1.NewTime(now)
	return &coordinationv1.Lease{
		Namespace: corev1.NamespaceNodeLease, Name: node,
		ManagedFields: []metav1.ManagedFieldsEntry{{Manager: "kubelet", Operation: metav1.ManagedFieldsOperationUpdate, Time: &written}},
		Spec:          coordinationv1.LeaseSpec{RenewTime: &renewed},
	}
}

func demoPod(namespace, name, node string, started time.Time, cpu, memory string) *corev1.Pod {
	return &corev1.Pod{
		Namespace: namespace, Name: name, CreationTimestamp: metav1.NewTime(started),
		Spec: corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{
			Name: appName, Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
				corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(memory),
			}},
		}}},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			StartTime:  &metav1.Time{Time: started},
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(started)}},
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: appName, Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(started)}},
			}},
		},
	}
}

func (f *demoFleet) velero(d *demoCluster) []runtime.Object {
	if !slices.Contains(d.AddOns, "backups") {
		return nil
	}
	obj := func(kind, name string, labels map[string]string, body map[string]any) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: body}
		u.SetAPIVersion("velero.io/v1")
		u.SetKind(kind)
		u.SetNamespace(provisioner.VeleroNamespace)
		u.SetName(name)
		u.SetLabels(labels)
		return u
	}
	local := f.now.In(demoLocation())
	nightly := time.Date(local.Year(), local.Month(), local.Day(), 3, 0, 0, 0, demoLocation())
	if nightly.After(f.now) {
		nightly = nightly.AddDate(0, 0, -1)
	}
	objects := []runtime.Object{
		obj("BackupStorageLocation", "default", nil, map[string]any{statusKey: map[string]any{phaseKey: "Available"}}),
		obj("Schedule", provisioner.VeleroSchedule, nil, map[string]any{
			"spec":    map[string]any{"schedule": "CRON_TZ=Europe/Zurich 0 3 * * *"},
			statusKey: map[string]any{"lastBackup": nightly.Format(time.RFC3339), phaseKey: "Enabled"},
		}),
	}
	backup := func(name string, labels map[string]string, start time.Time, items int64) *unstructured.Unstructured {
		return obj("Backup", name, labels, map[string]any{
			"spec":    map[string]any{"storageLocation": "default"},
			statusKey: demoBackupDone(start, 3*time.Minute+20*time.Second, items),
		})
	}
	days := 7
	if d.Name != "web" {
		days = 3 + len(d.Name)%3
	}
	for day := range days {
		at := nightly.AddDate(0, 0, -day)
		objects = append(objects, backup(provisioner.VeleroSchedule+"-"+at.UTC().Format("20060102150405"),
			map[string]string{"velero.io/schedule-name": provisioner.VeleroSchedule}, at, int64(1184+day*3+len(d.Name))))
	}
	if d.Name != "web" {
		return objects
	}
	manual := backup("before-ingress-change", nil, f.now.Add(-2*24*time.Hour-5*time.Hour), 1179)
	manual.SetAnnotations(map[string]string{"kubehenge.dev/requested-by": demoUser})
	return append(objects, manual)
}

func (f *demoFleet) connect(server string, _ []byte, _ string) (*Workload, error) {
	w, ok := f.workloads[server]
	if !ok {
		return nil, fmt.Errorf("the demo has no cluster at %s", server)
	}
	return w, nil
}

type demoAccounts struct {
	fleet *demoFleet
}

var demoPrivileges = pve.Privileges{
	"VM.Audit": true, "VM.Allocate": true, "VM.Console": true, "VM.PowerMgmt": true, "Sys.Modify": true, "Sys.Audit": true,
	"Datastore.AllocateSpace": true, "Datastore.AllocateTemplate": true, "SDN.Use": true, "Permissions.Modify": true,
	"User.Modify": true, "Group.Allocate": true, "Realm.AllocateUser": true, "Pool.Allocate": true,
	"Pool.Audit": true, "VM.Config.CPU": true, "VM.Config.Cloudinit": true, "VM.Config.Disk": true, "VM.Config.HWType": true,
	"VM.Config.Memory": true, "VM.Config.Network": true, "VM.Config.Options": true, "Datastore.Allocate": true,
	"SDN.Audit": true, "Sys.AccessNetwork": true,
}

func demoTicket(username string) *pve.Ticket {
	return &pve.Ticket{Username: username, Ticket: demoName, CSRF: demoName, Issued: time.Now()}
}

func (*demoAccounts) SignIn(_ context.Context, username, _ string) (*pve.Ticket, *pve.Challenge, error) {
	return demoTicket(username), nil, nil
}

func (*demoAccounts) TokenUser(_ context.Context, token string) (*pve.Ticket, error) {
	user, _, ok := strings.Cut(token, "!")
	if !ok {
		user = demoUser
	}
	return demoTicket(user), nil
}

func (*demoAccounts) Answer(context.Context, *pve.Challenge, string, string) (*pve.Ticket, error) {
	return nil, pve.ErrAuthentication
}

func (*demoAccounts) Renew(_ context.Context, t *pve.Ticket) (*pve.Ticket, error) {
	return demoTicket(t.Username), nil
}

func (*demoAccounts) ListTokens(context.Context, *pve.Ticket, string) ([]pve.APIToken, error) {
	return nil, nil
}

func (*demoAccounts) CreateToken(_ context.Context, _ *pve.Ticket, user, name, _ string, _ int64, _ bool) (string, string, error) {
	return user + "!" + name, demoName, nil
}

func (*demoAccounts) DeleteToken(context.Context, *pve.Ticket, string, string) error { return nil }

func (*demoAccounts) Realms(context.Context) ([]pve.Realm, error) {
	return []pve.Realm{{Realm: "pve", Type: "pve", Comment: "Proxmox VE authentication server", Default: true}}, nil
}

func (*demoAccounts) OpenIDAuthURL(context.Context, string, string) (string, error) {
	return "", errDemo
}

func (*demoAccounts) OpenIDLogin(context.Context, string, string, string) (*pve.Ticket, error) {
	return nil, errDemo
}

func (*demoAccounts) Privileges(context.Context, *pve.Ticket, string) (pve.Privileges, error) {
	return demoPrivileges, nil
}

func (*demoAccounts) Version(context.Context, *pve.Ticket) (string, error) {
	return "9.0.3", nil
}

func (*demoAccounts) AllPrivileges(context.Context, *pve.Ticket) (map[string]pve.Privileges, error) {
	return map[string]pve.Privileges{"/": demoPrivileges}, nil
}

func (a *demoAccounts) Storages(context.Context, *pve.Ticket) ([]pve.Storage, error) {
	nodes := a.fleet.data.ProxmoxNodes
	list := make([]pve.Storage, 0, 2*len(nodes))
	for i, node := range nodes {
		list = append(list,
			pve.Storage{Storage: "local-lvm", Node: node, Content: []string{"images", "rootdir"}, Active: true, Avail: int64(610+40*i) * demoGiB, Total: 900 * demoGiB},
			pve.Storage{Storage: "local", Node: node, Content: []string{"iso", "import", "vztmpl"}, Active: true, Avail: 80 * demoGiB, Total: 100 * demoGiB},
		)
	}
	return list, nil
}

func (*demoAccounts) NodeVersions(context.Context, *pve.Ticket, []pve.Node) map[string]string {
	return nil
}

func (a *demoAccounts) Nodes(context.Context, *pve.Ticket) ([]pve.Node, error) {
	nodes := a.fleet.data.ProxmoxNodes
	list := make([]pve.Node, 0, len(nodes))
	for i, node := range nodes {
		n := pve.Node{Node: node, Online: true, Memory: int64(148+22*i) * demoGiB, MaxMemory: 384 * demoGiB}
		if fault := a.fleet.unreachable(); fault.Node == node {
			n.Online, n.Fault = false, fault.Reason
		}
		list = append(list, n)
	}
	return list, nil
}

func (*demoAccounts) Bridges(_ context.Context, _ *pve.Ticket, node string) ([]pve.Bridge, error) {
	return []pve.Bridge{{Bridge: "vmbr0", Node: node, CIDR: "10.20.0.2/16", Gateway: "10.20.0.1", CIDR6: "fd00:20::2/64", Gateway6: "fd00:20::1"}}, nil
}

func (*demoAccounts) DNS(context.Context, *pve.Ticket, string) (pve.NodeDNS, error) {
	return pve.NodeDNS{Servers: []string{"10.20.0.53"}, Search: "corp.example"}, nil
}

func (*demoAccounts) NodeTimeZone(context.Context, *pve.Ticket, string) (string, error) {
	return "Europe/Zurich", nil
}

func (f *demoFleet) skewedNode() string {
	if nodes := f.data.ProxmoxNodes; len(nodes) > 1 {
		return nodes[1]
	}
	return ""
}

func (a *demoAccounts) NodeTime(_ context.Context, _ *pve.Ticket, node string) (time.Time, error) {
	if node == a.fleet.skewedNode() {
		return a.fleet.current().Add(95 * time.Second), nil
	}
	return a.fleet.current(), nil
}

func (f *demoFleet) current() time.Time {
	if f.clock == nil {
		return f.now
	}
	return f.clock().UTC()
}

func (*demoAccounts) AccessNames(context.Context, *pve.Ticket) (pve.Names, error) {
	return pve.Names{}, nil
}

func (*demoAccounts) OnHDD(context.Context, *pve.Ticket, string, string, string) bool { return false }

func (*demoAccounts) NodeAddresses(context.Context, *pve.Ticket) (map[string]string, error) {
	return map[string]string{}, nil
}

func (*demoAccounts) APIReach(context.Context, *pve.Ticket) (*pve.APIReach, error) {
	return &pve.APIReach{Enabled: true}, nil
}

func (*demoAccounts) ClusterMembers(context.Context, *pve.Ticket) ([]string, error) {
	return nil, nil
}

func (*demoAccounts) NextID(context.Context, *pve.Ticket) (pve.NextID, error) {
	return pve.NextID{}, nil
}

func (*demoAccounts) VMIDs(context.Context, *pve.Ticket) ([]int, error) {
	return nil, nil
}

func (*demoAccounts) NodeAffinityRules(context.Context, *pve.Ticket) ([]pve.HARule, error) {
	return nil, nil
}

func (*demoAccounts) Network(context.Context, *pve.Ticket, string) (pve.Network, error) {
	return pve.Network{Zone: pve.LocalZone}, nil
}

func (*demoAccounts) VMMACs(context.Context, *pve.Ticket, string, int) ([]string, error) {
	return nil, nil
}

func (*demoAccounts) ManagementRuns(context.Context, *pve.Ticket) (bool, error) { return false, nil }

func (a *demoAccounts) VMs(context.Context, *pve.Ticket) ([]pve.Member, error) {
	var vms []pve.Member
	for _, pool := range slices.Sorted(maps.Keys(a.fleet.members)) {
		members := a.fleet.members[pool]
		for i := range members {
			m := members[i]
			m.Pool = pool
			vms = append(vms, m)
		}
	}
	return vms, nil
}

func (a *demoAccounts) PoolMembers(_ context.Context, _ *pve.Ticket, pool string) ([]pve.Member, error) {
	return a.fleet.members[pool], nil
}

func (a *demoAccounts) VMLoad(_ context.Context, _ *pve.Ticket, _ string, vmid int) ([]pve.LoadPoint, error) {
	const minutes = 60
	points := make([]pve.LoadPoint, 0, minutes)
	startSec := a.fleet.now.Add(-time.Hour).Unix()
	for i := range minutes {
		load := 0.1 + float64((vmid*31+i*17)%40)/200
		points = append(points, pve.LoadPoint{Time: startSec + int64(i*60), CPU: &load})
	}
	return points, nil
}

func (a *demoAccounts) Templates(context.Context, *pve.Ticket, string) ([]pve.Member, error) {
	return a.fleet.templates, nil
}

func (*demoAccounts) GuestNode(context.Context, *pve.Ticket, int) (string, error) { return "pve1", nil }

func (*demoAccounts) BackupCovers(context.Context, *pve.Ticket, int) (bool, error) { return true, nil }

func (*demoAccounts) AddApplianceBackup(context.Context, *pve.Ticket, int) (string, error) {
	return "", nil
}

func (*demoAccounts) ApplianceID(_ context.Context, _ *pve.Ticket, hint int, _ []string) (int, map[string]string, error) {
	return hint, nil, nil
}

func (*demoAccounts) DeleteVM(context.Context, *pve.Ticket, string, int) error { return errDemo }

func (*demoAccounts) StopVM(context.Context, *pve.Ticket, string, int) error   { return errDemo }
func (*demoAccounts) RebootVM(context.Context, *pve.Ticket, string, int) error { return errDemo }

func (*demoAccounts) ReleaseHA(context.Context, *pve.Ticket, string) error { return errDemo }

func (*demoAccounts) CheckAccessControl(context.Context, *pve.Ticket) error { return nil }

func (*demoAccounts) OldAccessControl(context.Context, *pve.Ticket) []string { return nil }

func (*demoAccounts) CreateUpgrader(context.Context, *pve.Ticket, *pve.Upgrader) (string, error) {
	return "", errDemo
}

func (*demoAccounts) ReplaceUpgraderToken(context.Context, *pve.Ticket, *pve.Upgrader) (string, error) {
	return "", errDemo
}

func (*demoAccounts) GrantUpgrader(context.Context, *pve.Ticket, *pve.Upgrader) error { return errDemo }

func (*demoAccounts) RevokeToken(context.Context, string) error { return errDemo }

func (*demoAccounts) DeleteUser(context.Context, *pve.Ticket, string) error { return errDemo }

func (*demoAccounts) DeleteRoles(context.Context, *pve.Ticket, []string) error { return errDemo }
