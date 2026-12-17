package ui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

var setupPrivileges = []string{
	"Sys.Modify", "Permissions.Modify", "User.Modify", "Group.Allocate", "Realm.AllocateUser", "Pool.Allocate",
	"Pool.Audit", "VM.Allocate", "VM.Audit", "VM.PowerMgmt", "VM.Config.CPU", "VM.Config.Cloudinit", "VM.Config.Disk",
	"VM.Config.HWType", "VM.Config.Memory", "VM.Config.Network", "VM.Config.Options", "Datastore.Allocate",
	"Datastore.AllocateSpace", "Datastore.AllocateTemplate", "SDN.Audit", "SDN.Use", "Sys.AccessNetwork",
}

func runPrivileges(ha, etcdRestore bool) []string {
	privileges := slices.Clone(setupPrivileges)
	for _, optional := range []struct {
		on        bool
		privilege string
	}{{ha, haPrivilege}, {etcdRestore, restorePrivilege}} {
		if optional.on {
			privileges = append(privileges, optional.privilege)
		}
	}
	return privileges
}

type setupView struct {
	Appliance          bool                  `json:"appliance"`
	Ready              bool                  `json:"ready"`
	Allowed            bool                  `json:"allowed"`
	Blocked            map[string]block      `json:"blocked,omitempty"`
	Job                *appliance.JobView    `json:"job,omitempty"`
	Settings           *appliance.Settings   `json:"settings,omitempty"`
	SettingsStamp      string                `json:"settingsStamp,omitempty"`
	Backup             *bool                 `json:"backup,omitempty"`
	CertificateExpires *time.Time            `json:"certificateExpires,omitempty"`
	ApplianceVMID      int                   `json:"applianceVMID,omitempty"`
	AddressMoved       *addressMove          `json:"addressMoved,omitempty"`
	DiskFull           *diskFull             `json:"diskFull,omitempty"`
	CredentialsExpire  *time.Time            `json:"credentialsExpire,omitempty"`
	ProxmoxInsecure    bool                  `json:"proxmoxInsecure,omitempty"`
	Resumes            bool                  `json:"resumes,omitempty"`
	Passphrase         bool                  `json:"passphrase,omitempty"`
	PassphraseRequired bool                  `json:"passphraseRequired,omitempty"`
	Upgrade            *managementUpgrade    `json:"upgrade,omitempty"`
	BusyClusters       []string              `json:"busyClusters,omitempty"`
	ActivityFollows    bool                  `json:"activityFollows,omitempty"`
	SiteCAPlaces       []appliance.SitePlace `json:"siteCAPlaces,omitempty"`
	SiteFault          string                `json:"siteFault,omitempty"`
	TimeServers        []string              `json:"timeServers,omitempty"`
	HostProxy          string                `json:"hostProxy,omitempty"`
}

func (s *Server) setupStatus(w http.ResponseWriter, r *http.Request, u user) {
	v := setupView{Ready: s.currentKube() != nil, Blocked: map[string]block{}}
	if s.Appliance != nil && !s.applianceStatus(w, r, u, &v) {
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) applianceStatus(w http.ResponseWriter, r *http.Request, u user, v *setupView) bool {
	a := s.Appliance
	v.Appliance = true
	privs, err := s.Accounts.Privileges(r.Context(), u.ticket, "/")
	if err != nil {
		s.proxmoxError(w, r, err)
		return false
	}
	v.Allowed = privs.Has(setupPrivileges...)
	if !v.Allowed {
		return true
	}
	v.Blocked = s.applianceBlocks(v.Ready)
	v.Job, v.Settings, v.TimeServers = a.Current(), a.SavedSettings().Redacted(), a.HostTimeServers
	v.SettingsStamp = a.SettingsStamp()
	v.HostProxy = a.HostProxy
	v.Resumes = !v.Ready && a.HasState()
	v.Passphrase, v.PassphraseRequired = a.PassphraseNeeded(), a.PassphraseRequired()
	if v.Ready {
		v.Upgrade = s.managementUpgrade()
		v.BusyClusters = s.busyClusters(r.Context())
		v.ActivityFollows = s.followsAuditLog()
		if last := a.LastApplied(); last != nil && !last.CredentialsExpire.IsZero() {
			v.CredentialsExpire = &last.CredentialsExpire
		}
	}
	v.SiteCAPlaces, v.SiteFault = s.siteCAPlaces(r.Context()), a.SiteFault()
	v.ApplianceVMID, v.ProxmoxInsecure = s.applianceID(r.Context(), u), s.ProxmoxInsecure
	if expires := s.certificateExpires(); !expires.IsZero() {
		v.CertificateExpires = &expires
	}
	v.AddressMoved, v.DiskFull = s.addressMoved(r.Host), s.diskFull(r.Context())
	if !v.Ready || v.ApplianceVMID == 0 || !privs.Has("Sys.Audit") {
		return true
	}
	covered, err := s.backupCovers(r.Context(), u, v.ApplianceVMID)
	if err != nil {
		s.Log.WarnContext(r.Context(), "checking the appliance's backup", "error", err)
		return true
	}
	v.Backup = &covered
	return true
}

type backupCache struct {
	mu   sync.Mutex
	seen map[string]backupSeen
}

type backupSeen struct {
	vmid    int
	covered bool
	until   time.Time
}

const backupTTL = 5 * time.Minute

type addressMove struct {
	From []string `json:"from"`
	To   []string `json:"to"`
}

func (s *Server) addressMoved(host string) *addressMove {
	if c := s.Certificate; c != nil && (c.address.Load() != nil || c.served().source != certificateInstaller) {
		return nil
	}
	names, ips := s.certificateCovers()
	if len(ips) == 0 || s.OwnAddresses == nil {
		return nil
	}
	own := s.OwnAddresses()
	if slices.ContainsFunc(ips, func(ip netip.Addr) bool { return slices.Contains(own, ip) }) {
		return nil
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, host) }) {
		return nil
	}
	m := &addressMove{From: []string{}, To: []string{}}
	for _, ip := range ips {
		m.From = append(m.From, ip.String())
	}
	for _, ip := range own {
		m.To = append(m.To, ip.String())
	}
	return m
}

const (
	diskWarning = 80
	mebibyte    = 1 << 20
)

type diskFull struct {
	UsedPercent uint64          `json:"usedPercent"`
	FreeMiB     uint64          `json:"freeMiB"`
	BackupCopy  *backupCopyView `json:"backupCopy,omitempty"`
}

type backupCopyView struct {
	MiB    int64 `json:"mib"`
	CapMiB int64 `json:"capMiB"`
}

func (s *Server) diskFull(ctx context.Context) *diskFull {
	if s.DiskUse == nil {
		return nil
	}
	used, free, err := s.DiskUse()
	if err != nil {
		s.Log.WarnContext(ctx, "reading the appliance's disk use", "error", err)
		return nil
	}
	total := used + free
	if total == 0 {
		return nil
	}
	percent := (used*100 + total - 1) / total
	var tight *appliance.BackupCopy
	if s.Appliance != nil {
		tight = s.Appliance.CopyTight(free)
	}
	if percent < diskWarning && tight == nil {
		return nil
	}
	d := &diskFull{UsedPercent: percent, FreeMiB: free / mebibyte}
	if tight != nil {
		d.BackupCopy = &backupCopyView{MiB: tight.Bytes / mebibyte, CapMiB: tight.Cap / mebibyte}
	}
	return d
}

func (s *Server) applianceID(ctx context.Context, u user) int {
	if len(s.ApplianceMACs) == 0 {
		return s.ApplianceVMID
	}
	id, err := s.applianceIDs.get(ctx, u.ticket.Username, backupTTL, time.Now, func(ctx context.Context) int {
		id, config, err := s.Accounts.ApplianceID(ctx, u.ticket, s.ApplianceVMID, s.ApplianceMACs)
		switch {
		case errors.Is(err, pve.ErrNoAppliance):
			return 0
		case err != nil:
			s.Log.WarnContext(ctx, "finding the appliance's guest ID", "error", err)
			return s.ApplianceVMID
		}
		if s.Appliance != nil {
			if err := s.Appliance.RecordNetwork(config); err != nil {
				s.Log.WarnContext(ctx, "recording the appliance's network", "error", err)
			}
		}
		return id
	})
	if err != nil {
		return s.ApplianceVMID
	}
	return id
}

func (s *Server) backupCovers(ctx context.Context, u user, vmid int) (bool, error) {
	c, now := &s.backups, time.Now()
	c.mu.Lock()
	e, ok := c.seen[u.ticket.Username]
	c.mu.Unlock()
	if ok && e.vmid == vmid && now.Before(e.until) {
		return e.covered, nil
	}
	covered, err := s.Accounts.BackupCovers(ctx, u.ticket, vmid)
	if err != nil {
		return false, fmt.Errorf("the backup jobs covering VM %d: %w", vmid, err)
	}
	c.mu.Lock()
	if c.seen == nil {
		c.seen = map[string]backupSeen{}
	}
	for name, e := range c.seen {
		if now.After(e.until) {
			delete(c.seen, name)
		}
	}
	c.seen[u.ticket.Username] = backupSeen{vmid: vmid, covered: covered, until: now.Add(backupTTL)}
	c.mu.Unlock()
	return covered, nil
}

func (s *Server) credential(w http.ResponseWriter, r *http.Request, u user) {
	a := s.Appliance
	if a == nil {
		writeError(w, http.StatusNotFound, "this interface does not manage its management cluster")
		return
	}
	var req struct {
		Name       string `json:"name"`
		Passphrase string `json:"passphrase"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	done, ok := s.limiter.reserve(passphraseCount(u))
	if !ok {
		writeError(w, http.StatusTooManyRequests, "too many wrong passphrases. Try again later")
		return
	}
	data, err := a.Credential(r.Context(), req.Passphrase, req.Name)
	done(errors.Is(err, appliance.ErrPassphrase))
	switch {
	case errors.Is(err, appliance.ErrPassphrase):
		writeError(w, http.StatusForbidden, err.Error())
		return
	case errors.Is(err, appliance.ErrBusy), errors.Is(err, appliance.ErrUpgrading):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	s.Log.WarnContext(r.Context(), "handed out the management cluster's credential", "user", u.ticket.Username, "credential", req.Name)
	w.Header().Set("Content-Type", "application/yaml")
	w.Header().Set("Content-Disposition", `attachment; filename="management.`+req.Name+`"`)
	_, _ = w.Write(data)
}

func (s *Server) cancelRun(w http.ResponseWriter, r *http.Request, u user) {
	a := s.Appliance
	if a == nil {
		writeError(w, http.StatusNotFound, "this interface does not manage its management cluster")
		return
	}
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	switch err := a.Cancel(u.ticket.Username); {
	case errors.Is(err, appliance.ErrNothingRunning):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.Log.WarnContext(r.Context(), "management cluster run cancelled", "user", u.ticket.Username)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) takeOver(w http.ResponseWriter, r *http.Request, u user) {
	a := s.Appliance
	if a == nil {
		writeError(w, http.StatusNotFound, "this interface does not manage its management cluster")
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
	done, ok := s.limiter.reserve(passphraseCount(u))
	if !ok {
		writeError(w, http.StatusTooManyRequests, "too many wrong passphrases. Try again later")
		return
	}
	err := a.TakeOver(r.Context(), req.Passphrase)
	done(errors.Is(err, appliance.ErrPassphrase))
	switch {
	case errors.Is(err, appliance.ErrPassphrase):
		writeError(w, http.StatusForbidden, err.Error())
		return
	case errors.Is(err, appliance.ErrBusy), errors.Is(err, appliance.ErrUpgrading):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	s.Log.WarnContext(r.Context(), "took the management cluster over", "user", u.ticket.Username)
	w.WriteHeader(http.StatusNoContent)
}

const templatePool = "kubehenge-templates"

const managementPool = "kubehenge-management"

func (s *Server) removalMayGoOn(w http.ResponseWriter, r *http.Request, u user, asked error) bool {
	members, err := s.Accounts.PoolMembers(r.Context(), u.ticket, managementPool)
	if err != nil {
		s.proxmoxError(w, r, err)
		return false
	}
	var ids []string
	for i := range members {
		if members[i].Template == 0 {
			ids = append(ids, strconv.Itoa(members[i].VMID))
		}
	}
	if len(ids) == 0 {
		s.Log.WarnContext(r.Context(), "removing a management cluster that no longer answers", "error", asked)
		return true
	}
	writeError(w, http.StatusConflict, "the management cluster does not answer and Proxmox VE still holds its VMs "+
		strings.Join(ids, ", ")+". Start them so it can answer, or remove them in Proxmox VE, then remove again.")
	return false
}

func (s *Server) remove(w http.ResponseWriter, r *http.Request, u user) {
	a := s.Appliance
	if a == nil {
		writeError(w, http.StatusNotFound, "this interface does not manage its management cluster")
		return
	}
	var req struct {
		Passphrase    string `json:"passphrase"`
		Confirm       string `json:"confirm"`
		RemoveBackups bool   `json:"removeBackups"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Confirm != actionRemove {
		writeError(w, http.StatusUnprocessableEntity, `confirm with "remove"`)
		return
	}
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	if err := a.Idle(); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if kube := s.currentKube(); kube != nil {
		var list clusterv1.ClusterList
		if err := kube.List(r.Context(), &list); err != nil {
			if !s.removalMayGoOn(w, r, u, err) {
				return
			}
		} else if n := len(list.Items); n > 0 {
			writeError(w, http.StatusConflict, fmt.Sprintf("delete the %d clusters first", n))
			return
		}
	}
	ticket, err := s.Accounts.Renew(r.Context(), u.ticket)
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	backups := appliance.KeepBackups
	if req.RemoveBackups {
		backups = appliance.DeleteBackups
	}
	err = a.Remove(req.Passphrase, backups, ticket, s.beforeRemoval(ticket), func() { s.activeKube.Store(nil) }) //nolint:contextcheck // the job outlives the request on purpose
	switch {
	case jobConflict(err):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	s.Log.WarnContext(r.Context(), "management cluster removal started", "user", u.ticket.Username)
	writeJSON(w, http.StatusAccepted, a.Current())
}

const settingsHeader = "X-Kubehenge-Settings"

const settingsChanged = "the management settings changed meanwhile. Reload and try again"

func (s *Server) setup(w http.ResponseWriter, r *http.Request, u user) {
	a := s.Appliance
	if a == nil {
		writeError(w, http.StatusNotFound, "this interface does not manage its management cluster")
		return
	}
	var req struct {
		Settings   appliance.Settings `json:"settings"`
		Passphrase string             `json:"passphrase"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	req.Settings.KeepsProxySecret(a.SavedSettings())
	releasing := a.ReleasesHA(&req.Settings)
	if !s.require(w, r, u, "/", runPrivileges(req.Settings.ProxmoxHA || releasing, req.Settings.EtcdRestore)...) {
		return
	}
	findings, err := s.setupPreflight(r.Context(), u, &req.Settings)
	if err != nil {
		s.writeSetupError(w, r, err)
		return
	}
	if len(findings.Errors) > 0 {
		writeError(w, http.StatusUnprocessableEntity, strings.Join(findings.Errors, " "))
		return
	}
	ticket, err := s.Accounts.Renew(r.Context(), u.ticket)
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	err = a.ApplyFrom(r.Header.Get(settingsHeader), &req.Settings, req.Passphrase, ticket, s.applied(ticket, req.Passphrase)) //nolint:contextcheck // the job outlives the request on purpose
	if errors.Is(err, appliance.ErrSettingsChanged) {
		writeError(w, http.StatusPreconditionFailed, settingsChanged)
		return
	}
	if faults, ok := errors.AsType[appliance.SiteChainError](err); ok {
		writeJSON(w, http.StatusUnprocessableEntity, setupRefusal{Error: err.Error(), MissingRoots: faults.Roots, RequestID: w.Header().Get(requestIDHeader)})
		return
	}
	switch {
	case jobConflict(err):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	s.Log.InfoContext(r.Context(), "management cluster apply started", "user", u.ticket.Username)
	writeJSON(w, http.StatusAccepted, a.Current())
}

type setupRefusal struct {
	Error        string                  `json:"error"`
	MissingRoots []appliance.MissingRoot `json:"missingRoots,omitempty"`
	RequestID    string                  `json:"requestId,omitempty"`
}

func jobConflict(err error) bool {
	return errors.Is(err, appliance.ErrBusy) || errors.Is(err, appliance.ErrTemplateBusy) || errors.Is(err, appliance.ErrUpgrading)
}

func (s *Server) beforeRemoval(ticket *pve.Ticket) func(context.Context, *appliance.Job) error {
	templates := s.templateRemover(ticket)
	return func(ctx context.Context, j *appliance.Job) error {
		if err := templates(ctx, j); err != nil {
			return err
		}
		return s.dropUpgrader(ctx, ticket, j)
	}
}

func (s *Server) templateRemover(ticket *pve.Ticket) func(context.Context, *appliance.Job) error {
	return func(ctx context.Context, j *appliance.Job) error {
		members, err := s.Accounts.PoolMembers(ctx, ticket, templatePool)
		if err != nil {
			return fmt.Errorf("listing the templates: %w", err)
		}
		for i := range members {
			m := &members[i]
			if m.Template == 0 {
				j.Add(fmt.Sprintf("Stopping the unfinished build %s (VM %d)", m.Name, m.VMID))
				if err := s.Accounts.StopVM(ctx, ticket, m.Node, m.VMID); err != nil {
					return fmt.Errorf("stopping build %d: %w", m.VMID, err)
				}
			}
			j.Add(fmt.Sprintf("Deleting template %s (VM %d)", m.Name, m.VMID))
			if err := s.Accounts.DeleteVM(ctx, ticket, m.Node, m.VMID); err != nil {
				return fmt.Errorf("deleting template %d: %w", m.VMID, err)
			}
		}
		return nil
	}
}

const haPrivilege = "Sys.Console"

const restorePrivilege = "VM.GuestAgent.Unrestricted"

func (s *Server) applied(ticket *pve.Ticket, passphrase string) func(ctx context.Context, kubeconfig []byte) error {
	return func(ctx context.Context, kubeconfig []byte) error {
		if err := s.useKubeconfig(kubeconfig); err != nil {
			return err
		}
		a := s.Appliance
		if saved := a.SavedSettings(); saved != nil && a.ReleasesHA(saved) {
			if err := s.releaseHA(ctx, ticket); err != nil {
				return err
			}
			if err := a.HAReleased(); err != nil {
				return fmt.Errorf("recording that HA is off: %w", err)
			}
		}
		s.upgradesAfterApply(ctx, ticket, passphrase)
		return a.UpgradesSettled()
	}
}

func (s *Server) releaseHA(ctx context.Context, ticket *pve.Ticket) error {
	if err := s.Accounts.ReleaseHA(ctx, ticket, provisioner.HAComment(s.WorkloadPool+"/")); err != nil {
		return fmt.Errorf("removing the clusters from Proxmox VE HA: %w", err)
	}
	return nil
}

func (s *Server) useKubeconfig(kubeconfig []byte) error {
	kube, err := s.NewKube(kubeconfig)
	if err != nil {
		return fmt.Errorf("switching to the new management cluster: %w", err)
	}
	s.setKube(kube)
	return nil
}
