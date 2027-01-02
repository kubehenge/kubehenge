package provisioner

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const AddonMemoryAnnotation = "kubehenge.dev/addon-memory"

const AddonControlPlaneMemoryAnnotation = "kubehenge.dev/addon-control-plane-memory"

const CNIControlPlaneMemoryAnnotation = "kubehenge.dev/cni-control-plane-memory"

const NodeMemoryAnnotation = "kubehenge.dev/node-memory"

const AddonCPUAnnotation = "kubehenge.dev/addon-cpu"

const NodeCPUAnnotation = "kubehenge.dev/node-cpu"

const AddonMemoryRequestsAnnotation = "kubehenge.dev/addon-memory-requests"

const NodeMemoryRequestsAnnotation = "kubehenge.dev/node-memory-requests"

const CNIMemoryRequestsAnnotation = "kubehenge.dev/cni-memory-requests"

const CNIMemoryAnnotation = "kubehenge.dev/cni-memory"

const (
	certManagerFigure  = "certManager"
	rancherAgentFigure = "rancherAgent"
	bgpFigure          = "loadBalancerBGP"
)

var addonNames = map[string]string{
	headlampAddon: "Headlamp", monitoringAddon: "monitoring", logsAddon: "logs", backupsVariable: "backups", kyvernoAddon: "Kyverno", istioAddon: "Istio",
	clusterMeshVariable: "Cluster Mesh", loadBalancerVariable: "the load balancer", bgpFigure: "frr-k8s for BGP", certManagerFigure: "cert-manager", rancherAddon: "Rancher", rancherAgentFigure: "Rancher's agent",
	argoCD: "Argo CD", flux: "Flux", scanningAddon: "scanning",
}

var cniNames = map[string]string{cniCilium: "Cilium", cniCalico: "Calico"}

func addonsOn(cluster *clusterv1.Cluster) ([]string, error) {
	a, err := addonsOf(cluster)
	if err != nil {
		return nil, err
	}
	var on []string
	for _, a := range []struct {
		name string
		on   bool
	}{
		{headlampAddon, a.Headlamp.Enabled},
		{monitoringAddon, a.Monitoring.Enabled},
		{logsAddon, a.logsOn()},
		{backupsVariable, a.Backups.Enabled},
		{kyvernoAddon, a.PodSecurity.kyvernoOn()},
		{istioAddon, a.Istio.Enabled},
		{scanningAddon, a.Scanning.Enabled},
		{clusterMeshVariable, a.ClusterMesh.Enabled},
		{loadBalancerVariable, a.LoadBalancer.Enabled},
		{bgpFigure, a.LoadBalancer.Enabled && a.LoadBalancer.bgp()},
		{certManagerFigure, a.certManager()},
		{rancherAddon, a.Rancher.Install},
		{rancherAgentFigure, !a.Rancher.Install && a.Rancher.registers()},
		{argoCD, a.GitOps.on(argoCD)},
		{flux, a.GitOps.on(flux)},
	} {
		if a.on {
			on = append(on, a.name)
		}
	}
	return on, nil
}

type addonResource struct {
	addons, nodes string
	growth        string
	cni           string
	once          string
	unit, name    string
	of            func(controlPlaneSize) int
}

const mebibytes = "MiB"

var (
	addonMemory = &addonResource{
		addons: AddonMemoryAnnotation, nodes: NodeMemoryAnnotation, growth: AddonControlPlaneMemoryAnnotation,
		cni: CNIControlPlaneMemoryAnnotation, unit: mebibytes, name: "memory", of: func(s controlPlaneSize) int { return s.MemoryMiB },
	}
	addonMemoryRequests = &addonResource{
		addons: AddonMemoryRequestsAnnotation, nodes: NodeMemoryRequestsAnnotation, once: CNIMemoryRequestsAnnotation,
		unit: mebibytes, name: "requested memory", of: func(s controlPlaneSize) int { return s.MemoryMiB },
	}
	addonCPU = &addonResource{
		addons: AddonCPUAnnotation, nodes: NodeCPUAnnotation,
		unit: "millicores", name: "CPU", of: func(s controlPlaneSize) int { return s.Cores * millicores },
	}
)

const millicores = 1000

type addonRoom struct {
	Addons                             []string
	Need, Have                         int
	Base                               int
	WithoutWorkers                     bool
	Autoscaled                         bool
	ControlPlaneNeed, ControlPlaneHave int
}

func (r addonRoom) short() int { return r.Need - r.Have }

func (r addonRoom) controlPlaneShort() int { return r.ControlPlaneNeed - r.ControlPlaneHave }

// MoreAddonMemory says what a change to the add-ons takes on the workers, or why they do not fit.
func MoreAddonMemory(old, cluster *clusterv1.Cluster, class *clusterv1.ClusterClass) (int, error) {
	if err := checkAddonRoom(old, cluster, class); err != nil {
		return 0, err
	}
	was, err := addonRoomOf(addonMemory, old, class)
	if err != nil {
		return 0, err
	}
	room, err := addonRoomOf(addonMemory, cluster, class)
	return room.Need - was.Need, err
}

func checkAddonRoom(old, cluster *clusterv1.Cluster, class *clusterv1.ClusterClass) error {
	for _, r := range []*addonResource{addonMemory, addonMemoryRequests, addonCPU} {
		if err := checkRoomFor(r, old, cluster, class); err != nil {
			return err
		}
	}
	return nil
}

func checkRoomFor(r *addonResource, old, cluster *clusterv1.Cluster, class *clusterv1.ClusterClass) error {
	room, err := addonRoomOf(r, cluster, class)
	if err != nil {
		return err
	}
	excused := func(short func(addonRoom) int) bool {
		if old == nil {
			return false
		}
		was, err := addonRoomOf(r, old, class)
		return err == nil && short(room) <= short(was)
	}
	names := make([]string, len(room.Addons))
	for i, a := range room.Addons {
		names[i] = addonNames[a]
	}
	addons := strings.Join(names, ", ")
	if room.short() > 0 && !excused(addonRoom.short) {
		if room.WithoutWorkers {
			return fmt.Errorf("add-ons (%s) need %d %s of %s on control planes without workers, which have %d %s",
				addons, room.Need, r.unit, r.name, room.Have, r.unit)
		}
		if room.Autoscaled {
			return fmt.Errorf("add-ons (%s) need a worker. Set an autoscaled pool's minimum to 1 or more", addons)
		}
		return fmt.Errorf("add-ons (%s) need %d %s of %s on workers, which have %d %s for them",
			addons, room.Need, r.unit, r.name, room.Have, r.unit)
	}
	if room.controlPlaneShort() > 0 && !excused(addonRoom.controlPlaneShort) {
		return fmt.Errorf("each control plane needs %d %s of %s with %sadd-ons (%s), and has %d %s",
			room.ControlPlaneNeed, r.unit, r.name, cniCounted(r, cluster, class), addons, room.ControlPlaneHave, r.unit)
	}
	return nil
}

func cniMemoryWarnings(old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) admission.Warnings {
	withCNI := *addonMemory
	withCNI.once = CNIMemoryAnnotation
	f, ok, err := addonFigures(&withCNI, class)
	if err != nil || !ok {
		return nil
	}
	cni, _, err := optionalVariable[string](c, "cni")
	if err != nil || f.once[cni] == 0 {
		return nil
	}
	room, err := addonRoomOf(&withCNI, c, class)
	if err != nil || room.Need == 0 || room.WithoutWorkers || room.Autoscaled || room.short() <= 0 {
		return nil
	}
	if old != nil {
		if was, err := addonRoomOf(&withCNI, old, class); err != nil || room.short() <= was.short() {
			return nil
		}
	}
	return admission.Warnings{fmt.Sprintf("%s's pods leave the add-ons %d MiB short on the workers", cmp.Or(cniNames[cni], cni), room.short())}
}

func classFigures(class *clusterv1.ClusterClass, annotation string) (map[string]int, bool, error) {
	raw, ok := class.Annotations[annotation]
	if !ok {
		return nil, false, nil
	}
	figures := map[string]int{}
	if err := json.Unmarshal([]byte(raw), &figures); err != nil {
		return nil, false, fmt.Errorf("class %s, annotation %s: %w", class.Name, annotation, err)
	}
	return figures, true, nil
}

type resourceFigures struct {
	pods, growth, cni, nodes, once map[string]int
}

func addonFigures(r *addonResource, class *clusterv1.ClusterClass) (resourceFigures, bool, error) {
	var f resourceFigures
	var ok bool
	var err error
	if f.pods, ok, err = classFigures(class, r.addons); err != nil || !ok {
		return f, false, err
	}
	if f.nodes, _, err = classFigures(class, r.nodes); err != nil {
		return f, false, err
	}
	if f.growth, _, err = classFigures(class, r.growth); err != nil {
		return f, false, err
	}
	if f.cni, _, err = classFigures(class, r.cni); err != nil {
		return f, false, err
	}
	if f.once, _, err = classFigures(class, r.once); err != nil {
		return f, false, err
	}
	return f, true, nil
}

func cniOnce(f resourceFigures, cluster *clusterv1.Cluster) (int, error) {
	cni, _, err := optionalVariable[string](cluster, "cni")
	return f.once[cni], err
}

func cniCounted(r *addonResource, cluster *clusterv1.Cluster, class *clusterv1.ClusterClass) string {
	f, ok, err := addonFigures(r, class)
	if err != nil || !ok {
		return ""
	}
	cni, _, err := cniGrowth(f, cluster)
	if err != nil || cni == "" {
		return ""
	}
	return cmp.Or(cniNames[cni], cni) + " and "
}

func cniGrowth(f resourceFigures, cluster *clusterv1.Cluster) (string, int, error) {
	cni, _, err := optionalVariable[string](cluster, "cni")
	if err != nil || f.cni[cni] == 0 {
		return "", 0, err
	}
	return cni, f.cni[cni], nil
}

func addonNeeds(f resourceFigures, on []string, cluster *clusterv1.Cluster) (int, int, error) {
	pods, grown := 0, 0
	for _, a := range on {
		pods += f.pods[a]
		grown += f.growth[a]
	}
	_, cni, err := cniGrowth(f, cluster)
	return pods, grown + cni, err
}

func workersRoom(room *addonRoom, r *addonResource, cluster *clusterv1.Cluster, class *clusterv1.ClusterClass, once int) (int32, int32, error) {
	workers, most := int32(0), int32(0)
	for i := range cluster.Spec.Topology.Workers.MachineDeployments {
		md := &cluster.Spec.Topology.Workers.MachineDeployments[i]
		pool := workerRange(md)
		workers += pool.least
		most += pool.most
		cores, mem, sizeErr := nodeSize(cluster, class, "workerMachine", md.Variables.Overrides)
		if sizeErr != nil {
			return 0, 0, sizeErr
		}
		room.Have += int(pool.least) * max(r.of(controlPlaneSize{Cores: cores, MemoryMiB: mem})-room.Base, 0)
	}
	if workers > 0 {
		room.Have = max(room.Have-once, 0)
	}
	return workers, most, nil
}

func addonRoomOf(r *addonResource, cluster *clusterv1.Cluster, class *clusterv1.ClusterClass) (addonRoom, error) {
	var room addonRoom
	f, ok, err := addonFigures(r, class)
	if err != nil || !ok {
		return room, err
	}
	figures, growth, nodes := f.pods, f.growth, f.nodes
	on, err := addonsOn(cluster)
	if err != nil {
		return room, err
	}
	topology := cluster.Spec.Topology
	room.Base = nodes["worker"]
	if room.Base == 0 {
		room.Base = r.of(classMinimumSize(class, "workerMachine"))
	}
	once, err := cniOnce(f, cluster)
	if err != nil {
		return room, err
	}
	workers, most, err := workersRoom(&room, r, cluster, class, nodes["workers"]+once)
	if err != nil {
		return room, err
	}
	if workers == 0 && most > 0 {
		on = slices.DeleteFunc(on, func(a string) bool { return a == rancherAgentFigure })
	}
	pods, grown, err := addonNeeds(f, on, cluster)
	if err != nil {
		return room, err
	}
	room.Need = pods
	room.Addons = slices.DeleteFunc(on, func(a string) bool { return figures[a] == 0 && growth[a] == 0 })
	if workers > 0 || most > 0 {
		room.Autoscaled = workers == 0
		if len(room.Addons) == 0 || r.growth == "" || nodes["controlPlane"] == 0 {
			return room, nil
		}
		room.ControlPlaneNeed = nodes["controlPlane"] + grown
		cores, mem, sizeErr := nodeSize(cluster, class, "controlPlaneMachine", topology.ControlPlane.Variables.Overrides)
		room.ControlPlaneHave = r.of(controlPlaneSize{Cores: cores, MemoryMiB: mem})
		return room, sizeErr
	}
	room.WithoutWorkers = true
	need, have, err := controlPlaneFit(cluster, class)
	if err != nil {
		return room, err
	}
	room.Base = nodes["controlPlane"]
	if room.Base == 0 {
		room.Base = r.of(need)
	}
	room.Base += grown
	replicas := int32(1)
	if topology.ControlPlane.Replicas != nil {
		replicas = *topology.ControlPlane.Replicas
	}
	room.Have = int(replicas) * max(r.of(have)-room.Base, 0)
	return room, nil
}
