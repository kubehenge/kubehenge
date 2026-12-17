package provisioner

import (
	"context"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

type spaceSites struct {
	mu    sync.Mutex
	space []pve.Storage
}

func (s *spaceSites) Sites(context.Context) (*Sites, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &Sites{Storages: map[string]StorageSite{"local-lvm": {Nodes: []string{"pve1"}, Active: []string{"pve1"}}}, Space: s.space}, nil
}

func (s *spaceSites) set(kind string, freeGiB int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.space = []pve.Storage{{
		Storage: "local-lvm", Node: "pve1", Type: kind, Active: true, Content: []string{"images"},
		Avail: freeGiB << 30, Total: 2000 << 30,
	}}
}

func diskCluster(t *testing.T) *clusterv1.Cluster {
	t.Helper()
	web := cluster(
		clusterVariable(t, "controlPlaneMachine", map[string]int{"cores": 2, "memoryMiB": 2048, "diskGiB": 30}),
		clusterVariable(t, "workerMachine", map[string]int{"cores": 2, "memoryMiB": 2048, "diskGiB": 30}),
		clusterVariable(t, "storage", "local-lvm"),
	)
	web.Spec.Topology.ControlPlane.Replicas = ptr.To[int32](1)
	web.Spec.Topology.Workers.MachineDeployments = []clusterv1.MachineDeploymentTopology{{Class: "worker", Name: "md-0", Replicas: ptr.To[int32](2)}}
	return web
}

func webMachine(name, pool string, made bool) *clusterv1.Machine {
	labels := map[string]string{clusterv1.ClusterNameLabel: "web"}
	if pool == "" {
		labels[clusterv1.MachineControlPlaneLabel] = ""
	} else {
		labels[clusterv1.ClusterTopologyMachineDeploymentNameLabel] = pool
	}
	m := &clusterv1.Machine{Namespace: "team-a", Name: name, Labels: labels}
	m.Spec.ClusterName = "web"
	m.Spec.InfrastructureRef.Name = name
	m.Status.Initialization.InfrastructureProvisioned = new(made)
	return m
}

func clonedVM(name string, vmid int64) *unstructured.Unstructured {
	pm := &unstructured.Unstructured{}
	pm.SetGroupVersionKind(proxmoxMachineGVK)
	pm.SetNamespace("team-a")
	pm.SetName(name)
	pm.SetLabels(map[string]string{clusterv1.ClusterNameLabel: "web"})
	_ = unstructured.SetNestedField(pm.Object, vmid, "spec", "virtualMachineID")
	return pm
}

func placedOnSpace(t *testing.T, sites *spaceSites, objs ...client.Object) (*Placer, client.Client, *clusterv1.Cluster) {
	t.Helper()
	return placeOnSpace(t, diskCluster(t), sites, objs...)
}

func placeOnSpace(t *testing.T, web *clusterv1.Cluster, sites *spaceSites, objs ...client.Object) (*Placer, client.Client, *clusterv1.Cluster) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clusterv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	scheme.AddKnownTypeWithName(proxmoxMachineGVK, &unstructured.Unstructured{})
	scheme.AddKnownTypeWithName(proxmoxMachineGVK.GroupVersion().WithKind("ProxmoxMachineList"), &unstructured.UnstructuredList{})
	class := &clusterv1.ClusterClass{Name: "kubehenge-rke2", Namespace: "kubehenge-system"}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(append([]client.Object{class, web}, objs...)...).
		WithStatusSubresource(&clusterv1.Cluster{}).Build()
	nodes := &memNodes{free: map[string]int64{"pve1": 64_000}}
	return &Placer{Client: c, ClassNamespace: "kubehenge-system", Nodes: nodes, Sites: sites}, c, web
}

func spaceCondition(t *testing.T, c client.Client, web *clusterv1.Cluster) *metav1.Condition {
	t.Helper()
	got := &clusterv1.Cluster{}
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(web), got); err != nil {
		t.Fatal(err)
	}
	return meta.FindStatusCondition(got.Status.Conditions, StorageLacksSpaceCondition)
}

const shortOfSpace = "Storage local-lvm (on pve1) reserves each disk's whole size and has 10 GiB free. The machines still to be made need 90 GiB"

func TestPlacerSaysThickStorageLacksRoomForTheDisks(t *testing.T) {
	t.Parallel()
	sites := &spaceSites{}
	sites.set("lvm", 10)
	p, c, web := placedOnSpace(t, sites)
	p.placeAll(t.Context())
	if cond := spaceCondition(t, c, web); cond == nil || cond.Status != metav1.ConditionTrue || cond.Reason != "NoSpace" || cond.Message != shortOfSpace {
		t.Errorf("%s = %+v, want %q", StorageLacksSpaceCondition, cond, shortOfSpace)
	}
}

func TestPlacerNeverSaysThinStorageLacksRoom(t *testing.T) {
	t.Parallel()
	sites := &spaceSites{}
	sites.set("lvmthin", 10)
	p, c, web := placedOnSpace(t, sites)
	p.placeAll(t.Context())
	if cond := spaceCondition(t, c, web); cond != nil {
		t.Errorf("%s = %+v on thin storage", StorageLacksSpaceCondition, cond)
	}
}

func TestPlacerCountsOnlyTheDisksStillToBeMade(t *testing.T) {
	t.Parallel()
	sites := &spaceSites{}
	sites.set("lvm", 10)
	p, c, web := placedOnSpace(t, sites,
		webMachine("web-cp-a", "", true), webMachine("web-md-a", "md-0", true), webMachine("web-md-b", "md-0", true))
	p.placeAll(t.Context())
	if cond := spaceCondition(t, c, web); cond != nil {
		t.Errorf("%s = %+v for a running cluster", StorageLacksSpaceCondition, cond)
	}

	if err := c.Create(t.Context(), webMachine("web-md-c", "md-0", false)); err != nil {
		t.Fatal(err)
	}
	p.placeAll(t.Context())
	want := "Storage local-lvm (on pve1) reserves each disk's whole size and has 10 GiB free. The machines still to be made need 30 GiB"
	if cond := spaceCondition(t, c, web); cond == nil || cond.Message != want {
		t.Errorf("%s = %+v, want %q", StorageLacksSpaceCondition, cond, want)
	}
}

func TestPlacerCountsClonedVMsAsMade(t *testing.T) {
	t.Parallel()
	sites := &spaceSites{}
	sites.set("lvm", 10)
	p, c, web := placedOnSpace(t, sites,
		webMachine("web-cp-a", "", false), webMachine("web-md-a", "md-0", false), webMachine("web-md-b", "md-0", false),
		clonedVM("web-cp-a", 101), clonedVM("web-md-a", 102), clonedVM("web-md-b", 103))
	p.placeAll(t.Context())
	if cond := spaceCondition(t, c, web); cond != nil {
		t.Errorf("%s = %+v while every VM is cloned", StorageLacksSpaceCondition, cond)
	}
}

func autoscaledOnSpace(t *testing.T, sites *spaceSites, rec events.EventRecorder) (*Placer, client.Client, *clusterv1.Cluster) {
	t.Helper()
	web := diskCluster(t)
	md := &web.Spec.Topology.Workers.MachineDeployments[0]
	md.Replicas = nil
	md.Metadata.Annotations = map[string]string{AutoscalerMinAnnotation: "2", AutoscalerMaxAnnotation: "10"}
	p, c, web := placeOnSpace(t, web, sites,
		webMachine("web-cp-a", "", true), webMachine("web-md-a", "md-0", true), webMachine("web-md-b", "md-0", true))
	p.Events = rec
	return p, c, web
}

func TestPlacerLeavesAnAutoscaledPoolAtRestAlone(t *testing.T) {
	t.Parallel()
	sites := &spaceSites{}
	sites.set("lvm", 100)
	p, c, web := autoscaledOnSpace(t, sites, events.NewFakeRecorder(10))
	p.placeAll(t.Context())
	if cond := spaceCondition(t, c, web); cond != nil {
		t.Errorf("%s = %+v for a pool at 2 of 2 to 10 with nothing waiting", StorageLacksSpaceCondition, cond)
	}
}

func TestPlacerWarnsOnceThatTheAutoscaledMaximumLacksRoom(t *testing.T) {
	t.Parallel()
	sites := &spaceSites{}
	sites.set("lvm", 100)
	rec := events.NewFakeRecorder(10)
	p, c, web := autoscaledOnSpace(t, sites, rec)
	p.placeAll(t.Context())
	p.placeAll(t.Context())
	want := "Warning AutoscalerNoRoom Storage local-lvm (on pve1) has 100 GiB free. The pools at their most workers need 240 GiB"
	got := recorded(rec)
	if len(got) != 1 || got[0] != want {
		t.Errorf("events %q, want once %q", got, want)
	}
	if cond := spaceCondition(t, c, web); cond != nil {
		t.Errorf("%s = %+v for a maximum the autoscaler may never reach", StorageLacksSpaceCondition, cond)
	}
	sites.set("lvm", 240)
	p.placeAll(t.Context())
	if got := recorded(rec); len(got) != 0 {
		t.Errorf("events %q once the maximum fits", got)
	}
	sites.set("lvm", 100)
	p.placeAll(t.Context())
	if got := recorded(rec); len(got) != 1 {
		t.Errorf("events %q once the room is short again, want one", got)
	}
}

func TestPlacerClearsTheLackOfSpaceOnceTheDisksFit(t *testing.T) {
	t.Parallel()
	sites := &spaceSites{}
	sites.set("lvm", 10)
	p, c, web := placedOnSpace(t, sites)
	p.placeAll(t.Context())
	if cond := spaceCondition(t, c, web); cond == nil {
		t.Fatal("no condition while the storage is short")
	}
	sites.set("lvm", 90)
	p.placeAll(t.Context())
	if cond := spaceCondition(t, c, web); cond != nil {
		t.Errorf("%s = %+v once 90 GiB are free", StorageLacksSpaceCondition, cond)
	}
}

func TestPlacerCountsOnlyTheNodesTheTemplateReachesForDiskRoom(t *testing.T) {
	t.Parallel()
	web := diskCluster(t)
	p, c, web := placeOnSpace(t, web, &spaceSites{})
	local := StorageSite{Nodes: []string{"pve1", "pve2"}, Active: []string{"pve1", "pve2"}}
	space := func(node string, freeGiB int64) pve.Storage {
		return pve.Storage{Storage: "local-lvm", Node: node, Type: "lvm", Active: true, Content: []string{"images"}, Avail: freeGiB << 30, Total: 2000 << 30}
	}
	p.Nodes = &memNodes{free: map[string]int64{"pve1": 64_000, "pve2": 64_000}}
	p.Sites = fixedSites{&Sites{
		Storages:  map[string]StorageSite{"local-lvm": local, "templates": local},
		Templates: []TemplateSite{templateSiteOf(t, web, "pve1", "", "templates")},
		Space:     []pve.Storage{space("pve1", 10), space("pve2", 1000)},
	}}
	p.placeAll(t.Context())
	if cond := spaceCondition(t, c, web); cond == nil || cond.Message != shortOfSpace {
		t.Errorf("%s = %+v, want %q", StorageLacksSpaceCondition, cond, shortOfSpace)
	}
}
