package appliance

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/seal"
)

type Applied struct {
	Release           string            `json:"release"`
	Versions          map[string]string `json:"versions,omitempty"`
	Time              time.Time         `json:"time"`
	CredentialsExpire time.Time         `json:"credentialsExpire,omitzero"`
	SiteTrust         string            `json:"siteTrust,omitempty"`
	EtcdRestore       *bool             `json:"etcdRestore,omitempty"`
	SettingsStamp     string            `json:"settingsStamp,omitempty"`
}

func (a *Appliance) keepEtcdRestoreOff(s *Settings) {
	if last := a.LastApplied(); last != nil && last.EtcdRestore != nil && !*last.EtcdRestore {
		s.LeaveEtcdRestoreOff()
	}
}

func (a *Appliance) EtcdRestoreOff() bool {
	saved := a.SavedSettings()
	if saved == nil {
		return false
	}
	run := *saved
	a.keepEtcdRestoreOff(&run)
	return run.EtcdRestoreLeftOff()
}

func (a *Appliance) RunsEtcdRestore() bool {
	if last := a.LastApplied(); last != nil && last.EtcdRestore != nil {
		return *last.EtcdRestore
	}
	saved := a.SavedSettings()
	return saved != nil && saved.EtcdRestore != nil && *saved.EtcdRestore
}

func (a *Appliance) appliedPath() string { return filepath.Join(a.workdir(), "applied.json") }

func (a *Appliance) followedPath() string { return filepath.Join(a.workdir(), "followed") }

func (a *Appliance) Followed() string {
	raw, _ := os.ReadFile(a.followedPath())
	return strings.TrimSpace(string(raw))
}

func (a *Appliance) RecordFollowed(release string) error {
	if err := os.MkdirAll(a.workdir(), privateDir); err != nil {
		return fmt.Errorf("recording the automatic start: %w", err)
	}
	return WriteFileAtomic(a.followedPath(), []byte(release))
}

func (a *Appliance) ForgetFollowed() error { return removeFile(a.followedPath()) }

func (a *Appliance) sessionFollowedPath() string {
	return filepath.Join(a.workdir(), "followed-by-session")
}

func (a *Appliance) SessionStarts(release string) int {
	of, n, _ := a.sessionFollowed()
	if of != release {
		return 0
	}
	return n
}

func (a *Appliance) SessionAnswered() time.Time {
	_, _, answered := a.sessionFollowed()
	return answered
}

func (a *Appliance) sessionFollowed() (string, int, time.Time) {
	raw, _ := os.ReadFile(a.sessionFollowedPath())
	of, rest, _ := strings.Cut(string(raw), " ")
	count, stamp, _ := strings.Cut(rest, " ")
	n, _ := strconv.Atoi(count)
	answered, _ := time.Parse(time.RFC3339Nano, stamp)
	return of, n, answered
}

func (a *Appliance) RecordSessionStarts(release string, n int, answered time.Time) error {
	return WriteFileAtomic(a.sessionFollowedPath(), []byte(release+" "+strconv.Itoa(n)+" "+answered.Format(time.RFC3339Nano)))
}

func (a *Appliance) LastApplied() *Applied {
	raw, err := os.ReadFile(a.appliedPath())
	if err != nil {
		return nil
	}
	var ap Applied
	if json.Unmarshal(raw, &ap) != nil {
		return nil
	}
	return &ap
}

func (a *Appliance) recordApplied(credentialsExpire time.Time, s *Settings) error {
	raw, err := json.MarshalIndent(Applied{Release: a.Release, Versions: a.ModuleVersions(), Time: time.Now(), CredentialsExpire: credentialsExpire, SiteTrust: siteTrustDigest(s), EtcdRestore: new(s.RestoresEtcd()), SettingsStamp: a.SettingsStamp()}, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding what the apply ran: %w", err)
	}
	if err = WriteFileAtomic(a.upgradesPendingPath(), nil); err != nil {
		return err
	}
	return WriteFileAtomic(a.appliedPath(), raw)
}

func (a *Appliance) SettingsUnapplied() bool {
	ap, j := a.LastApplied(), a.Current()
	switch {
	case j != nil && j.State == StateRunning:
		return false
	case ap == nil:
		return j != nil && j.State == StateFailed && a.SavedSettings() != nil
	}
	return ap.SettingsStamp != "" && ap.SettingsStamp != a.SettingsStamp()
}

func (a *Appliance) ModuleVersions() map[string]string {
	out := map[string]string{}
	if raw, err := os.ReadFile(filepath.Join(a.Module, "versions.tf")); err == nil {
		block := ""
		for line := range strings.Lines(string(raw)) {
			if m := localBlock.FindStringSubmatch(line); m != nil {
				block = m[1]
				continue
			}
			if strings.TrimRight(line, "\r\n") == "  }" {
				block = ""
				continue
			}
			m := blockEntry.FindStringSubmatch(line)
			switch {
			case m == nil:
			case block == "tested_versions":
				out[m[1]] = m[2]
			case (block == "cert_manager" || block == "capi_operator") && m[1] == "chart":
				version, _, _ := strings.Cut(m[2], "@")
				out[block] = version
			}
		}
	}
	if raw, err := os.ReadFile(filepath.Join(a.Module, "..", "charts", "kubehenge", "Chart.yaml")); err == nil {
		if m := chartVersion.FindSubmatch(raw); m != nil {
			out["kubehenge"] = string(m[1])
		}
	}
	return out
}

var (
	localBlock   = regexp.MustCompile(`^ {2}(\w+) = \{\s*$`)
	blockEntry   = regexp.MustCompile(`^ {4}(\w+)\s*=\s*"([^"]+)"`)
	chartVersion = regexp.MustCompile(`(?m)^version:\s*"?([^"\s]+)"?\s*$`)
)

type Unattended struct {
	Passphrase string
	Token      string
	By         string
	Since      time.Time
	Narrow     bool
	Roles      string
}

func UpgraderRolesDigest() string {
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%v", provisioner.UpgraderRoles)))
}

var ErrNotUnattended = errors.New("automatic upgrades of the management cluster are off: the appliance keeps nothing to apply it with")

var ErrUnattendedKey = errors.New("automatic upgrades of the management cluster lost their key, as after a restore from a backup. Renew them on the Administration page")

func (a *Appliance) unattendedPath() string { return filepath.Join(a.Dir, "unattended.json") }

func (a *Appliance) unattendedKeyPath() string { return filepath.Join(a.KeyDir, "unattended.key") }

type unattendedFile struct {
	By     string    `json:"by"`
	Since  time.Time `json:"since"`
	User   string    `json:"user"`
	Narrow bool      `json:"narrow,omitempty"`
	Roles  string    `json:"roles,omitempty"`
	Sealed []byte    `json:"sealed"`
}

type unattendedSecrets struct {
	Passphrase string `json:"passphrase"`
	Token      string `json:"token"`
}

var unattendedSealing = []byte("kubehenge unattended upgrades")

const sealKeySize = seal.KeySize

func (a *Appliance) KeepUnattended(u Unattended) error { //nolint:gocritic // a copy, as the passphrase is dropped from it
	if !a.PassphraseRequired() {
		u.Passphrase = ""
	} else if err := ValidPassphrase(u.Passphrase); err != nil {
		return err
	}
	return a.sealUnattended(&u)
}

func (a *Appliance) sealUnattended(u *Unattended) error {
	id, secret, ok := strings.Cut(u.Token, "=")
	if !ok || !strings.Contains(id, "!") || secret == "" {
		return errors.New("the Proxmox VE API token must be user@realm!name=secret")
	}
	if a.KeyDir == "" {
		return errors.New("this appliance has no volume to keep the key of automatic upgrades on: upgrade it with install.sh --upgrade")
	}
	key := make([]byte, sealKeySize)
	if _, err := rand.Read(key); err != nil {
		return fmt.Errorf("making the key of automatic upgrades: %w", err)
	}
	plain, err := json.Marshal(unattendedSecrets{Passphrase: u.Passphrase, Token: u.Token})
	if err != nil {
		return fmt.Errorf("encoding what automatic upgrades keep: %w", err)
	}
	sealed, err := seal.Seal(key, plain, unattendedSealing)
	if err != nil {
		return fmt.Errorf("sealing what automatic upgrades keep: %w", err)
	}
	user, _, _ := strings.Cut(id, "!")
	raw, err := json.Marshal(unattendedFile{By: u.By, Since: u.Since, User: user, Narrow: u.Narrow, Roles: u.Roles, Sealed: sealed})
	if err != nil {
		return fmt.Errorf("encoding what automatic upgrades keep: %w", err)
	}
	if err := WriteFileAtomic(a.unattendedKeyPath(), key); err != nil {
		return fmt.Errorf("keeping the key of automatic upgrades: %w", err)
	}
	return WriteFileAtomic(a.unattendedPath(), raw)
}

func (a *Appliance) ForgetUnattended() error {
	paths := []string{a.unattendedPath()}
	if a.KeyDir != "" {
		paths = append(paths, a.unattendedKeyPath())
	}
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("deleting what automatic upgrades kept: %w", err)
		}
	}
	return nil
}

func unseal(key, sealed, use []byte) ([]byte, error) {
	plain, err := seal.Open(key, sealed, use)
	if err != nil {
		return nil, ErrUnattendedKey
	}
	return plain, nil
}

type UnattendedInfo struct {
	By      string
	Since   time.Time
	User    string
	KeyLost bool
	Narrow  bool
	Roles   string
}

func (a *Appliance) UnattendedOn() *UnattendedInfo {
	f, err := a.unattendedFile()
	if err != nil {
		return nil
	}
	_, err = a.unattended()
	return &UnattendedInfo{By: f.By, Since: f.Since, User: f.User, KeyLost: err != nil, Narrow: f.Narrow, Roles: f.Roles}
}

func (a *Appliance) unattendedFile() (*unattendedFile, error) {
	raw, err := os.ReadFile(a.unattendedPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotUnattended
	}
	if err != nil {
		return nil, fmt.Errorf("reading what automatic upgrades keep: %w", err)
	}
	var f unattendedFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("reading what automatic upgrades keep: %w", err)
	}
	return &f, nil
}

func (a *Appliance) unattended() (*Unattended, error) {
	f, err := a.unattendedFile()
	if err != nil {
		return nil, err
	}
	if a.KeyDir == "" {
		return nil, ErrUnattendedKey
	}
	key, err := os.ReadFile(a.unattendedKeyPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrUnattendedKey
	}
	if err != nil {
		return nil, fmt.Errorf("reading the key of automatic upgrades: %w", err)
	}
	plain, err := unseal(key, f.Sealed, unattendedSealing)
	if err != nil {
		return nil, err
	}
	var s unattendedSecrets
	if err := json.Unmarshal(plain, &s); err != nil {
		return nil, fmt.Errorf("reading what automatic upgrades keep: %w", err)
	}
	return &Unattended{Passphrase: s.Passphrase, Token: s.Token, By: f.By, Since: f.Since, Narrow: f.Narrow, Roles: f.Roles}, nil
}

const unattendedRunLimit = 4 * time.Hour

func (a *Appliance) ApplyUnattended(ready func(ctx context.Context, kubeconfig []byte) error) error {
	if a.removalUnfinished() {
		return ErrRemovalUnfinished
	}
	u, err := a.unattended()
	if err != nil {
		return err
	}
	user, _, _ := strings.Cut(u.Token, "!")
	by := runner{user: user, automatic: true, until: time.Now().Add(unattendedRunLimit)}
	return a.startIn(&a.job, by, "apply", nil, func(ctx context.Context, j *Job) error {
		ctx, err := frozenFor(ctx, u)
		if err != nil {
			return err
		}
		s := a.SavedSettings()
		if s == nil || !a.Ready() {
			return errors.New("there is no management cluster to upgrade")
		}
		a.keepEtcdRestoreOff(s)
		key, keyErr := a.statePassphrase(ctx, u.Passphrase)
		if keyErr != nil {
			return keyErr
		}
		if err = s.ValidateAgainst(s); err != nil {
			return err
		}
		unchecked, kept, err := a.resolveSiteKeeping(ctx, s)
		if err != nil {
			return err
		}
		noteSite(j, s, unchecked, kept)
		if a.ReleasesHA(s) {
			return errors.New("switching Proxmox VE HA off has not got through yet, and only an administrator's session can finish it: apply again from the Administration page")
		}
		j.Add(fmt.Sprintf("Upgrading the management cluster automatically, from what %s applied to what %s carries", a.appliedRelease(), a.Release))
		kubeconfig, err := a.run(ctx, j, s, key, &pve.Ticket{Username: user, Token: u.Token, Issued: time.Now()})
		if err != nil {
			return err
		}
		if err := ready(ctx, kubeconfig); err != nil {
			return fmt.Errorf("the management cluster is up, but the interface cannot use it: %w", err)
		}
		return nil
	})
}

func (a *Appliance) appliedRelease() string {
	if last := a.LastApplied(); last != nil && last.Release != "" {
		return last.Release
	}
	return "an earlier release"
}

func (a *Appliance) UnattendedToken() (string, error) {
	u, err := a.unattended()
	if err != nil {
		return "", err
	}
	return u.Token, nil
}

func (a *Appliance) UnattendedPassphrase() (string, error) {
	u, err := a.unattended()
	if err != nil {
		return "", err
	}
	return u.Passphrase, nil
}

func (a *Appliance) MarkUnattendedNarrow() error {
	u, err := a.unattended()
	if err != nil {
		return err
	}
	u.Narrow, u.Roles = true, UpgraderRolesDigest()
	return a.KeepUnattended(*u)
}

func (a *Appliance) ReplaceUnattendedToken(token string) error {
	u, err := a.unattended()
	if err != nil {
		return err
	}
	u.Token = token
	return a.KeepUnattended(*u)
}

func (a *Appliance) ForgetUnattendedPassphrase() error {
	u, err := a.unattended()
	if err != nil || u.Passphrase == "" {
		return nil //nolint:nilerr // nothing to forget
	}
	u.Passphrase = ""
	return a.sealUnattended(u)
}

type UnattendedChoice struct {
	Off    bool   `json:"off,omitempty"`
	Failed string `json:"failed,omitempty"`
}

func (a *Appliance) unattendedChoicePath() string {
	return filepath.Join(a.Dir, "unattended-choice.json")
}

func (a *Appliance) UnattendedChoice() UnattendedChoice {
	var c UnattendedChoice
	raw, err := os.ReadFile(a.unattendedChoicePath())
	if err == nil {
		_ = json.Unmarshal(raw, &c)
	}
	return c
}

func (a *Appliance) ChooseUnattended(c UnattendedChoice) error {
	if c == (UnattendedChoice{}) {
		return removeFile(a.unattendedChoicePath())
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return fmt.Errorf("encoding the choice of automatic upgrades: %w", err)
	}
	return WriteFileAtomic(a.unattendedChoicePath(), raw)
}

type accessFrozen struct{}

func frozenFor(ctx context.Context, u *Unattended) (context.Context, error) {
	switch {
	case !u.Narrow:
		return ctx, nil
	case u.Roles != UpgraderRolesDigest():
		return ctx, ErrNeedsAdministrator
	}
	return context.WithValue(ctx, accessFrozen{}, true), nil
}

var ErrNeedsAdministrator = errors.New("this upgrade changes Proxmox VE users, roles or ACLs, so it needs an administrator: Upgrade… on the Administration page runs it with your session")

var accessTypes = []string{
	"proxmox_virtual_environment_user", "proxmox_virtual_environment_group", "proxmox_virtual_environment_role",
	"proxmox_acl", "proxmox_user_token", "proxmox_virtual_environment_pool",
}

type resourceChange struct {
	Address string         `json:"address"`
	Type    string         `json:"type"`
	Change  plannedActions `json:"change"`
}

type plannedActions struct {
	Actions []string `json:"actions"`
}

func newAccess(shown []byte) ([]string, error) {
	var plan struct {
		ResourceChanges []resourceChange `json:"resource_changes"`
	}
	if err := json.Unmarshal(shown, &plan); err != nil {
		return nil, fmt.Errorf("reading the plan: %w", err)
	}
	var targets []string
	for _, rc := range plan.ResourceChanges {
		if slices.Contains(accessTypes, rc.Type) && slices.Contains(rc.Change.Actions, "create") {
			targets = append(targets, "-target="+rc.Address)
		}
	}
	return targets, nil
}

func changesAccess(shown []byte) (bool, error) {
	var plan struct {
		ResourceChanges []resourceChange `json:"resource_changes"`
	}
	if err := json.Unmarshal(shown, &plan); err != nil {
		return false, fmt.Errorf("reading the plan: %w", err)
	}
	for _, rc := range plan.ResourceChanges {
		if !slices.Contains(accessTypes, rc.Type) {
			continue
		}
		if slices.ContainsFunc(rc.Change.Actions, func(a string) bool { return a != "no-op" && a != "read" }) {
			return true, nil
		}
	}
	return false, nil
}
