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
	proxiedWorkloadSecret = "kubehenge-proxmox-proxied" //nolint:gosec // a Secret's name, not a credential

	csiProxyAddress      = "127.0.0.1:8006"
	csiProxyCA           = "/etc/kubehenge/proxmox/ca.crt"
	pveRelayName         = "kubehenge-pve-relay"
	pveRelayPort         = 18006
	pveRelayStartSeconds = 60
	pveRelayAddress      = "127.0.0.1:18006"
	pveRelayURL          = "http://" + pveRelayAddress + "/api2/json"
	csiRelayURL          = "http://" + csiProxyAddress + "/api2/json"
	csiProxyName         = "kubehenge-csi-proxy"
	verbUpdate           = "update"
	csiControllerAccount = "proxmox-csi-plugin-controller"
	kindNamespace        = "Namespace"

	snapshotControllerRelease = "snapshot-controller"
	snapshotClassRelease      = "snapshot-class"
	snapshotClass             = "proxmox"

	csiCopyTimeout = "5m"
)

const SnapshotStoragesAnnotation = "kubehenge.dev/snapshot-storages"

var snapshotStorageTypes = []string{"zfspool", "lvm", "lvmthin", "dir", "btrfs"}

type VolumeSnapshots struct {
	ProxyImage string
}

type copyProxy struct {
	on, copies, copied bool
	image              string
	endpoint           Endpoint
	owner              int
	pool, holders      string
}

func ParseCSIProxyImage(s string) (string, error) {
	name, digest, ok := strings.Cut(s, "@sha256:")
	if !ok || name == "" || !strings.Contains(name, "/") || !isDigest(digest) {
		return "", fmt.Errorf("%q is not <repository>@sha256:<digest>", s)
	}
	return s, nil
}

const csiVariable = "csi"

type CSI struct {
	VolumeSnapshots bool `json:"volumeSnapshots,omitempty"`
}

func csiOf(cluster *clusterv1.Cluster) (CSI, error) {
	c, _, err := optionalVariable[CSI](cluster, csiVariable)
	return c, err
}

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

func (r *Reconciler) volumeSnapshotsOn(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	csi, err := csiOf(cluster)
	if err != nil || !csi.VolumeSnapshots {
		return false, err
	}
	class := &clusterv1.ClusterClass{}
	if err = r.Client.Get(ctx, client.ObjectKey{Namespace: r.ClassNamespace, Name: cluster.Spec.Topology.ClassRef.Name}, class); err != nil {
		return false, fmt.Errorf("reading the cluster's ClusterClass: %w", err)
	}
	class, err = classAt(ctx, r.Client, class, cluster)
	if err != nil {
		return false, err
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

func (r *Reconciler) removeCopyRecords(ctx context.Context, cluster *clusterv1.Cluster) error {
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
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

func snapshotCharts(charts *Charts, distribution templates.Distribution) []chartProxy {
	var proxies []chartProxy
	if distribution != templates.RKE2 {
		proxies = append(proxies, chartProxy{snapshotControllerRelease, snapshotControllerRelease, metav1.NamespaceSystem, charts.SnapshotController, map[string]any{
			installCRDsKey: true,
			"keepCRDs":     true,
			controllerKey: map[string]any{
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

func (r *Reconciler) snapshotClassWaits(ctx context.Context, cluster *clusterv1.Cluster) (string, error) {
	if distributionOf(cluster) == templates.RKE2 {
		return "", nil
	}
	return r.releaseWait(ctx, cluster, snapshotControllerProxy(cluster))
}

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

func (p *copyProxy) relayOn() bool {
	return len(p.endpoint.Fallbacks) > 0 && p.image != ""
}

func pveRelayContainer(proxy *copyProxy, listen string) map[string]any {
	return proxmoxSidecar(pveRelayName, proxy.image, append([]any{"pve-proxy"}, proxy.connectionArgs(listen)...), nil)
}

func pveRelayStarted() map[string]any {
	return map[string]any{
		"tcpSocket":        map[string]any{"host": "127.0.0.1", "port": pveRelayPort},
		"periodSeconds":    1,
		"failureThreshold": pveRelayStartSeconds,
	}
}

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

type storageResource struct {
	Type       string `json:"type"`
	Storage    string `json:"storage"`
	PluginType string `json:"plugintype"`
	Shared     int    `json:"shared"`
}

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
