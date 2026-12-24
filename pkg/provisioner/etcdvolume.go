package provisioner

import (
	"context"
	"errors"
	"fmt"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// BackupVolume is the management cluster's backup volume, which keeps the etcd snapshots of every
// cluster whose etcdSnapshots name no target. The controller pulls each snapshot from the cluster's
// etcd and stores it there itself, so the management cluster opens nothing to workload networks.
type BackupVolume interface {
	// Open asks for the volume on behalf of holder and returns its store once it is awake, or
	// ErrVolumeAsleep. Each holder that may overlap another names itself apart.
	Open(ctx context.Context, holder string) (VolumeStore, error)
	// Done tells the volume that holder no longer needs it awake. It sleeps once no holder is left.
	Done(ctx context.Context, holder string) error
}

// VolumeStore is the store on the backup volume.
type VolumeStore interface {
	ObjectStore
	// Room returns the bytes free on the volume and its size.
	Room(ctx context.Context) (free, size int64, err error)
}

// ErrVolumeAsleep answers while the backup volume sleeps on a node's own storage, or its store is
// starting after Open woke it.
var ErrVolumeAsleep = errors.New("the backup volume is waking")

// ErrNoBackupKeys says a cluster has not been backed up yet, so there is nothing to read.
var ErrNoBackupKeys = errors.New("the cluster has no backup keys yet")

// VolumeTarget names the backup volume where a snapshot's target is asked for by name, as the
// empty name does in the etcdSnapshots variable and a restore request.
const VolumeTarget = ""

// volumeFolderPrefix holds the clusters' snapshots on the volume, apart from the management
// cluster's own.
const volumeFolderPrefix = "clusters"

// The reasons of the snapshot condition that are the volume's.
const (
	// EtcdSnapshotWaitingForVolume holds while the volume's store starts.
	EtcdSnapshotWaitingForVolume = "WaitingForVolume"
	// EtcdSnapshotVolumeFull refuses a snapshot the volume has no room for.
	EtcdSnapshotVolumeFull = "VolumeFull"
)

const (
	// volumeReserveShare is the share of the volume, in per cent, that cluster snapshots leave free,
	// for the management cluster's own backups.
	volumeReserveShare = 10
	// volumeFirstSnapshot is the room asked for a cluster's first snapshot, whose size is not known
	// yet.
	volumeFirstSnapshot = 64 << 20
)

// volumeWakingMessage says a snapshot or a restore waits for the volume.
const volumeWakingMessage = "Waiting for the backup volume to wake."

// ErrVolumeFull refuses a snapshot the volume has no room for.
var ErrVolumeFull = errors.New("the backup volume is nearly full")

type volumeReachError struct{ err error }

func (e *volumeReachError) Error() string {
	return "reading the backup volume's free space: " + e.err.Error()
}

func (e *volumeReachError) Unwrap() error { return e.err }

// volumeRoom refuses a snapshot into folder when the volume would keep less than its reserve free
// once the snapshot is stored. The snapshot is taken as large as the largest kept in folder.
func volumeRoom(ctx context.Context, store VolumeStore, folder string) error {
	free, size, err := store.Room(ctx)
	if err != nil {
		return &volumeReachError{err}
	}
	objects, err := store.List(ctx, folder+"/")
	if err != nil {
		return fmt.Errorf("listing the snapshots on the backup volume: %w", err)
	}
	var need int64 = volumeFirstSnapshot
	if len(objects) > 0 {
		need = 0
	}
	for _, o := range objects {
		need = max(need, o.Size)
	}
	reserve := size * volumeReserveShare / percent
	if free-need >= reserve {
		return nil
	}
	return fmt.Errorf("%w: %s free of %s, and the next snapshot needs about %s with %d%% kept free. Lower keep, or grow the volume", ErrVolumeFull, gibibytes(free), gibibytes(size), gibibytes(need), volumeReserveShare)
}

// gibibytes writes a size in GiB to one decimal.
func gibibytes(n int64) string {
	return fmt.Sprintf("%.1f GiB", float64(n)/gibibyte)
}

// openForSnapshot opens the cluster's target for a snapshot, and on the backup volume checks that
// the snapshot has room there. A full volume first loses the snapshots beyond keep minus one, never
// the newest, since the prune after a snapshot would never run while the room check refuses it.
func (s *EtcdSnapshotter) openForSnapshot(ctx context.Context, cluster *clusterv1.Cluster, target string, keep int) (*ClusterTarget, error) {
	t, err := s.Targets.Open(ctx, cluster, target, true)
	if err != nil || !t.OnVolume() {
		return t, err
	}
	err = volumeRoom(ctx, t.volume, t.Folder)
	if errors.Is(err, ErrVolumeFull) {
		removed, pruneErr := PruneEtcdSnapshots(ctx, t.Store, t.Folder, max(keep-1, 1), s.now())
		if removed > 0 {
			err = volumeRoom(ctx, t.volume, t.Folder)
		}
		if err != nil && pruneErr != nil {
			err = errors.Join(err, fmt.Errorf("deleting the oldest etcd snapshots: %w", pruneErr))
		}
	}
	if err != nil {
		s.release(ctx, t)
		return nil, err
	}
	return t, nil
}

// openVolume opens a cluster's folder on the backup volume with its keys.
func (ts *ClusterTargets) openVolume(ctx context.Context, cluster *clusterv1.Cluster, create bool) (*ClusterTarget, error) {
	if ts.Volume == nil {
		return nil, errors.New("the controller does not reach the backup volume")
	}
	keys, err := clusterKeys(ctx, ts.Client, cluster, create)
	if err != nil {
		return nil, err
	}
	if keys == nil {
		return nil, ErrNoBackupKeys
	}
	holder := ts.Holder
	if holder == "" {
		holder = "snapshots"
	}
	holder += " of " + cluster.Namespace + "/" + cluster.Name
	store, err := ts.Volume.Open(ctx, holder)
	if err != nil {
		return nil, err //nolint:wrapcheck // ErrVolumeAsleep is read as it is
	}
	return &ClusterTarget{
		Store: store, Folder: EtcdSnapshotPrefix(volumeFolderPrefix, cluster.Namespace, cluster.Name), Keys: keys,
		volume: store, done: func(ctx context.Context) error { return ts.Volume.Done(ctx, holder) },
	}, nil
}

// OnVolume tells whether the target is the backup volume.
func (t *ClusterTarget) OnVolume() bool { return t.volume != nil }

// Release lets the backup volume sleep again once its target is done with. A bucket has nothing to
// release.
func (t *ClusterTarget) Release(ctx context.Context) error {
	if t.done == nil {
		return nil
	}
	return t.done(context.WithoutCancel(ctx))
}
