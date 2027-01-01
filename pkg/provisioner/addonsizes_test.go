package provisioner

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const addonCPUFigures = `{"headlamp":10,"monitoring":300,"logs":75,"backups":70,"kyverno":500,"istio":400,"clusterMesh":30,"loadBalancer":60,"loadBalancerBGP":45,"certManager":30,"rancher":120,"rancherAgent":30,"argocd":90,"flux":50}`

func addonClass() *clusterv1.ClusterClass {
	return &clusterv1.ClusterClass{
		Name: "kubehenge-rke2",
		Annotations: map[string]string{
			ControlPlaneSizesAnnotation: rke2Sizes,
			AddonMemoryAnnotation:       `{"headlamp":50,"monitoring":3000,"kyverno":300,"istio":200,"clusterMesh":100,"certManager":100,"rancher":1500,"rancherAgent":250}`,
			NodeMemoryAnnotation:        `{"controlPlane":3840,"worker":640}`,
			AddonCPUAnnotation:          addonCPUFigures,
			NodeCPUAnnotation:           `{"controlPlane":1605,"worker":775}`,
		},
		Spec: clusterv1.ClusterClassSpec{Variables: []clusterv1.ClusterClassVariable{
			machineVariable("controlPlaneMachine"), machineVariable("workerMachine"),
		}},
	}
}

func withAddons(c *clusterv1.Cluster, vars map[string]string) *clusterv1.Cluster {
	for name, raw := range vars {
		c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, clusterv1.ClusterVariable{Name: name, Value: apiextensionsv1.JSON{Raw: []byte(raw)}})
	}
	return c
}

func workerMemory(c *clusterv1.Cluster, raw string) *clusterv1.Cluster {
	return withAddons(c, map[string]string{"workerMachine": raw})
}

var everyAddon = map[string]string{
	"headlamp": `{"enabled":true}`, "monitoring": `{"enabled":true}`, "podSecurity": `{"kyverno":"restricted"}`, "istio": `{"enabled":true}`,
	"clusterMesh": `{"enabled":true}`,
}

func TestWorkersHaveRoomForTheAddons(t *testing.T) {
	t.Parallel()
	class := addonClass()
	for _, tc := range []struct {
		name string
		c    *clusterv1.Cluster
		want string
	}{
		{"the agent on the least worker", sized("", new(int32(1))), ""},
		{"not registering, nothing on", withAddons(sized("", new(int32(1))), map[string]string{"rancher": `{"register":false}`}), ""},
		{
			"every add-on on the least worker", withAddons(sized("", new(int32(1))), everyAddon),
			"add-ons (Headlamp, monitoring, Kyverno, Istio, Cluster Mesh, cert-manager, Rancher's agent) need 4000 MiB of memory on workers, which have 3456 MiB for them",
		},
		{"Kyverno off", withAddons(sized("", new(int32(1))), map[string]string{
			"headlamp": `{"enabled":true}`, "monitoring": `{"enabled":true}`, "podSecurity": `{"admission":"restricted","kyverno":"off"}`,
		}), ""},
		{"room on one worker", workerMemory(withAddons(sized("", new(int32(1))), everyAddon), `{"cores":3,"memoryMiB":4644}`), ""},
		{"room shared over workers", withAddons(sized("", new(int32(2))), everyAddon), ""},
		{"a pool scaled to none", withAddons(sized("", new(int32(1)), new(int32(0))), everyAddon), "which have 3456 MiB"},
		{
			"Rancher in place of its agent",
			withAddons(sized(`{"cores":4,"memoryMiB":8192}`, new(int32(1))), map[string]string{"monitoring": `{"enabled":true}`, "rancher": `{"install":true,"hostname":"r.example.org"}`}),
			"(monitoring, cert-manager, Rancher) need 4600 MiB",
		},
		{"without workers, the agent", sized(`{"cores":4,"memoryMiB":8192}`), ""},
		{
			"without workers, every add-on", withAddons(sized(`{"cores":4,"memoryMiB":7680}`), everyAddon),
			"need 4000 MiB of memory on control planes without workers, which have 3840 MiB",
		},
		{"without workers, room on the control planes", withAddons(sized(`{"cores":4,"memoryMiB":7840}`), everyAddon), ""},
	} {
		err := checkAddonRoom(nil, tc.c, class)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: refused: %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v, want a refusal naming %q", tc.name, err, tc.want)
		}
	}
}

func TestWorkersWithoutRoomForCalicoAreWarnedNotRefused(t *testing.T) {
	t.Parallel()
	class := addonClass()
	class.Annotations[CNIMemoryAnnotation] = `{"calico":520}`
	on := func(cni string) *clusterv1.Cluster {
		return withAddons(sized("", new(int32(1))), map[string]string{"cni": `"` + cni + `"`, "monitoring": `{"enabled":true}`})
	}
	calico, cilium := on("calico"), on("cilium")
	if err := checkAddonRoom(nil, calico, class); err != nil {
		t.Fatalf("refused: %v", err)
	}
	want := admission.Warnings{"Calico's pods leave the add-ons 414 MiB short on the workers"}
	if got := cniMemoryWarnings(nil, calico, class); !slices.Equal(got, want) {
		t.Errorf("warnings %q, want %q", got, want)
	}
	if got := cniMemoryWarnings(nil, cilium, class); got != nil {
		t.Errorf("another CNI: %q", got)
	}
	if got := cniMemoryWarnings(nil, workerMemory(on("calico"), `{"cores":2,"memoryMiB":4510}`), class); got != nil {
		t.Errorf("workers with room: %q", got)
	}
	if got := cniMemoryWarnings(calico, calico.DeepCopy(), class); got != nil {
		t.Errorf("an update that leaves the room as it was: %q", got)
	}
}

func TestControlPlanesHaveRoomForTheAddons(t *testing.T) {
	t.Parallel()
	class := addonClass()
	class.Annotations[AddonControlPlaneMemoryAnnotation] = `{"monitoring":768,"kyverno":256,"rancherAgent":512}`
	every := func(controlPlane string) *clusterv1.Cluster {
		return workerMemory(withAddons(sized(controlPlane, new(int32(1))), everyAddon), `{"cores":3,"memoryMiB":4644}`)
	}
	for _, tc := range []struct {
		name string
		c    *clusterv1.Cluster
		want string
	}{
		{"nothing on", withAddons(sized("", new(int32(1))), map[string]string{"rancher": `{"register":false}`}), ""},
		{
			"the agent on the least control plane", sized("", new(int32(1))),
			"each control plane needs 4352 MiB of memory with add-ons (Rancher's agent), and has 4096 MiB",
		},
		{"the agent on a control plane with room", sized(`{"memoryMiB":4352}`, new(int32(1))), ""},
		{"every add-on, the room the agent leaves", every(`{"memoryMiB":4352}`), "each control plane needs 5376 MiB of memory with add-ons (Headlamp, monitoring, Kyverno, Istio, Cluster Mesh, cert-manager, Rancher's agent), and has 4352 MiB"},
		{"every add-on on a control plane with room", every(`{"memoryMiB":5376}`), ""},
		{
			"without workers, every add-on", withAddons(sized(`{"cores":4,"memoryMiB":9375}`), everyAddon),
			"on control planes without workers, which have 3999 MiB",
		},
		{"without workers, room on the control planes", withAddons(sized(`{"cores":4,"memoryMiB":9376}`), everyAddon), ""},
	} {
		err := checkAddonRoom(nil, tc.c, class)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: refused: %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v, want a refusal naming %q", tc.name, err, tc.want)
		}
	}
	short := sized("", new(int32(1)))
	edited := short.DeepCopy()
	edited.Labels = map[string]string{"team": "a"}
	if err := checkAddonRoom(short, edited, class); err != nil {
		t.Errorf("an unrelated edit to a cluster whose control planes are already short: %v", err)
	}
	bare := withAddons(sized("", new(int32(1))), map[string]string{"rancher": `{"register":false}`})
	if err := checkAddonRoom(bare, withAddons(bare.DeepCopy(), map[string]string{"monitoring": `{"enabled":true}`}), class); err == nil ||
		!strings.Contains(err.Error(), "each control plane needs 4608 MiB") {
		t.Errorf("monitoring switched on in a cluster whose control planes have no room for it: %v", err)
	}
}

func TestControlPlanesHaveRoomForTheirCNI(t *testing.T) {
	t.Parallel()
	class := addonClass()
	class.Annotations[AddonControlPlaneMemoryAnnotation] = `{"monitoring":768}`
	class.Annotations[CNIControlPlaneMemoryAnnotation] = `{"calico":1768,"cilium":1112}`
	monitoring := func(cni, controlPlane string) *clusterv1.Cluster {
		vars := map[string]string{"monitoring": `{"enabled":true}`, "rancher": `{"register":false}`}
		if cni != "" {
			vars["cni"] = `"` + cni + `"`
		}
		return workerMemory(withAddons(sized(controlPlane, new(int32(1))), vars), `{"cores":3,"memoryMiB":4644}`)
	}
	for _, tc := range []struct {
		name string
		c    *clusterv1.Cluster
		want string
	}{
		{"the class's own CNI", monitoring("", `{"memoryMiB":4608}`), ""},
		{"a CNI without a figure", monitoring("canal", `{"memoryMiB":4608}`), ""},
		{
			"Calico", monitoring("calico", `{"memoryMiB":4608}`),
			"each control plane needs 6376 MiB of memory with Calico and add-ons (monitoring, cert-manager), and has 4608 MiB",
		},
		{"Calico with room", monitoring("calico", `{"memoryMiB":6376}`), ""},
		{"Cilium", monitoring("cilium", `{"memoryMiB":5632}`), "needs 5720 MiB of memory with Cilium and add-ons"},
		{"Calico without add-ons", withAddons(sized("", new(int32(1))), map[string]string{"cni": `"calico"`, "rancher": `{"register":false}`}), ""},
		{
			"without workers, Calico under the add-ons' pods", withAddons(sized(`{"cores":4,"memoryMiB":9000}`), map[string]string{"cni": `"calico"`, "monitoring": `{"enabled":true}`, "rancher": `{"register":false}`}),
			"on control planes without workers, which have 2624 MiB",
		},
	} {
		err := checkAddonRoom(nil, tc.c, class)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: refused: %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v, want a refusal naming %q", tc.name, err, tc.want)
		}
	}
}

func everyAddonButRancher(c *clusterv1.Cluster) *clusterv1.Cluster {
	return withAddons(withAddons(c, everyAddon), map[string]string{
		"logs": `{"enabled":true}`, "backups": `{"enabled":true,"target":"store"}`, "gitops": `{"enabled":true,"engine":"flux"}`,
		"loadBalancer": `{"enabled":true,"implementation":"kube-vip","addresses":["192.0.2.100-192.0.2.110"]}`,
	})
}

func TestWorkersHaveCPUForTheAddons(t *testing.T) {
	t.Parallel()
	class := addonClass()
	for _, tc := range []struct {
		name string
		c    *clusterv1.Cluster
		want string
	}{
		{
			"every add-on but Rancher on the least worker", workerMemory(everyAddonButRancher(sized("", new(int32(1)))), `{"memoryMiB":8192}`),
			"add-ons (Headlamp, monitoring, logs, backups, Kyverno, Istio, Cluster Mesh, the load balancer, cert-manager, Rancher's agent, Flux) need 1555 millicores of CPU on workers, which have 1225 millicores for them",
		},
		{"every add-on but Rancher with a core more", workerMemory(everyAddonButRancher(sized("", new(int32(1)))), `{"cores":3,"memoryMiB":8192}`), ""},
		{"every add-on but Rancher shared over workers", workerMemory(everyAddonButRancher(sized("", new(int32(2)))), `{"memoryMiB":8192}`), ""},
		{
			"without workers, on two cores", withAddons(sized(`{"cores":2,"memoryMiB":16384}`), everyAddon),
			"need 1300 millicores of CPU on control planes without workers, which have 395 millicores",
		},
		{"without workers, on the least they need", withAddons(sized(`{"cores":4,"memoryMiB":16384}`), everyAddon), ""},
	} {
		err := checkAddonRoom(nil, tc.c, class)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: refused: %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v, want a refusal naming %q", tc.name, err, tc.want)
		}
	}
	bare := addonClass()
	bare.Annotations[AddonCPUAnnotation] = `{"headlamp":10}`
	bare.Annotations[NodeCPUAnnotation] = `{"controlPlane":1605,"worker":2000}`
	if err := checkRoomFor(addonCPU, nil, withAddons(sized("", new(int32(1))), map[string]string{"clusterMesh": `{"enabled":true}`}), bare); err != nil {
		t.Errorf("only add-ons that request no CPU, on a worker with none to spare: %v", err)
	}
	delete(bare.Annotations, NodeCPUAnnotation)
	if err := checkRoomFor(addonCPU, nil, withAddons(sized("", new(int32(1))), map[string]string{"headlamp": `{"enabled":true}`}), bare); err == nil ||
		!strings.Contains(err.Error(), "need 10 millicores of CPU on workers, which have 0 millicores") {
		t.Errorf("Headlamp on the least worker, without node figures: %v", err)
	}
	delete(bare.Annotations, AddonCPUAnnotation)
	if err := checkRoomFor(addonCPU, nil, everyAddonButRancher(sized("", new(int32(1)))), bare); err != nil {
		t.Errorf("a class without CPU figures: %v", err)
	}
}

func TestWorkersCountWhatEachClusterRunsOnce(t *testing.T) {
	t.Parallel()
	class := addonClass()
	class.Annotations[NodeCPUAnnotation] = `{"controlPlane":1605,"worker":775,"workers":700}`
	for _, tc := range []struct {
		name string
		c    *clusterv1.Cluster
		want string
	}{
		{
			"one worker with a core more", workerMemory(everyAddonButRancher(sized("", new(int32(1)))), `{"cores":3,"memoryMiB":8192}`),
			"need 1555 millicores of CPU on workers, which have 1525 millicores for them",
		},
		{"two of the least workers", workerMemory(everyAddonButRancher(sized("", new(int32(2)))), `{"memoryMiB":8192}`), ""},
		{
			"without workers, on two cores", withAddons(sized(`{"cores":2,"memoryMiB":16384}`), everyAddon),
			"need 1300 millicores of CPU on control planes without workers, which have 395 millicores",
		},
	} {
		err := checkAddonRoom(nil, tc.c, class)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: refused: %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v, want a refusal naming %q", tc.name, err, tc.want)
		}
	}
	class.Annotations[NodeCPUAnnotation] = `{"controlPlane":1605,"worker":775,"workers":5000}`
	if err := checkRoomFor(addonCPU, nil, withAddons(sized("", new(int32(1))), map[string]string{"rancher": `{"register":false}`}), class); err != nil {
		t.Errorf("no add-on on, more run once than the worker has: %v", err)
	}
}

func TestBGPModeAddsFRRK8sToTheLoadBalancersFigures(t *testing.T) {
	t.Parallel()
	class := addonClass()
	class.Annotations[AddonMemoryAnnotation] = `{"loadBalancer":128,"loadBalancerBGP":176}`
	class.Annotations[AddonCPUAnnotation] = `{"loadBalancer":60,"loadBalancerBGP":45}`
	small := `{"cores":3,"memoryMiB":900}`
	layer2 := workerMemory(withAddons(sized("", new(int32(1))), map[string]string{"loadBalancer": onAt(`"10.0.0.100-10.0.0.120"`)}), small)
	routed := workerMemory(withAddons(sized("", new(int32(1))), map[string]string{
		"loadBalancer": bgpOf("65001", peerOf("10.0.0.1", "64512")),
	}), small)
	if err := checkAddonRoom(nil, layer2, class); err != nil {
		t.Errorf("layer 2: %v", err)
	}
	err := checkAddonRoom(nil, routed, class)
	if err == nil || !strings.Contains(err.Error(), "(the load balancer, frr-k8s for BGP) need 304 MiB of memory on workers, which have 260 MiB") {
		t.Errorf("BGP: %v", err)
	}
	class.Annotations[NodeCPUAnnotation] = `{"worker":775}`
	cpu := func(cores int) *clusterv1.Cluster {
		return workerMemory(withAddons(sized("", new(int32(1))), map[string]string{"loadBalancer": bgpOf("65001", peerOf("10.0.0.1", "64512"))}),
			fmt.Sprintf(`{"cores":%d,"memoryMiB":8192}`, cores))
	}
	if err := checkRoomFor(addonCPU, nil, cpu(2), class); err != nil {
		t.Errorf("2 cores: %v", err)
	}
	class.Annotations[NodeCPUAnnotation] = `{"worker":1900}`
	if err := checkRoomFor(addonCPU, nil, cpu(2), class); err == nil || !strings.Contains(err.Error(), "need 105 millicores of CPU on workers, which have 100 millicores") {
		t.Errorf("2 cores with the worker's own 1900m: %v", err)
	}
}

func TestAddonCPUHoldsChangesThatLeaveLess(t *testing.T) {
	t.Parallel()
	class := addonClass()
	class.Annotations[AddonCPUAnnotation] = strings.Replace(addonCPUFigures, `"flux":50`, `"flux":500`, 1)
	short := workerMemory(everyAddonButRancher(sized("", new(int32(1)))), `{"memoryMiB":8192}`)
	edited := short.DeepCopy()
	edited.Labels = map[string]string{"team": "a"}
	if err := checkAddonRoom(short, edited, class); err != nil {
		t.Errorf("an unrelated edit to a cluster already short: %v", err)
	}
	if err := checkAddonRoom(short, withAddons(short.DeepCopy(), map[string]string{"rancher": `{"install":true,"hostname":"r.example.org"}`}), class); err == nil ||
		!strings.Contains(err.Error(), "millicores of CPU") {
		t.Errorf("Rancher switched on in a cluster already short of CPU: %v", err)
	}
}

func TestAddonRoomWithoutNodeFigures(t *testing.T) {
	t.Parallel()
	class := addonClass()
	delete(class.Annotations, NodeMemoryAnnotation)
	if err := checkAddonRoom(nil, sized("", new(int32(1))), class); err == nil || !strings.Contains(err.Error(), "on workers, which have 0 MiB") {
		t.Errorf("the agent on the least worker: %v", err)
	}
	if err := checkAddonRoom(nil, sized(`{"cores":4,"memoryMiB":8448}`), class); err != nil {
		t.Errorf("the agent without workers, with room beyond the control planes' least: %v", err)
	}
	if err := checkAddonRoom(nil, sized(""), &clusterv1.ClusterClass{}); err != nil {
		t.Errorf("a class without figures: %v", err)
	}
}

func talosAddonClass() *clusterv1.ClusterClass {
	class := addonClass()
	class.Name = "kubehenge-talos"
	class.Annotations[AddonMemoryAnnotation] = `{"headlamp":64,"monitoring":1536,"logs":512,"backups":384,"kyverno":640,"istio":488,"clusterMesh":128,"loadBalancer":128,"certManager":192,"rancher":2048,"rancherAgent":512,"argocd":512,"flux":384}`
	class.Annotations[NodeMemoryAnnotation] = `{"controlPlane":2392,"worker":704}`
	class.Annotations[AddonMemoryRequestsAnnotation] = `{"headlamp":64,"monitoring":752,"logs":464,"backups":192,"kyverno":448,"istio":484,"clusterMesh":128,"loadBalancer":128,"certManager":160,"rancher":640,"rancherAgent":192,"argocd":352,"flux":320}`
	class.Annotations[NodeMemoryRequestsAnnotation] = `{"controlPlane":2328,"worker":960,"workers":140}`
	return class
}

var istioAndFlux = map[string]string{
	"istio": `{"enabled":true}`, "gitops": `{"enabled":true,"engine":"flux"}`,
	"loadBalancer": `{"enabled":true,"addresses":["192.0.2.100-192.0.2.110"]}`,
}

var istioAlone = map[string]string{"istio": `{"enabled":true}`, "rancher": `{"register":false}`}

func TestWorkersHaveRoomForTheAddonsRequests(t *testing.T) {
	t.Parallel()
	class := talosAddonClass()
	for _, tc := range []struct {
		name, worker string
		addons       map[string]string
		want         string
	}{
		{
			"a worker with room for the pods' use alone", `{"memoryMiB":2216}`, istioAndFlux,
			"add-ons (Istio, the load balancer, Rancher's agent, Flux) need 1124 MiB of requested memory on workers, which have 1116 MiB for them",
		},
		{"a worker with room for their requests", `{"memoryMiB":2224}`, istioAndFlux, ""},
		{
			"Istio alone on a small worker", `{"memoryMiB":1536}`, istioAlone,
			"add-ons (Istio) need 484 MiB of requested memory on workers, which have 436 MiB for them",
		},
		{"Istio alone with room for its requests", `{"memoryMiB":1584}`, istioAlone, ""},
	} {
		c := workerMemory(withAddons(sized("", new(int32(1))), tc.addons), tc.worker)
		if err := checkRoomFor(addonMemory, nil, c, class); err != nil {
			t.Errorf("%s: refused for what the pods use: %v", tc.name, err)
		}
		err := checkAddonRoom(nil, c, class)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: refused: %v", tc.name, err)
		case tc.want != "" && (err == nil || err.Error() != tc.want):
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestAddonMemoryRequestsHoldChangesThatLeaveLess(t *testing.T) {
	t.Parallel()
	class := talosAddonClass()
	short := workerMemory(withAddons(sized("", new(int32(1))), istioAlone), `{"memoryMiB":1536}`)
	if err := checkAddonRoom(nil, short, class); err == nil || !strings.Contains(err.Error(), "of requested memory") {
		t.Fatalf("Istio on a worker of 1536 MiB: %v", err)
	}
	edited := short.DeepCopy()
	edited.Labels = map[string]string{"team": "a"}
	if err := checkAddonRoom(short, edited, class); err != nil {
		t.Errorf("an unrelated edit to a cluster already short of requested memory: %v", err)
	}
	if err := checkAddonRoom(short, withAddons(short.DeepCopy(), map[string]string{"headlamp": `{"enabled":true}`}), class); err == nil ||
		!strings.Contains(err.Error(), "of requested memory") {
		t.Errorf("Headlamp switched on in a cluster already short of requested memory: %v", err)
	}
}

func TestAddonRoomHoldsChangesThatLeaveLess(t *testing.T) {
	t.Parallel()
	class := addonClass()
	short := withAddons(sized("", new(int32(1))), everyAddon)
	edited := short.DeepCopy()
	edited.Labels = map[string]string{"team": "a"}
	if err := checkAddonRoom(short, edited, class); err != nil {
		t.Errorf("an unrelated edit to a cluster already short: %v", err)
	}
	if err := checkAddonRoom(short, withAddons(short.DeepCopy(), map[string]string{"rancher": `{"install":true,"hostname":"r.example.org"}`}), class); err == nil {
		t.Error("Rancher switched on in a cluster already short")
	}
	if err := checkAddonRoom(short, workerMemory(short.DeepCopy(), `{"memoryMiB":4224}`), class); err != nil {
		t.Errorf("workers made larger in a cluster still short: %v", err)
	}
}
