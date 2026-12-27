package appliance

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/minio/minio-go/v7"
)

// ErrNoTargetKey says that a backup target has no key stored.
var ErrNoTargetKey = errors.New("the backup target has no key")

// targetKeys are the snapshots' keys as the target has them now.
func (a *Appliance) targetKeys(ctx context.Context, target string) (*etcdBackupKeys, error) {
	if a.TargetKey == nil {
		return nil, ErrNoTargetKey
	}
	id, secret, at, err := a.TargetKey(ctx, target)
	if err != nil {
		return nil, err
	}
	if id == "" || secret == "" {
		return nil, ErrNoTargetKey
	}
	return &etcdBackupKeys{AccessKeyID: id, SecretAccessKey: secret, FollowsTarget: true, SetAt: at}, nil
}

// RefreshTargetKey takes a newer key of the backups' target into the appliance's copy, with which
// the management cluster is backed up and restored while it is down. An older one, which an etcd
// restore brings back, changes nothing.
func (a *Appliance) RefreshTargetKey(ctx context.Context) error {
	a.keysMu.Lock()
	defer a.keysMu.Unlock()
	keys, err := readJSONFile[etcdBackupKeys](a.etcdBackupFile("keys.json"))
	if err != nil || !keys.FollowsTarget {
		return nil //nolint:nilerr // no copy, or one of its own: nothing to follow with
	}
	s, err := readJSONFile[EtcdBackupSettings](a.etcdBackupFile("settings.json"))
	if err != nil {
		return nil //nolint:nilerr // the backups are switched off
	}
	now, err := a.targetKeys(ctx, s.Target)
	if errors.Is(err, ErrNoTargetKey) {
		return nil
	}
	if err != nil {
		return err
	}
	if !now.SetAt.After(keys.SetAt) {
		return nil
	}
	keys.AccessKeyID, keys.SecretAccessKey, keys.SetAt = now.AccessKeyID, now.SecretAccessKey, now.SetAt
	return writeJSONFile(a.etcdBackupFile("keys.json"), keys)
}

// EtcdBackupKey tells whether the backups take the target's key, and whether that is the last
// copy of it, the target's own not being readable.
func (a *Appliance) EtcdBackupKey(ctx context.Context) (followsTarget, lastKey bool) {
	keys, err := readJSONFile[etcdBackupKeys](a.etcdBackupFile("keys.json"))
	if err != nil || !keys.FollowsTarget {
		return false, false
	}
	s, err := readJSONFile[EtcdBackupSettings](a.etcdBackupFile("settings.json"))
	if err != nil {
		return true, false
	}
	_, err = a.targetKeys(ctx, s.Target)
	return true, err != nil
}

// TargetRefusesKey tells whether the store of a target refuses a key.
func (a *Appliance) TargetRefusesKey(ctx context.Context, target, id, secret string) bool {
	saved := a.SavedSettings()
	if saved == nil {
		return false
	}
	t := targetOf(saved.BackupTargets, target)
	store, err := a.openEtcdStore(&t, &etcdBackupKeys{AccessKeyID: id, SecretAccessKey: secret})
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, targetKeyCheck)
	defer cancel()
	_, err = store.List(ctx, t.Prefix)
	var answer minio.ErrorResponse
	return errors.As(err, &answer) && answer.StatusCode == http.StatusForbidden
}

// targetKeyCheck bounds the look at a store a saved key is checked with.
const targetKeyCheck = 10 * time.Second
