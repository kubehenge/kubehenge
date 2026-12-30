package appliance

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/minio/minio-go/v7"
)

var ErrNoTargetKey = errors.New("the backup target has no key")

type StoredTargetKey struct {
	ID, Secret string
	At         time.Time
}

func (a *Appliance) targetKeys(ctx context.Context, target string) (*etcdBackupKeys, error) {
	if a.TargetKey == nil {
		return nil, ErrNoTargetKey
	}
	key, err := a.TargetKey(ctx, target)
	if err != nil {
		return nil, err
	}
	if key.ID == "" || key.Secret == "" {
		return nil, ErrNoTargetKey
	}
	return &etcdBackupKeys{AccessKeyID: key.ID, SecretAccessKey: key.Secret, FollowsTarget: true, SetAt: key.At}, nil
}

func (a *Appliance) RefreshTargetKey(ctx context.Context) error {
	a.keysMu.Lock()
	defer a.keysMu.Unlock()
	keys, err := readJSONFile[etcdBackupKeys](a.etcdBackupFile("keys.json"))
	if err != nil || !keys.FollowsTarget {
		return nil
	}
	s, err := readJSONFile[EtcdBackupSettings](a.etcdBackupFile("settings.json"))
	if err != nil {
		return nil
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

func (a *Appliance) EtcdBackupKey(ctx context.Context) (bool, bool) {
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

const targetKeyCheck = 10 * time.Second
