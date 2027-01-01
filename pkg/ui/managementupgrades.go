package ui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/notify"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/release"
)

// The Proxmox VE user automatic upgrades of the management cluster act as. Its roles let it change
// the management cluster's VMs and read the rest (provisioner.UpgraderRoles). It is in the group of
// the module's token users (management-cluster/proxmox.tf, tokens), so that it reads their tokens
// and revokes its own.
const (
	upgraderUser      = "kubehenge-upgrader@pve"
	upgraderTokenName = "apply"
	upgraderComment   = "Kubehenge's appliance: upgrades the management cluster after each Kubehenge upgrade"
	upgraderGroup     = "kubehenge-tokens"
)

// Upgraders make, narrow and delete the Proxmox VE user automatic upgrades act as.
type Upgraders interface {
	CheckAccessControl(ctx context.Context, t *pve.Ticket) error
	OldAccessControl(ctx context.Context, t *pve.Ticket) []string
	CreateUpgrader(ctx context.Context, t *pve.Ticket, u *pve.Upgrader) (string, error)
	ReplaceUpgraderToken(ctx context.Context, t *pve.Ticket, u *pve.Upgrader) (string, error)
	ListTokens(ctx context.Context, t *pve.Ticket, userid string) ([]pve.APIToken, error)
	DeleteToken(ctx context.Context, t *pve.Ticket, userid, name string) error
	GrantUpgrader(ctx context.Context, t *pve.Ticket, u *pve.Upgrader) error
	RevokeToken(ctx context.Context, token string) error
	DeleteUser(ctx context.Context, t *pve.Ticket, userid string) error
	DeleteRoles(ctx context.Context, t *pve.Ticket, ids []string) error
}

// upgraderOf is the upgrader for the management cluster the settings describe.
func upgraderOf(s *appliance.Settings) *pve.Upgrader {
	network := "/sdn/zones/localnetwork/" + s.Bridge
	if zone, vnet, ok := strings.Cut(s.Bridge, "/"); ok {
		network = "/sdn/zones/" + zone + "/" + vnet
	}
	places := &provisioner.UpgraderPlaces{
		ManagementPool: managementPool, VMDatastore: s.VMDatastore, ImageDatastore: s.ImageDatastore,
		Network: network, TokenGroup: upgraderGroup, Nodes: s.Nodes,
	}
	grants := provisioner.UpgraderGrants(places)
	u := &pve.Upgrader{User: upgraderUser, Token: upgraderTokenName, Comment: upgraderComment, Group: upgraderGroup, Roles: provisioner.UpgraderRoles}
	for _, g := range grants {
		u.Grants = append(u.Grants, pve.Grant{Path: g.Path, Role: g.Role, Propagate: g.Propagate})
	}
	return u
}

// managementUpgrade tells whether the management cluster runs what an older release of the
// appliance applied, and what applying this one changes.
type managementUpgrade struct {
	// Applied is the release that last applied the management cluster, Carried the appliance's own.
	Applied string `json:"applied"`
	Carried string `json:"carried"`
	Behind  bool   `json:"behind"`
	// Changes are the components whose versions applying this release changes, in the order the
	// module lists them. A side the record does not know is left out.
	Changes []versionChange `json:"changes,omitempty"`
}

type versionChange struct {
	Component string `json:"component"`
	From      string `json:"from,omitempty"`
	To        string `json:"to,omitempty"`
}

// componentOrder is how the module's tested set lists its components, the management cluster's
// own first.
var componentOrder = []string{
	"talos", "kubernetes", "cluster_api", "capmox", "rke2", "k3s", "ipam_in_cluster", "helm_addon",
	"talos_bootstrap", "talos_control_plane", "cert_manager", "capi_operator", "kubehenge",
}

// managementUpgrade is nil until an apply of a release that records itself has succeeded.
func (s *Server) managementUpgrade() *managementUpgrade {
	a := s.Appliance
	last := a.LastApplied()
	if last == nil || !a.Ready() {
		return nil
	}
	v := &managementUpgrade{Applied: last.Release, Carried: a.Release, Behind: newerRelease(last.Release, a.Release)}
	if v.Behind {
		v.Changes = versionChanges(last.Versions, a.ModuleVersions())
	}
	return v
}

// newerRelease tells whether carried is a later release than applied. A build that is no release,
// such as dev, is never.
func newerRelease(applied, carried string) bool {
	was, err := release.ParseVersion(applied)
	if err != nil {
		return false
	}
	now, err := release.ParseVersion(carried)
	return err == nil && was.Less(now)
}

func versionChanges(from, to map[string]string) []versionChange {
	keys := slices.Clone(componentOrder)
	var others []string
	for _, m := range []map[string]string{from, to} {
		for k := range m {
			if !slices.Contains(keys, k) && !slices.Contains(others, k) {
				others = append(others, k)
			}
		}
	}
	slices.Sort(others)
	var out []versionChange
	for _, k := range append(keys, others...) {
		if f, t := from[k], to[k]; f != t {
			out = append(out, versionChange{Component: k, From: f, To: t})
		}
	}
	return out
}

// managementAutomatic is whether the appliance applies the management cluster on its own after
// upgrading itself, never with the secrets it keeps for that.
type managementAutomatic struct {
	// Possible tells that there is a management cluster to upgrade.
	Possible bool       `json:"possible"`
	On       bool       `json:"on"`
	By       string     `json:"by,omitempty"`
	Since    *time.Time `json:"since,omitempty"`
	// User is the Proxmox VE user the runs act as.
	User string `json:"user"`
	// KeyLost tells that the runs cannot open what was kept, as after a restore, until renewed.
	KeyLost bool `json:"keyLost,omitempty"`
	// Refused tells that Proxmox VE no longer takes the kept token, as after an administrator deleted
	// or disabled it. Switching on again makes a new one.
	Refused bool `json:"refused,omitempty"`
	// Failed says why the last apply could not switch them on.
	Failed string `json:"failed,omitempty"`
	// Waiting says why a due run has not started: a management node does not answer.
	Waiting string `json:"waiting,omitempty"`
	// ImageStorage is the storage whose files the user may delete, beyond the management cluster's
	// own VMs.
	ImageStorage string `json:"imageStorage,omitempty"`
	// TokenBlocked says why the token cannot be replaced now, while an apply or upgrade may use it.
	TokenBlocked string `json:"tokenBlocked,omitempty"`
	// Left names the token a renewal left in Proxmox VE, which may be another appliance's.
	Left string `json:"left,omitempty"`
}

func (s *Server) managementAutomatic(ctx context.Context) *managementAutomatic {
	a := s.Appliance
	if a == nil {
		return nil
	}
	v := &managementAutomatic{Possible: a.Ready(), User: upgraderUser, Failed: a.UnattendedChoice().Failed}
	if saved := a.SavedSettings(); saved != nil {
		v.ImageStorage = saved.ImageDatastore
	}
	if kept := a.UnattendedOn(); kept != nil && !a.UnattendedChoice().Off {
		s.showKept(ctx, v, kept)
	}
	return v
}

// showKept fills in what the setting says of the automatic upgrades that are on.
func (s *Server) showKept(ctx context.Context, v *managementAutomatic, kept *appliance.UnattendedInfo) {
	a := s.Appliance
	v.On, v.By, v.Since, v.User, v.KeyLost = true, kept.By, &kept.Since, kept.User, kept.KeyLost
	if !kept.KeyLost {
		v.Failed = ""
	}
	if err := a.Idle(); err != nil {
		v.TokenBlocked = err.Error()
	} else {
		v.TokenBlocked = a.Holding()
	}
	if s.upgraderTokenRefused(ctx, false) {
		v.Refused, v.Failed = true, upgraderTokenState().Message()
	}
	if w, mu := s.upgradeWait.Load(), s.managementUpgrade(); w != nil && mu != nil && mu.Behind {
		v.Waiting = w.nodes
	}
}

// upgraderTokenState is the failed test of the kept token, worded as Health words the other tokens.
func upgraderTokenState() *provisioner.TokenState {
	return &provisioner.TokenState{Name: "Automatic upgrades", Problem: provisioner.TokenRefused, Error: pve.ErrAuthentication.Error()}
}

// upgraderTokenRefused tells whether Proxmox VE refuses the token automatic upgrades keep. Any
// other failure, or a token that cannot be opened, is no refusal, so that nothing is replaced for
// a network fault. A read is kept for the interval the controller tests its tokens at, unless fresh.
func (s *Server) upgraderTokenRefused(ctx context.Context, fresh bool) bool { //nolint:revive // flag-parameter: fresh is when the answer is wanted, not a mode
	a := s.Appliance
	if a == nil || s.Accounts == nil || a.UnattendedOn() == nil {
		return false
	}
	token, err := a.UnattendedToken()
	if err != nil {
		return false
	}
	ask := func(ctx context.Context) bool {
		_, askErr := s.Accounts.TokenUser(ctx, token)
		return errors.Is(askErr, pve.ErrAuthentication)
	}
	if fresh {
		return ask(ctx)
	}
	refused, err := s.upgraderToken.get(ctx, token, provisioner.TokenCheckInterval, s.now, ask)
	return err == nil && refused
}

// switchOnUpgrades makes the user automatic upgrades act as, with the administrator's session, and
// keeps a token of this appliance's own, and the passphrase where the state requires one. It does
// nothing before every node of Proxmox VE has a libpve-access-control that keeps a group's
// user-modifiers from making tokens that act as its members. A user kept already is given the
// upgrader's grants alone, as one made with Administrator on / needs. One that is gone is made anew.
// A lost key gets a new token and leaves the grants, which this state may be too old to know. Any
// other failure leaves the user and its tokens as they are.
func (s *Server) switchOnUpgrades(ctx context.Context, t *pve.Ticket, passphrase string) error {
	a := s.Appliance
	saved := a.SavedSettings()
	if saved == nil {
		return errors.New("no management cluster to upgrade yet")
	}
	if err := s.Accounts.CheckAccessControl(ctx, t); err != nil {
		return fmt.Errorf("checking the access control package: %w", err)
	}
	spec := upgraderOf(saved)
	if kept := a.UnattendedOn(); kept != nil && !kept.KeyLost && !s.upgraderTokenRefused(ctx, true) {
		err := s.Accounts.GrantUpgrader(ctx, t, spec)
		switch {
		case err == nil:
			return s.markNarrow(kept)
		case !pve.IsNoSuchUser(err):
			return fmt.Errorf("giving %s its grants: %w", upgraderUser, err)
		}
		s.Log.WarnContext(ctx, "the automatic upgrades' Proxmox VE user is gone and is made anew", "error", err)
	}
	return s.keepNewToken(ctx, t, spec, passphrase)
}

// keepNewToken makes a token of this appliance's own, keeps it, and only then deletes its old ones.
func (s *Server) keepNewToken(ctx context.Context, t *pve.Ticket, spec *pve.Upgrader, passphrase string) error {
	a := s.Appliance
	own := s.ownTokens(ctx, t)
	listed, err := s.Accounts.ListTokens(ctx, t, upgraderUser)
	there := err == nil
	if err != nil && !pve.IsNoSuchUser(err) {
		return fmt.Errorf("listing the tokens of %s: %w", upgraderUser, err)
	}
	spec.Token = own.name
	if slices.ContainsFunc(listed, func(l pve.APIToken) bool { return l.Name == spec.Token }) {
		spec.Token += "-2"
	}
	mint, narrow, roles := s.Accounts.CreateUpgrader, true, appliance.UpgraderRolesDigest()
	if there {
		if err = s.dropToken(ctx, t, upgraderUser, spec.Token); err != nil {
			return err
		}
		if kept := a.UnattendedOn(); kept != nil && kept.KeyLost {
			mint, narrow, roles = s.Accounts.ReplaceUpgraderToken, kept.Narrow, kept.Roles
		}
	}
	token, err := mint(ctx, t, spec)
	if err != nil {
		return fmt.Errorf("making %s: %w", upgraderUser, err)
	}
	err = a.KeepUnattended(appliance.Unattended{Passphrase: passphrase, Token: token, By: t.Username, Since: s.now(), Narrow: narrow, Roles: roles})
	switch {
	case err != nil && there:
		return errors.Join(err, s.Accounts.DeleteToken(ctx, t, upgraderUser, spec.Token))
	case err != nil:
		return errors.Join(err, s.Accounts.DeleteUser(ctx, t, upgraderUser))
	}
	s.dropOwnTokens(ctx, t, listed, own, spec.Token)
	return nil
}

// dropOwnTokens deletes this appliance's tokens among listed, but for the one kept. A failure
// leaves an unused token behind, so it is only logged.
func (s *Server) dropOwnTokens(ctx context.Context, t *pve.Ticket, listed []pve.APIToken, own ownTokenNames, kept string) {
	for _, l := range listed {
		if l.Name == kept || !own.has(l.Name) {
			continue
		}
		if err := s.Accounts.DeleteToken(ctx, t, upgraderUser, l.Name); err != nil {
			s.Log.ErrorContext(ctx, "deleting the automatic upgrades' old token", "token", l.Name, "error", err)
		}
	}
}

// ownTokenNames are the upgrader's tokens that are this appliance's: those named after its
// container, and the one of older releases where it sits in the container it was installed in.
type ownTokenNames struct {
	name    string
	inPlace bool
}

func (o ownTokenNames) has(token string) bool {
	return token == o.name || token == o.name+"-2" || o.inPlace && (token == upgraderTokenName || token == upgraderTokenName+"-2")
}

// ownTokens names this appliance's tokens. Where its container cannot be told from another, as
// beside a copy with its MAC address, the name is a new one, so that no other's token is touched.
func (s *Server) ownTokens(ctx context.Context, t *pve.Ticket) ownTokenNames {
	if len(s.ApplianceMACs) > 0 {
		id, _, err := s.Accounts.ApplianceID(ctx, t, s.ApplianceVMID, s.ApplianceMACs)
		if err == nil {
			return ownTokenNames{name: upgraderTokenName + "-" + strconv.Itoa(id), inPlace: id == s.ApplianceVMID}
		}
		s.Log.WarnContext(ctx, "telling the appliance's container apart", "error", err)
	}
	return ownTokenNames{name: upgraderTokenName + "-" + strconv.FormatInt(s.now().UnixNano(), 36)}
}

// markNarrow records that the kept user holds the upgrader's grants alone.
func (s *Server) markNarrow(kept *appliance.UnattendedInfo) error {
	if kept.Narrow && kept.Roles == appliance.UpgraderRolesDigest() {
		return nil
	}
	if err := s.Appliance.MarkUnattendedNarrow(); err != nil {
		return fmt.Errorf("recording the narrowed upgrader: %w", err)
	}
	return nil
}

// upgradesAfterApply switches automatic upgrades on after a successful apply with an
// administrator's session, with what the apply had, unless an administrator switched them off. A
// failure leaves the apply as it is, shows on the setting, and the next apply tries again.
func (s *Server) upgradesAfterApply(ctx context.Context, t *pve.Ticket, passphrase string) {
	a := s.Appliance
	c := a.UnattendedChoice()
	if c.Off || s.Upgrades == nil {
		return
	}
	c.Failed = ""
	if err := s.switchOnUpgrades(ctx, t, passphrase); err != nil {
		s.Log.ErrorContext(ctx, "switching automatic upgrades of the management cluster on", "error", err)
		c.Failed = fmt.Sprintf("Off: %s could not be made (%v). Apply again as a Proxmox VE administrator.", upgraderUser, err)
		if errors.Is(err, pve.ErrAccessControlOld) {
			c.Failed = fmt.Sprintf("Off: %v. Then apply again.", errors.Unwrap(err))
		}
	}
	if err := a.ChooseUnattended(c); err != nil {
		s.Log.ErrorContext(ctx, "recording automatic upgrades of the management cluster", "error", err)
	}
}

// keepUnattended switches automatic upgrades of the management cluster on, or renews them after a
// restore lost their key. A passphrase is asked for only where the state requires one.
func (s *Server) keepUnattended(w http.ResponseWriter, r *http.Request, u user) {
	a, up := s.Appliance, s.Upgrades
	if a == nil || up == nil {
		writeError(w, http.StatusNotFound, "Automatic upgrades run only on the appliance.")
		return
	}
	var req struct {
		Passphrase string `json:"passphrase"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	if !a.Ready() {
		writeError(w, http.StatusConflict, "no management cluster to upgrade yet")
		return
	}
	if a.PassphraseRequired() {
		done, wait := s.limiter.reserve(passphraseCount(u))
		if wait > 0 {
			tooMany(w, passphrasesWrong, wait)
			return
		}
		err := a.CheckPassphrase(r.Context(), req.Passphrase)
		done(errors.Is(err, appliance.ErrPassphrase), err == nil)
		switch {
		case errors.Is(err, appliance.ErrPassphrase):
			writeError(w, http.StatusForbidden, err.Error())
			return
		case errors.Is(err, appliance.ErrBusy):
			writeError(w, http.StatusConflict, err.Error())
			return
		case err != nil:
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
	}
	// A request of the same session may be renewing a lost token.
	s.finishMu.Lock()
	defer s.finishMu.Unlock()
	if err := s.switchOnUpgrades(r.Context(), u.ticket, req.Passphrase); err != nil {
		s.proxmoxChangeError(w, r, err)
		return
	}
	if err := a.ChooseUnattended(appliance.UnattendedChoice{}); err != nil {
		s.Log.ErrorContext(r.Context(), "recording automatic upgrades of the management cluster", "error", err)
		writeError(w, http.StatusInternalServerError, "automatic upgrades could not be switched on")
		return
	}
	s.Log.InfoContext(r.Context(), "automatic upgrades of the management cluster switched on", "user", u.ticket.Username, "proxmoxUser", upgraderUser)
	up.wake()
	writeJSON(w, http.StatusOK, s.managementAutomatic(r.Context()))
}

// replaceUnattendedToken replaces the token automatic upgrades act with, without switching them
// off: the new token is made beside the old one and checked, then kept, and only then is the old one
// deleted. A failure before the keeping leaves the old token in use. It is refused while an apply or
// upgrade runs, which may use the old token, and the lock keeps one from starting meanwhile.
func (s *Server) replaceUnattendedToken(w http.ResponseWriter, r *http.Request, u user) {
	a, up := s.Appliance, s.Upgrades
	if a == nil || up == nil {
		writeError(w, http.StatusNotFound, "Automatic upgrades run only on the appliance.")
		return
	}
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	saved, kept := a.SavedSettings(), a.UnattendedOn()
	if saved == nil || kept == nil || kept.KeyLost || a.UnattendedChoice().Off {
		writeError(w, http.StatusConflict, "automatic upgrades are not on, or lost their key. Switch them on first")
		return
	}
	// The follow-up of an interrupted apply may switch automatic upgrades on with a token of its own.
	s.finishMu.Lock()
	defer s.finishMu.Unlock()
	unlock, err := appliance.LockJobs(a.Dir)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	defer unlock()
	old, err := a.UnattendedToken()
	if err != nil {
		s.Log.ErrorContext(r.Context(), "opening the automatic upgrades' token", "error", err)
		writeError(w, http.StatusInternalServerError, "the automatic upgrades' token could not be opened")
		return
	}
	id, _, _ := strings.Cut(old, "=")
	user, oldName, _ := strings.Cut(id, "!")
	spec := upgraderOf(saved)
	own := s.ownTokens(r.Context(), u.ticket)
	spec.Token = own.name
	if oldName == spec.Token {
		spec.Token += "-2"
	}
	// A token of the new name left by an earlier replacement is unused, since the kept one has another name.
	if err = s.dropToken(r.Context(), u.ticket, user, spec.Token); err != nil {
		s.proxmoxChangeError(w, r, err)
		return
	}
	token, err := s.Accounts.ReplaceUpgraderToken(r.Context(), u.ticket, spec)
	if err != nil {
		s.proxmoxChangeError(w, r, err)
		return
	}
	if err := a.ReplaceUnattendedToken(token); err != nil {
		s.Log.ErrorContext(r.Context(), "keeping the automatic upgrades' new token", "error", err)
		if delErr := s.Accounts.DeleteToken(r.Context(), u.ticket, user, spec.Token); delErr != nil {
			s.Log.ErrorContext(r.Context(), "deleting the automatic upgrades' unused token", "error", delErr)
		}
		writeError(w, http.StatusInternalServerError, "the new token could not be kept. The old one is still in use")
		return
	}
	s.Log.InfoContext(r.Context(), "automatic upgrades of the management cluster have a new token", "user", u.ticket.Username, "proxmoxUser", upgraderUser)
	s.answerReplaced(w, r, u.ticket, own, user, oldName)
}

// answerReplaced deletes the replaced token where it is this appliance's, and names it where not.
func (s *Server) answerReplaced(w http.ResponseWriter, r *http.Request, t *pve.Ticket, own ownTokenNames, user, old string) {
	left := ""
	if !own.has(old) {
		left = user + "!" + old
	} else if err := s.Accounts.DeleteToken(r.Context(), t, user, old); err != nil {
		s.Log.ErrorContext(r.Context(), "deleting the automatic upgrades' old token", "error", err)
		writeError(w, http.StatusBadGateway, "automatic upgrades use the new token. The old token "+old+" of "+user+" is left. Delete it in Proxmox VE: "+err.Error())
		return
	}
	v := s.managementAutomatic(r.Context())
	v.Left = left
	writeJSON(w, http.StatusOK, v)
}

// forgetUnattended switches automatic upgrades of the management cluster off for good: the choice
// is recorded first, so that no apply switches them on again and a crash midway is finished by the
// next minute's check (finishSwitchOff).
func (s *Server) forgetUnattended(w http.ResponseWriter, r *http.Request, u user) {
	a, up := s.Appliance, s.Upgrades
	if a == nil || up == nil {
		writeError(w, http.StatusNotFound, "Automatic upgrades run only on the appliance.")
		return
	}
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	// A renewal under way would keep a new token after this.
	s.finishMu.Lock()
	defer s.finishMu.Unlock()
	if err := a.ChooseUnattended(appliance.UnattendedChoice{Off: true}); err != nil {
		s.Log.ErrorContext(r.Context(), "switching automatic upgrades of the management cluster off", "error", err)
		writeError(w, http.StatusInternalServerError, "automatic upgrades could not be switched off")
		return
	}
	s.Log.WarnContext(r.Context(), "automatic upgrades of the management cluster switched off", "user", u.ticket.Username)
	up.wake()
	err := s.forgetUpgrader(r.Context(), u.ticket)
	var left *upgraderLeftError
	switch {
	case errors.As(err, &left):
		s.Log.ErrorContext(r.Context(), "deleting what the automatic upgrades left in Proxmox VE", "error", err)
		writeError(w, http.StatusBadGateway, "automatic upgrades are off, but "+left.what()+" left. Delete them in Proxmox VE: "+left.Error())
		return
	case err != nil:
		s.Log.ErrorContext(r.Context(), "revoking the automatic upgrades' token", "error", err)
		writeError(w, http.StatusBadGateway, "automatic upgrades are off. Their token is revoked within a minute: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.managementAutomatic(r.Context()))
}

// upgraderLeftError is a switch-off that left the upgrader's user, its roles or both, without its
// token.
type upgraderLeftError struct{ userErr, rolesErr error }

// upgraderRoleNames are the roles of the upgrader, sorted.
func upgraderRoleNames() []string { return slices.Sorted(maps.Keys(provisioner.UpgraderRoles)) }

func (e *upgraderLeftError) Error() string {
	var parts []string
	if e.userErr != nil {
		parts = append(parts, "deleting the user "+upgraderUser+": "+e.userErr.Error())
	}
	if e.rolesErr != nil {
		parts = append(parts, "deleting the roles: "+e.rolesErr.Error())
	}
	return strings.Join(parts, "; ")
}

func (e *upgraderLeftError) Unwrap() []error { return []error{e.userErr, e.rolesErr} }

// what names what is left, in the words of a sentence that continues with "left".
func (e *upgraderLeftError) what() string {
	roles := "the roles " + strings.Join(upgraderRoleNames(), ", ") + " are"
	switch {
	case e.userErr == nil:
		return roles
	case e.rolesErr == nil:
		return "user " + upgraderUser + " is"
	}
	return "user " + upgraderUser + " and " + roles
}

// forgetUpgrader deletes what automatic upgrades keep and what they act as: the passphrase, then
// the token in Proxmox VE, then the key and the sealed token. The key goes after the token, so that a
// crash at any step leaves the token revocable with itself. The session, when there is one,
// deletes the user with its token. Otherwise, or when it may not, the token revokes itself.
func (s *Server) forgetUpgrader(ctx context.Context, t *pve.Ticket) error {
	a := s.Appliance
	if err := a.ForgetUnattendedPassphrase(); err != nil {
		return fmt.Errorf("deleting the kept passphrase: %w", err)
	}
	var userErr error
	if t != nil {
		userErr = s.Accounts.DeleteUser(ctx, t, upgraderUser)
	}
	if t == nil || userErr != nil {
		token, err := a.UnattendedToken()
		switch {
		case err == nil:
			if revokeErr := s.Accounts.RevokeToken(ctx, token); revokeErr != nil {
				return errors.Join(userErr, revokeErr)
			}
		// A token whose key is gone opens for no one.
		case !errors.Is(err, appliance.ErrNotUnattended) && !errors.Is(err, appliance.ErrUnattendedKey):
			return fmt.Errorf("opening the kept token: %w", err)
		}
	}
	if err := a.ForgetUnattended(); err != nil {
		return fmt.Errorf("deleting the kept token and its key: %w", err)
	}
	if userErr != nil {
		return &upgraderLeftError{userErr: userErr}
	}
	if t != nil {
		if err := s.Accounts.DeleteRoles(ctx, t, upgraderRoleNames()); err != nil {
			return &upgraderLeftError{rolesErr: err}
		}
	}
	return nil
}

// finishSwitchOff ends a switch-off that a crash cut short: the token revokes itself.
func (s *Server) finishSwitchOff(ctx context.Context) {
	a := s.Appliance
	if !a.UnattendedChoice().Off || a.UnattendedOn() == nil {
		return
	}
	if err := s.forgetUpgrader(ctx, nil); err != nil {
		s.Log.ErrorContext(ctx, "finishing switching automatic upgrades of the management cluster off", "error", err)
		return
	}
	s.Log.InfoContext(ctx, "automatic upgrades of the management cluster: their token is revoked, and user "+upgraderUser+" and the roles "+strings.Join(upgraderRoleNames(), ", ")+" are left")
}

// narrowUpgrader moves a user made with Administrator on / to the upgrader's grants alone, with its
// own token, once an automatic run with it has applied the release that brings them.
func (s *Server) narrowUpgrader(ctx context.Context) {
	a := s.Appliance
	kept, saved := a.UnattendedOn(), a.SavedSettings()
	if kept == nil || kept.Narrow || saved == nil {
		return
	}
	token, err := a.UnattendedToken()
	if err == nil {
		id, _, _ := strings.Cut(token, "=")
		err = s.Accounts.GrantUpgrader(ctx, &pve.Ticket{Username: id, Token: token}, upgraderOf(saved))
	}
	if err == nil {
		err = a.MarkUnattendedNarrow()
	}
	if err != nil {
		s.Log.ErrorContext(ctx, "moving the automatic upgrades' Proxmox VE user to its own roles", "error", err)
	}
}

// proxmoxChangeError answers a change Proxmox VE refused with what it said.
func (s *Server) proxmoxChangeError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, pve.ErrAuthentication) || errors.Is(err, pve.ErrForbidden) {
		s.proxmoxError(w, r, err)
		return
	}
	s.Log.ErrorContext(r.Context(), "proxmox VE refused a change", "error", err)
	writeError(w, http.StatusBadGateway, "Proxmox VE: "+err.Error())
}

// dropUpgrader is part of removing the management cluster: automatic upgrades go with it, the
// Proxmox VE user included, whether or not they were on.
func (s *Server) dropUpgrader(ctx context.Context, t *pve.Ticket, j *appliance.Job) error {
	a := s.Appliance
	if a.UnattendedOn() != nil {
		j.Add("Switching automatic upgrades off")
	}
	if err := s.forgetUpgrader(ctx, t); err != nil {
		return fmt.Errorf("switching automatic upgrades off: %w", err)
	}
	return nil
}

// managementNodesWait says why the management cluster's nodes are not all ready for an upgrade
// that reboots them one by one, or is "" when they are. The module's reboots check no etcd quorum.
func (s *Server) managementNodesWait() string {
	kube := s.currentKube()
	if kube == nil {
		return "Waits until the management cluster answers."
	}
	ctx, cancel := context.WithTimeout(context.Background(), managementHealthTimeout)
	defer cancel()
	set, err := provisioner.ManagementEtcd(ctx, kube, nil)
	if err != nil || len(set.Members) == 0 {
		s.Log.Warn("reading the management cluster's nodes before its automatic upgrade", "error", err)
		return "Waits until the management cluster answers."
	}
	var down []string
	for _, m := range set.Members {
		if !m.Healthy {
			down = append(down, m.Machine)
		}
	}
	if len(down) == 0 {
		if err := s.Appliance.ForgetRemaking(); err != nil {
			s.Log.Warn("forgetting the management nodes made again", "error", err)
		}
		return ""
	}
	if s.makesAgain(ctx, set) {
		return ""
	}
	verb := " does not."
	if len(down) > 1 {
		verb = " do not."
	}
	wait := "Waits until every management node answers: " + strings.Join(down, ", ") + verb
	if s.newWait(wait) {
		s.Log.Warn("automatic management-cluster upgrade waits for its nodes", "nodes", down)
	}
	return wait
}

// makesAgain tells whether the upgrade makes every node that is down again first.
func (s *Server) makesAgain(ctx context.Context, set provisioner.EtcdSet) bool {
	token, err := s.Appliance.UnattendedToken()
	if err != nil {
		return false
	}
	user, _, _ := strings.Cut(token, "!")
	ticket := &pve.Ticket{Username: user, Token: token}
	vms, err := s.Accounts.PoolMembers(ctx, ticket, managementPool)
	if err != nil {
		s.Log.Warn("reading the management VMs before the automatic upgrade", "error", err)
	}
	hosts, err := s.Accounts.ClusterMembers(ctx, ticket)
	if err != nil {
		s.Log.Warn("reading the Proxmox VE cluster's nodes before the automatic upgrade", "error", err)
	}
	return len(appliance.LostNodes(set, vms, hosts, s.Appliance.Remaking())) > 0
}

// waitForManagementUpgrade records and tells whether busy clusters or the management nodes hold the
// automatic upgrade back. A wait is not a try: the release stays due and the next minute looks again.
func (s *Server) waitForManagementUpgrade() bool {
	if busy := s.busyClusters(context.Background()); len(busy) > 0 {
		if names := strings.Join(busy, ", "); s.newWait("busy: " + names) {
			s.Log.Info("automatic management-cluster upgrade waits for busy clusters", "clusters", names)
		}
		s.upgradeWait.Store(&upgradeWait{clusters: busy, at: s.now()})
		return true
	}
	if wait := s.managementNodesWait(); wait != "" {
		s.upgradeWait.Store(&upgradeWait{nodes: wait, at: s.now()})
		return true
	}
	s.waitLogged.Store(nil)
	return false
}

// newWait tells whether the upgrade waits for another reason than the one logged last.
func (s *Server) newWait(reason string) bool {
	last := s.waitLogged.Swap(&reason)
	return last == nil || *last != reason
}

// applyDueManagement starts an automatic apply of the management cluster when it is due: switched
// on, behind the appliance's release, never beside another job or an upgrade of the appliance asked
// for or at work, and while every management node answers. The first for a release starts at once, later ones in the upgrade hour,
// once a day. A run that fails is tried again the next day, not before.
func (s *Server) applyDueManagement() {
	a, up := s.Appliance, s.Upgrades
	if a == nil || up == nil {
		return
	}
	s.finishSwitchOff(context.Background())
	s.upgradeWait.Store(nil)
	if kept := a.UnattendedOn(); kept == nil || kept.KeyLost || a.UnattendedChoice().Off {
		return
	}
	mu := s.managementUpgrade()
	first := a.Followed() != a.Release
	due := first && !s.applying() || up.managementDue(s.applying())
	if mu == nil || !mu.Behind || up.Spool.Pending() || up.Spool.Working() || !due {
		return
	}
	if s.waitForManagementUpgrade() {
		return
	}
	if first {
		if err := a.RecordFollowed(a.Release); err != nil {
			s.Log.Error("recording the automatic management-cluster upgrade", "error", err)
			return
		}
	}
	err := a.ApplyUnattended(func(ctx context.Context, kubeconfig []byte) error {
		if err := s.useKubeconfig(kubeconfig); err != nil {
			return err
		}
		s.narrowUpgrader(ctx)
		return a.UpgradesSettled()
	})
	switch {
	case jobConflict(err):
		// Another job took the appliance meanwhile, or the appliance's upgrade is still checking. The
		// next minute looks again.
		if first {
			if forgetErr := a.ForgetFollowed(); forgetErr != nil {
				s.Log.Error("undoing the record of the automatic management-cluster upgrade", "error", forgetErr)
			}
		}
		return
	case err != nil:
		s.Log.Error("automatic management-cluster upgrade", "error", err)
	default:
		s.Log.Info("automatic management-cluster upgrade started", "from", mu.Applied, "to", mu.Carried)
	}
	up.managementStarted()
}

// upgradeWait is what the automatic management-cluster upgrade last waited for, and when: busy
// clusters, or why the management nodes are not ready.
type upgradeWait struct {
	clusters []string
	nodes    string
	at       time.Time
}

// findUpgradeWait adds the problem that the automatic management-cluster upgrade waits for busy
// clusters. The upgrade looks once a minute within its hour, so a wait older than that is over.
func (s *Server) findUpgradeWait(found *notifyFound) {
	w := s.upgradeWait.Load()
	if w == nil || len(w.clusters) == 0 || s.now().Sub(w.at) > 2*time.Minute {
		return
	}
	found.problems = append(found.problems, notify.Notice{
		Key: notifyUpgradeWaitKey, Severity: notify.Warning, Title: "Management cluster upgrade is waiting",
		Text: "Busy: " + strings.Join(w.clusters, ", ") + ". Each is upgrading or restoring, or is paused or marked busy by mistake. " +
			"Unpause it, or remove " + provisioner.TalosUpgradingAnnotation + " or " + provisioner.EtcdRestoreAnnotation + " if none runs.",
		Link: s.notifyLink("/administration/management"),
	})
}

// dropToken deletes the user's token of the name, if there is one.
func (s *Server) dropToken(ctx context.Context, ticket *pve.Ticket, user, name string) error {
	listed, err := s.Accounts.ListTokens(ctx, ticket, user)
	if err != nil {
		return fmt.Errorf("listing the tokens of %s: %w", user, err)
	}
	if !slices.ContainsFunc(listed, func(t pve.APIToken) bool { return t.Name == name }) {
		return nil
	}
	if err = s.Accounts.DeleteToken(ctx, ticket, user, name); err != nil {
		return fmt.Errorf("deleting the unused token %s: %w", name, err)
	}
	return nil
}
