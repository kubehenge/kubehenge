package provisioner

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"hash/fnv"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"filippo.io/age"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

const (
	etcdSnapshotsVariable         = "etcdSnapshots"
	EtcdSnapshotAnnotation        = "kubehenge.dev/etcd-snapshot"
	EtcdSnapshotRequestAnnotation = "kubehenge.dev/etcd-snapshot-requested"
	EtcdSnapshotsSinceAnnotation  = "kubehenge.dev/etcd-snapshots-since"
	EtcdSnapshotCondition         = "EtcdSnapshotSucceeded"
	EtcdSnapshotFolder            = "etcd"

	EtcdSnapshotSuffix     = ".db.age"
	EtcdSnapshotInfoSuffix = ".json"
	etcdSnapshotTimeLayout = "20060102T150405Z"

	defaultEtcdSnapshotSchedule = "0 */12 * * *"
	defaultEtcdSnapshotKeep     = 14
	maxEtcdSnapshotKeep         = 1000

	etcdSnapshotJitter  = 10 * time.Minute
	etcdSnapshotRetry   = 15 * time.Minute
	EtcdSnapshotTimeout = 20 * time.Minute
	etcdSnapshotWait    = time.Minute
	etcdRequestWait     = 5 * time.Minute
	etcdTrailerSize     = sha256.Size
)

const (
	SnapshotMetaKubernetes   = "kubernetes-version"
	SnapshotMetaDistribution = "distribution"
	SnapshotMetaRevision     = "etcd-revision"
	SnapshotMetaEtcd         = "etcd-version"
	SnapshotMetaSHA256       = "sha256"
	SnapshotMetaSize         = "size"
)

type EtcdSnapshots struct {
	Enabled            bool   `json:"enabled"`
	Target             string `json:"target,omitempty"`
	Schedule           string `json:"schedule,omitempty"`
	TimeZone           string `json:"timeZone,omitempty"`
	Keep               int    `json:"keep,omitempty"`
	DistributionUpload bool   `json:"distributionUpload,omitempty"`
}

func (s *EtcdSnapshots) withDefaults() {
	s.Schedule = cmp.Or(s.Schedule, defaultEtcdSnapshotSchedule)
	s.TimeZone = cmp.Or(s.TimeZone, siteZone())
	s.Keep = cmp.Or(s.Keep, defaultEtcdSnapshotKeep)
}

func (s *EtcdSnapshots) valid() error {
	if _, err := parseSchedule(etcdSnapshotsVariable, s.Schedule, s.TimeZone); err != nil {
		return err
	}
	if s.Keep < 1 || s.Keep > maxEtcdSnapshotKeep {
		return fmt.Errorf("etcdSnapshots: keep 1 to %d, not %d", maxEtcdSnapshotKeep, s.Keep)
	}
	return nil
}

func EtcdSnapshotsOf(c *clusterv1.Cluster) (EtcdSnapshots, error) {
	s, found, err := optionalVariable[EtcdSnapshots](c, etcdSnapshotsVariable)
	if !found {
		s.Enabled = true
	}
	s.withDefaults()
	return s, err
}

func checkEtcdSnapshots(old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) error {
	s, err := EtcdSnapshotsOf(c)
	if err != nil {
		return err
	}
	if err := checkEtcdUpload(c, &s); err != nil || !s.Enabled {
		return err
	}
	if err := s.valid(); err != nil {
		return err
	}
	if s.Target == VolumeTarget {
		return nil
	}
	if err := checkSharedTarget(old, c, &s); err != nil {
		return err
	}
	if old != nil {
		if was, werr := EtcdSnapshotsOf(old); werr == nil && was.Enabled && was.Target == s.Target {
			return nil
		}
	}
	return targetOffered(class, s.Target, "etcd snapshots")
}

func etcdCredentialMissing(ctx context.Context, c client.Reader, keys string, cluster *clusterv1.Cluster) (string, error) {
	s, err := EtcdSnapshotsOf(cluster)
	if err != nil || !s.Enabled || s.Target == "" {
		return "", err
	}
	_, why, err := backupCredential(ctx, c, keys, cluster, s.Target)
	return why, err
}

const EtcdSnapshotWaitingForKey = "WaitingForKey"

const EtcdSnapshotWaitingForEtcd = "WaitingForEtcd"

func checkSharedTarget(old, c *clusterv1.Cluster, s *EtcdSnapshots) error {
	b, _, _ := optionalVariable[Backups](c, backupsVariable)
	if !b.Enabled || b.Target == "" || b.Target == s.Target {
		return nil
	}
	if old != nil {
		was, _, berr := optionalVariable[Backups](old, backupsVariable)
		wasSnapshots, serr := EtcdSnapshotsOf(old)
		if berr == nil && serr == nil && was.Enabled && was.Target == b.Target && wasSnapshots.Enabled && wasSnapshots.Target == s.Target {
			return nil
		}
	}
	return fmt.Errorf("etcdSnapshots: use the backups' target %q, not %q: the cluster's one access key reaches one store", b.Target, s.Target)
}

func EtcdSnapshotPrefix(prefix, namespace, cluster string) string {
	return targetFolder(prefix, namespace, cluster, EtcdSnapshotFolder)
}

type EtcdSnapshot struct {
	Name              string    `json:"name"`
	Time              time.Time `json:"time"`
	KubernetesVersion string    `json:"kubernetesVersion,omitempty"`
	Distribution      string    `json:"distribution,omitempty"`
	Revision          int64     `json:"revision,omitempty"`
	EtcdVersion       string    `json:"etcdVersion,omitempty"`
	SHA256            string    `json:"sha256,omitempty"`
	Size              int64     `json:"size,omitempty"`
	StoredSize        int64     `json:"storedSize,omitempty"`
}

type EtcdSnapshotRequest struct {
	By string    `json:"by,omitempty"`
	At time.Time `json:"at"`
}

var unsafeInName = regexp.MustCompile(`[^A-Za-z0-9.-]`)

func EtcdSnapshotName(at time.Time, version string) string {
	return at.UTC().Format(etcdSnapshotTimeLayout) + "-" + unsafeInName.ReplaceAllString(version, "-") + EtcdSnapshotSuffix
}

func snapshotOf(o StoredObject, folder string) (EtcdSnapshot, bool) {
	name, inside := strings.CutPrefix(o.Key, folder+"/")
	if !inside || strings.Contains(name, "/") || !strings.HasSuffix(name, EtcdSnapshotSuffix) || len(name) < len(etcdSnapshotTimeLayout) {
		return EtcdSnapshot{}, false
	}
	at, err := time.Parse(etcdSnapshotTimeLayout, name[:len(etcdSnapshotTimeLayout)])
	if err != nil {
		return EtcdSnapshot{}, false
	}
	m := o.Metadata
	s := EtcdSnapshot{
		Name: name, Time: at, StoredSize: o.Size,
		KubernetesVersion: m[SnapshotMetaKubernetes], Distribution: m[SnapshotMetaDistribution],
		EtcdVersion: m[SnapshotMetaEtcd], SHA256: m[SnapshotMetaSHA256],
	}
	s.Revision, _ = strconv.ParseInt(m[SnapshotMetaRevision], 10, 64)
	s.Size, _ = strconv.ParseInt(m[SnapshotMetaSize], 10, 64)
	return s, true
}

func ValidSnapshotName(name string) bool {
	_, ok := snapshotOf(StoredObject{Key: "f/" + name}, "f")
	return ok
}

const maxSnapshotInfo = 64 << 10

func readSnapshotInfo(ctx context.Context, store ObjectStore, key string) (map[string]string, error) {
	r, err := store.Get(ctx, key+EtcdSnapshotInfoSuffix)
	if errors.Is(err, ErrNoObject) {
		return nil, nil //nolint:nilnil // no record is a snapshot without facts, not a failure
	}
	if err != nil {
		return nil, fmt.Errorf("reading the facts of %s: %w", key, err)
	}
	defer func() { _ = r.Close() }()
	var info map[string]string
	if err := json.NewDecoder(io.LimitReader(r, maxSnapshotInfo)).Decode(&info); err != nil {
		return nil, nil //nolint:nilnil // a record that does not read leaves the snapshot without facts
	}
	return info, nil
}

func ReadEtcdSnapshot(ctx context.Context, store ObjectStore, folder, name string) (EtcdSnapshot, error) {
	key := folder + "/" + name
	o, err := store.Stat(ctx, key)
	if err != nil {
		return EtcdSnapshot{}, fmt.Errorf("reading snapshot %s: %w", name, err)
	}
	if info, err := readSnapshotInfo(ctx, store, key); err != nil {
		return EtcdSnapshot{}, err
	} else if info != nil {
		o.Metadata = info
	}
	s, ok := snapshotOf(o, folder)
	if !ok {
		return EtcdSnapshot{}, fmt.Errorf("%q: %w", name, ErrNoObject)
	}
	return s, nil
}

func ListEtcdSnapshots(ctx context.Context, store ObjectStore, folder string) ([]EtcdSnapshot, error) {
	objects, err := store.List(ctx, folder+"/")
	if err != nil {
		return nil, fmt.Errorf("listing the snapshots: %w", err)
	}
	var out []EtcdSnapshot
	for _, o := range objects {
		if _, ok := snapshotOf(o, folder); !ok {
			continue
		}
		if info, err := readSnapshotInfo(ctx, store, o.Key); err != nil {
			return nil, err
		} else if info != nil {
			o.Metadata = info
		}
		s, _ := snapshotOf(o, folder)
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b EtcdSnapshot) int { return strings.Compare(b.Name, a.Name) })
	return out, nil
}

func PruneEtcdSnapshots(ctx context.Context, store ObjectStore, folder string, keep int, now time.Time) (int, error) {
	snapshots, err := ListEtcdSnapshots(ctx, store, folder)
	if err != nil {
		return 0, err
	}
	var errs []error
	removed, kept := 0, 0
	for i := range snapshots {
		future := snapshots[i].Time.After(now)
		if snapshots[i].SHA256 == "" {
			if snapshots[i].Time.After(now.Add(-EtcdSnapshotTimeout)) {
				continue
			}
		} else if future || kept < keep {
			if !future {
				kept++
			}
			continue
		}
		key := folder + "/" + snapshots[i].Name
		if err := errors.Join(store.Remove(ctx, key), store.Remove(ctx, key+EtcdSnapshotInfoSuffix)); err != nil {
			errs = append(errs, err)
			continue
		}
		removed++
	}
	return removed, errors.Join(errs...)
}

type trailerCheck struct {
	hash    hash.Hash
	tail    [etcdTrailerSize]byte
	tailLen int
}

func newTrailerCheck() *trailerCheck { return &trailerCheck{hash: sha256.New()} }

func (t *trailerCheck) Write(p []byte) (int, error) {
	if len(p) >= etcdTrailerSize {
		t.hash.Write(t.tail[:t.tailLen])
		t.hash.Write(p[:len(p)-etcdTrailerSize])
		t.tailLen = copy(t.tail[:], p[len(p)-etcdTrailerSize:])
		return len(p), nil
	}
	var both [2 * etcdTrailerSize]byte
	n := copy(both[:], t.tail[:t.tailLen])
	n += copy(both[n:], p)
	if over := n - etcdTrailerSize; over > 0 {
		t.hash.Write(both[:over])
		t.tailLen = copy(t.tail[:], both[over:n])
	} else {
		t.tailLen = copy(t.tail[:], both[:n])
	}
	return len(p), nil
}

func (t *trailerCheck) check() error {
	if t.tailLen < etcdTrailerSize || !bytes.Equal(t.hash.Sum(nil), t.tail[:]) {
		return errors.New("etcd's checksum at the end of the snapshot does not match it: the stream was cut off")
	}
	return nil
}

type sealed struct {
	r       *io.PipeReader
	plain   hash.Hash
	trailer *trailerCheck
	size    int64
	err     error
	done    chan struct{}
}

func seal(snapshot io.Reader, to age.Recipient) *sealed {
	pr, pw := io.Pipe()
	s := &sealed{r: pr, plain: sha256.New(), trailer: newTrailerCheck(), done: make(chan struct{})}
	go func() {
		s.err = s.encrypt(snapshot, pw, to)
		_ = pw.CloseWithError(s.err)
		close(s.done)
	}()
	return s
}

func (s *sealed) Read(p []byte) (int, error) {
	return s.r.Read(p) //nolint:wrapcheck // a reader hands on its source's errors, io.EOF among them, as they are
}

func (s *sealed) encrypt(snapshot io.Reader, out io.Writer, to age.Recipient) error {
	w, err := age.Encrypt(out, to)
	if err != nil {
		return fmt.Errorf("encrypting the snapshot: %w", err)
	}
	n, err := io.Copy(w, io.TeeReader(snapshot, io.MultiWriter(s.plain, s.trailer)))
	s.size = n
	if err != nil {
		return fmt.Errorf("reading the snapshot from etcd: %w", err)
	}
	if err := s.trailer.check(); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("encrypting the snapshot: %w", err)
	}
	return nil
}

func (s *sealed) finish() (string, int64, error) {
	<-s.done
	if s.err != nil {
		return "", s.size, s.err
	}
	return hex.EncodeToString(s.plain.Sum(nil)), s.size, nil
}

func (s *sealed) abort() {
	_ = s.r.Close()
	<-s.done
}

type EtcdSnapshotter struct {
	Client              client.Client
	Reader              client.Reader
	ClassNamespace      string
	CredentialNamespace string
	Etcd                EtcdSource
	Targets             *ClusterTargets
	Events              events.EventRecorder
	Now                 func() time.Time

	mu     sync.Mutex
	failed map[string]time.Time
}

func (s *EtcdSnapshotter) SetupWithManager(mgr ctrl.Manager) error {
	err := ctrl.NewControllerManagedBy(mgr).
		For(&clusterv1.Cluster{}, builder.WithPredicates(predicate.Or(
			predicate.GenerationChangedPredicate{},
			predicate.AnnotationChangedPredicate{},
		))).
		Named("etcd-snapshots").
		WithOptions(controller.Options{MaxConcurrentReconciles: 1, ReconciliationTimeout: EtcdSnapshotTimeout + time.Minute}).
		Complete(s)
	if err != nil {
		return fmt.Errorf("setting up the etcd snapshotter: %w", err)
	}
	return nil
}

func (s *EtcdSnapshotter) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	cluster := &clusterv1.Cluster{}
	if err := s.Reader.Get(ctx, req.NamespacedName, cluster); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("reading the cluster: %w", err)
	}
	if !Owns(cluster, s.ClassNamespace) {
		return ctrl.Result{}, nil
	}
	switch {
	case !cluster.DeletionTimestamp.IsZero():
		return s.removed(ctx, cluster)
	case !heldByClusterAPI(cluster):
		return ctrl.Result{RequeueAfter: clusterFinalizerWait}, nil
	}
	if err := s.holdDeletion(ctx, cluster); err != nil {
		return ctrl.Result{}, err
	}
	settings, err := EtcdSnapshotsOf(cluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !settings.Enabled {
		return ctrl.Result{}, s.off(ctx, cluster)
	}
	if waiting, werr := s.snapshotsWaitForKey(ctx, cluster); werr != nil || waiting {
		return ctrl.Result{RequeueAfter: etcdSnapshotWait}, werr
	}
	_, requested := cluster.Annotations[EtcdSnapshotRequestAnnotation]
	if RestoreInProgress(cluster) || !meta.IsStatusConditionTrue(cluster.Status.Conditions, clusterv1.ClusterControlPlaneInitializedCondition) {
		return ctrl.Result{RequeueAfter: etcdSnapshotWait}, nil
	}
	if serr := s.since(ctx, cluster); serr != nil {
		return ctrl.Result{}, serr
	}
	now := s.now()
	next, err := s.nextSnapshot(cluster, &settings)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !requested && now.Before(next) {
		return ctrl.Result{RequeueAfter: lookAgain(cluster, next.Sub(now))}, nil
	}
	tctx, cancel := context.WithTimeout(ctx, EtcdSnapshotTimeout)
	defer cancel()
	t, err := s.openForSnapshot(tctx, cluster, settings.Target, settings.Keep)
	if errors.Is(err, ErrVolumeAsleep) {
		return ctrl.Result{RequeueAfter: etcdSnapshotWait}, s.condition(ctx, cluster, &metav1.Condition{
			Type: EtcdSnapshotCondition, Status: metav1.ConditionFalse, Reason: EtcdSnapshotWaitingForVolume,
			Message: volumeWakingMessage,
		})
	}
	var taken EtcdSnapshot
	if err == nil {
		defer s.release(ctx, t)
		taken, err = s.take(tctx, cluster, t)
	}
	if s.waitsForMember(cluster, err) {
		return ctrl.Result{RequeueAfter: peerWait}, nil
	}
	if err != nil {
		return ctrl.Result{RequeueAfter: etcdSnapshotRetry}, s.record(ctx, cluster, cluster.Annotations[EtcdSnapshotRequestAnnotation], nil, s.failure(ctx, cluster, err))
	}
	pruneErr := s.prune(tctx, t, settings.Keep)
	return s.succeeded(ctx, cluster, &settings, &taken, pruneErr)
}

func (s *EtcdSnapshotter) waitsForMember(cluster *clusterv1.Cluster, failed error) bool {
	var req EtcdSnapshotRequest
	err := json.Unmarshal([]byte(cluster.Annotations[EtcdSnapshotRequestAnnotation]), &req)
	asked := s.now().Sub(req.At)
	return errors.Is(failed, errNoEtcdMembers) && err == nil && asked >= -time.Minute && asked <= etcdRequestWait
}

func (s *EtcdSnapshotter) prune(ctx context.Context, t *ClusterTarget, keep int) error {
	_, err := PruneEtcdSnapshots(ctx, t.Store, t.Folder, keep, s.now())
	if t.OnVolume() {
		if _, rerr := PruneRemovedClusters(ctx, s.Reader, t.Store, s.now()); rerr != nil {
			ctrl.LoggerFrom(ctx).Info("pruning removed clusters' etcd snapshots failed", "error", rerr.Error())
		}
	}
	return err
}

func (s *EtcdSnapshotter) succeeded(ctx context.Context, cluster *clusterv1.Cluster, settings *EtcdSnapshots, taken *EtcdSnapshot, pruneErr error) (ctrl.Result, error) {
	s.mu.Lock()
	delete(s.failed, string(cluster.UID))
	s.mu.Unlock()
	ctrl.LoggerFrom(ctx).Info("took an etcd snapshot", "snapshot", taken.Name, "bytes", taken.Size)
	s.eventf(cluster, corev1.EventTypeNormal, "EtcdSnapshotTaken", "took etcd snapshot %s, %d bytes", taken.Name, taken.Size)
	message := "Took " + taken.Name + " at " + taken.Time.UTC().Format(time.RFC3339) + "."
	if pruneErr != nil {
		s.eventf(cluster, corev1.EventTypeWarning, "EtcdSnapshotsNotPruned", "deleting the oldest etcd snapshots: %v", pruneErr)
		message += " Deleting the oldest failed: " + pruneErr.Error()
	}
	cond := &metav1.Condition{Type: EtcdSnapshotCondition, Status: metav1.ConditionTrue, Reason: "Taken", Message: message}
	if err := s.record(ctx, cluster, cluster.Annotations[EtcdSnapshotRequestAnnotation], taken, cond); err != nil {
		return ctrl.Result{}, err
	}
	next, err := s.nextSnapshot(cluster, settings)
	return ctrl.Result{RequeueAfter: max(next.Sub(s.now()), etcdSnapshotWait)}, err
}

func (s *EtcdSnapshotter) snapshotsWaitForKey(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	missing, err := etcdCredentialMissing(ctx, s.Client, s.CredentialNamespace, cluster)
	if err != nil {
		return false, err
	}
	if missing == "" {
		if have := meta.FindStatusCondition(cluster.Status.Conditions, EtcdSnapshotCondition); have != nil && have.Reason == EtcdSnapshotWaitingForKey {
			return false, s.condition(ctx, cluster, nil)
		}
		return false, nil
	}
	return true, s.condition(ctx, cluster, &metav1.Condition{
		Type: EtcdSnapshotCondition, Status: metav1.ConditionFalse, Reason: EtcdSnapshotWaitingForKey, Message: missing,
	})
}

func (s *EtcdSnapshotter) since(ctx context.Context, cluster *clusterv1.Cluster) error {
	if _, ok := cluster.Annotations[EtcdSnapshotsSinceAnnotation]; ok {
		return nil
	}
	if _, taken := LastEtcdSnapshot(cluster); taken {
		return nil
	}
	patch := client.MergeFromWithOptions(cluster.DeepCopy(), client.MergeFromWithOptimisticLock{})
	metav1.SetMetaDataAnnotation(&cluster.ObjectMeta, EtcdSnapshotsSinceAnnotation, s.now().UTC().Format(time.RFC3339))
	if err := s.Client.Patch(ctx, cluster, patch); err != nil {
		return fmt.Errorf("recording when snapshots were switched on: %w", err)
	}
	return nil
}

func (s *EtcdSnapshotter) off(ctx context.Context, cluster *clusterv1.Cluster) error {
	_, requested := cluster.Annotations[EtcdSnapshotRequestAnnotation]
	_, since := cluster.Annotations[EtcdSnapshotsSinceAnnotation]
	if requested || since {
		patch := client.MergeFromWithOptions(cluster.DeepCopy(), client.MergeFromWithOptimisticLock{})
		delete(cluster.Annotations, EtcdSnapshotRequestAnnotation)
		delete(cluster.Annotations, EtcdSnapshotsSinceAnnotation)
		if err := s.Client.Patch(ctx, cluster, patch); err != nil {
			return fmt.Errorf("taking the snapshot annotations away: %w", err)
		}
	}
	if meta.FindStatusCondition(cluster.Status.Conditions, EtcdSnapshotCondition) == nil {
		return nil
	}
	return s.condition(ctx, cluster, nil)
}

func (s *EtcdSnapshotter) nextSnapshot(cluster *clusterv1.Cluster, settings *EtcdSnapshots) (time.Time, error) {
	schedule, err := parseSchedule(etcdSnapshotsVariable, settings.Schedule, settings.TimeZone)
	if err != nil {
		return time.Time{}, err
	}
	base := cluster.CreationTimestamp.Time
	if last, ok := LastEtcdSnapshot(cluster); ok {
		base = last.Time
		if now := s.now(); base.After(now) {
			base = now
		}
	}
	next := schedule.Next(base).Add(jitter(string(cluster.UID), etcdSnapshotJitter))
	if minorRolledOut(cluster) {
		next = s.now()
	}
	s.mu.Lock()
	failed, ok := s.failed[string(cluster.UID)]
	s.mu.Unlock()
	if ok && failed.Add(etcdSnapshotRetry).After(next) {
		next = failed.Add(etcdSnapshotRetry)
	}
	return next, nil
}

func EtcdSnapshotInterval(s *EtcdSnapshots, after time.Time) (time.Duration, error) {
	schedule, err := parseSchedule(etcdSnapshotsVariable, s.Schedule, s.TimeZone)
	if err != nil {
		return 0, err
	}
	first := schedule.Next(after)
	return schedule.Next(first).Sub(first), nil
}

func SecondEtcdSnapshotRun(s *EtcdSnapshots, after time.Time) (time.Time, error) {
	schedule, err := parseSchedule(etcdSnapshotsVariable, s.Schedule, s.TimeZone)
	if err != nil {
		return time.Time{}, err
	}
	return schedule.Next(schedule.Next(after)), nil
}

func jitter(of string, spread time.Duration) time.Duration {
	h := fnv.New64a()
	_, _ = h.Write([]byte(of))
	return time.Duration(h.Sum64()%uint64(spread.Seconds())) * time.Second //nolint:gosec // the remainder is below spread
}

func LastEtcdSnapshot(c *clusterv1.Cluster) (EtcdSnapshot, bool) {
	raw, ok := c.Annotations[EtcdSnapshotAnnotation]
	if !ok {
		return EtcdSnapshot{}, false
	}
	var last EtcdSnapshot
	if err := json.Unmarshal([]byte(raw), &last); err != nil || last.Time.IsZero() {
		return EtcdSnapshot{}, false
	}
	return last, true
}

func oldestControlPlaneVersion(c *clusterv1.Cluster) string {
	oldest := c.Spec.Topology.Version
	if cp := c.Status.ControlPlane; cp != nil && len(cp.Versions) > 0 {
		oldest = cp.Versions[0].Version
		for _, sv := range cp.Versions[1:] {
			if a, ok := parseKubeVersion(sv.Version); ok {
				if b, ok := parseKubeVersion(oldest); !ok || a.less(b) {
					oldest = sv.Version
				}
			}
		}
	}
	return oldest
}

func minorPending(c *clusterv1.Cluster) bool {
	last, ok := LastEtcdSnapshot(c)
	if !ok {
		return false
	}
	was, ok := kubernetesMinor(last.KubernetesVersion)
	want, known := kubernetesMinor(c.Spec.Topology.Version)
	return ok && known && was != want
}

func minorRolledOut(c *clusterv1.Cluster) bool {
	cp := c.Status.ControlPlane
	want, _ := kubernetesMinor(c.Spec.Topology.Version)
	running, ok := kubernetesMinor(oldestControlPlaneVersion(c))
	return minorPending(c) && cp != nil && len(cp.Versions) > 0 && ok && running == want
}

func lookAgain(c *clusterv1.Cluster, until time.Duration) time.Duration {
	if minorPending(c) {
		return min(until, etcdSnapshotWait)
	}
	return until
}

func (s *EtcdSnapshotter) take(ctx context.Context, cluster *clusterv1.Cluster, t *ClusterTarget) (EtcdSnapshot, error) {
	return takeEtcdSnapshot(ctx, s.Etcd, s.now(), cluster, t)
}

type etcdReachError struct{ err error }

func (e *etcdReachError) Error() string { return "reaching etcd: " + e.err.Error() }

func (e *etcdReachError) Unwrap() error { return e.err }

func takeEtcdSnapshot(ctx context.Context, etcd EtcdSource, at time.Time, cluster *clusterv1.Cluster, t *ClusterTarget) (EtcdSnapshot, error) {
	identity, err := t.EtcdIdentity()
	if err != nil {
		return EtcdSnapshot{}, err
	}
	stream, err := etcd.Snapshot(ctx, cluster)
	if err != nil {
		return EtcdSnapshot{}, &etcdReachError{err}
	}
	defer func() { _ = stream.Close() }()
	version := oldestControlPlaneVersion(cluster)
	taken := EtcdSnapshot{
		Name:              EtcdSnapshotName(at, version),
		KubernetesVersion: version,
		Distribution:      string(distributionOf(cluster)),
		Revision:          stream.Revision,
		EtcdVersion:       stream.Version,
	}
	if err := StoreEtcdSnapshot(ctx, t.Store, t.Folder, &taken, stream, identity.Recipient()); err != nil {
		return EtcdSnapshot{}, err
	}
	return taken, nil
}

func StoreEtcdSnapshot(ctx context.Context, store ObjectStore, folder string, taken *EtcdSnapshot, stream io.Reader, to age.Recipient) error {
	taken.Time, _ = time.Parse(etcdSnapshotTimeLayout, taken.Name[:len(etcdSnapshotTimeLayout)])
	key := folder + "/" + taken.Name
	metadata := map[string]string{
		SnapshotMetaKubernetes:   taken.KubernetesVersion,
		SnapshotMetaDistribution: taken.Distribution,
		SnapshotMetaRevision:     strconv.FormatInt(taken.Revision, 10),
		SnapshotMetaEtcd:         taken.EtcdVersion,
	}
	body := seal(stream, to)
	stored, err := store.Put(ctx, key, body, nil)
	if err != nil {
		body.abort()
		return fmt.Errorf("taking the snapshot: %w", err)
	}
	sum, size, err := body.finish()
	if err != nil {
		_ = store.Remove(context.WithoutCancel(ctx), key)
		return err
	}
	taken.SHA256, taken.Size, taken.StoredSize = sum, size, stored
	metadata[SnapshotMetaSHA256] = sum
	metadata[SnapshotMetaSize] = strconv.FormatInt(size, 10)
	record, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("recording the snapshot's checksum: %w", err)
	}
	if _, err := store.Put(ctx, key+EtcdSnapshotInfoSuffix, bytes.NewReader(record), nil); err != nil {
		_ = store.Remove(context.WithoutCancel(ctx), key)
		return fmt.Errorf("recording the snapshot's checksum: %w", err)
	}
	return nil
}

type ClusterTargets struct {
	Client              client.Client
	ClassNamespace      string
	CredentialNamespace string
	OpenStore           OpenStore
	Volume              BackupVolume
	Holder              string
}

type ClusterTarget struct {
	Store         ObjectStore
	Folder        string
	Keys          *corev1.Secret
	CACertificate string

	volume VolumeStore
	done   func(context.Context) error
}

func (t *ClusterTarget) EtcdIdentity() (*AgeKey, error) {
	identity, err := ParseAgeKey(string(t.Keys.Data[BackupKeysKeyEtcd]))
	if err != nil {
		return nil, fmt.Errorf("the cluster's etcd snapshot key: %w", err)
	}
	return identity, nil
}

func (t *ClusterTarget) OpenEtcdSnapshot(ctx context.Context, name string) (io.ReadCloser, error) {
	if !ValidSnapshotName(name) {
		return nil, fmt.Errorf("%q: %w", name, ErrNoObject)
	}
	identity, err := t.EtcdIdentity()
	if err != nil {
		return nil, err
	}
	r, err := t.Store.Get(ctx, t.Folder+"/"+name)
	if err != nil {
		return nil, fmt.Errorf("reading snapshot %s: %w", name, err)
	}
	plain, err := age.Decrypt(r, identity)
	if err != nil {
		_ = r.Close()
		return nil, fmt.Errorf("decrypting snapshot %s: %w", name, err)
	}
	return &closing{ReadCloser: io.NopCloser(plain), then: r.Close}, nil
}

func DecryptEtcdSnapshot(r io.Reader, identity string, w io.Writer) (string, int64, error) {
	ids, err := age.ParseIdentities(strings.NewReader(identity))
	if err != nil {
		return "", 0, errors.New("the identity holds no age secret key (AGE-SECRET-KEY-1... or AGE-SECRET-KEY-PQ-1...)")
	}
	plain, err := age.Decrypt(r, ids...)
	if err != nil {
		return "", 0, fmt.Errorf("decrypting the snapshot: %w", err)
	}
	sum, trailer := sha256.New(), newTrailerCheck()
	n, err := io.Copy(io.MultiWriter(w, sum, trailer), plain)
	if err != nil {
		return "", n, fmt.Errorf("decrypting the snapshot: %w", err)
	}
	if err := trailer.check(); err != nil {
		return "", n, err
	}
	return hex.EncodeToString(sum.Sum(nil)), n, nil
}

func (ts *ClusterTargets) Open(ctx context.Context, cluster *clusterv1.Cluster, name string, create bool) (*ClusterTarget, error) {
	if name == VolumeTarget {
		return ts.openVolume(ctx, cluster, create)
	}
	target, found, err := classTarget(ctx, ts.Client, ts.ClassNamespace, cluster, name)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("backup target %q does not exist", name)
	}
	credential, missing, err := backupCredential(ctx, ts.Client, ts.CredentialNamespace, cluster, name)
	if err != nil {
		return nil, err
	}
	if missing != "" {
		return nil, errors.New(missing)
	}
	keys, err := clusterKeys(ctx, ts.Client, cluster, create)
	if err != nil {
		return nil, err
	}
	if keys == nil {
		return nil, ErrNoBackupKeys
	}
	store, err := ts.OpenStore(&target, credential)
	if err != nil {
		return nil, err
	}
	return &ClusterTarget{
		Store: store, Folder: EtcdSnapshotPrefix(target.Prefix, cluster.Namespace, cluster.Name), Keys: keys,
		CACertificate: target.CACertificate,
	}, nil
}

func (s *EtcdSnapshotter) failure(ctx context.Context, cluster *clusterv1.Cluster, err error) *metav1.Condition {
	s.mu.Lock()
	if s.failed == nil {
		s.failed = map[string]time.Time{}
	}
	s.failed[string(cluster.UID)] = s.now()
	s.mu.Unlock()
	ctrl.LoggerFrom(ctx).Info("etcd snapshot failed", "error", err.Error())
	cond := &metav1.Condition{Type: EtcdSnapshotCondition, Status: metav1.ConditionFalse, Reason: "Failed", Message: err.Error()}
	var etcd *etcdReachError
	var volume *volumeReachError
	have := meta.FindStatusCondition(cluster.Status.Conditions, EtcdSnapshotCondition)
	_, requested := cluster.Annotations[EtcdSnapshotRequestAnnotation]
	first := have == nil || have.Status != metav1.ConditionFalse || s.now().Sub(have.LastTransitionTime.Time) < etcdSnapshotRetry
	if first && !requested && (notThereYet(err) || errors.Is(err, errNoEtcdMembers)) {
		switch {
		case errors.As(err, &etcd):
			cond.Reason, cond.Message = EtcdSnapshotWaitingForEtcd, unansweredWait+err.Error()
			return cond
		case errors.As(err, &volume):
			cond.Reason, cond.Message = EtcdSnapshotWaitingForVolume, unansweredWait+err.Error()
			return cond
		}
	}
	if errors.Is(err, ErrVolumeFull) {
		cond.Reason = EtcdSnapshotVolumeFull
	}
	s.eventf(cluster, corev1.EventTypeWarning, "EtcdSnapshotFailed", "etcd snapshot failed: %v", err)
	return cond
}

func (*EtcdSnapshotter) release(ctx context.Context, t *ClusterTarget) {
	if err := t.Release(ctx); err != nil {
		ctrl.LoggerFrom(ctx).Info("letting the backup volume sleep", "error", err.Error())
	}
}

func (s *EtcdSnapshotter) eventf(cluster *clusterv1.Cluster, kind, reason, format string, args ...any) {
	if s.Events != nil {
		s.Events.Eventf(cluster, nil, kind, reason, "SnapshotEtcd", format, args...)
	}
}

func (s *EtcdSnapshotter) record(ctx context.Context, cluster *clusterv1.Cluster, answered string, taken *EtcdSnapshot, cond *metav1.Condition) error {
	if err := s.condition(ctx, cluster, cond); err != nil {
		return err
	}
	var raw []byte
	if taken != nil {
		var err error
		if raw, err = json.Marshal(taken); err != nil {
			return fmt.Errorf("recording the snapshot: %w", err)
		}
	}
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		fresh := &clusterv1.Cluster{}
		if err := s.Reader.Get(ctx, client.ObjectKeyFromObject(cluster), fresh); err != nil {
			return fmt.Errorf("reading the cluster: %w", err)
		}
		patch := client.MergeFromWithOptions(fresh.DeepCopy(), client.MergeFromWithOptimisticLock{})
		if answered != "" && fresh.Annotations[EtcdSnapshotRequestAnnotation] == answered {
			delete(fresh.Annotations, EtcdSnapshotRequestAnnotation)
		}
		if taken != nil {
			metav1.SetMetaDataAnnotation(&fresh.ObjectMeta, EtcdSnapshotAnnotation, string(raw))
		}
		if err := s.Client.Patch(ctx, fresh, patch); err != nil {
			return fmt.Errorf("patching the cluster: %w", err)
		}
		fresh.DeepCopyInto(cluster)
		return nil
	})
	if err != nil {
		return fmt.Errorf("recording the snapshot: %w", err)
	}
	return nil
}

func (s *EtcdSnapshotter) condition(ctx context.Context, cluster *clusterv1.Cluster, cond *metav1.Condition) error {
	_, err := setClusterCondition(ctx, s.Client, s.Reader, client.ObjectKeyFromObject(cluster), EtcdSnapshotCondition, cond)
	return err
}

func (s *EtcdSnapshotter) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}
