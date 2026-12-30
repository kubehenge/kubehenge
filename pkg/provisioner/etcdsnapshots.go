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
	etcdSnapshotsVariable = "etcdSnapshots"
	// EtcdSnapshotAnnotation on a Cluster records its last etcd snapshot, as an EtcdSnapshot in JSON.
	EtcdSnapshotAnnotation = "kubehenge.dev/etcd-snapshot"
	// EtcdSnapshotRequestAnnotation asks for a snapshot at once, as an EtcdSnapshotRequest in JSON.
	// The controller takes it away once it has tried.
	EtcdSnapshotRequestAnnotation = "kubehenge.dev/etcd-snapshot-requested"
	// EtcdSnapshotsSinceAnnotation on a Cluster with no snapshot yet is when the controller first saw
	// snapshots switched on, in RFC 3339.
	EtcdSnapshotsSinceAnnotation = "kubehenge.dev/etcd-snapshots-since"
	// EtcdSnapshotCondition on a Cluster says whether its last etcd snapshot was taken.
	EtcdSnapshotCondition = "EtcdSnapshotSucceeded"
	// EtcdSnapshotFolder is the folder of a cluster's own in its target that holds its snapshots.
	EtcdSnapshotFolder = "etcd"

	// EtcdSnapshotSuffix ends the name of every snapshot: an etcd database encrypted with age.
	EtcdSnapshotSuffix = ".db.age"
	// EtcdSnapshotInfoSuffix ends the name of the small object that holds a snapshot's facts and
	// checksum, beside the snapshot. A bucket with object lock keeps every version of an object, so
	// the checksum, known only after the upload, cannot be written onto the snapshot itself without
	// leaving a second locked copy of the whole database.
	EtcdSnapshotInfoSuffix = ".json"
	etcdSnapshotTimeLayout = "20060102T150405Z"

	// The defaults of the etcdSnapshots variable, as the chart's schema has them: twice a day, as
	// RKE2 and k3s take their own. They keep a week.
	defaultEtcdSnapshotSchedule = "0 */12 * * *"
	defaultEtcdSnapshotKeep     = 14
	maxEtcdSnapshotKeep         = 1000

	// etcdSnapshotJitter spreads the snapshots of clusters on the same schedule over the minutes
	// after it, so that they do not all stream through the management cluster at once.
	etcdSnapshotJitter = 10 * time.Minute
	// etcdSnapshotRetry is how soon a snapshot that failed is tried again.
	etcdSnapshotRetry = 15 * time.Minute
	// EtcdSnapshotTimeout bounds one snapshot: etcd's largest database at a few MB/s.
	EtcdSnapshotTimeout = 20 * time.Minute
	// etcdSnapshotWait is how soon a cluster that cannot be snapshotted yet is looked at again.
	etcdSnapshotWait = time.Minute
	// etcdRequestWait is how long a snapshot asked for waits for a ready etcd member.
	etcdRequestWait = 5 * time.Minute
	// etcdTrailerSize is the SHA-256 etcd appends to every snapshot it streams.
	etcdTrailerSize = sha256.Size
)

// The metadata each snapshot's object carries.
const (
	SnapshotMetaKubernetes   = "kubernetes-version"
	SnapshotMetaDistribution = "distribution"
	SnapshotMetaRevision     = "etcd-revision"
	SnapshotMetaEtcd         = "etcd-version"
	SnapshotMetaSHA256       = "sha256"
	SnapshotMetaSize         = "size"
)

// EtcdSnapshots is a cluster's etcdSnapshots variable.
type EtcdSnapshots struct {
	Enabled  bool   `json:"enabled"`
	Target   string `json:"target,omitempty"`
	Schedule string `json:"schedule,omitempty"`
	TimeZone string `json:"timeZone,omitempty"`
	Keep     int    `json:"keep,omitempty"`
	// DistributionUpload has RKE2's or k3s's servers also upload snapshots of their own to the
	// target, on the same schedule read in UTC and keeping as many (etcdupload.go).
	DistributionUpload bool `json:"distributionUpload,omitempty"`
}

// withDefaults fills in what the cluster left to the chart's schema.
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

// EtcdSnapshotsOf reads a cluster's etcdSnapshots variable with the chart's defaults. Unset, they
// are on, to the backup volume.
func EtcdSnapshotsOf(c *clusterv1.Cluster) (EtcdSnapshots, error) {
	s, found, err := optionalVariable[EtcdSnapshots](c, etcdSnapshotsVariable)
	if !found {
		s.Enabled = true
	}
	s.withDefaults()
	return s, err
}

// checkEtcdSnapshots holds a cluster's etcdSnapshots variable to a schedule cron reads and a target
// of the class, as checkBackups holds its backups. No target is the backup volume.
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

// etcdCredentialMissing says what the controller lacks to write the cluster's etcd snapshots to its
// target: the store's keys, from the cluster's own credential or the target's. It is empty where
// snapshots are off or the keys are there.
func etcdCredentialMissing(ctx context.Context, c client.Reader, keys string, cluster *clusterv1.Cluster) (string, error) {
	s, err := EtcdSnapshotsOf(cluster)
	if err != nil || !s.Enabled || s.Target == "" {
		return "", err
	}
	_, why, err := backupCredential(ctx, c, keys, cluster, s.Target)
	return why, err
}

// EtcdSnapshotWaitingForKey is the reason of the snapshot condition of a cluster whose snapshots
// have no keys for their target yet. The condition holds until a key is stored, and is the one place
// that says so.
const EtcdSnapshotWaitingForKey = "WaitingForKey"

// EtcdSnapshotWaitingForEtcd is the reason of the snapshot condition while the cluster's API gives a
// scheduled snapshot no answer, or no etcd member is ready.
const EtcdSnapshotWaitingForEtcd = "WaitingForEtcd"

// checkSharedTarget holds etcd snapshots and backups that are both on to one target. Both are
// written with the one access key the cluster has, which reaches one store. A cluster already on two
// targets is refused only once it changes either.
func checkSharedTarget(old, c *clusterv1.Cluster, s *EtcdSnapshots) error {
	// A backups variable that cannot be read leaves the zero value, and checkBackups reports it.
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

// EtcdSnapshotPrefix is the folder of a cluster's etcd snapshots in its target, beside its Velero
// backups.
func EtcdSnapshotPrefix(prefix, namespace, cluster string) string {
	return targetFolder(prefix, namespace, cluster, EtcdSnapshotFolder)
}

// EtcdSnapshot is one snapshot of a cluster's etcd in its target.
type EtcdSnapshot struct {
	// Name is the object's name in the cluster's snapshot folder.
	Name              string    `json:"name"`
	Time              time.Time `json:"time"`
	KubernetesVersion string    `json:"kubernetesVersion,omitempty"`
	Distribution      string    `json:"distribution,omitempty"`
	Revision          int64     `json:"revision,omitempty"`
	EtcdVersion       string    `json:"etcdVersion,omitempty"`
	// SHA256 and Size are of the database as etcd sent it, before encryption.
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
	// StoredSize is the encrypted object's.
	StoredSize int64 `json:"storedSize,omitempty"`
}

// EtcdSnapshotRequest asks for a snapshot at once.
type EtcdSnapshotRequest struct {
	By string    `json:"by,omitempty"`
	At time.Time `json:"at"`
}

var unsafeInName = regexp.MustCompile(`[^A-Za-z0-9.-]`)

// EtcdSnapshotName names a snapshot by when it was taken, in UTC, and the Kubernetes version it
// holds the objects of, so that names sort by time.
func EtcdSnapshotName(at time.Time, version string) string {
	return at.UTC().Format(etcdSnapshotTimeLayout) + "-" + unsafeInName.ReplaceAllString(version, "-") + EtcdSnapshotSuffix
}

// snapshotOf reads a snapshot from its object in folder, or false for an object that is none.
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

// ValidSnapshotName tells whether name is one a snapshot could have, so that nothing else of a
// cluster's folder is ever read or restored as one.
func ValidSnapshotName(name string) bool {
	_, ok := snapshotOf(StoredObject{Key: "f/" + name}, "f")
	return ok
}

// maxSnapshotInfo bounds what is read of a record, which holds six short values.
const maxSnapshotInfo = 64 << 10

// readSnapshotInfo reads the facts stored beside a snapshot. A snapshot without them, or with a
// record that does not read, has none: older snapshots kept their facts on the object itself.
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

// ReadEtcdSnapshot reads one snapshot of a folder with its facts. A name with no snapshot behind it
// answers ErrNoObject.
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

// ListEtcdSnapshots lists a cluster's snapshots in its folder, newest first.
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

// PruneEtcdSnapshots deletes all but the newest keep snapshots and tells how many went. One dated
// after now, from a clock that ran ahead, is neither counted nor deleted: it would otherwise take
// the place of a real one. One with no checksum is no snapshot: it is not counted, and goes once
// no upload of it can still run.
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

// trailerCheck holds back the last bytes written, which end every snapshot etcd streams as the
// SHA-256 of what came before, and checks them once the stream has ended, so that a stream cut off
// is never stored as a snapshot.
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

// sealed streams a snapshot encrypted to an age recipient and hashes it as it goes. It reads from the
// snapshot only as fast as its reader takes the encrypted bytes, through buffers of fixed size, so
// a database of any size streams in the same memory.
type sealed struct {
	r       *io.PipeReader
	plain   hash.Hash
	trailer *trailerCheck
	size    int64
	// err is how the stream ended, once done is closed.
	err  error
	done chan struct{}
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

// finish waits for the stream to end and returns the SHA-256 and size of what etcd sent.
func (s *sealed) finish() (string, int64, error) {
	<-s.done
	if s.err != nil {
		return "", s.size, s.err
	}
	return hex.EncodeToString(s.plain.Sum(nil)), s.size, nil
}

// abort stops the stream, whose reader gave up, and waits for it to end.
func (s *sealed) abort() {
	_ = s.r.Close()
	<-s.done
}

// EtcdSnapshotter snapshots every cluster's etcd on its etcdSnapshots schedule and when asked
// through EtcdSnapshotRequestAnnotation, into its backup target, encrypted to the age identity in
// its backup keys. It keeps the newest the cluster says. No etcd key or S3 credential enters the
// workload cluster: the controller signs itself an etcd client certificate for each snapshot,
// reaches etcd through the cluster's API server, and stores the snapshot itself.
type EtcdSnapshotter struct {
	Client client.Client
	// Reader reads the cluster past any cache: a reconcile queued while a snapshot streamed can
	// start before the cache has the request taken away, and would take another.
	Reader         client.Reader
	ClassNamespace string
	// CredentialNamespace is the interface's, which holds the targets' keys.
	CredentialNamespace string
	Etcd                EtcdSource
	Targets             *ClusterTargets
	// Events reports on a Cluster each snapshot and why one failed. It may be nil.
	Events events.EventRecorder
	Now    func() time.Time

	mu     sync.Mutex
	failed map[string]time.Time
}

// SetupWithManager registers the snapshotter. One snapshot streams at a time, so that the
// management cluster holds one snapshot's buffers however many clusters are due.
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

// Reconcile implements reconcile.Reconciler.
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
	if !cluster.DeletionTimestamp.IsZero() {
		return s.removed(ctx, cluster)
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

// waitsForMember goes by the request's own time, so that the wait ends across a restart too.
func (s *EtcdSnapshotter) waitsForMember(cluster *clusterv1.Cluster, failed error) bool {
	var req EtcdSnapshotRequest
	err := json.Unmarshal([]byte(cluster.Annotations[EtcdSnapshotRequestAnnotation]), &req)
	asked := s.now().Sub(req.At)
	return errors.Is(failed, errNoEtcdMembers) && err == nil && asked >= -time.Minute && asked <= etcdRequestWait
}

// prune deletes the cluster's snapshots beyond keep, and on the backup volume the removed clusters'.
func (s *EtcdSnapshotter) prune(ctx context.Context, t *ClusterTarget, keep int) error {
	_, err := PruneEtcdSnapshots(ctx, t.Store, t.Folder, keep, s.now())
	if t.OnVolume() {
		if _, rerr := PruneRemovedClusters(ctx, s.Reader, t.Store, s.now()); rerr != nil {
			ctrl.LoggerFrom(ctx).Info("pruning removed clusters' etcd snapshots failed", "error", rerr.Error())
		}
	}
	return err
}

// succeeded records a snapshot taken, and says when the next is due.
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

// snapshotsWaitForKey sets the snapshot condition to waiting while the cluster has no keys for its
// target, and says whether it did. Once a key is there it clears the wait at once: the control
// plane may still be coming up, and no snapshot would set the condition for a while.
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

// since records when snapshots were switched on, which the first one is overdue from.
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

// off clears what a cluster that no longer snapshots shows of its snapshots: a request nobody will
// answer, when they were switched on, and the condition. The last snapshot stays recorded.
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

// nextSnapshot is when the cluster's next snapshot is due: the schedule's next time after its last
// snapshot, or after it was created, a few minutes later by the cluster's own jitter, and no sooner
// than a while after one that failed.
func (s *EtcdSnapshotter) nextSnapshot(cluster *clusterv1.Cluster, settings *EtcdSnapshots) (time.Time, error) {
	schedule, err := parseSchedule(etcdSnapshotsVariable, settings.Schedule, settings.TimeZone)
	if err != nil {
		return time.Time{}, err
	}
	base := cluster.CreationTimestamp.Time
	if last, ok := LastEtcdSnapshot(cluster); ok {
		// A last snapshot dated ahead of this clock would hold the next one back until it caught up.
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

// EtcdSnapshotInterval is the time between a cluster's snapshots: the gap between two runs of its
// schedule after the given time.
func EtcdSnapshotInterval(s *EtcdSnapshots, after time.Time) (time.Duration, error) {
	schedule, err := parseSchedule(etcdSnapshotsVariable, s.Schedule, s.TimeZone)
	if err != nil {
		return 0, err
	}
	first := schedule.Next(after)
	return schedule.Next(first).Sub(first), nil
}

// SecondEtcdSnapshotRun is the second run of a cluster's schedule after the given time.
func SecondEtcdSnapshotRun(s *EtcdSnapshots, after time.Time) (time.Time, error) {
	schedule, err := parseSchedule(etcdSnapshotsVariable, s.Schedule, s.TimeZone)
	if err != nil {
		return time.Time{}, err
	}
	return schedule.Next(schedule.Next(after)), nil
}

// jitter is a cluster's own offset within spread, the same every time.
func jitter(of string, spread time.Duration) time.Duration {
	h := fnv.New64a()
	_, _ = h.Write([]byte(of))
	return time.Duration(h.Sum64()%uint64(spread.Seconds())) * time.Second //nolint:gosec // the remainder is below spread
}

// LastEtcdSnapshot reads the snapshot recorded on a cluster as its last.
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

// oldestControlPlaneVersion is the oldest Kubernetes version a control plane machine runs, which is what a
// snapshot holds the objects of while an upgrade rolls out. It is the desired version when no
// machine reports one.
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

// minorPending tells whether the cluster's Kubernetes minor is another than its last snapshot's.
// It reads both off the cluster, so it holds across a restart, and ends once a snapshot of the
// new minor is recorded.
func minorPending(c *clusterv1.Cluster) bool {
	last, ok := LastEtcdSnapshot(c)
	if !ok {
		return false
	}
	was, ok := kubernetesMinor(last.KubernetesVersion)
	want, known := kubernetesMinor(c.Spec.Topology.Version)
	return ok && known && was != want
}

// minorRolledOut tells whether a pending minor runs on every control plane machine.
func minorRolledOut(c *clusterv1.Cluster) bool {
	cp := c.Status.ControlPlane
	want, _ := kubernetesMinor(c.Spec.Topology.Version)
	running, ok := kubernetesMinor(oldestControlPlaneVersion(c))
	return minorPending(c) && cp != nil && len(cp.Versions) > 0 && ok && running == want
}

// lookAgain is how long until a cluster not yet due is looked at. A minor upgrade rolling out
// changes the status only, which nothing here watches, so it is polled.
func lookAgain(c *clusterv1.Cluster, until time.Duration) time.Duration {
	if minorPending(c) {
		return min(until, etcdSnapshotWait)
	}
	return until
}

// take snapshots the cluster's etcd into its target.
func (s *EtcdSnapshotter) take(ctx context.Context, cluster *clusterv1.Cluster, t *ClusterTarget) (EtcdSnapshot, error) {
	return takeEtcdSnapshot(ctx, s.Etcd, s.now(), cluster, t)
}

// etcdReachError is a failure to reach etcd, apart from one of the target.
type etcdReachError struct{ err error }

func (e *etcdReachError) Error() string { return "reaching etcd: " + e.err.Error() }

func (e *etcdReachError) Unwrap() error { return e.err }

// takeEtcdSnapshot snapshots the cluster's etcd from etcd into target t, named for at.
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

// StoreEtcdSnapshot encrypts what etcd sends to recipient into folder, under taken's name, with
// taken's facts and checksum in a record beside it (EtcdSnapshotInfoSuffix), and fills in its
// checksum and sizes. A snapshot that fails part way is removed again.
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
		// The store has what etcd sent before it failed, which is no snapshot.
		_ = store.Remove(context.WithoutCancel(ctx), key)
		return err
	}
	taken.SHA256, taken.Size, taken.StoredSize = sum, size, stored
	// The checksum is known only once the snapshot has been read, after its upload began.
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

// ClusterTargets opens the targets clusters store their etcd snapshots in.
type ClusterTargets struct {
	Client         client.Client
	ClassNamespace string
	// CredentialNamespace is the interface's, which holds the targets' keys.
	CredentialNamespace string
	OpenStore           OpenStore
	// Volume is the backup volume, for clusters whose snapshots name no target. It may be nil
	// where nothing reads the volume.
	Volume BackupVolume
	// Holder names what holds the volume awake through these targets, for each cluster apart:
	// "snapshots" where empty. The restorer names itself, so that a snapshot ending does not let
	// the volume sleep under a restore.
	Holder string
}

// ClusterTarget is a cluster's way into its snapshot folder in its target, with its keys.
type ClusterTarget struct {
	Store  ObjectStore
	Folder string
	Keys   *corev1.Secret
	// CACertificate is the target's CA, when it has one, for whatever else fetches from the store.
	CACertificate string

	volume VolumeStore
	done   func(context.Context) error
}

// EtcdIdentity is the age identity the cluster's snapshots are encrypted to.
func (t *ClusterTarget) EtcdIdentity() (*AgeKey, error) {
	identity, err := ParseAgeKey(string(t.Keys.Data[BackupKeysKeyEtcd]))
	if err != nil {
		return nil, fmt.Errorf("the cluster's etcd snapshot key: %w", err)
	}
	return identity, nil
}

// OpenEtcdSnapshot decrypts a snapshot as it is read.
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

// DecryptEtcdSnapshot decrypts a snapshot with the age identity of the cluster's backup keys into
// w, checks etcd's own checksum at its end, and returns the SHA-256 and size of what it wrote.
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

// Open opens the target a cluster's etcd snapshots name, with the credential its backups use, and
// reads its keys. It makes them first when create is set. VolumeTarget opens the cluster's folder
// on the backup volume, which needs no credential. Release lets the volume sleep again.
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

// failure holds the next try back and gives the condition of a snapshot not taken. The first
// scheduled one to find the cluster's API or the backup volume not answering, or no etcd member
// ready, waits without a warning.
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

// release lets the backup volume sleep again after a snapshot. A request left behind runs out by
// itself.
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

// record sets the condition, then takes the request away and records the snapshot taken, if any, as
// the last. The condition is a write of its own, to the status, so it goes first: whoever asked
// reads the request gone as the answer, and the condition then says how it went. Only the request
// this run answered goes: one made while it ran stays for the next run.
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

// condition sets the snapshot condition on the cluster, or takes it away when cond is nil.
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
