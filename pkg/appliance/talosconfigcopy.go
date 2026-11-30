package appliance

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"filippo.io/age"
)

// machineSecretsAddress is the module's Talos machine secrets, which its client configuration is made from.
const machineSecretsAddress = moduleAddress + "talos_machine_secrets.this"

// talosconfigCopyPath is the admin talosconfig as the first run's early step kept it, sealed with the
// state's key. A running or failed apply leaves the state unreadable, and the talosconfig is what
// repairs a stuck first install.
func (a *Appliance) talosconfigCopyPath() string {
	return filepath.Join(a.workdir(), "talosconfig.age")
}

// keepTalosconfig applies only the resources the admin talosconfig needs, which touch no Proxmox VE
// resource, and keeps the talosconfig the state then holds. It runs before the full apply of a
// management cluster that is not up yet. A run on the same secrets finds the same talosconfig, and a
// failure only leaves the last copy, since the full apply goes on without it.
func (a *Appliance) keepTalosconfig(ctx context.Context, j *Job, env []string, key string) {
	if a.Ready() {
		return
	}
	err := a.tofu(ctx, j, env, jsonMessage, "apply", "-input=false", "-json", "-auto-approve", "-target="+machineSecretsAddress, "-target="+talosconfigAddress)
	var pulled []byte
	if err == nil {
		pulled, err = a.read(ctx, env, "state", "pull")
	}
	if err == nil {
		err = a.sealTalosconfig(stateTalosconfig(pulled), key)
	}
	if err != nil {
		j.Add("Keeping the admin talosconfig for download failed, so it is available once the run has ended: " + err.Error())
	}
}

func (a *Appliance) sealTalosconfig(talosconfig []byte, key string) error {
	if len(talosconfig) == 0 {
		return errors.New("the state holds no talosconfig")
	}
	with, err := age.NewScryptRecipient(key)
	if err != nil {
		return fmt.Errorf("reading the passphrase: %w", err)
	}
	if a.KeyWorkFactor != 0 {
		with.SetWorkFactor(a.KeyWorkFactor)
	}
	var sealed bytes.Buffer
	w, err := age.Encrypt(&sealed, with)
	if err == nil {
		_, err = w.Write(talosconfig)
	}
	if err == nil {
		err = w.Close()
	}
	if err != nil {
		return fmt.Errorf("sealing the talosconfig: %w", err)
	}
	return writeFileAtomic(a.talosconfigCopyPath(), sealed.Bytes())
}

// keptTalosconfig opens the kept copy with the state's key. found is false where none is kept.
func (a *Appliance) keptTalosconfig(key string) ([]byte, bool, error) {
	sealed, err := os.ReadFile(a.talosconfigCopyPath())
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, false, nil
	case err != nil:
		return nil, true, fmt.Errorf("reading the kept talosconfig: %w", err)
	}
	with, err := age.NewScryptIdentity(key)
	if err != nil {
		return nil, true, ErrPassphrase
	}
	r, err := age.Decrypt(bytes.NewReader(sealed), with)
	if err != nil {
		return nil, true, ErrPassphrase
	}
	talosconfig, err := io.ReadAll(r)
	if err != nil {
		return nil, true, ErrPassphrase
	}
	return talosconfig, true, nil
}
