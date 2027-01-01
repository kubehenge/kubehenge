package appliance

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/kubehenge/kubehenge/pkg/seal"
)

var sessionsSealing = []byte("kubehenge sessions")

func (a *Appliance) sessionsPath() string { return filepath.Join(a.Dir, "sessions-v2.sealed") }

func (a *Appliance) olderSessionsPath() string { return filepath.Join(a.Dir, "sessions.sealed") }

func (a *Appliance) sessionsKeyPath() string { return filepath.Join(a.KeyDir, "sessions.key") }

func (a *Appliance) KeepSessions(plain []byte) error {
	if a.KeyDir == "" {
		return errors.New("this appliance has no volume to keep the key of sessions on")
	}
	key, err := os.ReadFile(a.sessionsKeyPath())
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(key) != sealKeySize {
		key = make([]byte, sealKeySize)
		if _, err = rand.Read(key); err == nil {
			err = WriteFileAtomic(a.sessionsKeyPath(), key)
		}
	}
	if err != nil {
		return fmt.Errorf("the key of sessions: %w", err)
	}
	sealed, err := seal.Seal(key, plain, sessionsSealing)
	if err != nil {
		return fmt.Errorf("sealing the sessions: %w", err)
	}
	if err := WriteFileAtomic(a.sessionsPath(), sealed); err != nil {
		return err
	}
	if err := os.Remove(a.olderSessionsPath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("removing an older release's sessions: %w", err)
	}
	return nil
}

func (a *Appliance) KeptSessions() ([]byte, error) {
	sealed, err := os.ReadFile(a.olderSessionsPath())
	if errors.Is(err, fs.ErrNotExist) {
		sealed, err = os.ReadFile(a.sessionsPath())
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the kept sessions: %w", err)
	}
	key, err := os.ReadFile(a.sessionsKeyPath())
	if err != nil {
		return nil, fmt.Errorf("the key of sessions: %w", err)
	}
	plain, err := unseal(key, sealed, sessionsSealing)
	if err != nil {
		return nil, errors.New("the kept sessions do not open with their key")
	}
	return plain, nil
}
