package appliance

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"time"

	"filippo.io/age"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// Why a spec's Secrets cannot be opened.
var (
	// ErrNoSpecKey means the appliance holds no recovery key for the Secrets in specs.
	ErrNoSpecKey = errors.New("this appliance holds no recovery key for the Secrets in specs")
	// ErrWrongSpecKey means the Secret was sealed with another appliance's recovery key.
	ErrWrongSpecKey = errors.New("the Secret was sealed with another recovery key")
)

// StoreClusterSpec writes a cluster's exported spec into the target the management cluster's etcd
// is backed up to. Only the appliance holds that target's access key, which is why it writes the
// specs and the controller does not. It answers ErrNoEtcdBackups where there is no target.
// build makes the spec with the sealer it is given. It runs under the lock a rotation holds, so a
// rotation cannot change the key between the sealing and the write.
func (a *Appliance) StoreClusterSpec(ctx context.Context, namespace, name string, build func(seal provisioner.SecretSealer) ([]byte, error)) error {
	b, err := a.backupSetup()
	if err != nil {
		return err
	}
	a.specMu.Lock()
	defer a.specMu.Unlock()
	spec, err := build(a.SealSpecSecret)
	if err != nil {
		return fmt.Errorf("sealing the spec of %s/%s: %w", namespace, name, err)
	}
	key := provisioner.ClusterSpecKey(b.target.Prefix, namespace, name)
	if err := keepEarlierSpec(ctx, b.store, key, spec); err != nil {
		return fmt.Errorf("keeping the earlier spec of %s/%s in target %s: %w", namespace, name, b.target.Name, err)
	}
	if _, err := b.store.Put(ctx, key, bytes.NewReader(spec), specContentType()); err != nil {
		return fmt.Errorf("storing the spec of %s/%s in target %s: %w", namespace, name, b.target.Name, err)
	}
	return nil
}

// keepEarlierSpec copies the stored spec aside before next, another cluster's, replaces it, so that
// the keys sealed in it stay.
func keepEarlierSpec(ctx context.Context, store provisioner.ObjectStore, key string, next []byte) error {
	old, err := readStored(ctx, store, key)
	if errors.Is(err, provisioner.ErrNoObject) {
		return nil
	}
	if err != nil {
		return err
	}
	of, oldErr := provisioner.ParseClusterSpec(old)
	n, nextErr := provisioner.ParseClusterSpec(next)
	if oldErr == nil && nextErr == nil {
		stored, serr := store.Stat(ctx, key)
		if serr != nil {
			return serr //nolint:wrapcheck // the caller names the spec
		}
		// A spec without the annotation parses to the zero time.
		made, _ := time.Parse(time.RFC3339, n.Annotations[provisioner.ClusterMadeAnnotation])
		if provisioner.SpecIsOf(of, n.Annotations[provisioner.ClusterUIDAnnotation], made, stored.Modified) {
			return nil
		}
	}
	_, err = store.Put(ctx, provisioner.EarlierClusterSpecKey(key), bytes.NewReader(old), specContentType())
	return err //nolint:wrapcheck // the caller names the spec
}

func specContentType() map[string]string {
	return map[string]string{"content-type": "application/yaml"}
}

// StoredClusterSpec reads a cluster's spec from the target and when it was written, or nothing where
// none is stored. It takes no lock, so StoreClusterSpec's build may call it.
func (a *Appliance) StoredClusterSpec(ctx context.Context, namespace, name string) ([]byte, time.Time, error) {
	b, err := a.backupSetup()
	if err != nil {
		return nil, time.Time{}, err
	}
	key := provisioner.ClusterSpecKey(b.target.Prefix, namespace, name)
	raw, err := readStored(ctx, b.store, key)
	var stored provisioner.StoredObject
	if err == nil {
		stored, err = b.store.Stat(ctx, key)
	}
	if errors.Is(err, provisioner.ErrNoObject) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("reading the stored spec of %s/%s: %w", namespace, name, err)
	}
	return raw, stored.Modified, nil
}

func (a *Appliance) specKeyFile() string { return a.etcdBackupFile("spec-recovery.key") }

// specIdentity reads the recovery key, which never leaves the appliance except in an export.
func (a *Appliance) specIdentity() (*provisioner.AgeKey, error) {
	raw, err := os.ReadFile(a.specKeyFile())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoSpecKey
	}
	if err != nil {
		return nil, fmt.Errorf("reading the recovery key: %w", err)
	}
	id, err := provisioner.ParseAgeKey(string(raw))
	if err != nil {
		return nil, fmt.Errorf("reading the recovery key: %w", err)
	}
	return id, nil
}

// ensureSpecIdentity reads the recovery key and makes it where there is none.
func (a *Appliance) ensureSpecIdentity() (*provisioner.AgeKey, error) {
	id, err := a.specIdentity()
	if !errors.Is(err, ErrNoSpecKey) {
		return id, err
	}
	a.keyMu.Lock()
	defer a.keyMu.Unlock()
	if id, err = a.specIdentity(); !errors.Is(err, ErrNoSpecKey) {
		return id, err
	}
	generated, err := age.GenerateHybridIdentity()
	if err != nil {
		return nil, fmt.Errorf("making the recovery key: %w", err)
	}
	id = provisioner.NewAgeKey(generated)
	if err = os.MkdirAll(a.etcdBackupDir(), privateDir); err != nil {
		return nil, fmt.Errorf("preparing the backups' folder: %w", err)
	}
	if err = WriteFileAtomic(a.specKeyFile(), []byte(id.String())); err != nil {
		return nil, err
	}
	return id, nil
}

// SpecRecipients are the extra public keys the administrator set, which every spec is sealed to
// besides the appliance's own.
func (a *Appliance) SpecRecipients() []string {
	s, _ := readJSONFile[EtcdBackupSettings](a.etcdBackupFile("settings.json"))
	if s == nil {
		return nil
	}
	return s.SpecRecipients
}

// SealSpecSecret seals a Secret's data for a spec with the recovery key's public half, making the
// key on first use, and with each extra recipient. Only a holder of one of those keys opens it.
func (a *Appliance) SealSpecSecret(plain []byte) (string, error) {
	id, err := a.ensureSpecIdentity()
	if err != nil {
		return "", err
	}
	return a.sealToRecipients(id, plain)
}

func (a *Appliance) sealToRecipients(id *provisioner.AgeKey, plain []byte) (string, error) {
	recipients := []age.Recipient{id.Recipient()}
	for _, key := range a.SpecRecipients() {
		r, perr := age.ParseHybridRecipient(key)
		if perr != nil {
			return "", fmt.Errorf("the recipient %q: %w", key, perr)
		}
		recipients = append(recipients, r)
	}
	var out bytes.Buffer
	w, err := age.Encrypt(&out, recipients...)
	if err != nil {
		return "", fmt.Errorf("sealing a Secret: %w", err)
	}
	if _, err = w.Write(plain); err != nil {
		return "", fmt.Errorf("sealing a Secret: %w", err)
	}
	if err = w.Close(); err != nil {
		return "", fmt.Errorf("sealing a Secret: %w", err)
	}
	return base64.StdEncoding.EncodeToString(out.Bytes()), nil
}

// OpenSpecSecret opens what SealSpecSecret sealed. It answers ErrNoSpecKey where the appliance has
// no key and ErrWrongSpecKey where the key is not the one that sealed it.
func (a *Appliance) OpenSpecSecret(sealed string) ([]byte, error) {
	ids, err := a.specIdentities()
	if err != nil {
		return nil, err
	}
	return OpenSealedSecret(sealed, ids...)
}

func (a *Appliance) retiringKeyFile() string { return a.etcdBackupFile("spec-recovery.retiring.key") }

// retiringSpecIdentity is the key a rotation replaced, kept until every stored spec is re-sealed.
func (a *Appliance) retiringSpecIdentity() (*provisioner.AgeKey, bool) {
	raw, err := os.ReadFile(a.retiringKeyFile())
	if err != nil {
		return nil, false
	}
	id, err := provisioner.ParseAgeKey(string(raw))
	return id, err == nil
}

// specIdentities are the keys that open stored specs: the current one, then the retiring one.
func (a *Appliance) specIdentities() ([]age.Identity, error) {
	cur, err := a.specIdentity()
	if err != nil {
		return nil, err
	}
	ids := []age.Identity{cur}
	if old, ok := a.retiringSpecIdentity(); ok {
		ids = append(ids, old)
	}
	return ids, nil
}

// RotateSpecKey makes a new recovery key and re-seals every stored spec to it and the extra
// recipients. It returns the object keys of the specs that neither key opens, which it leaves as
// they are. The old key stays beside the new one until every spec is re-sealed and read back, so
// a run that stops halfway is finished by the next. Specs sealed to a removed recipient are
// re-sealed the same way.
func (a *Appliance) RotateSpecKey(ctx context.Context) ([]string, error) {
	if err := a.beginSpecRotation(); err != nil {
		return nil, err
	}
	return a.resealSpecs(ctx)
}

// beginSpecRotation switches to a new key unless a rotation is still waiting to finish.
func (a *Appliance) beginSpecRotation() error {
	a.specMu.Lock()
	defer a.specMu.Unlock()
	cur, err := a.ensureSpecIdentity()
	if err != nil {
		return err
	}
	old, pending := a.retiringSpecIdentity()
	if !pending {
		if err = WriteFileAtomic(a.retiringKeyFile(), []byte(cur.String())); err != nil {
			return err
		}
	} else if old.String() != cur.String() {
		return nil
	}
	fresh, err := age.GenerateHybridIdentity()
	if err != nil {
		return fmt.Errorf("making the recovery key: %w", err)
	}
	return WriteFileAtomic(a.specKeyFile(), []byte(fresh.String()))
}

// errSpecUnreadable marks a stored spec that neither the current nor the retiring key opens.
var errSpecUnreadable = errors.New("no known recovery key opens the spec")

// errSpecNeedsOldKey marks an unreadable spec with a Secret that only the retiring key opens.
var errSpecNeedsOldKey = fmt.Errorf("%w, and the retiring key opens some of its Secrets", errSpecUnreadable)

// resealSpecs re-seals each stored spec to the current key and recipients, and retires the old key
// once all are done. A spec that fails keeps the old key, and the error says to run it again. A
// spec that no known key opens was unreadable already, so it is skipped, logged and returned.
func (a *Appliance) resealSpecs(ctx context.Context) ([]string, error) {
	b, err := a.backupSetup()
	if err != nil {
		return nil, err
	}
	objs, err := b.store.List(ctx, path.Join(b.target.Prefix, "clusters")+"/")
	if err != nil {
		return nil, fmt.Errorf("listing the stored specs: %w", err)
	}
	var errs []error
	var unreadable []string
	keepOld := false
	for i := range objs {
		if path.Base(objs[i].Key) != provisioner.ClusterSpecFile {
			continue
		}
		err = a.resealStored(ctx, b.store, objs[i].Key)
		switch {
		case errors.Is(err, errSpecUnreadable):
			a.Log.Warn("a stored spec is not opened by any known recovery key and is left as it is", "object", objs[i].Key)
			unreadable = append(unreadable, objs[i].Key)
			if errors.Is(err, errSpecNeedsOldKey) {
				keepOld = true
			}
		case err != nil:
			errs = append(errs, fmt.Errorf("re-sealing %s: %w", objs[i].Key, err))
		}
	}
	if len(errs) > 0 {
		return unreadable, fmt.Errorf("not every stored spec is re-sealed, run it again: %w", errors.Join(errs...))
	}
	if keepOld {
		a.Log.Warn("the retiring recovery key is kept, since an unreadable spec has Secrets only it opens")
		return unreadable, nil
	}
	a.specMu.Lock()
	defer a.specMu.Unlock()
	if err = os.Remove(a.retiringKeyFile()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return unreadable, fmt.Errorf("retiring the old recovery key: %w", err)
	}
	return unreadable, nil
}

// resealStored reads a spec fresh under the lock that every write of a spec holds, re-seals it,
// writes it and reads it back.
func (a *Appliance) resealStored(ctx context.Context, store provisioner.ObjectStore, key string) error {
	a.specMu.Lock()
	defer a.specMu.Unlock()
	raw, err := readStored(ctx, store, key)
	if err != nil {
		return err
	}
	sealed, err := a.resealSpec(raw)
	if errors.Is(err, ErrWrongSpecKey) {
		if a.onlyRetiringKeyOpens(raw) {
			return errSpecNeedsOldKey
		}
		return errSpecUnreadable
	}
	if err != nil {
		return err
	}
	if _, err = store.Put(ctx, key, bytes.NewReader(sealed), map[string]string{"content-type": "application/yaml"}); err != nil {
		return fmt.Errorf("writing it: %w", err)
	}
	back, err := readStored(ctx, store, key)
	if err != nil {
		return err
	}
	cur, err := a.specIdentity()
	if err != nil {
		return err
	}
	secrets, err := provisioner.ParseSpecSecrets(back)
	if err != nil {
		return fmt.Errorf("reading it back: %w", err)
	}
	for i := range secrets {
		if secrets[i].Sealed == "" {
			continue
		}
		if _, err = OpenSealedSecret(secrets[i].Sealed, cur); err != nil {
			return fmt.Errorf("read back: %w", err)
		}
	}
	return nil
}

// onlyRetiringKeyOpens tells whether a spec has a Secret that the retiring key opens and the
// current one does not.
func (a *Appliance) onlyRetiringKeyOpens(raw []byte) bool {
	old, ok := a.retiringSpecIdentity()
	cur, err := a.specIdentity()
	secrets, perr := provisioner.ParseSpecSecrets(raw)
	if !ok || err != nil || perr != nil {
		return false
	}
	return slices.ContainsFunc(secrets, func(s provisioner.SpecSecret) bool {
		if s.Sealed == "" {
			return false
		}
		if _, err := OpenSealedSecret(s.Sealed, cur); err == nil {
			return false
		}
		_, err := OpenSealedSecret(s.Sealed, old)
		return err == nil
	})
}

func readStored(ctx context.Context, store provisioner.ObjectStore, key string) ([]byte, error) {
	rc, err := store.Get(ctx, key)
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller names the spec
	}
	defer func() { _ = rc.Close() }()
	raw, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", key, err)
	}
	return raw, nil
}

// resealSpec seals every Secret of a spec again to the current key and recipients. It opens them
// with the current and the retiring key, so a spec in either state comes out the same.
func (a *Appliance) resealSpec(raw []byte) ([]byte, error) {
	secrets, err := provisioner.ParseSpecSecrets(raw)
	if err != nil {
		return nil, fmt.Errorf("reading the spec: %w", err)
	}
	for i := range secrets {
		old := secrets[i].Sealed
		if old == "" {
			continue
		}
		plain, err := a.OpenSpecSecret(old)
		if err != nil {
			return nil, fmt.Errorf("the Secret %s/%s: %w", secrets[i].Namespace, secrets[i].Name, err)
		}
		fresh, err := a.SealSpecSecret(plain)
		if err != nil {
			return nil, err
		}
		if raw = bytes.Replace(raw, []byte(old), []byte(fresh), 1); !bytes.Contains(raw, []byte(fresh)) {
			return nil, fmt.Errorf("the Secret %s/%s: its sealed values are not where they were read", secrets[i].Namespace, secrets[i].Name)
		}
	}
	return raw, nil
}

// unreadableSpecs counts the stored specs that carry a Secret the appliance's keys do not open.
// A target it cannot read counts none.
func (a *Appliance) unreadableSpecs(ctx context.Context) int {
	b, err := a.backupSetup()
	if err != nil {
		return 0
	}
	objs, err := b.store.List(ctx, path.Join(b.target.Prefix, "clusters")+"/")
	if err != nil {
		return 0
	}
	n := 0
	for i := range objs {
		if path.Base(objs[i].Key) != provisioner.ClusterSpecFile {
			continue
		}
		raw, err := readStored(ctx, b.store, objs[i].Key)
		if err != nil {
			continue
		}
		secrets, err := provisioner.ParseSpecSecrets(raw)
		if err != nil {
			continue
		}
		if slices.ContainsFunc(secrets, func(s provisioner.SpecSecret) bool {
			if s.Sealed == "" {
				return false
			}
			_, err := a.OpenSpecSecret(s.Sealed)
			return errors.Is(err, ErrWrongSpecKey)
		}) {
			n++
		}
	}
	return n
}

// ParseSpecIdentities reads the age identities (secret keys, one per line, comments allowed) of an
// identity file an administrator keeps offline.
func ParseSpecIdentities(r io.Reader) ([]age.Identity, error) {
	ids, err := age.ParseIdentities(r)
	if err != nil {
		return nil, fmt.Errorf("reading the identity file: %w", err)
	}
	return ids, nil
}

// OpenSealedSecret opens a sealed value with identities that need no appliance. It answers
// ErrWrongSpecKey where none of them is a recipient the value was sealed to.
func OpenSealedSecret(sealed string, ids ...age.Identity) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil {
		return nil, fmt.Errorf("the sealed Secret is damaged: %w", err)
	}
	r, err := age.Decrypt(bytes.NewReader(raw), ids...)
	if _, wrong := errors.AsType[*age.NoIdentityMatchError](err); wrong {
		return nil, ErrWrongSpecKey
	}
	if err != nil {
		return nil, fmt.Errorf("the sealed Secret is damaged: %w", err)
	}
	plain, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("the sealed Secret is damaged: %w", err)
	}
	return plain, nil
}
