package appliance

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"filippo.io/age"
)

var ErrNeedsPassphrase = errors.New("the management cluster's state requires its passphrase")

const stateKeyBytes = 32

func (a *Appliance) stateKeyPath() string { return filepath.Join(a.workdir(), "state.key") }

func (a *Appliance) sealedStateKeyPath() string { return filepath.Join(a.workdir(), "state.key.age") }

func (a *Appliance) PassphraseRequired() bool {
	_, err := os.Stat(a.sealedStateKeyPath())
	return err == nil
}

func (a *Appliance) PassphraseNeeded() bool {
	if a.PassphraseRequired() {
		return true
	}
	_, err := os.Stat(a.stateKeyPath())
	return err != nil && a.HasState()
}

func (a *Appliance) statePassphrase(ctx context.Context, passphrase string) (string, error) {
	sealed, err := os.ReadFile(a.sealedStateKeyPath())
	switch {
	case err == nil:
		key, openErr := openStateKey(sealed, passphrase)
		if openErr != nil {
			return "", openErr
		}
		return key, removeFile(a.stateKeyPath())
	case !errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("reading the state's sealed key: %w", err)
	}
	key, err := os.ReadFile(a.stateKeyPath())
	switch {
	case err == nil:
		return string(key), nil
	case !errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("reading the state's key: %w", err)
	case !a.HasState():
		return a.makeStateKey()
	case passphrase == "":
		return "", ErrNeedsPassphrase
	}
	if err := ValidPassphrase(passphrase); err != nil {
		return "", err
	}
	if _, err := a.output(ctx, a.stateEnv(passphrase), "api_endpoint"); err == nil {
		if err := a.keepKeyOpen(passphrase); err != nil {
			return "", err
		}
	}
	return passphrase, nil
}

func (a *Appliance) makeStateKey() (string, error) {
	raw := make([]byte, stateKeyBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("making the state's key: %w", err)
	}
	key := base64.RawURLEncoding.EncodeToString(raw)
	if err := os.MkdirAll(a.workdir(), privateDir); err != nil {
		return "", fmt.Errorf("preparing the management cluster's folder: %w", err)
	}
	return key, a.keepKeyOpen(key)
}

func (a *Appliance) keepKeyOpen(key string) error {
	if err := WriteFileAtomic(a.stateKeyPath(), []byte(key)); err != nil {
		return fmt.Errorf("keeping the state's key: %w", err)
	}
	return a.rekeepUnattended("")
}

func (a *Appliance) RequirePassphrase(ctx context.Context, current, next string) error {
	if a.PassphraseRequired() {
		return errors.New("a passphrase is required already: switch it off first to set another")
	}
	if err := ValidPassphrase(next); err != nil {
		return err
	}
	key, err := a.statePassphrase(ctx, current)
	if err != nil {
		return err
	}
	sealed, err := a.sealWith(next, []byte(key))
	if err != nil {
		return err
	}
	if err := WriteFileAtomic(a.sealedStateKeyPath(), sealed); err != nil {
		return fmt.Errorf("keeping the state's sealed key: %w", err)
	}
	if err := a.rekeepUnattended(next); err != nil {
		return err
	}
	return removeFile(a.stateKeyPath())
}

func (a *Appliance) KeepStateKey(ctx context.Context, passphrase string) error {
	if !a.PassphraseRequired() {
		return nil
	}
	key, err := a.statePassphrase(ctx, passphrase)
	if err != nil {
		return err
	}
	if err := WriteFileAtomic(a.stateKeyPath(), []byte(key)); err != nil {
		return fmt.Errorf("keeping the state's key: %w", err)
	}
	if err := removeFile(a.sealedStateKeyPath()); err != nil {
		return err
	}
	return a.rekeepUnattended("")
}

func (a *Appliance) rekeepUnattended(passphrase string) error {
	u, err := a.unattended()
	if err != nil || u.Passphrase == passphrase {
		return nil //nolint:nilerr // nothing to keep again
	}
	u.Passphrase = passphrase
	return a.KeepUnattended(*u)
}

func openStateKey(sealed []byte, passphrase string) (string, error) {
	if passphrase == "" {
		return "", ErrNeedsPassphrase
	}
	with, err := age.NewScryptIdentity(passphrase)
	if err != nil {
		return "", ErrPassphrase
	}
	r, err := age.Decrypt(bytes.NewReader(sealed), with)
	if err != nil {
		return "", ErrPassphrase
	}
	key, err := io.ReadAll(r)
	if err != nil {
		return "", ErrPassphrase
	}
	return string(key), nil
}

func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("deleting %s: %w", path, err)
	}
	return nil
}

func (a *Appliance) stateEnv(passphrase string) []string {
	return []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + a.Dir, "TF_IN_AUTOMATION=1", "TF_ENCRYPTION=" + encryption(passphrase)}
}

func (a *Appliance) stateCredential(ctx context.Context, key, name string) ([]byte, error) {
	if name != "kubeconfig" && name != talosconfigName {
		return nil, fmt.Errorf("no credential %q", name)
	}
	out, err := a.stateOutput(ctx, key, name)
	if err != nil {
		return nil, err
	}
	return []byte(out), nil
}
