package provisioner

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const (
	ServicesTargetName = "services"
	StorePort          = 32381
	DefaultStoreGiB    = 100

	StoreOnlyWarning = "backups: they are kept only on the services cluster, so losing it loses them"

	storeApp        = "backup-store"
	storeBucket     = "backups"
	storeContainer  = 8333
	storeConfigDir  = "/etc/weed-s3/"
	storeIdentities = "s3.json"
	storeDataDir    = "/data"
	storeKeyPurpose = "services-store"
)

// weed reads its identities again on SIGHUP, so a new cluster's key needs no restart.
const storeScript = `cd /tmp
weed server -dir=/data -ip=127.0.0.1 -ip.bind=127.0.0.1 -volume.max=0 -master.volumeSizeLimitMB=256 \
  -s3 -s3.ip.bind=0.0.0.0 -s3.port=8333 -s3.port.iceberg=0 -s3.port.lance=0 -s3.iam=false -s3.config=/etc/weed-s3/s3.json \
  -s3.cert.file=/etc/weed-s3/tls.crt -s3.key.file=/etc/weed-s3/tls.key &
weed=$!
trap 'kill $weed; wait $weed; exit' TERM INT
shell() { echo "$1" | timeout 30 weed shell -master=127.0.0.1:9333 -filer=127.0.0.1:8888 2>/dev/null; }
seen=$(sha256sum /etc/weed-s3/s3.json)
bucket=
while kill -0 $weed 2>/dev/null; do
  if [ -z "$bucket" ]; then
    shell 's3.bucket.list' | grep -qw backups && bucket=made || shell 's3.bucket.create -name backups' >/dev/null
  fi
  now=$(sha256sum /etc/weed-s3/s3.json)
  [ "$now" = "$seen" ] || { kill -HUP $weed && seen=$now; }
  sleep 5 & wait $!
done
wait $weed
`

type StoreService struct {
	Enabled bool `json:"enabled"`
	SizeGiB int  `json:"sizeGiB,omitempty"`
}

func (s StoreService) GiB() int {
	if s.SizeGiB == 0 {
		return DefaultStoreGiB
	}
	return s.SizeGiB
}

func (s *ServicesRecord) Store() string {
	host := s.Hostname
	if host == "" {
		host = s.Address
	}
	return "https://" + net.JoinHostPort(host, strconv.Itoa(StorePort))
}

func (s *ServicesRecord) Target() BackupTarget {
	return BackupTarget{Name: ServicesTargetName, Endpoint: s.Store(), Bucket: storeBucket, CACertificate: s.CA}
}

func storeTarget(ctx context.Context, c client.Reader, classNamespace string, cluster *clusterv1.Cluster) (BackupTarget, bool, error) {
	record, found, err := ReadServices(ctx, c, classNamespace)
	if err != nil || !found || record.Cluster == client.ObjectKeyFromObject(cluster) {
		return BackupTarget{}, false, err
	}
	return record.Target(), true, nil
}

func UsesStore(c *clusterv1.Cluster) bool {
	b, _, err := optionalVariable[Backups](c, backupsVariable)
	return err == nil && b.Enabled && (b.Target == ServicesTargetName || b.SecondTarget == ServicesTargetName)
}

func StoreClients(clusters []clusterv1.Cluster, classNamespace string, holder client.ObjectKey) []*clusterv1.Cluster {
	var clients []*clusterv1.Cluster
	for i := range clusters {
		c := &clusters[i]
		if ownedAndLive(c, classNamespace) && client.ObjectKeyFromObject(c) != holder && UsesStore(c) {
			clients = append(clients, c)
		}
	}
	slices.SortFunc(clients, func(a, b *clusterv1.Cluster) int {
		if olderCluster(a, b) {
			return -1
		}
		return 1
	})
	return clients
}

func StoreHolder(clusters []clusterv1.Cluster, classNamespace string) *clusterv1.Cluster {
	holder := ServicesHolder(clusters, classNamespace)
	if holder == nil {
		return nil
	}
	if host, set, err := ServicesOf(holder); err != nil || !set || !host.Backups.Enabled {
		return nil
	}
	return holder
}

func StoreMissing(ctx context.Context, c client.Reader, classNamespace string, cluster *clusterv1.Cluster) (string, error) {
	if !UsesStore(cluster) {
		return "", nil
	}
	if _, outside, err := outsideTarget(ctx, c, classNamespace, cluster, ServicesTargetName); err != nil || outside {
		return "", err
	}
	clusters := &clusterv1.ClusterList{}
	if err := c.List(ctx, clusters); err != nil {
		return "", fmt.Errorf("listing the clusters: %w", err)
	}
	if StoreHolder(clusters.Items, classNamespace) != nil {
		return "", nil
	}
	b, _, err := optionalVariable[Backups](cluster, backupsVariable)
	which := "backup target"
	if b.Target != ServicesTargetName {
		which = "second backup target"
	}
	return fmt.Sprintf("%s %q does not exist", which, ServicesTargetName), err
}

func (r *Reconciler) holdStoreMissing(ctx context.Context, cluster *clusterv1.Cluster) error {
	missing, err := StoreMissing(ctx, r.Client, r.ClassNamespace, cluster)
	if missing != "" {
		r.holdBackups(ctx, cluster, "BackupTargetMissing", missing)
	}
	return err
}

func (r *Reconciler) isStore(ctx context.Context, cluster *clusterv1.Cluster, target string) (bool, error) {
	if target != ServicesTargetName {
		return false, nil
	}
	_, outside, err := outsideTarget(ctx, r.Client, r.ClassNamespace, cluster, target)
	return !outside, err
}

func (h *Hooks) onlyInStore(ctx context.Context, holder *clusterv1.Cluster) string {
	host, _, err := ServicesOf(holder)
	clusters := &clusterv1.ClusterList{}
	if err != nil || !host.Backups.Enabled || h.Reader == nil || h.Reader.List(ctx, clusters) != nil {
		return ""
	}
	var names []string
	for _, c := range StoreClients(clusters.Items, h.ClassNamespace, client.ObjectKeyFromObject(holder)) {
		if storeOnly(nil, c) {
			names = append(names, client.ObjectKeyFromObject(c).String())
		}
	}
	if names == nil {
		return ""
	}
	return ". Backed up only there: " + strings.Join(names, ", ")
}

func (h *Hooks) storeOffered(ctx context.Context, c *clusterv1.Cluster) ([]BackupTarget, error) {
	if h.Reader == nil || !UsesStore(c) {
		return nil, nil
	}
	clusters := &clusterv1.ClusterList{}
	if err := h.Reader.List(ctx, clusters); err != nil {
		return nil, fmt.Errorf("listing the clusters: %w", err)
	}
	holder := StoreHolder(clusters.Items, h.ClassNamespace)
	if holder == nil || client.ObjectKeyFromObject(holder) == client.ObjectKeyFromObject(c) {
		return nil, nil
	}
	return []BackupTarget{{Name: ServicesTargetName, Endpoint: ServicesTargetName, Bucket: storeBucket}}, nil
}

func (h *Hooks) checkClusterBackups(ctx context.Context, old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) error {
	store, err := h.storeOffered(ctx, c)
	if err != nil {
		return err
	}
	return checkBackups(old, c, class, store...)
}

func storeOnlyWarnings(old, c *clusterv1.Cluster) admission.Warnings {
	if storeOnly(old, c) {
		return admission.Warnings{StoreOnlyWarning}
	}
	return nil
}

func storeOnly(old, c *clusterv1.Cluster) bool {
	b, _, err := optionalVariable[Backups](c, backupsVariable)
	if err != nil || !b.Enabled || b.Target != ServicesTargetName || b.SecondTarget != "" {
		return false
	}
	if old == nil {
		return true
	}
	was, _, err := optionalVariable[Backups](old, backupsVariable)
	return err != nil || !reflect.DeepEqual(was, b)
}

// An absent secondTarget takes the default, and an empty one is the switch that turns the second copy off.
// A second target that becomes the first one is dropped, so nobody is refused over a field they never typed.
func (d *ClusterDefaulter) defaultSecondCopy(ctx context.Context, c *clusterv1.Cluster) error {
	i := slices.IndexFunc(c.Spec.Topology.Variables, func(v clusterv1.ClusterVariable) bool { return v.Name == backupsVariable })
	if i < 0 {
		return nil
	}
	var set map[string]any
	if err := json.Unmarshal(c.Spec.Topology.Variables[i].Value.Raw, &set); err != nil {
		return nil //nolint:nilerr // refused by the checks of the variables
	}
	was, err := backupsBefore(ctx)
	if err != nil {
		return err
	}
	target, named := set["target"].(string)
	_, chosen := set["secondTarget"]
	on, isBool := set["enabled"].(bool)
	switch {
	case named && was.SecondTarget == target && set["secondTarget"] == any(target):
		delete(set, "secondTarget")
	case chosen || !isBool || !on || target != ServicesTargetName:
		return nil
	default:
		second, serr := d.secondCopy(ctx, c, &was)
		if serr != nil || second == "" {
			return serr
		}
		set["secondTarget"] = second
	}
	raw, err := json.Marshal(set)
	if err != nil {
		return fmt.Errorf("writing the second backup target: %w", err)
	}
	c.Spec.Topology.Variables[i].Value.Raw = raw
	return nil
}

func backupsBefore(ctx context.Context) (Backups, error) {
	req, err := admission.RequestFromContext(ctx)
	if err != nil || req.Operation != admissionv1.Update {
		return Backups{}, nil //nolint:nilerr // without a request there is no cluster as it was
	}
	old := &clusterv1.Cluster{}
	if err = json.Unmarshal(req.OldObject.Raw, old); err != nil {
		return Backups{}, fmt.Errorf("reading the cluster as it was: %w", err)
	}
	was, _, err := optionalVariable[Backups](old, backupsVariable)
	if err != nil {
		return Backups{}, nil //nolint:nilerr // what cannot be read set nothing
	}
	return was, nil
}

func (d *ClusterDefaulter) secondCopy(ctx context.Context, c *clusterv1.Cluster, was *Backups) (string, error) {
	if was.Enabled && was.Target == ServicesTargetName {
		return was.SecondTarget, nil
	}
	class, err := d.Hooks.classOf(c)(ctx)
	if err != nil || class == nil {
		return "", err
	}
	targets, err := BackupTargets(class)
	if err != nil || len(targets) != 1 || targets[0].Name == ServicesTargetName {
		return "", nil //nolint:nilerr // without exactly one outside target there is no default
	}
	return targets[0].Name, nil
}

func (r *Reconciler) storeHolderOf(ctx context.Context, obj client.Object) []ctrl.Request {
	changed, ok := obj.(*clusterv1.Cluster)
	if !ok || !UsesStore(changed) && !HostsServices(changed) {
		return nil
	}
	clusters := &clusterv1.ClusterList{}
	if err := r.Client.List(ctx, clusters); err != nil {
		return nil
	}
	if HostsServices(changed) {
		var requests []ctrl.Request
		for _, c := range StoreClients(clusters.Items, r.ClassNamespace, client.ObjectKeyFromObject(changed)) {
			requests = append(requests, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(c)})
		}
		return requests
	}
	holder := ServicesHolder(clusters.Items, r.ClassNamespace)
	if holder == nil {
		return nil
	}
	return []ctrl.Request{{NamespacedName: client.ObjectKeyFromObject(holder)}}
}

func storeKey(ctx context.Context, c client.Client, reader client.Reader, key client.ObjectKey) (*corev1.Secret, error) {
	s := &corev1.Secret{}
	err := c.Get(ctx, key, s)
	if apierrors.IsNotFound(err) {
		s = &corev1.Secret{
			Namespace: key.Namespace, Name: key.Name,
			Data: map[string][]byte{backupAccessKeyID: []byte(rand.Text()), backupSecretAccessKey: []byte(rand.Text() + rand.Text())},
		}
		if err = c.Create(ctx, s); apierrors.IsAlreadyExists(err) {
			s = &corev1.Secret{}
			err = liveOr(reader, c).Get(ctx, key, s)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("keeping the backup store's key %s: %w", key.Name, err)
	}
	return s, nil
}

func clientStoreKey(cluster *clusterv1.Cluster) client.ObjectKey {
	return client.ObjectKey{Namespace: cluster.Namespace, Name: CredentialName(cluster.Name, storeKeyPurpose)}
}

func (r *Reconciler) storeCredential(ctx context.Context, cluster *clusterv1.Cluster) (map[string][]byte, string, error) {
	key := clientStoreKey(cluster)
	if _, err := storeKey(ctx, r.Client, r.Reader, key); err != nil {
		return nil, "", err
	}
	return readBackupCredential(ctx, r.Client, key.Namespace, key.Name)
}

type storeIdentity struct {
	Name        string            `json:"name"`
	Credentials []storeAccessPair `json:"credentials"`
	Actions     []string          `json:"actions"`
}

type storeAccessPair struct {
	AccessKey string `json:"accessKey"`
	SecretKey string `json:"secretKey"`
}

func storeIdentityOf(name string, key *corev1.Secret, actions []string) storeIdentity {
	pair := storeAccessPair{AccessKey: string(key.Data[backupAccessKeyID]), SecretKey: string(key.Data[backupSecretAccessKey])}
	return storeIdentity{Name: name, Credentials: []storeAccessPair{pair}, Actions: actions}
}

func folderActions(namespace, cluster string, rights ...string) []string {
	actions := make([]string, len(rights))
	for i, right := range rights {
		actions[i] = right + ":" + storeBucket + "/" + namespace + "." + cluster + "/*"
	}
	return actions
}

// The admin identity stays even with no client: a store with no identity at all takes anyone.
func (r *Reconciler) storeConfig(ctx context.Context, clients []*clusterv1.Cluster) ([]byte, error) {
	adminKey, err := storeKey(ctx, r.Client, r.Reader, client.ObjectKey{Namespace: r.ClassNamespace, Name: ServicesName + "-store-admin"})
	if err != nil {
		return nil, err
	}
	identities := []storeIdentity{storeIdentityOf("admin", adminKey, []string{"Admin", "Read", "Write", "List", "Tagging"})}
	for _, c := range clients {
		b, _, setErr := optionalVariable[Backups](c, backupsVariable)
		if setErr != nil {
			return nil, setErr
		}
		key, keyErr := storeKey(ctx, r.Client, r.Reader, clientStoreKey(c))
		if keyErr != nil {
			return nil, keyErr
		}
		actions := folderActions(c.Namespace, c.Name, "Read", "Write", "List", "Tagging")
		for _, source := range b.ReadFrom {
			_, why, sourceErr := sourceKeys(ctx, r.Client, c, ServicesTargetName, source)
			if sourceErr != nil {
				return nil, sourceErr
			}
			if why != "" || b.Target != ServicesTargetName {
				continue
			}
			actions = append(actions, folderActions(c.Namespace, source, "Read", "List")...)
		}
		identities = append(identities, storeIdentityOf(c.Namespace+"."+c.Name, key, actions))
	}
	config, err := json.Marshal(map[string]any{"identities": identities})
	if err != nil {
		return nil, fmt.Errorf("writing the backup store's identities: %w", err)
	}
	return config, nil
}

func (r *Reconciler) applyStore(ctx context.Context, workload client.Client, record *ServicesRecord, sizeGiB int, ca *meshCA, clients []*clusterv1.Cluster) error {
	config, err := r.storeConfig(ctx, clients)
	if err != nil {
		return err
	}
	var certificate []byte
	secret := &corev1.Secret{Namespace: registryNamespace, Name: storeApp}
	_, err = controllerutil.CreateOrUpdate(ctx, workload, secret, func() error {
		cert := serviceCert(record, storeApp)
		if !ca.current(secret, &cert, time.Now()) {
			certPEM, keyPEM, issueErr := ca.issue(&cert, time.Now())
			if issueErr != nil {
				return issueErr
			}
			secret.Data = map[string][]byte{meshCAKey: ca.certPEM, corev1.TLSCertKey: certPEM, corev1.TLSPrivateKeyKey: keyPEM}
		}
		secret.Data[storeIdentities] = config
		certificate = secret.Data[corev1.TLSCertKey]
		return nil
	})
	if err != nil {
		return fmt.Errorf("writing the backup store's settings: %w", err)
	}
	if err := applyServiceVolume(ctx, workload, storeApp, sizeGiB); err != nil {
		return err
	}
	hash := registryHash(map[string][]byte{corev1.TLSCertKey: certificate})
	return applyStorePods(ctx, workload, r.Charts.BackupStore.String(), hash)
}

func applyStorePods(ctx context.Context, workload client.Client, image, hash string) error {
	labels := map[string]string{appNameLabel: storeApp}
	if err := applyServiceDeployment(ctx, workload, storeApp, hash, new(storePod(image))); err != nil {
		return err
	}
	if err := applyServicePort(ctx, workload, storeApp, storeContainer, StorePort); err != nil {
		return err
	}
	// weed's other ports take requests without a key.
	policy := &networkingv1.NetworkPolicy{Namespace: registryNamespace, Name: storeApp}
	_, err := controllerutil.CreateOrUpdate(ctx, workload, policy, func() error {
		port := intstr.FromInt32(storeContainer)
		policy.Spec.PodSelector = metav1.LabelSelector{MatchLabels: labels}
		policy.Spec.PolicyTypes = []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}
		policy.Spec.Ingress = []networkingv1.NetworkPolicyIngressRule{{Ports: []networkingv1.NetworkPolicyPort{{Protocol: new(corev1.ProtocolTCP), Port: &port}}}}
		return nil
	})
	if err != nil {
		return fmt.Errorf("closing the backup store's other ports: %w", err)
	}
	return nil
}

func storePod(image string) corev1.PodSpec {
	pod := servicePod(storeApp, storeContainer)
	container := &pod.Containers[0]
	container.Image, container.Command = image, []string{"/bin/sh", "-c", storeScript}
	container.Env = []corev1.EnvVar{{Name: "HOME", Value: "/tmp"}}
	container.Resources = corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m"), corev1.ResourceMemory: resource.MustParse("256Mi")},
		Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")},
	}
	container.VolumeMounts = append(container.VolumeMounts, corev1.VolumeMount{Name: "config", MountPath: storeConfigDir, ReadOnly: true},
		corev1.VolumeMount{Name: registryStoreVolume, MountPath: storeDataDir})
	return pod
}

func serviceCert(record *ServicesRecord, name string) meshCert {
	cert := meshCert{secret: name, commonName: name, usage: x509.ExtKeyUsageServerAuth}
	cert.ips = []net.IP{net.ParseIP(record.Address)}
	if record.Hostname != "" {
		cert.dns = []string{record.Hostname}
	}
	return cert
}

func removeStore(ctx context.Context, workload client.Client) error {
	return removeService(ctx, workload, storeApp, &appsv1.Deployment{}, &corev1.Service{}, &networkingv1.NetworkPolicy{})
}
