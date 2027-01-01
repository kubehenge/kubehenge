package provisioner

import (
	"context"
	"errors"
	"fmt"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

type BackupVolume interface {
	Open(ctx context.Context, holder string) (VolumeStore, error)
	Done(ctx context.Context, holder string) error
}

type VolumeStore interface {
	ObjectStore
	Room(ctx context.Context) (free, size int64, err error)
}

var ErrVolumeAsleep = errors.New("the backup volume is waking")

var ErrNoBackupKeys = errors.New("the cluster has no backup keys yet")

const VolumeTarget = ""

const volumeFolderPrefix = "clusters"

const (
	EtcdSnapshotWaitingForVolume = "WaitingForVolume"
	EtcdSnapshotVolumeFull       = "VolumeFull"
)

const (
	volumeReserveShare  = 10
	volumeFirstSnapshot = 64 << 20
)

const volumeWakingMessage = "Waiting for the backup volume to wake."

var ErrVolumeFull = errors.New("the backup volume is nearly full")

type volumeReachError struct{ err error }

func (e *volumeReachError) Error() string {
	return "reading the backup volume's free space: " + e.err.Error()
}

func (e *volumeReachError) Unwrap() error { return e.err }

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

func gibibytes(n int64) string {
	return fmt.Sprintf("%.1f GiB", float64(n)/gibibyte)
}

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

func (t *ClusterTarget) OnVolume() bool { return t.volume != nil }

func (t *ClusterTarget) Release(ctx context.Context) error {
	if t.done == nil {
		return nil
	}
	return t.done(context.WithoutCancel(ctx))
}
