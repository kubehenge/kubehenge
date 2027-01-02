package provisioner

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"filippo.io/age"
	"github.com/robfig/cron/v3"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const BackupTargetsAnnotation = "kubehenge.dev/backup-targets"

const (
	backupsVariable         = "backups"
	VeleroNamespace         = "velero"
	veleroRelease           = "velero"
	nodeAgentConfig         = veleroRelease + "-node-agent-config"
	backupKeysWhat          = "the cluster's backup keys"
	VeleroSchedule          = "velero-scheduled"
	veleroLocation          = "default"
	backupCredentialPurpose = "backup"

	BackupKeysKeyRepository    = "repository-password"
	BackupKeysKeySSEC          = "sse-c-key"
	BackupKeysKeyEtcd          = "etcd-snapshot-identity"
	backupsInstalledAnnotation = "kubehenge.dev/backups-installed"

	backupKeysMadeAnnotation = "kubehenge.dev/backup-keys-made"

	BackupKeysGoneCondition = "BackupKeysGone"

	veleroRepoSecret        = "velero-repo-credentials" //nolint:gosec // a Secret's name, not a credential
	veleroRepoKey           = "repository-password"
	veleroSSECSecret        = "velero-sse-c" //nolint:gosec // a Secret's name, not a credential
	veleroSSECKey           = "key"
	veleroCredentialsSecret = "cloud-credentials" //nolint:gosec // a Secret's name, not a credential
	veleroCredentialsKey    = "cloud"

	backupAccessKeyID     = "accessKeyID"
	backupSecretAccessKey = "secretAccessKey"

	sseCKeyBytes = 32
	hoursPerDay  = 24
	veleroUser   = 1002
	veleroGroup  = 1000
)

const (
	defaultBackupSchedule  = "0 2 * * *"
	DefaultTimeZone        = "UTC"
	defaultBackupRetention = 7
	backupVolumesAll       = "all"
	backupVolumesAnnotated = "annotated"
	defaultBackupRegion    = "us-east-1"
)

type Backups struct {
	Enabled          bool     `json:"enabled"`
	Target           string   `json:"target,omitempty"`
	SecondTarget     string   `json:"secondTarget,omitempty"`
	Schedule         string   `json:"schedule,omitempty"`
	TimeZone         string   `json:"timeZone,omitempty"`
	RetentionDays    int      `json:"retentionDays,omitempty"`
	Volumes          string   `json:"volumes,omitempty"`
	ExistingSecret   string   `json:"existingSecret,omitempty"`
	SharedCredential bool     `json:"sharedCredential,omitempty"`
	ReadFrom         []string `json:"readFrom,omitempty"`
}

func (b *Backups) withDefaults() {
	if b.Schedule == "" {
		b.Schedule = defaultBackupSchedule
	}
	if b.TimeZone == "" {
		b.TimeZone = siteZone()
	}
	if b.RetentionDays == 0 {
		b.RetentionDays = defaultBackupRetention
	}
	if b.Volumes == "" {
		b.Volumes = backupVolumesAll
	}
}

func (b *Backups) cron() string {
	return zonedCron(b.Schedule, b.TimeZone)
}

func zonedCron(schedule, timeZone string) string {
	return "CRON_TZ=" + timeZone + " " + schedule
}

func parseSchedule(what, schedule, timeZone string) (cron.Schedule, error) { //nolint:ireturn // robfig/cron parses to its Schedule interface alone
	if _, err := time.LoadLocation(timeZone); err != nil || timeZone == "Local" {
		return nil, fmt.Errorf("%s: time zone %q is not an IANA time zone", what, timeZone)
	}
	if strings.HasPrefix(schedule, "TZ=") || strings.HasPrefix(schedule, "CRON_TZ=") {
		return nil, fmt.Errorf("%s: set the time zone in timeZone, not in the schedule", what)
	}
	s, err := cron.ParseStandard(zonedCron(schedule, timeZone))
	if err != nil {
		return nil, fmt.Errorf("%s: schedule %q: %w", what, schedule, err)
	}
	return s, nil
}

type BackupTarget struct {
	Name          string `json:"name"`
	Endpoint      string `json:"endpoint,omitempty"`
	Bucket        string `json:"bucket"`
	Region        string `json:"region,omitempty"`
	Prefix        string `json:"prefix,omitempty"`
	CACertificate string `json:"caCertificate,omitempty"`
	Checksums     *bool  `json:"checksums,omitempty"`
	NoSSEC        bool   `json:"noSSEC,omitempty"`
	AllowHTTP     bool   `json:"allowHTTP,omitempty"`
}

func (t *BackupTarget) SSEC() bool { return !t.NoSSEC && !t.unencrypted() }

func (t *BackupTarget) unencrypted() bool { return strings.HasPrefix(t.Endpoint, "http://") }

func (t *BackupTarget) endpointURL() (*url.URL, error) {
	u, err := url.Parse(t.Endpoint)
	if err != nil || u.Host == "" || u.Scheme != schemeHTTPS && (u.Scheme != schemeHTTP || !t.AllowHTTP) {
		return nil, t.badEndpoint()
	}
	return u, nil
}

func (t *BackupTarget) badEndpoint() error {
	return fmt.Errorf("target %s: endpoint %q is not an https:// address without a path, or an http:// one the target allows", t.Name, t.Endpoint)
}

const (
	backupModesAnnotation       = "kubehenge.dev/backup-modes"
	secondBackupModesAnnotation = "kubehenge.dev/second-backup-modes"
	modeSSEC                    = "sse-c"
	modePlain                   = "plain"
)

const veleroPlainLocation = "plain"

func OwnBackupLocation(name string) bool {
	return name == "" || name == veleroLocation || name == veleroPlainLocation || SecondBackupLocation(name)
}

func plainBackupPrefix(prefix, namespace, cluster string) string {
	return targetFolder(prefix, namespace, cluster, "velero-plain")
}

func usedModes(keys *corev1.Secret) []string {
	if keys == nil {
		return nil
	}
	modes, recorded := keys.Annotations[backupModesAnnotation]
	if !recorded {
		return []string{modeSSEC}
	}
	return strings.Fields(modes)
}

func modeOf(t *BackupTarget) string {
	if t.SSEC() {
		return modeSSEC
	}
	return modePlain
}

func ownLocations(t *BackupTarget, cluster *clusterv1.Cluster, used []string) []any {
	var out []any
	add := func(name, prefix, sseC string) {
		l := veleroLocationValues(t, prefix, sseC)
		l["name"], l[defaultKey] = name, (name == veleroLocation) == t.SSEC()
		out = append(out, l)
	}
	if t.SSEC() || !t.unencrypted() && slices.Contains(used, modeSSEC) {
		add(veleroLocation, BackupPrefix(t.Prefix, cluster.Namespace, cluster.Name), veleroSSECSecret)
	}
	if !t.SSEC() || slices.Contains(used, modePlain) {
		add(veleroPlainLocation, plainBackupPrefix(t.Prefix, cluster.Namespace, cluster.Name), "")
	}
	return out
}

func BackupTargets(class *clusterv1.ClusterClass) ([]BackupTarget, error) {
	raw, ok := class.Annotations[BackupTargetsAnnotation]
	if !ok || raw == "" {
		return nil, nil
	}
	var targets []BackupTarget
	if err := json.Unmarshal([]byte(raw), &targets); err != nil {
		return nil, fmt.Errorf("class %s, annotation %s: %w", class.Name, BackupTargetsAnnotation, err)
	}
	return targets, nil
}

func BackupTargetsInUse(c *clusterv1.Cluster) ([]string, error) {
	b, _, err := optionalVariable[Backups](c, backupsVariable)
	if err != nil {
		return nil, err
	}
	snapshots, err := EtcdSnapshotsOf(c)
	if err != nil {
		return nil, err
	}
	var names []string
	if b.Enabled && b.Target != "" {
		names = append(names, b.Target)
	}
	if b.Enabled && b.SecondTarget != "" {
		names = append(names, b.SecondTarget)
	}
	if snapshots.Enabled && snapshots.Target != "" && !slices.Contains(names, snapshots.Target) {
		names = append(names, snapshots.Target)
	}
	return names, nil
}

func BackupPrefix(prefix, namespace, cluster string) string {
	return targetFolder(prefix, namespace, cluster, "velero")
}

func targetFolder(prefix, namespace, cluster, folder string) string {
	own := namespace + "." + cluster + "/" + folder
	if prefix == "" {
		return own
	}
	return prefix + "/" + own
}

func checkBackups(old, c *clusterv1.Cluster, class *clusterv1.ClusterClass, store ...BackupTarget) error {
	b, _, err := optionalVariable[Backups](c, backupsVariable)
	if err != nil || !b.Enabled {
		return err
	}
	b.withDefaults()
	if err = b.valid(); err != nil {
		return err
	}
	if err = b.checkReadFrom(c.Name); err != nil {
		return err
	}
	if err = b.checkSecondTarget(); err != nil {
		return err
	}
	var was Backups
	kept := false
	if old != nil {
		v, _, werr := optionalVariable[Backups](old, backupsVariable)
		was, kept = v, werr == nil && v.Enabled
	}
	targets, err := BackupTargets(class)
	if err != nil {
		return err
	}
	targets = append(targets, store...)
	if !kept || was.Target != b.Target {
		if err = targetListed(targets, b.Target, "backups"); err != nil {
			return err
		}
	}
	sameSecond := kept && was.SecondTarget == b.SecondTarget
	if b.SecondTarget == "" || sameSecond && was.Target == b.Target {
		return nil
	}
	if !sameSecond {
		if err = targetListed(targets, b.SecondTarget, "backups"); err != nil {
			return err
		}
	}
	return b.checkSecondPlace(targets)
}

func targetOffered(class *clusterv1.ClusterClass, name, what string) error {
	targets, err := BackupTargets(class)
	if err != nil {
		return err
	}
	return targetListed(targets, name, what)
}

func targetListed(targets []BackupTarget, name, what string) error {
	if !slices.ContainsFunc(targets, func(t BackupTarget) bool { return t.Name == name }) {
		if len(targets) == 0 {
			return fmt.Errorf("%s: no backup target is set up. Ask an administrator to add one", what)
		}
		return fmt.Errorf("backup target %q does not exist", name)
	}
	return nil
}

func (b *Backups) valid() error {
	if _, err := parseSchedule(backupsVariable, b.Schedule, b.TimeZone); err != nil {
		return err
	}
	if b.Volumes != backupVolumesAll && b.Volumes != backupVolumesAnnotated {
		return fmt.Errorf("backups: volumes is all or annotated, not %q", b.Volumes)
	}
	if slices.Contains([]string{veleroRepoSecret, veleroSSECSecret, veleroCredentialsSecret, veleroSecondCredentialsSecret}, b.ExistingSecret) ||
		strings.HasPrefix(b.ExistingSecret, sourceSSECPrefix) {
		return fmt.Errorf("backups: existingSecret cannot be %s. Name a Secret of your own", b.ExistingSecret)
	}
	return nil
}

func veleroProxy(cluster *clusterv1.Cluster) string {
	return cluster.Name + "-" + veleroRelease
}

func BackupKeysSecretName(cluster string) string { return cluster + "-backup-keys" }

func backupsExcluded(exempt []string) []any {
	names := []string{
		metav1.NamespaceSystem, metav1.NamespacePublic, corev1.NamespaceNodeLease, VeleroNamespace,
		headlampAddon, monitoringAddon, logsNamespace, logsNodeNamespace, certManagerAddon, kyvernoAddon,
		"istio-system", rancherNamespace,
	}
	for _, ns := range exempt {
		if !slices.Contains(names, ns) {
			names = append(names, ns)
		}
	}
	out := make([]any, len(names))
	for i, n := range names {
		out[i] = n
	}
	return out
}

var backupsExcludedResources = []any{
	"nodes", "events", "events.events.k8s.io", "csinodes.storage.k8s.io", "volumeattachments.storage.k8s.io",
	"certificatesigningrequests.certificates.k8s.io", "leases.coordination.k8s.io",
	"ciliumendpoints.cilium.io", "ciliumendpointslices.cilium.io", "ciliumidentities.cilium.io", "ciliumnodes.cilium.io",
	"ipamblocks.crd.projectcalico.org", "blockaffinities.crd.projectcalico.org", "ipamhandles.crd.projectcalico.org",
}

const veleroPolicy = `version: v1
volumePolicies:
  - conditions:
      volumeTypes: [emptyDir]
    action:
      type: skip
`

func veleroValues(charts *Charts, b *Backups, t *BackupTarget, cluster *clusterv1.Cluster, sources []backupSource, used []string, second *BackupTarget, secondUsed []string) map[string]any {
	locations := ownLocations(t, cluster, used)
	if second != nil {
		locations = append(locations, secondLocations(second, cluster, secondUsed)...)
	}
	for _, s := range sources {
		add := func(name, prefix, sseC string) {
			l := veleroLocationValues(t, prefix, sseC)
			l["name"], l["accessMode"] = name, "ReadOnly"
			l["annotations"] = map[string]any{BackupSourceAnnotation: s.name, VolumeDataAnnotation: strconv.FormatBool(s.volumeData)}
			locations = append(locations, l)
		}
		if s.sseC != nil && !t.unencrypted() {
			add(SourceLocation(s.name), BackupPrefix(t.Prefix, cluster.Namespace, s.name), sourceSSECPrefix+s.name)
		}
		if s.plain {
			add(plainSourceLocationPrefix+s.name, plainBackupPrefix(t.Prefix, cluster.Namespace, s.name), "")
		}
	}
	all := b.Volumes == backupVolumesAll
	policyName := veleroRelease + "-resource-policy"
	tolerations := []any{toleration(controlPlaneTaint.Key, controlPlaneTaint.Effect)}
	values := map[string]any{
		"image": map[string]any{
			"repository": charts.VeleroImage.Registry + "/" + charts.VeleroImage.Repository,
			"tag":        charts.VeleroImage.Tag + "@sha256:" + charts.VeleroImage.Digest,
		},
		"initContainers": []any{map[string]any{
			"name": "velero-plugin-for-aws", "image": charts.VeleroPlugin.String(), "imagePullPolicy": "IfNotPresent",
			"volumeMounts": []any{map[string]any{"mountPath": "/target", "name": "plugins"}},
			securityKey:    restrictedContainer(nil),
		}},
		podSecurityKey: map[string]any{
			nonRootKey: true, "runAsUser": veleroUser, "runAsGroup": veleroGroup, "fsGroup": veleroGroup,
			seccompProfileKey: runtimeDefault(),
		},
		"containerSecurityContext": restrictedContainer(nil),
		"resources": map[string]any{
			requestsKey: map[string]any{cpuKey: "50m", memoryKey: "128Mi"},
			"limits":    map[string]any{memoryKey: "1Gi"},
		},
		tolerationsKey:     tolerations,
		"metrics":          map[string]any{"enabled": false},
		"snapshotsEnabled": false,
		"deployNodeAgent":  true,
		"nodeAgent": map[string]any{
			"resources":    map[string]any{requestsKey: map[string]any{cpuKey: "20m", memoryKey: memory64Mi}},
			tolerationsKey: tolerations,
			podSecurityKey: map[string]any{seLinuxKey: hostSELinux()},
			extraArgsKey:   []any{"--node-agent-configmap=" + nodeAgentConfig},
		},
		"credentials": map[string]any{"useSecret": true, "existingSecret": cmp.Or(b.ExistingSecret, veleroCredentialsSecret)},
		"configuration": map[string]any{
			"uploaderType":             "kopia",
			"defaultVolumesToFsBackup": all,
			"backupStorageLocation":    locations,
		},
		"schedules": map[string]any{
			strings.TrimPrefix(VeleroSchedule, veleroRelease+"-"): map[string]any{
				"schedule": b.cron(),
				"template": map[string]any{
					"ttl":                      fmt.Sprintf("%dh0m0s", b.RetentionDays*hoursPerDay),
					"storageLocation":          currentLocation(t),
					"excludedNamespaces":       backupsExcluded(charts.PodSecurityExempt.all()),
					"excludedResources":        backupsExcludedResources,
					"defaultVolumesToFsBackup": all,
					"snapshotVolumes":          false,
					"resourcePolicy":           map[string]any{"kind": "configmap", "name": policyName},
				},
			},
		},
		"configMaps": map[string]any{
			strings.TrimPrefix(policyName, veleroRelease+"-"): map[string]any{"data": map[string]any{"policy.yaml": veleroPolicy}},
			// SELinux allows reading volumes through the host only to a privileged pod, as Velero offers.
			strings.TrimPrefix(nodeAgentConfig, veleroRelease+"-"): map[string]any{"data": map[string]any{"config.json": `{"privilegedFsBackup":true}`}},
			"restore-helper": map[string]any{
				"labels": map[string]any{"velero.io/plugin-config": "", "velero.io/pod-volume-restore": "RestoreItemAction"},
				"data": map[string]any{
					"image": charts.VeleroImage.String(), "cpuRequest": cpu10m, "memRequest": "16Mi", "memLimit": memory64Mi,
					"secCtx": fmt.Sprintf("runAsNonRoot: true\nrunAsUser: %d\nrunAsGroup: %d\nallowPrivilegeEscalation: false\n"+
						"capabilities:\n  drop: [ALL]\nseccompProfile:\n  type: RuntimeDefault\n", veleroUser, veleroGroup),
				},
			},
		},
	}
	if schedules, ok := values["schedules"].(map[string]any); ok && second != nil {
		withSecondSchedule(schedules, second)
	}
	return values
}

func currentLocation(t *BackupTarget) string {
	if t.SSEC() {
		return veleroLocation
	}
	return veleroPlainLocation
}

func veleroLocationValues(t *BackupTarget, prefix, sseC string) map[string]any {
	config := map[string]any{regionKey: t.Region}
	if sseC != "" {
		config["customerKeyEncryptionSecret"] = sseC + "/" + veleroSSECKey
	}
	if t.Region == "" {
		config[regionKey] = defaultBackupRegion
	}
	if t.Endpoint != "" {
		config["s3Url"] = t.Endpoint
		config["s3ForcePathStyle"] = strconv.FormatBool(true)
	}
	if t.Checksums != nil && !*t.Checksums {
		config["checksumAlgorithm"] = ""
	}
	location := map[string]any{"provider": "aws", "bucket": t.Bucket, "prefix": prefix, configKey: config}
	if t.CACertificate != "" {
		location["caCert"] = base64.StdEncoding.EncodeToString([]byte(t.CACertificate))
	}
	return location
}

func (r *Reconciler) backupTarget(ctx context.Context, cluster *clusterv1.Cluster, name string) (BackupTarget, bool, error) {
	return classTarget(ctx, r.Client, r.ClassNamespace, cluster, name)
}

func classTarget(ctx context.Context, c client.Reader, classNamespace string, cluster *clusterv1.Cluster, name string) (BackupTarget, bool, error) {
	t, found, err := outsideTarget(ctx, c, classNamespace, cluster, name)
	if err != nil || found || name != ServicesTargetName {
		return t, found, err
	}
	return storeTarget(ctx, c, classNamespace, cluster)
}

// An administrator's own target keeps its name, also where it is the store's.
func outsideTarget(ctx context.Context, c client.Reader, classNamespace string, cluster *clusterv1.Cluster, name string) (BackupTarget, bool, error) {
	class := &clusterv1.ClusterClass{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: classNamespace, Name: cluster.Spec.Topology.ClassRef.Name}, class); err != nil {
		return BackupTarget{}, false, fmt.Errorf("reading the cluster's ClusterClass: %w", err)
	}
	targets, err := BackupTargets(class)
	if err != nil {
		return BackupTarget{}, false, err
	}
	i := slices.IndexFunc(targets, func(t BackupTarget) bool { return t.Name == name })
	if i < 0 {
		return BackupTarget{}, false, nil
	}
	return targets[i], true, nil
}

func (r *Reconciler) holdBackups(ctx context.Context, cluster *clusterv1.Cluster, reason, message string) {
	ctrl.LoggerFrom(ctx).V(1).Info("holding backups: " + message)
	if r.Events != nil {
		r.Events.Eventf(cluster, nil, corev1.EventTypeWarning, reason, "InstallBackups", "%s", message)
	}
}

func (r *Reconciler) backupKeys(ctx context.Context, cluster *clusterv1.Cluster, create bool) (*corev1.Secret, error) {
	keys, err := clusterKeys(ctx, r.Client, cluster, create)
	var gone *KeysGoneError
	switch {
	case errors.As(err, &gone):
		return nil, r.holdKeys(ctx, cluster, BackupKeysGoneCondition, gone)
	case err != nil:
		return nil, err
	case keys != nil:
		_, err = keepCondition(ctx, r.Client, r.Reader, cluster, BackupKeysGoneCondition, nil)
	}
	return keys, err
}

type KeysGoneError struct {
	Secret, What, Loss string
	Unreadable         bool
}

func (e *KeysGoneError) Error() string {
	if e.Unreadable {
		return fmt.Sprintf("Secret %s with %s is unreadable. Restore it. %s", e.Secret, e.What, e.Loss)
	}
	return fmt.Sprintf("Secret %s with %s is gone. Restore it. %s", e.Secret, e.What, e.Loss)
}

func (r *Reconciler) holdKeys(ctx context.Context, cluster *clusterv1.Cluster, condType string, gone *KeysGoneError) error {
	cond := &metav1.Condition{Status: metav1.ConditionTrue, Reason: "SecretGone", Message: gone.Error()}
	if gone.Unreadable {
		cond.Reason = "SecretUnreadable"
		mark := client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"annotations":{"`+UnreadableSecretAnnotation+`":"true"}}}`))
		secret := &corev1.Secret{Namespace: cluster.Namespace, Name: gone.Secret}
		if err := client.IgnoreNotFound(r.Client.Patch(ctx, secret, mark)); err != nil {
			return fmt.Errorf("marking Secret %s unreadable: %w", gone.Secret, err)
		}
	}
	wrote, err := keepCondition(ctx, r.Client, r.Reader, cluster, condType, cond)
	if wrote && r.Events != nil {
		r.Events.Eventf(cluster, nil, corev1.EventTypeWarning, condType, "KeepKeys", "%s", clip(gone.Error(), eventNoteMax))
	}
	return err
}

func backupKeysIntact(s *corev1.Secret) bool {
	return len(s.Data[BackupKeysKeyRepository]) > 0 && len(s.Data[BackupKeysKeySSEC]) == sseCKeyBytes && len(s.Data[BackupKeysKeyEtcd]) > 0
}

const UnreadableSecretAnnotation = "kubehenge.dev/unreadable" //nolint:gosec // an annotation's name

func clusterKeys(ctx context.Context, c client.Client, cluster *clusterv1.Cluster, create bool) (*corev1.Secret, error) {
	s := &corev1.Secret{}
	err := c.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: BackupKeysSecretName(cluster.Name)}, s)
	switch {
	case err == nil:
		if !backupKeysIntact(s) {
			return nil, &KeysGoneError{
				Secret: BackupKeysSecretName(cluster.Name), What: backupKeysWhat,
				Loss: "Its backups cannot be read without it", Unreadable: true,
			}
		}
		return s, markKeysMade(ctx, c, cluster)
	case !apierrors.IsNotFound(err):
		return nil, fmt.Errorf("reading the cluster's backup keys: %w", err)
	case !create:
		return nil, nil //nolint:nilnil // none yet is no error
	case cluster.Annotations[backupKeysMadeAnnotation] != "":
		return nil, &KeysGoneError{
			Secret: BackupKeysSecretName(cluster.Name), What: backupKeysWhat,
			Loss: "Its backups cannot be read without it",
		}
	}
	password := make([]byte, sseCKeyBytes)
	key := make([]byte, sseCKeyBytes)
	if _, err = rand.Read(password); err != nil {
		return nil, fmt.Errorf("making a repository password: %w", err)
	}
	if _, err = rand.Read(key); err != nil {
		return nil, fmt.Errorf("making an SSE-C key: %w", err)
	}
	identity, err := age.GenerateHybridIdentity()
	if err != nil {
		return nil, fmt.Errorf("making an etcd snapshot key: %w", err)
	}
	repository := []byte(base64.RawURLEncoding.EncodeToString(password))
	shared, err := sourceRepository(ctx, c, cluster)
	if err != nil {
		return nil, err
	}
	if shared != nil {
		repository = shared
	}
	s = &corev1.Secret{
		Namespace: cluster.Namespace, Name: BackupKeysSecretName(cluster.Name),
		Labels:      map[string]string{clusterv1.ClusterNameLabel: cluster.Name},
		Annotations: map[string]string{backupModesAnnotation: ""},
		Type:        corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			BackupKeysKeyRepository: repository,
			BackupKeysKeySSEC:       key,
			BackupKeysKeyEtcd:       []byte(identity.String()),
		},
	}
	if err := c.Create(ctx, s); err != nil {
		return nil, fmt.Errorf("storing the cluster's backup keys: %w", err)
	}
	return s, markKeysMade(ctx, c, cluster)
}

func markKeysMade(ctx context.Context, c client.Client, cluster *clusterv1.Cluster) error {
	if cluster.Annotations[backupKeysMadeAnnotation] != "" {
		return nil
	}
	marked := cluster.DeepCopy()
	if marked.Annotations == nil {
		marked.Annotations = map[string]string{}
	}
	marked.Annotations[backupKeysMadeAnnotation] = strconv.FormatBool(true)
	if err := c.Patch(ctx, marked, client.MergeFrom(cluster)); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("recording that the cluster's backup keys were made: %w", err)
	}
	if cluster.Annotations == nil {
		cluster.Annotations = map[string]string{}
	}
	cluster.Annotations[backupKeysMadeAnnotation] = strconv.FormatBool(true)
	return nil
}

func ClusterBackupCredentialName(cluster string) string {
	return CredentialName(cluster, backupCredentialPurpose)
}

func backupCredential(ctx context.Context, c client.Reader, keys string, cluster *clusterv1.Cluster, target string) (map[string][]byte, string, error) {
	b, _, err := optionalVariable[Backups](cluster, backupsVariable)
	if err != nil {
		return nil, "", err
	}
	none := noTargetKey
	if !b.SharedCredential {
		own, reason, ownErr := readBackupCredential(ctx, c, cluster.Namespace, ClusterBackupCredentialName(cluster.Name))
		if ownErr != nil || own != nil || reason != "" {
			return own, reason, ownErr
		}
		none = noBackupCredential
	}
	creds, missing, err := readBackupCredential(ctx, c, keys, TargetKeySecretName(target))
	if err == nil && creds == nil && missing == "" {
		missing = fmt.Sprintf(none, target)
	}
	return creds, missing, err
}

func (r *Reconciler) handedCredential(ctx context.Context, cluster *clusterv1.Cluster, b *Backups, target string) (map[string][]byte, string, error) {
	if store, err := r.isStore(ctx, cluster, target); err != nil {
		return nil, "", err
	} else if store {
		return r.storeCredential(ctx, cluster)
	}
	namespace, name, none := cluster.Namespace, ClusterBackupCredentialName(cluster.Name), noClusterBackupCredential
	if b.SharedCredential {
		namespace, name, none = r.CredentialNamespace, TargetKeySecretName(target), fmt.Sprintf(noTargetKey, target)
	}
	creds, missing, err := readBackupCredential(ctx, r.Client, namespace, name)
	if err == nil && creds == nil && missing == "" {
		missing = none
	}
	return creds, missing, err
}

func readBackupCredential(ctx context.Context, c client.Reader, namespace, name string) (map[string][]byte, string, error) {
	s := &corev1.Secret{}
	err := c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, s)
	if apierrors.IsNotFound(err) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("reading the backup credential %s: %w", name, err)
	}
	if len(s.Data[backupAccessKeyID]) == 0 || len(s.Data[backupSecretAccessKey]) == 0 {
		return nil, fmt.Sprintf("Secret %s holds no %s and %s", name, backupAccessKeyID, backupSecretAccessKey), nil
	}
	s.Data[credentialVersion] = []byte(s.ResourceVersion)
	return s.Data, "", nil
}

const (
	noBackupCredential        = "backup target %s has no key: set one on the target, or one for the cluster"
	noTargetKey               = "backup target %s has no key: set one on the target"
	noClusterBackupCredential = "no access key of the cluster's own for the backup target: type one in for it, or set backups.sharedCredential to take the target's"
)

func (r *Reconciler) backupsWait(ctx context.Context, cluster *clusterv1.Cluster, b *Backups, t *BackupTarget, sources []backupSource) (string, error) {
	keys, err := r.backupKeys(ctx, cluster, true)
	switch {
	case err != nil:
		return "", err
	case keys == nil:
		return backupKeysWhat, nil
	}
	creds, held, err := r.veleroCredential(ctx, cluster, b)
	switch {
	case err != nil:
		return "", err
	case held:
		return "a credential for the backup target", nil
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return clusterAPIWait, err
	}
	if err = r.markBackupsInstalled(ctx, keys, modeOf(t)); err != nil {
		return "", err
	}
	secondCreds := r.secondBackupsWait(ctx, cluster, b, keys)
	secrets := veleroSecrets(keys, creds, sources)
	if secondCreds != nil {
		secrets[veleroSecondCredentialsSecret] = credentialsFile(secondCreds)
	}
	if err = fillVeleroNamespace(ctx, workload.client, secrets, sources, b.SecondTarget); err != nil {
		r.Remotes.forget(cluster)
		return "", err
	}
	if err = r.noteSecondTargetKey(ctx, cluster, b, secondCreds); err != nil {
		r.holdSecondBackups(ctx, cluster, b, err.Error())
	}
	return "", r.noteTargetKey(ctx, cluster, b, creds)
}

func (r *Reconciler) veleroCredential(ctx context.Context, cluster *clusterv1.Cluster, b *Backups) (map[string][]byte, bool, error) {
	if b.ExistingSecret != "" {
		return nil, false, nil
	}
	creds, missing, err := r.handedCredential(ctx, cluster, b, b.Target)
	if err != nil {
		return nil, false, err
	}
	if missing == noClusterBackupCredential {
		missing += ", or name a Secret of the cluster's velero namespace in existingSecret"
	}
	if missing != "" {
		r.holdBackups(ctx, cluster, "BackupCredentialMissing", missing)
		return nil, true, nil
	}
	return creds, false, nil
}

func (r *Reconciler) markBackupsInstalled(ctx context.Context, keys *corev1.Secret, mode string) error {
	used := usedModes(keys)
	if !slices.Contains(used, mode) {
		used = append(used, mode)
	}
	modes := strings.Join(used, " ")
	stored, recorded := keys.Annotations[backupModesAnnotation]
	if keys.Annotations[backupsInstalledAnnotation] == strconv.FormatBool(true) && recorded && stored == modes {
		return nil
	}
	patch := client.MergeFrom(keys.DeepCopy())
	metav1.SetMetaDataAnnotation(&keys.ObjectMeta, backupsInstalledAnnotation, strconv.FormatBool(true))
	metav1.SetMetaDataAnnotation(&keys.ObjectMeta, backupModesAnnotation, modes)
	if err := r.Client.Patch(ctx, keys, patch); err != nil {
		return fmt.Errorf("marking the backup keys: %w", err)
	}
	return nil
}

func veleroSecrets(keys *corev1.Secret, creds map[string][]byte, sources []backupSource) map[string]map[string][]byte {
	secrets := map[string]map[string][]byte{
		veleroRepoSecret: {veleroRepoKey: keys.Data[BackupKeysKeyRepository]},
		veleroSSECSecret: {veleroSSECKey: keys.Data[BackupKeysKeySSEC]},
	}
	if creds != nil {
		secrets[veleroCredentialsSecret] = credentialsFile(creds)
	}
	for _, s := range sources {
		if s.sseC != nil {
			secrets[sourceSSECPrefix+s.name] = map[string][]byte{veleroSSECKey: s.sseC}
		}
	}
	return secrets
}

func credentialsFile(creds map[string][]byte) map[string][]byte {
	return map[string][]byte{veleroCredentialsKey: fmt.Appendf(nil,
		"[default]\naws_access_key_id=%s\naws_secret_access_key=%s\n",
		strings.TrimSpace(string(creds[backupAccessKeyID])), strings.TrimSpace(string(creds[backupSecretAccessKey])))}
}

func fillVeleroNamespace(ctx context.Context, workload client.Client, secrets map[string]map[string][]byte, sources []backupSource, second string) error {
	if err := putSecrets(ctx, workload, VeleroNamespace, secrets); err != nil {
		return err
	}
	if err := removeOldSources(ctx, workload, sources, second); err != nil {
		return err
	}
	for _, name := range []string{veleroCredentialsSecret, veleroSecondCredentialsSecret} {
		if _, handed := secrets[name]; handed || name == veleroSecondCredentialsSecret && second != "" {
			continue
		}
		stale := &corev1.Secret{Namespace: VeleroNamespace, Name: name}
		if err := workload.Delete(ctx, stale); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting Secret %s/%s: %w", VeleroNamespace, name, err)
		}
	}
	return nil
}

func putSecrets(ctx context.Context, workload client.Client, namespace string, secrets map[string]map[string][]byte) error {
	ns := &corev1.Namespace{Name: namespace}
	if err := workload.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating the %s namespace: %w", namespace, err)
	}
	names := make([]string, 0, len(secrets))
	for name := range secrets {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		data := secrets[name]
		s := &corev1.Secret{Namespace: namespace, Name: name}
		_, err := controllerutil.CreateOrUpdate(ctx, workload, s, func() error {
			s.Type = corev1.SecretTypeOpaque
			s.Data = data
			return nil
		})
		if err != nil {
			return fmt.Errorf("applying Secret %s/%s: %w", namespace, name, err)
		}
	}
	return nil
}

func (r *Reconciler) removeBackups(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	keys, err := r.backupKeys(ctx, cluster, false)
	if err != nil || keys == nil || keys.Annotations[backupsInstalledAnnotation] != strconv.FormatBool(true) {
		return false, err
	}
	if err = r.removeProxies(ctx, cluster, veleroProxy(cluster)); err != nil {
		return false, err
	}
	there, perr := r.anyProxy(ctx, cluster, veleroProxy(cluster))
	if there {
		ctrl.LoggerFrom(ctx).Info("waiting for the Velero release to be uninstalled")
	}
	if perr != nil || there {
		return there, perr
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return true, err
	}
	gone, err := removeVelero(ctx, workload.client)
	if err != nil {
		r.Remotes.forget(cluster)
		return false, err
	}
	if !gone {
		ctrl.LoggerFrom(ctx).Info("waiting for Velero's resources and namespace to go from the cluster")
		return true, nil
	}
	patch := client.MergeFrom(keys.DeepCopy())
	delete(keys.Annotations, backupsInstalledAnnotation)
	if err := r.Client.Patch(ctx, keys, patch); err != nil {
		return false, fmt.Errorf("unmarking the backup keys: %w", err)
	}
	return false, nil
}

const (
	veleroAPIGroup       = "velero.io"
	veleroDeleteRequests = "deletebackuprequests"
)

func removeVelero(ctx context.Context, workload client.Client) (bool, error) {
	defs := &metav1.PartialObjectMetadataList{}
	defs.SetGroupVersionKind(crdGVK.GroupVersion().WithKind(crdGVK.Kind + "List"))
	if err := workload.List(ctx, defs); err != nil {
		return false, fmt.Errorf("listing the resource definitions: %w", err)
	}
	left := false
	for i := range defs.Items {
		if !strings.HasSuffix(defs.Items[i].Name, "."+veleroAPIGroup) {
			continue
		}
		crd := &unstructured.Unstructured{}
		crd.SetGroupVersionKind(crdGVK)
		err := workload.Get(ctx, client.ObjectKey{Name: defs.Items[i].Name}, crd)
		switch {
		case apierrors.IsNotFound(err):
			continue
		case err != nil:
			return false, fmt.Errorf("reading %s: %w", defs.Items[i].Name, err)
		}
		if group, _, _ := unstructured.NestedString(crd.Object, "spec", "group"); group != veleroAPIGroup {
			continue
		}
		left = true
		if err := unfinalize(ctx, workload, crd); err != nil {
			return false, err
		}
		if err := client.IgnoreNotFound(workload.Delete(ctx, crd)); err != nil {
			return false, fmt.Errorf("deleting %s: %w", crd.GetName(), err)
		}
	}
	ns := &corev1.Namespace{}
	err := workload.Get(ctx, client.ObjectKey{Name: VeleroNamespace}, ns)
	switch {
	case apierrors.IsNotFound(err):
		return !left, nil
	case err != nil:
		return false, fmt.Errorf("reading the velero namespace: %w", err)
	}
	if ns.DeletionTimestamp.IsZero() {
		if err := client.IgnoreNotFound(workload.Delete(ctx, ns)); err != nil {
			return false, fmt.Errorf("deleting the velero namespace: %w", err)
		}
	}
	return false, nil
}

func unfinalize(ctx context.Context, workload client.Client, crd *unstructured.Unstructured) error {
	kind, _, _ := unstructured.NestedString(crd.Object, "spec", "names", "kind")
	versions, _, _ := unstructured.NestedSlice(crd.Object, "spec", "versions")
	version := ""
	for _, v := range versions {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		if stored, isBool := m["storage"].(bool); isBool && stored {
			if name, isText := m["name"].(string); isText {
				version = name
			}
		}
	}
	if kind == "" || version == "" {
		return nil
	}
	gvk := schema.GroupVersionKind{Group: veleroAPIGroup, Version: version, Kind: kind}
	list := &metav1.PartialObjectMetadataList{}
	list.SetGroupVersionKind(gvk.GroupVersion().WithKind(kind + "List"))
	if err := workload.List(ctx, list); err != nil {
		return fmt.Errorf("listing %s: %w", kind, err)
	}
	unfinalized := client.RawPatch(types.MergePatchType, []byte(`{"metadata":{"finalizers":null}}`))
	for i := range list.Items {
		o := &list.Items[i]
		if len(o.Finalizers) == 0 {
			continue
		}
		o.SetGroupVersionKind(gvk)
		if err := client.IgnoreNotFound(workload.Patch(ctx, o, unfinalized)); err != nil {
			return fmt.Errorf("taking the finalizers off %s %s: %w", kind, client.ObjectKeyFromObject(o), err)
		}
	}
	return nil
}
