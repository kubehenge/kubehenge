package provisioner

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	addonsv1 "sigs.k8s.io/cluster-api/api/addons/v1beta2"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/yaml"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

const (
	workloadSecret         = "kubehenge-proxmox" //nolint:gosec // a Secret's name, not a credential
	proxmoxCAKey           = "ca.crt"
	proxmoxTrustAnnotation = "kubehenge.dev/proxmox-trust"
	proxmoxCAVolume        = "proxmox-ca"
	secretKind             = "Secret"

	headlampAddon    = "headlamp"
	rancherAddon     = "rancher"
	certManagerAddon = "cert-manager"
	rancherNamespace = "cattle-system"
	cisVariable      = "cis"
	kubernetesName   = "kubernetes"

	apiVersionKey     = "apiVersion"
	seccompProfileKey = "seccompProfile"
	seLinuxKey        = "seLinuxOptions"
	ingressKey        = "ingress"
	valueKey          = "value"
	createKey         = "create"
	v1alpha1          = "v1alpha1"
	requestsKey       = "requests"
	tolerationsKey    = "tolerations"
	memoryKey         = "memory"
	cpuKey            = "cpu"
	controllerKey     = "controller"
	annotationsKey    = "annotations"
	securityKey       = "securityContext"
	podSecurityKey    = "podSecurityContext"
	extraArgsKey      = "extraArgs"
	nonRootKey        = "runAsNonRoot"
	readOnlyRootKey   = "readOnlyRootFilesystem"
	configKey         = "config"
	globalKey         = "global"
	regionKey         = "region"
	defaultKey        = "default"
	installCRDsKey    = "installCRDs"
	etcdKey           = "etcd"
	cpu10m            = "10m"
	memory64Mi        = "64Mi"
	csiConfigKey      = "csi.yaml"

	cniCilium = "cilium"
	cniCalico = "calico"
)

func restrictedContainer(with map[string]any) map[string]any {
	context := map[string]any{"allowPrivilegeEscalation": false, "capabilities": map[string]any{"drop": []any{"ALL"}}}
	maps.Copy(context, with)
	return context
}

func runtimeDefault() map[string]any {
	return map[string]any{"type": string(corev1.SeccompProfileTypeRuntimeDefault)}
}

func hostSELinux() *corev1.SELinuxOptions {
	return &corev1.SELinuxOptions{Type: "spc_t", Level: "s0"}
}

func restrictedPod(user int64) *corev1.PodSecurityContext {
	return &corev1.PodSecurityContext{
		RunAsNonRoot: new(true), RunAsUser: new(user), RunAsGroup: new(user),
		SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}
}

func restrictedSecurity() *corev1.SecurityContext {
	return &corev1.SecurityContext{
		AllowPrivilegeEscalation: new(false),
		ReadOnlyRootFilesystem:   new(true),
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
	}
}

type Charts struct {
	CCM                  Chart
	CSI                  Chart
	CSINewest            Chart
	SnapshotController   Chart
	Cilium               Chart
	Calico               Chart
	CalicoImages         []Image
	Headlamp             Chart
	CertManager          Chart
	Rancher              Chart
	Turtles              Image
	TurtlesClusterAPI    Image
	Monitoring           Chart
	KubeRBACProxy        Image
	Loki                 Chart
	Alloy                Chart
	AlloyImage           Image
	Velero               Chart
	VeleroImage          Image
	VeleroPlugin         Image
	Kyverno              Chart
	KyvernoPolicies      Chart
	Istio                Chart
	IstioBase            Chart
	IstioCNI             Chart
	IstioZtunnel         Chart
	Traefik              Chart
	MetalLB              Chart
	KubeVip              Chart
	KubeVipImage         Image
	KubeVipCloudProvider Chart
	ArgoCD               Chart
	FluxOperator         Chart
	FluxVersion          string
	PodSecurityExempt    PodSecurityExempt
	Mirrors              ChartMirrors
}

type Addons struct {
	StorageClasses  []StorageClassSpec
	Headlamp        Headlamp
	Rancher         Rancher
	Monitoring      Monitoring
	Logs            Logs
	Backups         Backups
	PodSecurity     PodSecurity
	Istio           Istio
	ClusterMesh     ClusterMesh
	LoadBalancer    LoadBalancer
	Certificates    Certificates
	GitOps          GitOps
	Egress          EgressProxy
	viaProxy        egressEnv
	CIS             bool
	NamespaceLabels map[string]string
	CSINewest       bool
	VolumeSnapshots bool

	// A change must roll the pods: their mounts of the Secret never refresh.
	proxmoxTrust string

	copyProxy           copyProxy
	backupTarget        *BackupTarget
	backupSources       []backupSource
	gitOpsFound         gitOpsState
	monitoringFound     monitoringState
	rollout             rolloutGate
	pending             []AddonChange
	conflicts           []addonConflict
	certManagerConflict addonConflict
	certManagerWaiting  []string
	clusterCertManager  bool
	certManagerUnread   bool
	waits               []addonWait
	talosServing        bool
}

func addonsOf(cluster *clusterv1.Cluster) (Addons, error) {
	var a Addons
	var err error
	if a.StorageClasses, err = storageClassesOf(cluster); err != nil {
		return a, err
	}
	if a.Headlamp, _, err = optionalVariable[Headlamp](cluster, headlampAddon); err != nil {
		return a, err
	}
	if a.Monitoring, _, err = optionalVariable[Monitoring](cluster, monitoringAddon); err != nil {
		return a, err
	}
	if a.Logs, _, err = optionalVariable[Logs](cluster, logsAddon); err != nil {
		return a, err
	}
	if a.Backups, _, err = optionalVariable[Backups](cluster, backupsVariable); err != nil {
		return a, err
	}
	a.Backups.withDefaults()
	if a.PodSecurity, _, err = optionalVariable[PodSecurity](cluster, podSecurityVariable); err != nil {
		return a, err
	}
	if a.CIS, _, err = optionalVariable[bool](cluster, cisVariable); err != nil {
		return a, err
	}
	if a.Istio, _, err = optionalVariable[Istio](cluster, istioAddon); err != nil {
		return a, err
	}
	if a.ClusterMesh, _, err = optionalVariable[ClusterMesh](cluster, clusterMeshVariable); err != nil {
		return a, err
	}
	if a.LoadBalancer, _, err = optionalVariable[LoadBalancer](cluster, loadBalancerVariable); err != nil {
		return a, err
	}
	if a.Certificates, err = CertificatesOf(cluster); err != nil {
		return a, err
	}
	if a.GitOps, _, err = optionalVariable[GitOps](cluster, gitopsVariable); err != nil {
		return a, err
	}
	if a.Egress, _, err = optionalVariable[EgressProxy](cluster, egressVariable); err != nil {
		return a, err
	}
	if a.NamespaceLabels, _, err = optionalVariable[map[string]string](cluster, namespaceLabelsVariable); err != nil {
		return a, err
	}
	a.Rancher, err = rancherOf(cluster)
	return a, err
}

func (a *Addons) certManager() bool {
	return a.Rancher.Install || a.Monitoring.Enabled || a.logsOn() || a.Certificates.on()
}

func certManagerProxy(cluster *clusterv1.Cluster) string {
	return cluster.Name + "-" + certManagerAddon
}

func rancherOf(cluster *clusterv1.Cluster) (Rancher, error) {
	r, _, err := optionalVariable[Rancher](cluster, rancherAddon)
	return r, err
}

func rancherProxy(cluster *clusterv1.Cluster) string {
	return cluster.Name + "-" + rancherAddon
}

// Rancher's chart gives a start two minutes, which a first start on one small node can overrun, so
// the startup window is ten minutes. The server URL joins the chart's own extraEnv, which a list here would replace.
func rancherValues(r Rancher, base map[string]any) map[string]any {
	const (
		replicas      = -3
		probeTimeout  = 5
		probePeriod   = 10
		probeFailures = 60
	)
	var env []any
	if e, ok := base["extraEnv"].([]any); ok {
		env = slices.Clone(e)
	}
	return map[string]any{
		"hostname":     r.Hostname,
		"replicas":     replicas,
		"agentTLSMode": "strict",
		// Rancher's chart labels its Issuer only with its own labels, so the mark goes on the Ingress that asks for its certificate.
		ingressKey:     map[string]any{"tls": map[string]any{"source": "rancher"}, "extraAnnotations": servedBy()},
		"extraEnv":     append(env, map[string]any{"name": "CATTLE_SERVER_URL", valueKey: "https://" + r.Hostname}),
		"startupProbe": map[string]any{"timeoutSeconds": probeTimeout, "periodSeconds": probePeriod, "failureThreshold": probeFailures},
		"resources":    reserved("50m", "128Mi"),
		"webhook":      map[string]any{"resources": reserved(cpu10m, memory64Mi)},
		"fleet":        map[string]any{"resources": reserved(cpu10m, memory64Mi)},
	}
}

type Headlamp struct {
	Enabled   bool   `json:"enabled"`
	Hostname  string `json:"hostname,omitempty"`
	TLSSecret string `json:"tlsSecret,omitempty"`
	Access    string `json:"access,omitempty"`
}

const headlampViewAccess = "view"

type Chart struct {
	Repository string
	Name       string
	Version    string
	Digest     string
	Values     map[string]any
}

func ParseChart(s string) (Chart, error) {
	name, digest, ok := strings.Cut(s, "@sha256:")
	at := strings.LastIndex(name, ":")
	slash := strings.LastIndex(name, "/")
	if !ok || !isDigest(digest) || slash < 0 || at <= slash+1 || at == len(name)-1 {
		return Chart{}, fmt.Errorf("%q is not <repository>/<name>:<version>@sha256:<digest>", s)
	}
	return Chart{Repository: name[:slash], Name: name[slash+1 : at], Version: name[at+1:], Digest: digest}, nil
}

func (c Chart) pinnedVersion() string {
	return c.Version + "@sha256:" + c.Digest
}

func isDigest(s string) bool {
	const sha256Hex = 64
	if len(s) != sha256Hex {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

const CNIAnnotation = "kubehenge.dev/cni"

const CNIForwardingAnnotation = "kubehenge.dev/cni-container-forwarding"

type CNI struct {
	Name                string
	Pods                string
	ContainerForwarding bool
	ClusterID           int
}

type Endpoint struct {
	URL       string
	CA        string
	Insecure  bool
	Fallbacks []string
}

type proxmoxConfig struct {
	Features proxmoxFeatures  `json:"features"`
	Clusters []proxmoxCluster `json:"clusters"`
}

type proxmoxFeatures struct {
	Provider       string `json:"provider"`
	ControllerVMID int    `json:"controllerVmID,omitempty"`
}

type proxmoxCluster struct {
	URL         string `json:"url"`
	Insecure    bool   `json:"insecure"`
	TokenID     string `json:"token_id,omitempty"`
	TokenSecret string `json:"token_secret,omitempty"`
	Region      string `json:"region"`
}

func proxmoxTrustOf(resources *corev1.Secret) string {
	sum := sha256.Sum256(resources.Data[workloadSecret+".yaml"])
	return hex.EncodeToString(sum[:])
}

func resourceSetSecret(cluster *clusterv1.Cluster, endpoint Endpoint, c Credentials, addons *Addons) (*corev1.Secret, error) {
	pve := proxmoxCluster{URL: endpoint.URL + "/api2/json", Insecure: endpoint.Insecure, TokenID: c.TokenID, TokenSecret: c.TokenSecret, Region: c.Region}
	csiPVE := pve
	if addons.copyProxy.relayOn() {
		pve.URL = pveRelayURL
		if !addons.copyProxy.on {
			csiPVE.URL = csiRelayURL
		}
	}
	ccm, err := yaml.Marshal(proxmoxConfig{Features: proxmoxFeatures{Provider: "capmox"}, Clusters: []proxmoxCluster{pve}})
	if err != nil {
		return nil, fmt.Errorf("encoding the cloud controller manager's configuration: %w", err)
	}
	csi, err := csiConfig(c, &csiPVE)
	if err != nil {
		return nil, err
	}
	manifest, err := workloadManifest(workloadSecret, map[string]string{"ccm.yaml": string(ccm), csiConfigKey: csi, proxmoxCAKey: endpoint.CA})
	if err != nil {
		return nil, err
	}
	data := map[string][]byte{workloadSecret + ".yaml": manifest}
	if addons.copyProxy.on {
		proxied, err := copyProxyManifests(c, &addons.copyProxy)
		if err != nil {
			return nil, err
		}
		maps.Copy(data, proxied)
	}
	return &corev1.Secret{
		Name: cluster.Name + "-proxmox", Namespace: cluster.Namespace,
		Type: addonsv1.ClusterResourceSetSecretType,
		Data: data,
	}, nil
}

func csiConfig(c Credentials, pve *proxmoxCluster) (string, error) {
	csi, err := yaml.Marshal(proxmoxConfig{
		Features: proxmoxFeatures{Provider: "capmox", ControllerVMID: c.VolumeOwner},
		Clusters: []proxmoxCluster{*pve},
	})
	if err != nil {
		return "", fmt.Errorf("encoding the CSI plugin's configuration: %w", err)
	}
	return string(csi), nil
}

func workloadManifest(name string, data map[string]string) ([]byte, error) {
	manifest, err := yaml.Marshal(&corev1.Secret{
		APIVersion: "v1",
		Kind:       secretKind,
		Name:       name,
		Namespace:  metav1.NamespaceSystem,
		Type:       corev1.SecretTypeOpaque,
		StringData: data,
	})
	if err != nil {
		return nil, fmt.Errorf("encoding the workload cluster's Secret %s: %w", name, err)
	}
	return manifest, nil
}

func podRanges(cluster *clusterv1.Cluster, cni CNI) (podFamilies, error) {
	var r podFamilies
	blocks := cluster.Spec.ClusterNetwork.Pods.CIDRBlocks
	if len(blocks) == 0 {
		if cni.Pods == "" {
			return r, fmt.Errorf("cluster %s/%s: no pod range for the CNI", cluster.Namespace, cluster.Name)
		}
		blocks = []string{cni.Pods}
	}
	for _, b := range blocks {
		p, err := netip.ParsePrefix(b)
		switch {
		case err != nil:
			return r, fmt.Errorf("cluster %s/%s: pod range %q: %w", cluster.Namespace, cluster.Name, b, err)
		case p.Addr().Is4():
			r.ipv4 = b
		default:
			r.ipv6 = b
		}
	}
	return r, nil
}

type podFamilies struct{ ipv4, ipv6 string }

func ciliumFamilies(values map[string]any, r podFamilies) {
	if r.ipv6 != "" {
		values["ipv6"] = map[string]any{"enabled": true}
	}
	if r.ipv4 == "" {
		values["ipv4"] = map[string]any{"enabled": false}
		values["underlayProtocol"] = "ipv6"
	}
}

func ciliumPools(values map[string]any, r podFamilies) {
	operator := map[string]any{}
	if r.ipv4 != "" {
		operator["clusterPoolIPv4PodCIDRList"] = []any{r.ipv4}
	}
	if r.ipv6 != "" {
		operator["clusterPoolIPv6PodCIDRList"] = []any{r.ipv6}
	}
	values["ipam"] = map[string]any{"mode": "cluster-pool", "operator": operator}
}

func calicoPools(network map[string]any, r podFamilies) {
	var pools []any
	if r.ipv4 != "" {
		pools = append(pools, map[string]any{"cidr": r.ipv4, "encapsulation": "VXLANCrossSubnet"})
	}
	if r.ipv6 != "" {
		pools = append(pools, map[string]any{"cidr": r.ipv6, "encapsulation": "VXLAN", "natOutgoing": "Enabled"})
		network["nodeAddressAutodetectionV6"] = map[string]any{kubernetesName: "NodeInternalIP"}
	}
	network["ipPools"] = pools
}

func calicoResourcesName(cluster *clusterv1.Cluster) string {
	return cluster.Name + "-calico"
}

func ParseCalicoImages(refs []string) ([]Image, error) {
	images := make([]Image, 0, len(refs))
	for _, ref := range refs {
		image, err := ParseImage(ref)
		if err != nil {
			return nil, err
		}
		if len(images) > 0 && image.Tag != images[0].Tag {
			return nil, fmt.Errorf("%s is not at %s, the release of %s", ref, images[0].Tag, images[0])
		}
		images = append(images, image)
	}
	if len(images) == 0 {
		return nil, errors.New("no images")
	}
	return images, nil
}

func calicoImageSet(images []Image) map[string]any {
	pinned := make([]any, 0, len(images))
	for _, i := range images {
		pinned = append(pinned, map[string]any{"image": i.Repository, "digest": "sha256:" + i.Digest})
	}
	return map[string]any{
		"kind":     "ImageSet",
		"metadata": map[string]any{"name": "calico-" + images[0].Tag},
		"spec":     map[string]any{"images": pinned},
	}
}

// The chart would render these before the operator has created their CRDs, which a Helm release cannot wait for.
// Nor can Helm install the CRDs first: Calico's CRD chart is larger than the 1 MiB Secret a release is kept in.
func calicoResources(cluster *clusterv1.Cluster, cni CNI, images []Image) (*corev1.Secret, error) {
	pods, err := podRanges(cluster, cni)
	if err != nil {
		return nil, err
	}
	network := map[string]any{}
	calicoPools(network, pods)
	if cni.ContainerForwarding {
		network["containerIPForwarding"] = "Enabled"
	}
	installation := overlay(calicoComponents(), map[string]any{
		"cni":                     map[string]any{"type": "Calico"},
		"calicoNetwork":           network,
		"kubeletVolumePluginPath": "None",
		// Nor its FlexVolume driver, which it would install into /usr, read-only on every node OS:
		// Talos's and the image-mode templates' alike.
		"flexVolumePath": "None",
	})
	apiServer := map[string]any{
		"apiServerDeployment":      calicoPod(calicoContainer("calico-apiserver", cpu10m, memory64Mi)),
		"calicoWebhooksDeployment": calicoPod(calicoContainer("calico-webhooks", cpu10m, "32Mi")),
	}
	resources := []map[string]any{
		calicoImageSet(images),
		{"kind": "Installation", "spec": installation},
		{"kind": "APIServer", "spec": apiServer},
	}
	var manifest []byte
	for _, r := range resources {
		r[apiVersionKey] = "operator.tigera.io/v1"
		if _, named := r["metadata"]; !named {
			r["metadata"] = map[string]any{"name": "default"}
		}
		doc, err := yaml.Marshal(r)
		if err != nil {
			return nil, fmt.Errorf("encoding Calico's %s: %w", r["kind"], err)
		}
		manifest = append(append(manifest, "---\n"...), doc...)
	}
	return &corev1.Secret{
		Name: calicoResourcesName(cluster), Namespace: cluster.Namespace,
		Type: addonsv1.ClusterResourceSetSecretType,
		Data: map[string][]byte{"calico.yaml": manifest},
	}, nil
}

// The defaults give up within 10 s, which a node short of CPU, or an API server waiting on etcd,
// makes them miss.
const (
	leaseDuration = "60s"
	leaseRenew    = "40s"
	leaseRetry    = "10s"
)

func leaseArgs(prefix string) []any {
	return []any{
		"--" + prefix + "-lease-duration=" + leaseDuration,
		"--" + prefix + "-renew-deadline=" + leaseRenew,
		"--" + prefix + "-retry-period=" + leaseRetry,
	}
}

func ciliumValues(cluster *clusterv1.Cluster, id int, addons *Addons, operator map[string]any) (map[string]any, error) {
	if len(cluster.Name) > MaxCiliumClusterName {
		return nil, fmt.Errorf("cluster %s/%s: Cilium takes cluster names of at most %d characters", cluster.Namespace, cluster.Name, MaxCiliumClusterName)
	}
	// The agents and the operator read their configuration only when they start: an agent that
	// started with cni.exclusive goes on taking istio-cni's plugin out after Istio is switched on.
	operator["rollOutPods"] = true
	operator[extraArgsKey] = leaseArgs("leader-election")
	operator["resources"] = reserved(cpu10m, memory64Mi)
	// Without kube-proxy replacement, Cilium serves host ports only through the portmap plugin chained behind it.
	// Not exclusive: Cilium would take istio-cni's plugin out of the node's CNI configuration.
	cni := map[string]any{"chainingMode": "portmap", "exclusive": false}
	values := map[string]any{
		"cluster":           map[string]any{"name": cluster.Name, "id": id},
		"rollOutCiliumPods": true,
		"operator":          operator,
		"cni":               cni,
		"resources":         reserved("50m", "128Mi"),
		// RKE2's chart runs Envoy inside the agent and takes this without running it.
		"envoy": map[string]any{"resources": reserved(cpu10m, memory64Mi)},
	}
	if addons.ClusterMesh.Enabled {
		values["clustermesh"] = clusterMeshValues()
	}
	return values, nil
}

// Talos mounts the cgroup hierarchy itself, and its kernel takes no modules from containers.
func talosCilium(values map[string]any) {
	values["cgroup"] = map[string]any{"autoMount": map[string]any{"enabled": false}, "hostRoot": "/sys/fs/cgroup"}
	values[securityKey] = map[string]any{"capabilities": map[string]any{
		"ciliumAgent": []any{
			"CHOWN", "KILL", "NET_ADMIN", "NET_RAW", "IPC_LOCK", "SYS_ADMIN", "SYS_RESOURCE",
			"DAC_OVERRIDE", "FOWNER", "SETGID", "SETUID",
		},
		"cleanCiliumState": []any{"NET_ADMIN", "SYS_ADMIN", "SYS_RESOURCE"},
	}}
}

const (
	rke2CiliumChart = "rke2-cilium"
	rke2CalicoChart = "rke2-calico"
)

func rke2CiliumName(cluster *clusterv1.Cluster) string {
	return cluster.Name + "-" + rke2CiliumChart
}

func rke2CalicoName(cluster *clusterv1.Cluster) string {
	return cluster.Name + "-" + rke2CalicoChart
}

func rke2CiliumConfig(cluster *clusterv1.Cluster, id int, addons *Addons) (*corev1.Secret, error) {
	values, err := ciliumValues(cluster, id, addons, map[string]any{})
	if err != nil {
		return nil, err
	}
	// RKE2's chart has IPv6 on only when told.
	if len(cluster.Spec.ClusterNetwork.Pods.CIDRBlocks) > 0 {
		pods, err := podRanges(cluster, CNI{})
		if err != nil {
			return nil, err
		}
		ciliumFamilies(values, pods)
	}
	return rke2ChartConfig(rke2CiliumName(cluster), cluster, rke2CiliumChart, values)
}

func rke2CalicoConfig(cluster *clusterv1.Cluster) (*corev1.Secret, error) {
	return rke2ChartConfig(rke2CalicoName(cluster), cluster, rke2CalicoChart, map[string]any{
		tolerationsKey: calicoTolerations(),
		"resources":    reserved(cpu10m, memory64Mi),
		"installation": calicoComponents(),
	})
}

func rke2ChartConfig(name string, cluster *clusterv1.Cluster, chart string, values map[string]any) (*corev1.Secret, error) {
	content, err := yaml.Marshal(values)
	if err != nil {
		return nil, fmt.Errorf("encoding the values of %s: %w", chart, err)
	}
	manifest, err := yaml.Marshal(map[string]any{
		apiVersionKey: "helm.cattle.io/v1",
		"kind":        "HelmChartConfig",
		"metadata":    map[string]any{"name": chart, "namespace": metav1.NamespaceSystem},
		"spec":        map[string]any{"valuesContent": string(content)},
	})
	if err != nil {
		return nil, fmt.Errorf("encoding the configuration of %s: %w", chart, err)
	}
	return &corev1.Secret{
		Name: name, Namespace: cluster.Namespace,
		Type: addonsv1.ClusterResourceSetSecretType,
		Data: map[string][]byte{chart + ".yaml": manifest},
	}, nil
}

func traefikConfigName(cluster *clusterv1.Cluster) string {
	return cluster.Name + "-traefik"
}

func traefikConfig(cluster *clusterv1.Cluster, certs *Certificates) (*corev1.Secret, error) {
	values := traefikCertificateValues(certs)
	if values == nil {
		values = map[string]any{}
	}
	content, err := yaml.Marshal(values)
	if err != nil {
		return nil, fmt.Errorf("encoding Traefik's values: %w", err)
	}
	manifest, err := workloadManifest(traefikValuesSecret, map[string]string{traefikValuesKey: string(content)})
	if err != nil {
		return nil, err
	}
	return &corev1.Secret{
		Name: traefikConfigName(cluster), Namespace: cluster.Namespace,
		Type: addonsv1.ClusterResourceSetSecretType,
		Data: map[string][]byte{traefikValuesSecret + ".yaml": manifest},
	}, nil
}

func ResourceSetName(cluster *clusterv1.Cluster) string { return cluster.Name + "-proxmox" }

func clusterResourceSet(cluster *clusterv1.Cluster, secrets []*corev1.Secret) *addonsv1.ClusterResourceSet {
	resources := make([]addonsv1.ResourceRef, 0, len(secrets))
	for _, s := range secrets {
		resources = append(resources, addonsv1.ResourceRef{Kind: secretKind, Name: s.Name})
	}
	return &addonsv1.ClusterResourceSet{
		Name: ResourceSetName(cluster), Namespace: cluster.Namespace,
		Spec: addonsv1.ClusterResourceSetSpec{
			ClusterSelector: metav1.LabelSelector{MatchLabels: map[string]string{clusterv1.ClusterNameLabel: cluster.Name}},
			Resources:       resources,
			Strategy:        string(addonsv1.ClusterResourceSetStrategyReconcile),
		},
	}
}

// The service account token stays mounted: Headlamp reads the API server's address and CA through it.
func headlampValues(h Headlamp, certs *Certificates) map[string]any {
	const user, group = 100, 101
	binding := map[string]any{createKey: false}
	config := map[string]any{"oidc": map[string]any{"secret": map[string]any{createKey: false}}}
	if h.Access == headlampViewAccess {
		binding = map[string]any{createKey: true, "clusterRoleName": "view"}
		config["unsafeUseServiceAccountToken"] = true
	}
	values := map[string]any{
		"clusterRoleBinding": binding,
		configKey:            config,
		"pluginsManager":     map[string]any{"enabled": false},
		// The chart's own default leaves out what Pod Security's restricted level requires.
		securityKey: restrictedContainer(map[string]any{
			nonRootKey:        true,
			"runAsUser":       user,
			"runAsGroup":      group,
			"privileged":      false,
			readOnlyRootKey:   true,
			seccompProfileKey: runtimeDefault(),
		}),
		"resources": map[string]any{
			requestsKey: map[string]any{cpuKey: cpu10m, memoryKey: memory64Mi},
			"limits":    map[string]any{memoryKey: "256Mi"},
		},
	}
	if h.Hostname != "" {
		tls, annotations := addonIngress(certs, headlampAddon, h.Hostname, h.TLSSecret)
		ingress := map[string]any{
			"enabled": true,
			"hosts":   []any{map[string]any{"host": h.Hostname, "paths": []any{map[string]any{"path": "/", "type": "Prefix"}}}},
			"tls":     []any{tls},
		}
		if annotations != nil {
			ingress["annotations"] = annotations
		}
		values[ingressKey] = ingress
	}
	return values
}

func traefikProxy(cluster *clusterv1.Cluster) string {
	return cluster.Name + "-traefik"
}

func traefikValues(endpoint string, certs *Certificates) map[string]any {
	const http, https = 80, 443
	gatewayProvider := map[string]any{"enabled": true}
	if endpoint != "" {
		gatewayProvider["statusAddress"] = map[string]any{"ip": endpoint}
	}
	return overlay(map[string]any{
		"deployment": map[string]any{"kind": kindDaemonSet},
		// A host port is held by the pod on it, so a node's new pod starts only once the old one is gone.
		"updateStrategy": map[string]any{"rollingUpdate": map[string]any{"maxUnavailable": 1, "maxSurge": 0}},
		"ports": map[string]any{
			"web":       map[string]any{hostPortKey: http},
			"websecure": map[string]any{hostPortKey: https},
		},
		"service": map[string]any{"spec": map[string]any{"type": "ClusterIP"}},
		"providers": map[string]any{
			"kubernetesIngress": map[string]any{"publishedService": map[string]any{"enabled": false}},
			"kubernetesGateway": gatewayProvider,
		},
		"gateway": map[string]any{"listeners": map[string]any{webListener: map[string]any{"namespacePolicy": map[string]any{"from": "All"}}}},
		// Routes whose TLS options conflict fail rather than fall back to the defaults, which would
		// drop a host's client-certificate check (GHSA-g55h-rg46-x9c5).
		"core":         map[string]any{"strictTLSOptions": true},
		tolerationsKey: []any{toleration(controlPlaneTaint.Key, controlPlaneTaint.Effect)},
		"resources":    map[string]any{requestsKey: map[string]any{cpuKey: cpu10m, memoryKey: memory64Mi}},
	}, traefikCertificateValues(certs))
}

var helmChartProxyGVK = schema.GroupVersionKind{Group: "addons.cluster.x-k8s.io", Version: v1alpha1, Kind: "HelmChartProxy"}

func headlampProxy(cluster *clusterv1.Cluster) string {
	return cluster.Name + "-headlamp"
}

func toleration(key string, effect corev1.TaintEffect) map[string]any {
	return map[string]any{"key": key, "operator": string(corev1.TolerationOpExists), "effect": string(effect)}
}

// Their charts' own tolerate every taint: the scheduler puts them back onto a node being drained,
// and the drain never ends.
func calicoTolerations() []any {
	return []any{
		toleration(controlPlaneTaint.Key, controlPlaneTaint.Effect),
		toleration("node-role.kubernetes.io/etcd", corev1.TaintEffectNoExecute),
		toleration(corev1.TaintNodeNotReady, corev1.TaintEffectNoSchedule),
		toleration(corev1.TaintNodeNotReady, corev1.TaintEffectNoExecute),
		toleration(corev1.TaintNodeNetworkUnavailable, corev1.TaintEffectNoSchedule),
		toleration("node.cloudprovider.kubernetes.io/uninitialized", corev1.TaintEffectNoSchedule),
	}
}

func calicoComponents() map[string]any {
	typha := calicoContainer("calico-typha", cpu10m, memory64Mi)
	typha[tolerationsKey] = calicoTolerations()
	return map[string]any{
		"calicoNodeDaemonSet":             calicoPod(calicoContainer("calico-node", "50m", "128Mi")),
		"typhaDeployment":                 calicoPod(typha),
		"calicoKubeControllersDeployment": calicoPod(calicoContainer("calico-kube-controllers", cpu10m, memory64Mi)),
	}
}

func calicoContainer(name, cpu, memory string) map[string]any {
	return map[string]any{"containers": []any{map[string]any{"name": name, "resources": reserved(cpu, memory)}}}
}

func calicoPod(spec map[string]any) map[string]any {
	return map[string]any{"spec": map[string]any{"template": map[string]any{"spec": spec}}}
}

func proxmoxValues(storage string, addons *Addons) (map[string]any, map[string]any) {
	// The charts have no CA setting, so the image's trust store is replaced with the Proxmox VE CA.
	ca := map[string]any{
		"extraVolumes": []any{map[string]any{
			"name":   proxmoxCAVolume,
			"secret": map[string]any{"secretName": workloadSecret, "items": []any{map[string]any{"key": proxmoxCAKey, "path": proxmoxCAKey}}},
		}},
		"extraVolumeMounts": []any{map[string]any{
			"name": proxmoxCAVolume, "mountPath": "/etc/ssl/certs/ca-certificates.crt", "subPath": proxmoxCAKey, "readOnly": true,
		}},
	}
	controlPlane := map[string]any{"nodeAffinity": map[string]any{"requiredDuringSchedulingIgnoredDuringExecution": map[string]any{
		"nodeSelectorTerms": []any{map[string]any{matchExpressionsKey: []any{map[string]any{
			"key": controlPlaneRole, "operator": string(corev1.NodeSelectorOpExists),
		}}}},
	}}}
	controlPlaneTolerations := func(more ...any) []any {
		return append([]any{
			toleration(controlPlaneTaint.Key, controlPlaneTaint.Effect),
			toleration("node-role.kubernetes.io/etcd", corev1.TaintEffectNoExecute),
		}, more...)
	}
	trust := map[string]any{proxmoxTrustAnnotation: addons.proxmoxTrust}
	ccm := map[string]any{ //nolint:gosec // names a Secret
		"podAnnotations":          trust,
		"existingConfigSecret":    workloadSecret,
		"existingConfigSecretKey": "ccm.yaml",
		// On the host's network: nodes are initialised before the CNI runs, and a CNI that waits
		// for initialised nodes (RKE2's Calico schedules Typha only there) would otherwise leave a
		// CCM on the pod network unable to reach Proxmox VE, and the cluster stuck.
		"useDaemonSet": true,
		// The node's resolver, not the chart's cluster DNS: CoreDNS waits for the initialised nodes,
		// so a Proxmox VE address given as a name would otherwise never resolve.
		"dnsPolicy":    string(corev1.DNSDefault),
		"affinity":     controlPlane,
		tolerationsKey: controlPlaneTolerations(toleration("node.cloudprovider.kubernetes.io/uninitialized", corev1.TaintEffectNoSchedule)),
		extraArgsKey:   leaseArgs("leader-elect"),
	}
	if addons.copyProxy.relayOn() {
		relay := pveRelayContainer(&addons.copyProxy, pveRelayAddress)
		relay["startupProbe"] = pveRelayStarted()
		ccm["initContainers"] = []any{relay}
	}
	sidecar := func(args ...any) map[string]any {
		return map[string]any{"args": append(args, leaseArgs("leader-election")...)}
	}
	snapshotter := sidecar()
	config := workloadSecret
	csi := map[string]any{
		// A sidecar's args replace the chart's own, which for the attacher and the provisioner are the file system they default to.
		controllerKey: map[string]any{
			"podAnnotations": trust,
			"attacher":       sidecar("--default-fstype=ext4"),
			"provisioner":    sidecar("--default-fstype=ext4"),
			"resizer":        sidecar(),
			"snapshotter":    snapshotter,
		},
		"node":                    map[string]any{"plugin": map[string]any{"resources": reserved(cpu10m, "32Mi")}},
		"affinity":                controlPlane,
		tolerationsKey:            controlPlaneTolerations(),
		"existingConfigSecretKey": csiConfigKey,
		"storageClass":            storageClassValues(storage, addons.StorageClasses),
	}
	if addons.VolumeSnapshots {
		snapshotter["enabled"] = true
	}
	if addons.copyProxy.on {
		config = proxiedWorkloadSecret
		if addons.copyProxy.copied {
			csi["timeout"] = csiCopyTimeout
		}
		csi["initContainers"] = []any{csiProxyContainer(&addons.copyProxy)}
	} else if addons.copyProxy.relayOn() {
		csi["initContainers"] = []any{pveRelayContainer(&addons.copyProxy, csiProxyAddress)}
	}
	csi["existingConfigSecret"] = config
	for k, v := range ca {
		ccm[k], csi[k] = v, v
	}
	return ccm, csi
}

func proxmoxCharts(charts *Charts, distribution templates.Distribution, storage string, addons *Addons) []chartProxy {
	ccm, csi := proxmoxValues(storage, addons)
	csiChart := charts.CSI
	if addons.CSINewest || addons.copyProxy.copied {
		csiChart = charts.CSINewest
	}
	wanted := []chartProxy{
		{"proxmox-ccm", "proxmox-cloud-controller-manager", metav1.NamespaceSystem, charts.CCM, ccm},
		{"proxmox-csi", "proxmox-csi-plugin", metav1.NamespaceSystem, csiChart, csi},
	}
	if addons.VolumeSnapshots {
		wanted = append(wanted, snapshotCharts(charts, distribution)...)
	}
	return wanted
}

type chartProxy struct {
	suffix, release, namespace string
	chart                      Chart
	values                     map[string]any
}

func cniChart(cluster *clusterv1.Cluster, charts *Charts, cni CNI, addons *Addons) ([]chartProxy, error) {
	switch cni.Name {
	case "":
		return nil, nil
	case cniCilium:
		pods, err := podRanges(cluster, cni)
		if err != nil {
			return nil, err
		}
		values, err := ciliumValues(cluster, cni.ClusterID, addons, map[string]any{"replicas": 1})
		if err != nil {
			return nil, err
		}
		ciliumFamilies(values, pods)
		ciliumPools(values, pods)
		if isTalos(cluster) {
			talosCilium(values)
		}
		return []chartProxy{{"cni", cniCilium, metav1.NamespaceSystem, charts.Cilium, values}}, nil
	case cniCalico:
		off := map[string]any{"enabled": false}
		return []chartProxy{{"cni", cniCalico, "tigera-operator", charts.Calico, map[string]any{
			"manageCRDs": true, "installation": off, "apiServer": off, "goldmane": off, "whisker": off,
			tolerationsKey: calicoTolerations(),
			"resources":    reserved(cpu10m, memory64Mi),
		}}}, nil
	}
	return nil, fmt.Errorf("cluster %s/%s: no chart for CNI %q", cluster.Namespace, cluster.Name, cni.Name)
}

func helmChartProxies(cluster *clusterv1.Cluster, charts *Charts, distribution templates.Distribution, storage string, cni CNI, addons *Addons) ([]*unstructured.Unstructured, error) {
	wanted := proxmoxCharts(charts, distribution, storage, addons)
	cniCharts, err := cniChart(cluster, charts, cni, addons)
	if err != nil {
		return nil, err
	}
	wanted = append(wanted, cniCharts...)
	if addons.Headlamp.Enabled {
		wanted = append(wanted, chartProxy{headlampAddon, headlampAddon, headlampAddon, charts.Headlamp, headlampValues(addons.Headlamp, &addons.Certificates)})
	}
	if addons.certManager() {
		wanted = append(wanted, chartProxy{certManagerAddon, certManagerAddon, certManagerAddon, charts.CertManager, certManagerValues(&addons.Certificates)})
	}
	if addons.Rancher.Install {
		if addons.Rancher.Hostname == "" {
			return nil, fmt.Errorf("cluster %s/%s: Rancher needs a hostname", cluster.Namespace, cluster.Name)
		}
		wanted = append(wanted, chartProxy{rancherAddon, rancherAddon, rancherNamespace, charts.Rancher, rancherValues(addons.Rancher, charts.Rancher.Values)})
	}
	if addons.Monitoring.Enabled {
		wanted = append(wanted, chartProxy{
			monitoringAddon, monitoringRelease, monitoringAddon, charts.Monitoring,
			monitoringValues(distribution, charts.KubeRBACProxy, addons),
		})
	}
	if addons.logsOn() {
		wanted = append(wanted, logsCharts(charts, distribution, addons.Logs)...)
	}
	if addons.Backups.Enabled && addons.backupTarget != nil {
		wanted = append(wanted, chartProxy{veleroRelease, veleroRelease, VeleroNamespace, charts.Velero, veleroValues(charts, &addons.Backups, addons.backupTarget, cluster, addons.backupSources)})
	}
	if addons.PodSecurity.kyvernoOn() {
		runs, _, cniErr := optionalVariable[string](cluster, "cni")
		if cniErr != nil {
			return nil, cniErr
		}
		wanted = append(wanted,
			chartProxy{kyvernoAddon, kyvernoAddon, kyvernoAddon, charts.Kyverno, kyvernoValues()},
			chartProxy{kyvernoPolicies, kyvernoPolicies, kyvernoAddon, charts.KyvernoPolicies, kyvernoPolicyValues(addons.PodSecurity.Kyverno, charts.PodSecurityExempt.For(runs, addons))},
		)
	}
	if addons.Istio.Enabled {
		wanted = append(wanted, istioCharts(charts, distribution, cni)...)
	}
	serving, err := servingCharts(cluster, charts, distribution, addons)
	if err != nil {
		return nil, err
	}
	return chartProxyObjects(cluster, addons.viaProxy.apply(append(wanted, serving...)), charts.Mirrors)
}

func servingCharts(cluster *clusterv1.Cluster, charts *Charts, distribution templates.Distribution, addons *Addons) ([]chartProxy, error) {
	var wanted []chartProxy
	if distribution == templates.Kubeadm || distribution == templates.Talos {
		endpoint, _, err := optionalVariable[string](cluster, "controlPlaneEndpoint")
		if err != nil {
			return nil, err
		}
		wanted = append(wanted, chartProxy{"traefik", "traefik", metav1.NamespaceSystem, charts.Traefik, traefikValues(endpoint, &addons.Certificates)})
	}
	if addons.LoadBalancer.Enabled {
		lb, err := loadBalancerCharts(charts, addons.LoadBalancer)
		if err != nil {
			return nil, fmt.Errorf("cluster %s/%s: %w", cluster.Namespace, cluster.Name, err)
		}
		wanted = append(wanted, lb...)
	}
	if addons.GitOps.Enabled {
		g, err := gitOpsCharts(charts, &addons.Certificates, &addons.GitOps, &addons.gitOpsFound)
		if err != nil {
			return nil, fmt.Errorf("cluster %s/%s: %w", cluster.Namespace, cluster.Name, err)
		}
		wanted = append(wanted, g...)
	}
	return wanted, nil
}

func chartProxyObjects(cluster *clusterv1.Cluster, wanted []chartProxy, mirrors ChartMirrors) ([]*unstructured.Unstructured, error) {
	proxies := make([]*unstructured.Unstructured, 0, len(wanted))
	for i := range wanted {
		p := &wanted[i]
		values, err := yaml.Marshal(overlay(p.chart.Values, p.values))
		if err != nil {
			return nil, fmt.Errorf("encoding the values of %s: %w", p.release, err)
		}
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(helmChartProxyGVK)
		u.SetName(cluster.Name + "-" + p.suffix)
		u.SetNamespace(cluster.Namespace)
		u.Object["spec"] = map[string]any{
			"clusterSelector": map[string]any{matchLabelsKey: map[string]any{clusterv1.ClusterNameLabel: cluster.Name}},
			"repoURL":         mirrors.Repository(p.chart.Repository),
			"chartName":       p.chart.Name,
			"version":         p.chart.pinnedVersion(),
			"releaseName":     p.release,
			"namespace":       p.namespace,
			"options":         map[string]any{"install": map[string]any{"createNamespace": true}},
			// The provider renders values as a Go template, which none of them is, so braces are escaped.
			"valuesTemplate": strings.ReplaceAll(string(values), "{{", `{{"{{"}}`),
		}
		proxies = append(proxies, u)
	}
	return proxies, nil
}

func overlay(base, values map[string]any) map[string]any {
	merged := maps.Clone(values)
	if merged == nil {
		merged = map[string]any{}
	}
	for k, b := range base {
		v, ok := merged[k]
		if !ok {
			merged[k] = b
			continue
		}
		bm, bIsMap := b.(map[string]any)
		vm, vIsMap := v.(map[string]any)
		if bIsMap && vIsMap {
			merged[k] = overlay(bm, vm)
		}
	}
	return merged
}

func credentialsSecretName(cluster *clusterv1.Cluster) string {
	return cluster.Name + ".proxmox-token"
}

func credentialsSecret(cluster *clusterv1.Cluster, c Credentials, ready bool) *corev1.Secret {
	return &corev1.Secret{
		Name: credentialsSecretName(cluster), Namespace: cluster.Namespace,
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			"tokenID":         []byte(c.TokenID),
			"tokenSecret":     []byte(c.TokenSecret),
			"volumeOwner":     []byte(strconv.Itoa(c.VolumeOwner)),
			"volumeOwnerNode": []byte(c.VolumeOwnerNode),
			regionKey:         []byte(c.Region),
			"ready":           []byte(strconv.FormatBool(ready)),
		},
	}
}

func credentialsFrom(s *corev1.Secret) (Credentials, error) {
	owner, err := strconv.Atoi(string(s.Data["volumeOwner"]))
	if err != nil {
		return Credentials{}, fmt.Errorf("secret %s/%s: volumeOwner: %w", s.Namespace, s.Name, err)
	}
	return Credentials{
		TokenID:         string(s.Data["tokenID"]),
		TokenSecret:     string(s.Data["tokenSecret"]),
		VolumeOwner:     owner,
		VolumeOwnerNode: string(s.Data["volumeOwnerNode"]),
		Region:          string(s.Data[regionKey]),
	}, nil
}

func isReady(s *corev1.Secret) bool {
	return string(s.Data["ready"]) == trueText
}
