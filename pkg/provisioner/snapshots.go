package provisioner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/luthermonson/go-proxmox"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/kubehenge/kubehenge/pkg/csiproxy"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

const (
	// proxiedWorkloadSecret holds, in each workload cluster, the CSI plugin's configuration that
	// reaches Proxmox VE through the proxy beside it, with the cluster's own token. It is a Secret
	// apart from workloadSecret so that the plugin's controller mounts it by name: a new pod waits
	// until it is there.
	proxiedWorkloadSecret = "kubehenge-proxmox-proxied" //nolint:gosec // a Secret's name, not a credential

	// csiProxyAddress is where the CSI plugin's controller reaches the proxy beside it: on the
	// pod's own loopback, as the plugin's calls carry the cluster's token over plain HTTP.
	csiProxyAddress = "127.0.0.1:8006"
	// csiProxyCA is where the proxy reads the Proxmox VE CA.
	csiProxyCA = "/etc/kubehenge/proxmox/ca.crt"
	// pveRelayName names the relay's container, which beside the cloud controller manager and the CSI
	// plugin gives them failover between the nodes' addresses.
	pveRelayName = "kubehenge-pve-relay"
	// pveRelayPort is where the cloud controller manager's relay listens. That pod is on the node's
	// network, where 8006 is Proxmox VE's own on a node that is also a Proxmox VE host, so it takes a port
	// nothing else uses.
	pveRelayPort = 18006
	// pveRelayStartSeconds is how long the pod waits for that relay to listen.
	pveRelayStartSeconds = 60
	// pveRelayAddress and pveRelayURL are that relay's address and the Proxmox VE address the cloud
	// controller manager is given while it runs.
	pveRelayAddress = "127.0.0.1:18006"
	pveRelayURL     = "http://" + pveRelayAddress + "/api2/json"
	// csiRelayURL is the CSI plugin's Proxmox VE address while its relay runs, on the pod's own loopback.
	csiRelayURL = "http://" + csiProxyAddress + "/api2/json"
	// csiProxyName names the proxy's container, and its Roles and RoleBindings in csiproxy.Namespace,
	// for the copies' records, and in kube-system, for its events.
	csiProxyName = "kubehenge-csi-proxy"
	// verbUpdate is the RBAC verb that lets a subject change an object.
	verbUpdate = "update"
	// csiControllerAccount is the CSI plugin's controller's ServiceAccount in kube-system, as its
	// chart names it for the release proxmox-csi-plugin.
	csiControllerAccount = "proxmox-csi-plugin-controller"
	// kindNamespace is a Namespace's kind in a manifest.
	kindNamespace = "Namespace"

	// The two releases of the snapshot-controller chart: the CRDs and the controller, on the
	// distributions that bring none, and the CSI plugin's VolumeSnapshotClass, on every one.
	snapshotControllerRelease = "snapshot-controller"
	snapshotClassRelease      = "snapshot-class"
	// snapshotClass is the VolumeSnapshotClass, the cluster's default.
	snapshotClass = "proxmox"

	// csiCopyTimeout is the CSI plugin's sidecars' timeout with volume snapshots on, as long as the
	// plugin's own calls to Proxmox VE may take, so that a copy the proxy waits on is not cut short
	// by the chart's three minutes. A copy that takes longer runs on, and the sidecar's next try
	// waits on the same copy.
	csiCopyTimeout = "5m"
)

// SnapshotStoragesAnnotation lists on every ClusterClass, comma-separated, the storages the CSI
// plugin takes volume snapshots on: those local to each node, of a type whose volumes Proxmox VE
// copies.
const SnapshotStoragesAnnotation = "kubehenge.dev/snapshot-storages"

// snapshotStorageTypes are the Proxmox VE storage types whose volumes the CSI plugin copies for a
// snapshot, a restore or a clone.
var snapshotStorageTypes = []string{"zfspool", "lvm", "lvmthin", "dir", "btrfs"}

// VolumeSnapshots lets clusters take volume snapshots through the CSI plugin. The plugin copies
// volumes through a Proxmox VE method only root@pam may call, so a proxy beside it, Kubehenge's own
// csi-proxy (package csiproxy), makes the copies with the cluster's own token instead. The proxy
// runs beside every cluster's plugin, as it also reads a storage's configuration for a token that
// may only see it in the storage list.
type VolumeSnapshots struct {
	// ProxyImage is the proxy's image, <repository>@sha256:<digest>. Empty, no cluster runs the
	// proxy and none may take volume snapshots.
	ProxyImage string
}

// copyProxy is the proxy beside the CSI plugin's controller: whether it runs, whether it makes
// copies, whether copies are made or left (copied), which it then finds through their records, and
// what it runs with. Without copied it reads no records and needs no rights in the workload cluster.
type copyProxy struct {
	on, copies, copied bool
	image              string
	endpoint           Endpoint
	// owner is the cluster's volume owner VM. pool and holders are its pool and holder VMs' name.
	owner         int
	pool, holders string
}

// ParseCSIProxyImage checks that the proxy's image is named by its digest, as
// <repository>@sha256:<digest>, the form the controller's own image is given in.
func ParseCSIProxyImage(s string) (string, error) {
	name, digest, ok := strings.Cut(s, "@sha256:")
	if !ok || name == "" || !strings.Contains(name, "/") || !isDigest(digest) {
		return "", fmt.Errorf("%q is not <repository>@sha256:<digest>", s)
	}
	return s, nil
}

// csiVariable configures a cluster's Proxmox VE CSI plugin.
const csiVariable = "csi"

// CSI is a cluster's csi variable.
type CSI struct {
	// VolumeSnapshots has the plugin take volume snapshots, restore them and clone volumes, with the
	// copies they need made by the CSI proxy beside it.
	VolumeSnapshots bool `json:"volumeSnapshots,omitempty"`
}

// csiOf reads a cluster's csi variable, the zero value if it has none.
func csiOf(cluster *clusterv1.Cluster) (CSI, error) {
	c, _, err := optionalVariable[CSI](cluster, csiVariable)
	return c, err
}

// Refusal says why the cluster may not take volume snapshots as its csi variable asks: the
// controller has no image of the proxy, or the cluster's storage is not one the plugin takes them
// on (class's SnapshotStoragesAnnotation). It returns "" when nothing stands in the way, or when the
// cluster does not ask.
func (v VolumeSnapshots) Refusal(cluster *clusterv1.Cluster, class *clusterv1.ClusterClass) (string, error) {
	csi, err := csiOf(cluster)
	if err != nil || !csi.VolumeSnapshots {
		return "", err
	}
	if v.ProxyImage == "" {
		return "volume snapshots need the copy proxy's image, which the controller was not given", nil
	}
	storage, err := variable[string](cluster, "storage")
	if err != nil {
		return "", err
	}
	if class == nil || !slices.Contains(splitList(class.Annotations[SnapshotStoragesAnnotation]), storage) {
		return "volume snapshots need local storage (ZFS, LVM, LVM-thin, directory or btrfs), not " + storage, nil
	}
	return "", nil
}

// volumeSnapshotsOn reports whether the cluster's csi variable asks for volume snapshots and nothing
// stands in the way. When something does, it says why on the Cluster, and the plugin goes without.
func (r *Reconciler) volumeSnapshotsOn(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	csi, err := csiOf(cluster)
	if err != nil || !csi.VolumeSnapshots {
		return false, err
	}
	class := &clusterv1.ClusterClass{}
	if err = r.Client.Get(ctx, client.ObjectKey{Namespace: r.ClassNamespace, Name: cluster.Spec.Topology.ClassRef.Name}, class); err != nil {
		return false, fmt.Errorf("reading the cluster's ClusterClass: %w", err)
	}
	refused, err := r.VolumeSnapshots.Refusal(cluster, class)
	if err != nil {
		return false, err
	}
	if refused != "" {
		r.refuse(ctx, cluster, "VolumeSnapshots", refused)
	}
	return refused == "", nil
}

// checkVolumeSnapshots refuses volume snapshots for a cluster that cannot take them.
func (h *Hooks) checkVolumeSnapshots(cluster *clusterv1.Cluster, class *clusterv1.ClusterClass) error {
	refused, err := h.VolumeSnapshots.Refusal(cluster, class)
	if err != nil {
		return err
	}
	if refused != "" {
		return errors.New(refused)
	}
	return nil
}

// copyProxyFor is the proxy the cluster's CSI plugin reaches Proxmox VE through. It runs for every
// cluster, since the plugin's read of a shared storage's configuration is allowed only to
// Datastore.Allocate, which the cluster's token lacks, and the proxy answers it from the storage
// list. It makes copies, and the cluster gets holder VMs on the nodes its volumes may be on, while
// the cluster takes volume snapshots. Once they are switched off it only finds the copies made
// before (copied), until none is left. Then the empty holder VMs go, and the copies' namespace and
// the proxy's rights before the ClusterResourceSet drops them, so that a failure is tried again. Only a cluster whose set still applies them is
// asked for its copies. Without the image, or a volume owner, the plugin reaches Proxmox VE
// directly. The holder VMs are made apart, by ensureHolders.
func (r *Reconciler) copyProxyFor(ctx context.Context, cluster *clusterv1.Cluster, creds Credentials, addons *Addons) (copyProxy, error) {
	names, err := NamesFor(r.WorkloadPool, cluster.Namespace, cluster.Name)
	if err != nil {
		return copyProxy{}, err
	}
	proxy := copyProxy{
		on: r.VolumeSnapshots.ProxyImage != "" && creds.VolumeOwner > 0, copies: addons.VolumeSnapshots, copied: addons.VolumeSnapshots,
		image: r.VolumeSnapshots.ProxyImage, endpoint: r.Endpoint,
		owner: creds.VolumeOwner, pool: names.Pool, holders: names.VolumeHolders(),
	}
	if addons.VolumeSnapshots {
		return proxy, nil
	}
	if !proxy.on {
		return proxy, nil
	}
	had, err := r.copyRecordsApplied(ctx, cluster)
	if err != nil || !had {
		return proxy, err
	}
	if proxy.copied, err = r.copiesRemain(ctx, cluster); err != nil || proxy.copied {
		return proxy, err
	}
	all, err := r.Cloud.RemoveEmptyVolumeHolders(ctx, names)
	if err != nil {
		return proxy, fmt.Errorf("removing the cluster's empty holder VMs: %w", err)
	}
	if !all {
		return proxy, nil
	}
	return proxy, r.removeCopyRecords(ctx, cluster)
}

// ensureHolders gives the cluster its holder VMs while it takes volume snapshots. Its failure must
// not keep the proxy's settings from the plugin, so the caller returns it after the other steps.
func (r *Reconciler) ensureHolders(ctx context.Context, cluster *clusterv1.Cluster, addons *Addons) error {
	if !addons.VolumeSnapshots {
		return nil
	}
	names, err := NamesFor(r.WorkloadPool, cluster.Namespace, cluster.Name)
	if err != nil {
		return err
	}
	nodes, err := holderNodes(cluster)
	if err != nil {
		return err
	}
	if err = r.Cloud.EnsureVolumeHolders(ctx, names, nodes); err != nil {
		return fmt.Errorf("creating the cluster's holder VMs: %w", err)
	}
	return nil
}

// copyRecordsApplied reports whether the cluster's ClusterResourceSet applies the copies' namespace
// and the proxy's rights, as it does while copies are made or left.
func (r *Reconciler) copyRecordsApplied(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	s := &corev1.Secret{}
	err := r.Client.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: ResourceSetName(cluster)}, s)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the cluster's ClusterResourceSet Secret: %w", err)
	}
	_, applied := s.Data[csiproxy.Namespace+".yaml"]
	return applied, nil
}

// removeCopyRecords deletes from the workload cluster what the ClusterResourceSet applied for the
// copies, which it never deletes itself: the proxy's rights for its events, and the namespace of
// the copies' records with its rights there. The proxied configuration stays.
func (r *Reconciler) removeCopyRecords(ctx context.Context, cluster *clusterv1.Cluster) error {
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		// Without a kubeconfig, nothing was ever applied to the cluster.
		return err
	}
	for _, o := range []client.Object{
		&rbacv1.RoleBinding{Namespace: metav1.NamespaceSystem, Name: csiProxyName},
		&rbacv1.Role{Namespace: metav1.NamespaceSystem, Name: csiProxyName},
		&corev1.Namespace{Name: csiproxy.Namespace},
	} {
		if err := client.IgnoreNotFound(workload.client.Delete(ctx, o)); err != nil {
			r.Remotes.forget(cluster)
			return fmt.Errorf("deleting the copies' namespace from the cluster: %w", err)
		}
	}
	return nil
}

// holderNodes are the nodes the cluster's volumes may be on, which hold its copies: those its VMs
// may be placed on.
func holderNodes(cluster *clusterv1.Cluster) ([]string, error) {
	chosen, _, err := optionalVariable[[]string](cluster, allowedNodesVariable)
	if err != nil {
		return nil, err
	}
	var online []string
	if value := cluster.Annotations[OnlineNodesAnnotation]; value != "" {
		online = strings.Split(value, ",")
	}
	return placement(chosen, online), nil
}

// copiesRemain reports whether the workload cluster has a record of a copy, made or under way. The
// proxy writes them only through the namespace and rights its ClusterResourceSet applies, so a
// cluster that lacks either has none.
func (r *Reconciler) copiesRemain(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return false, err
	}
	list := &corev1.ConfigMapList{}
	err = workload.client.List(ctx, list, client.InNamespace(csiproxy.Namespace), client.HasLabels{csiproxy.CopyLabel}, client.Limit(1))
	if apierrors.IsForbidden(err) || apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		r.Remotes.forget(cluster)
		return false, fmt.Errorf("listing the cluster's volume copies: %w", err)
	}
	return len(list.Items) > 0, nil
}

// snapshotCharts are the cluster's releases of the snapshot-controller chart: the CRDs and the
// controller where the distribution brings none (RKE2 runs its own, and two would contend for the
// same objects), and the plugin's VolumeSnapshotClass. The CRDs stay when the controller goes:
// deleting them would take every VolumeSnapshot left with them, or hang on finalizers that no
// controller clears any more.
func snapshotCharts(charts *Charts, distribution templates.Distribution) []chartProxy {
	var proxies []chartProxy
	if distribution != templates.RKE2 {
		proxies = append(proxies, chartProxy{snapshotControllerRelease, snapshotControllerRelease, metav1.NamespaceSystem, charts.SnapshotController, map[string]any{
			installCRDsKey: true,
			"keepCRDs":     true,
			controllerKey: map[string]any{
				// Beside the CSI plugin's controller, so that a cluster without workers takes
				// snapshots too.
				tolerationsKey: []any{
					toleration(controlPlaneTaint.Key, controlPlaneTaint.Effect),
					toleration("node-role.kubernetes.io/etcd", corev1.TaintEffectNoExecute),
				},
				"resources":    map[string]any{requestsKey: map[string]any{cpuKey: cpu10m, memoryKey: "32Mi"}},
				podSecurityKey: map[string]any{nonRootKey: true, seccompProfileKey: runtimeDefault()},
				securityKey:    restrictedContainer(map[string]any{readOnlyRootKey: true}),
			},
		}})
	}
	return append(proxies, chartProxy{snapshotClassRelease, snapshotClassRelease, metav1.NamespaceSystem, charts.SnapshotController, map[string]any{
		installCRDsKey: false,
		controllerKey:  map[string]any{"enabled": false},
		"volumeSnapshotClasses": []any{map[string]any{
			"name":           snapshotClass,
			annotationsKey:   map[string]any{"snapshot.storage.kubernetes.io/is-default-class": strconv.FormatBool(true)},
			"driver":         csiDriver,
			"deletionPolicy": "Delete",
		}},
	}})
}

func snapshotControllerProxy(cluster *clusterv1.Cluster) string {
	return cluster.Name + "-" + snapshotControllerRelease
}

func snapshotClassProxy(cluster *clusterv1.Cluster) string {
	return cluster.Name + "-" + snapshotClassRelease
}

// snapshotClassWaits holds the VolumeSnapshotClass back until the snapshot controller's release,
// with the CRDs, is deployed: Helm cannot install a release of kinds the API server does not serve
// yet. RKE2's are there from the start.
func (r *Reconciler) snapshotClassWaits(ctx context.Context, cluster *clusterv1.Cluster) (string, error) {
	if distributionOf(cluster) == templates.RKE2 {
		return "", nil
	}
	return r.releaseWait(ctx, cluster, snapshotControllerProxy(cluster))
}

// removeVolumeSnapshots takes volume snapshots out of a cluster that switched them off: the
// VolumeSnapshotClass, and the controller once the class's release is gone, as that cannot be
// uninstalled once its kind is no longer served. It reports whether a removal waits on another.
func (r *Reconciler) removeVolumeSnapshots(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	class, controller := snapshotClassProxy(cluster), snapshotControllerProxy(cluster)
	on, err := r.anyProxy(ctx, cluster, class, controller)
	if err != nil || !on {
		return false, err
	}
	if err = r.removeProxies(ctx, cluster, class); err != nil {
		return false, err
	}
	waiting, err := r.anyProxy(ctx, cluster, class)
	if err != nil || waiting {
		return waiting, err
	}
	return false, r.removeProxies(ctx, cluster, controller)
}

// copyProxyManifests are, for the ClusterResourceSet, the CSI plugin's configuration that reaches
// Proxmox VE through the proxy, and while copies are made or left, the namespace of the copies'
// records (which only the plugin's controller, and with it the proxy, may write) and its right to
// record events in kube-system.
func copyProxyManifests(c Credentials, proxy *copyProxy) (map[string][]byte, error) {
	csi, err := csiConfig(c, &proxmoxCluster{URL: "http://" + csiProxyAddress + "/api2/json", TokenID: c.TokenID, TokenSecret: c.TokenSecret, Region: c.Region})
	if err != nil {
		return nil, err
	}
	config, err := workloadManifest(proxiedWorkloadSecret, map[string]string{csiConfigKey: csi})
	if err != nil {
		return nil, err
	}
	if !proxy.copied {
		return map[string][]byte{proxiedWorkloadSecret + ".yaml": config}, nil
	}
	role := func(namespace string, rule rbacv1.PolicyRule) []any {
		return []any{
			&rbacv1.Role{
				APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "Role", Namespace: namespace, Name: csiProxyName,
				Rules: []rbacv1.PolicyRule{rule},
			},
			&rbacv1.RoleBinding{
				APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "RoleBinding", Namespace: namespace, Name: csiProxyName,
				RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: csiProxyName},
				Subjects: []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Namespace: metav1.NamespaceSystem, Name: csiControllerAccount}},
			},
		}
	}
	objects := append([]any{&corev1.Namespace{APIVersion: "v1", Kind: kindNamespace, Name: csiproxy.Namespace}},
		role(csiproxy.Namespace, rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"configmaps"}, Verbs: []string{"get", "list", "create", verbUpdate, "delete"}})...)
	objects = append(objects, role(metav1.NamespaceSystem, rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"events"}, Verbs: []string{"create"}})...)
	var records []byte
	for _, o := range objects {
		manifest, err := yaml.Marshal(o)
		if err != nil {
			return nil, fmt.Errorf("encoding the proxy's rights: %w", err)
		}
		records = append(append(records, "---\n"...), manifest...)
	}
	return map[string][]byte{proxiedWorkloadSecret + ".yaml": config, csiproxy.Namespace + ".yaml": records}, nil
}

// csiProxyContainer is the proxy beside the CSI plugin's controller, as a native sidecar, which
// starts before the plugin and runs as long as it does.
func csiProxyContainer(proxy *copyProxy) map[string]any {
	fieldEnv := func(name, path string) map[string]any {
		return map[string]any{"name": name, "valueFrom": map[string]any{"fieldRef": map[string]any{"fieldPath": path}}}
	}
	args := append([]any{"csi-proxy"}, proxy.connectionArgs(csiProxyAddress)...)
	args = append(args,
		"--volume-owner="+strconv.Itoa(proxy.owner), "--pool="+proxy.pool, "--holders="+proxy.holders,
		"--copies="+strconv.FormatBool(proxy.copies), "--find-copies="+strconv.FormatBool(proxy.copied))
	return proxmoxSidecar(csiProxyName, proxy.image, args, []any{fieldEnv("POD_NAME", "metadata.name"), fieldEnv("POD_NAMESPACE", "metadata.namespace")})
}

// relayOn reports whether components that take one Proxmox VE address reach it through the relay:
// when the API has fallback addresses and the controller knows its own image to run it from.
func (p *copyProxy) relayOn() bool {
	return len(p.endpoint.Fallbacks) > 0 && p.image != ""
}

// pveRelayContainer is the relay listening on listen beside a component, as a native sidecar.
func pveRelayContainer(proxy *copyProxy, listen string) map[string]any {
	return proxmoxSidecar(pveRelayName, proxy.image, append([]any{"pve-proxy"}, proxy.connectionArgs(listen)...), nil)
}

// pveRelayStarted holds the pod back until the cloud controller manager's relay listens. The pod is on
// the node's network, so the kubelet reaches the relay's loopback address. A pod on its own network
// is out of the kubelet's reach there, so the other relays have no such probe.
func pveRelayStarted() map[string]any {
	return map[string]any{
		"tcpSocket":        map[string]any{"host": "127.0.0.1", "port": pveRelayPort},
		"periodSeconds":    1,
		"failureThreshold": pveRelayStartSeconds,
	}
}

// connectionArgs are the arguments that have a sidecar listen on the proxy's address and reach the API.
func (p *copyProxy) connectionArgs(listen string) []any {
	args := []any{
		"--listen=" + listen, "--proxmox-url=" + p.endpoint.URL, "--proxmox-ca=" + csiProxyCA,
		"--proxmox-insecure=" + strconv.FormatBool(p.endpoint.Insecure),
	}
	if len(p.endpoint.Fallbacks) > 0 {
		args = append(args, "--proxmox-fallback-urls="+strings.Join(p.endpoint.Fallbacks, ","))
	}
	return args
}

// proxmoxSidecar is a native sidecar that reaches Proxmox VE, which starts before the pod's own
// containers and runs as long as they do.
func proxmoxSidecar(name, image string, args, env []any) map[string]any {
	c := map[string]any{
		"name":          name,
		"image":         image,
		"restartPolicy": string(corev1.ContainerRestartPolicyAlways),
		"args":          args,
		"resources":     map[string]any{requestsKey: map[string]any{cpuKey: cpu10m, memoryKey: "32Mi"}},
		securityKey:     restrictedContainer(map[string]any{readOnlyRootKey: true}),
		"volumeMounts":  []any{map[string]any{"name": proxmoxCAVolume, "mountPath": csiProxyCA, "subPath": proxmoxCAKey, "readOnly": true}},
	}
	if env != nil {
		c["env"] = env
	}
	return c
}

// storageResource is a storage as Proxmox VE's resource list shows it, once per node.
type storageResource struct {
	Type       string `json:"type"`
	Storage    string `json:"storage"`
	PluginType string `json:"plugintype"`
	Shared     int    `json:"shared"`
}

// snapshotStorages are the storages the token sees that the CSI plugin takes volume snapshots on,
// sorted. A storage of the same name that is shared, or of another type, on any node rules it out.
func snapshotStorages(ctx context.Context, c *proxmox.Client) ([]string, error) {
	var resources []storageResource
	if err := c.Get(ctx, "/cluster/resources?type=storage", &resources); err != nil {
		return nil, fmt.Errorf("listing storages: %w", err)
	}
	var out, ruledOut []string
	for _, s := range resources {
		if s.Type != "storage" || slices.Contains(ruledOut, s.Storage) {
			continue
		}
		if s.Shared != 0 || !slices.Contains(snapshotStorageTypes, s.PluginType) {
			ruledOut = append(ruledOut, s.Storage)
			out = slices.DeleteFunc(out, func(name string) bool { return name == s.Storage })
			continue
		}
		if !slices.Contains(out, s.Storage) {
			out = append(out, s.Storage)
		}
	}
	slices.Sort(out)
	return out, nil
}
