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

// Applied is what the last successful apply ran: the appliance's release and the versions its
// module pins.
type Applied struct {
	Release  string            `json:"release"`
	Versions map[string]string `json:"versions,omitempty"`
	Time     time.Time         `json:"time"`
	// CredentialsExpire is when the first of the admin kubeconfig's and talosconfig's client
	// certificates the apply left in the state runs out. Talos's provider renews them on an apply in
	// their last month, and nothing else does: the state opens only with the passphrase.
	CredentialsExpire time.Time `json:"credentialsExpire,omitzero"`
	// SiteTrust names the authority the apply gave the nodes. Empty in a record from before.
	SiteTrust string `json:"siteTrust,omitempty"`
	// EtcdRestore tells whether the apply set up etcd restores. Unset in a record from before.
	EtcdRestore *bool `json:"etcdRestore,omitempty"`
}

// keepEtcdRestoreOff holds restores off unattended where the last apply left them so.
func (a *Appliance) keepEtcdRestoreOff(s *Settings) {
	if last := a.LastApplied(); last != nil && last.EtcdRestore != nil && !*last.EtcdRestore {
		s.LeaveEtcdRestoreOff()
	}
}

// EtcdRestoreOff tells whether the last apply left restores off in settings that do not choose them.
func (a *Appliance) EtcdRestoreOff() bool {
	saved := a.SavedSettings()
	if saved == nil {
		return false
	}
	run := *saved
	a.keepEtcdRestoreOff(&run)
	return run.EtcdRestoreLeftOff()
}

// RunsEtcdRestore tells whether the management cluster restores etcd through the guest agent. A
// record from before says nothing, and settings saved then name restores only when they are on.
func (a *Appliance) RunsEtcdRestore() bool {
	if last := a.LastApplied(); last != nil && last.EtcdRestore != nil {
		return *last.EtcdRestore
	}
	saved := a.SavedSettings()
	return saved != nil && saved.EtcdRestore != nil && *saved.EtcdRestore
}

func (a *Appliance) appliedPath() string { return filepath.Join(a.workdir(), "applied.json") }

func (a *Appliance) followedPath() string { return filepath.Join(a.workdir(), "followed") }

// Followed is the release whose upgrade of the management cluster was started on its own, or tried,
// "" before any. It is recorded before the start, so that no failure or restart tries it twice.
func (a *Appliance) Followed() string {
	raw, _ := os.ReadFile(a.followedPath())
	return strings.TrimSpace(string(raw))
}

// RecordFollowed records the release an upgrade of the management cluster is being started for.
func (a *Appliance) RecordFollowed(release string) error {
	if err := os.MkdirAll(a.workdir(), privateDir); err != nil {
		return fmt.Errorf("recording the automatic start: %w", err)
	}
	return WriteFileAtomic(a.followedPath(), []byte(release))
}

// ForgetFollowed undoes RecordFollowed for a start that was refused before anything began.
func (a *Appliance) ForgetFollowed() error { return removeFile(a.followedPath()) }

func (a *Appliance) sessionFollowedPath() string {
	return filepath.Join(a.workdir(), "followed-by-session")
}

// SessionStarts is how often a session started the upgrade to release, whose automatic run needed
// an administrator.
func (a *Appliance) SessionStarts(release string) int {
	of, n, _ := a.sessionFollowed()
	if of != release {
		return 0
	}
	return n
}

// SessionAnswered is when the job began that the last of those starts answered.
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

// RecordSessionStarts records that sessions started the upgrade to release n times, the last time in
// answer to the job begun at answered.
func (a *Appliance) RecordSessionStarts(release string, n int, answered time.Time) error {
	return WriteFileAtomic(a.sessionFollowedPath(), []byte(release+" "+strconv.Itoa(n)+" "+answered.Format(time.RFC3339Nano)))
}

// LastApplied returns what the last successful apply ran, or nil before any.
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
	raw, err := json.MarshalIndent(Applied{Release: a.Release, Versions: a.ModuleVersions(), Time: time.Now(), CredentialsExpire: credentialsExpire, SiteTrust: siteTrustDigest(s), EtcdRestore: new(s.RestoresEtcd())}, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding what the apply ran: %w", err)
	}
	if err = WriteFileAtomic(a.upgradesPendingPath(), nil); err != nil {
		return err
	}
	return WriteFileAtomic(a.appliedPath(), raw)
}

// ModuleVersions are the versions the module released with the appliance pins, by the keys of
// its tested set (versions.tf), with the charts beneath the providers (cert_manager,
// capi_operator) and Kubehenge's own chart (kubehenge).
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

// The module's versions.tf is held to tofu fmt, so its locals sit at two spaces and their entries
// at four. The images nested deeper are not versions of their own.
var (
	localBlock   = regexp.MustCompile(`^ {2}(\w+) = \{\s*$`)
	blockEntry   = regexp.MustCompile(`^ {4}(\w+)\s*=\s*"([^"]+)"`)
	chartVersion = regexp.MustCompile(`(?m)^version:\s*"?([^"\s]+)"?\s*$`)
)

// Unattended is what the appliance keeps, only when an administrator chose so, to apply the
// management cluster with nobody signed in: an API token of a Proxmox VE user of its own, as
// user@realm!name=secret, and, where the state requires a passphrase, that passphrase, which no
// derived key can stand in for (OpenTofu derives a new key for every state it writes). Both are kept
// sealed. Where the appliance keeps the state's key, the runs use that and the passphrase is empty.
type Unattended struct {
	Passphrase string
	Token      string
	By         string
	Since      time.Time
	// Narrow tells that the token's user holds the upgrader's own roles. One made before holds the
	// Administrator role on /.
	Narrow bool
	// Roles is the UpgraderRolesDigest of the roles that user was last given.
	Roles string
}

// UpgraderRolesDigest tells this release's upgrader roles from another's.
func UpgraderRolesDigest() string {
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%v", provisioner.UpgraderRoles)))
}

// ErrNotUnattended is an automatic apply asked for while the appliance keeps nothing to run it.
var ErrNotUnattended = errors.New("automatic upgrades of the management cluster are off: the appliance keeps nothing to apply it with")

// ErrUnattendedKey is what automatic upgrades keep without the key that opens it, as after the
// appliance was restored from a backup, which leaves the key out.
var ErrUnattendedKey = errors.New("automatic upgrades of the management cluster lost their key, as after a restore from a backup. Renew them on the Administration page")

// unattendedPath sits in the appliance's own directory, which only its user may read. It holds the
// passphrase and the token sealed with the key at unattendedKeyPath.
func (a *Appliance) unattendedPath() string { return filepath.Join(a.Dir, "unattended.json") }

// unattendedKeyPath is on a volume of its own that Proxmox VE's backups of the container leave
// out, so that a backup, which holds the state, never holds what opens it as well.
func (a *Appliance) unattendedKeyPath() string { return filepath.Join(a.KeyDir, "unattended.key") }

// unattendedFile is what the appliance keeps on disk: who switched automatic upgrades on, when, and
// the Proxmox VE user the runs act as, in the open. The passphrase and token are sealed.
type unattendedFile struct {
	By     string    `json:"by"`
	Since  time.Time `json:"since"`
	User   string    `json:"user"`
	Narrow bool      `json:"narrow,omitempty"`
	Roles  string    `json:"roles,omitempty"`
	Sealed []byte    `json:"sealed"`
}

// unattendedSecrets is what is sealed.
type unattendedSecrets struct {
	Passphrase string `json:"passphrase"`
	Token      string `json:"token"`
}

// unattendedSealing binds a sealed value to its use, so that no other sealed value opens as it.
var unattendedSealing = []byte("kubehenge unattended upgrades")

// sealKeySize is AES-256's key size.
const sealKeySize = seal.KeySize

// KeepUnattended keeps what an unattended apply needs, sealed with a new key. The caller has
// checked the passphrase against the state (CheckPassphrase) and made the token. The passphrase is
// kept only where the state requires one: otherwise the state's kept key is the one copy.
func (a *Appliance) KeepUnattended(u Unattended) error { //nolint:gocritic // a copy, as the passphrase is dropped from it
	if !a.PassphraseRequired() {
		u.Passphrase = ""
	} else if err := ValidPassphrase(u.Passphrase); err != nil {
		return err
	}
	return a.sealUnattended(&u)
}

// sealUnattended seals and keeps u as it is.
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

// ForgetUnattended deletes what KeepUnattended kept, and its key. Nothing kept is no error.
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

// unseal opens what was sealed for one use. Whatever fails means the key no longer opens it.
func unseal(key, sealed, use []byte) ([]byte, error) {
	plain, err := seal.Open(key, sealed, use)
	if err != nil {
		return nil, ErrUnattendedKey
	}
	return plain, nil
}

// UnattendedInfo is what may be shown of what KeepUnattended kept: who chose it and when, and the
// Proxmox VE user the runs act as. It never shows the secrets.
type UnattendedInfo struct {
	By    string
	Since time.Time
	User  string
	// KeyLost tells that the key no longer opens what was kept. A restored backup has the sealed
	// file but not the key volume, which backups leave out.
	KeyLost bool
	Narrow  bool
	Roles   string
}

// UnattendedOn returns what may be shown of what the appliance keeps for unattended applies, or
// nil while it keeps nothing.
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

// unattended opens what KeepUnattended kept.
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

// unattendedRunLimit stops a hung automatic run. The token never expires, so the limit follows the
// run's own longest timeouts, about 130 minutes in all (the Talos update 40, the read 15, five Helm
// releases of 15 each), twice over.
const unattendedRunLimit = 4 * time.Hour

// ApplyUnattended starts applying the saved settings again with what KeepUnattended kept, as an
// automatic run, and returns at once. It fails with ErrNotUnattended while nothing is kept. What
// keeps the run from going ahead once it has started fails it, so that its record says why. ready
// is called as for Apply.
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
		// Inside the run, so that a kept passphrase that no longer opens the state leaves a failed run.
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

// UnattendedToken returns the API token automatic upgrades keep, as user@realm!name=secret.
func (a *Appliance) UnattendedToken() (string, error) {
	u, err := a.unattended()
	if err != nil {
		return "", err
	}
	return u.Token, nil
}

// UnattendedPassphrase returns the passphrase automatic upgrades keep, empty where none is required.
func (a *Appliance) UnattendedPassphrase() (string, error) {
	u, err := a.unattended()
	if err != nil {
		return "", err
	}
	return u.Passphrase, nil
}

// MarkUnattendedNarrow records that the kept token's user holds the upgrader's own roles now.
func (a *Appliance) MarkUnattendedNarrow() error {
	u, err := a.unattended()
	if err != nil {
		return err
	}
	u.Narrow, u.Roles = true, UpgraderRolesDigest()
	return a.KeepUnattended(*u)
}

// ReplaceUnattendedToken keeps what automatic upgrades keep again with token, the passphrase and who
// chose them as they were.
func (a *Appliance) ReplaceUnattendedToken(token string) error {
	u, err := a.unattended()
	if err != nil {
		return err
	}
	u.Token = token
	return a.KeepUnattended(*u)
}

// ForgetUnattendedPassphrase keeps what automatic upgrades keep again without the passphrase, the
// first step of switching them off. Nothing kept, or nothing that still opens, stays as it is.
func (a *Appliance) ForgetUnattendedPassphrase() error {
	u, err := a.unattended()
	if err != nil || u.Passphrase == "" {
		return nil //nolint:nilerr // nothing to forget
	}
	u.Passphrase = ""
	return a.sealUnattended(u)
}

// UnattendedChoice is what an administrator chose for automatic upgrades of the management
// cluster, and why the last try to switch them on failed. They are on unless switched off.
type UnattendedChoice struct {
	Off bool `json:"off,omitempty"`
	// Failed says why the last apply could not switch them on, which the next apply tries again.
	Failed string `json:"failed,omitempty"`
}

func (a *Appliance) unattendedChoicePath() string {
	return filepath.Join(a.Dir, "unattended-choice.json")
}

// UnattendedChoice returns what was chosen, on when nothing was.
func (a *Appliance) UnattendedChoice() UnattendedChoice {
	var c UnattendedChoice
	raw, err := os.ReadFile(a.unattendedChoicePath())
	if err == nil {
		_ = json.Unmarshal(raw, &c)
	}
	return c
}

// ChooseUnattended records the choice.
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

// accessFrozen marks a run whose token may change no Proxmox VE user, group, role, ACL, token or
// pool, as the upgrader's token cannot.
type accessFrozen struct{}

// frozenFor marks ctx accessFrozen for a token made with the upgrader's roles. One made before,
// with Administrator on /, may still change them. Changed roles are given with an administrator's
// session, so a user with another release's roles is refused before the run needs them.
func frozenFor(ctx context.Context, u *Unattended) (context.Context, error) {
	switch {
	case !u.Narrow:
		return ctx, nil
	case u.Roles != UpgraderRolesDigest():
		return ctx, ErrNeedsAdministrator
	}
	return context.WithValue(ctx, accessFrozen{}, true), nil
}

// ErrNeedsAdministrator is an automatic run whose release changes what only an administrator may.
var ErrNeedsAdministrator = errors.New("this upgrade changes Proxmox VE users, roles or ACLs, so it needs an administrator: Upgrade… on the Administration page runs it with your session")

// accessTypes are the module's resources only an administrator may change.
var accessTypes = []string{
	"proxmox_virtual_environment_user", "proxmox_virtual_environment_group", "proxmox_virtual_environment_role",
	"proxmox_acl", "proxmox_user_token", "proxmox_virtual_environment_pool",
}

// resourceChange is one resource's planned change in tofu show -json.
type resourceChange struct {
	Address string         `json:"address"`
	Type    string         `json:"type"`
	Change  plannedActions `json:"change"`
}

type plannedActions struct {
	Actions []string `json:"actions"`
}

// newAccess gives a -target for each of accessTypes the plan creates.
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

// changesAccess tells whether a plan, as tofu show -json gives it, changes one of accessTypes.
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
