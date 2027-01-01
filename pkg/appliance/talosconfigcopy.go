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

const machineSecretsAddress = moduleAddress + "talos_machine_secrets.this"

func (a *Appliance) talosconfigCopyPath() string {
	return filepath.Join(a.workdir(), "talosconfig.age")
}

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
		j.Add("Could not keep the admin talosconfig early, so it downloads once the run ends: " + err.Error())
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
	return WriteFileAtomic(a.talosconfigCopyPath(), sealed.Bytes())
}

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
