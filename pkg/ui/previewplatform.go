package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/release"
)

// previewAllClusters adds every cluster of Kubehenge's classes, for an action on what runs them.
func (s *Server) previewAllClusters(ctx context.Context, u user, p *preview) *previewRefusal {
	if u.kube = s.currentKube(); u.kube == nil {
		return nil
	}
	var list clusterv1.ClusterList
	if err := u.kube.List(ctx, &list); err != nil {
		return s.failed(ctx, err)
	}
	for i := range list.Items {
		if provisioner.Owns(&list.Items[i], s.ClassNamespace) {
			s.previewCluster(ctx, u, p, &list.Items[i])
		}
	}
	return nil
}

func (s *Server) previewTestNotifications(ctx context.Context, u user) (*preview, *previewRefusal) {
	p := &preview{}
	no := ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool {
		targets, _, ok := s.testTargets(w, r, u)
		for _, t := range targets {
			p.touch("Notification target", t.Kind())
		}
		return ok
	})
	if no != nil {
		return nil, no
	}
	return p.done()
}

func (s *Server) previewManagementSnapshot(ctx context.Context, u user) (*preview, *previewRefusal) {
	p := &preview{}
	no := ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool {
		if !s.mayBackUpManagement(w, r, u) {
			return false
		}
		status := s.Appliance.EtcdBackups()
		switch {
		case status.Settings == nil:
			return !refuse(w, appliance.ErrNoEtcdBackups.Error())
		case status.Taking:
			return !refuse(w, appliance.ErrEtcdSnapshotTaking.Error())
		}
		p.readValue("Appliance part", "etcd backups", status.Settings)
		return true
	})
	if no != nil {
		return nil, no
	}
	p.touch("Snapshot", "new management cluster snapshot")
	return p.done()
}

func (s *Server) previewApplianceUpgrade(ctx context.Context, u user, version string) (*preview, *previewRefusal) {
	var up *Upgrades
	no := ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool {
		var ok bool
		up, ok = s.upgradable(w, r, u, version)
		return ok
	})
	if no != nil {
		return nil, no
	}
	p := &preview{}
	p.readValue("Appliance part", "release", up.Current)
	p.touch("Appliance part", "interface")
	p.touch("Appliance part", "management cluster")
	p.change("release", up.Current, version)
	p.note(warnSignsOut, "Everyone signs out")
	no = s.previewAllClusters(ctx, u, p)
	if no != nil {
		return nil, no
	}
	return p.done()
}

func (s *Server) previewUpgradeSettings(ctx context.Context, u user, req UpgradeSettings) (*preview, *previewRefusal) {
	no := ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool {
		return s.upgradeSettingsAllowed(w, r, u, &req)
	})
	if no != nil {
		return nil, no
	}
	// Settings that cannot be read leave automatic upgrades off.
	was, err := s.Upgrades.settings()
	if err != nil {
		was.Policy = release.PolicyOff
	}
	p := &preview{}
	p.readValue("Appliance part", "upgrade settings", was)
	p.touch("Appliance part", "upgrade settings")
	if was.Policy != req.Policy {
		p.change("policy", string(was.Policy), string(req.Policy))
	}
	p.change("hour", strconv.Itoa(was.Hour), strconv.Itoa(req.Hour))
	p.change("time zone", was.TimeZone, req.TimeZone)
	wider := []release.Policy{release.PolicyOff, release.PolicyPatch, release.PolicyMinor}
	if slices.Index(wider, req.Policy) < slices.Index(wider, was.Policy) {
		p.note(warnGuardWeaker, "Fewer automatic upgrades")
	}
	return p.done()
}

func (s *Server) previewManagementChange(ctx context.Context, u user, settings *appliance.Settings) (*preview, *previewRefusal) {
	var findings appliance.Findings
	var placed []string
	var was *appliance.Settings
	no := ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool {
		var ok bool
		if findings, placed, ok = s.setupChecks(w, r, u, settings, nil); !ok {
			return false
		}
		// What applying checks before it starts.
		a := s.Appliance
		was = a.SavedSettings()
		if err := a.Idle(); err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return false
		}
		err := settings.ValidateAgainst(was)
		if err == nil && was != nil && a.Ready() {
			err = settings.KeepsFixed(was, placed)
		}
		if err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return false
		}
		return true
	})
	if no != nil {
		return nil, no
	}
	p := &preview{}
	p.readValue("Appliance part", "settings", s.Appliance.SettingsStamp())
	p.touch("Appliance part", "management cluster")
	for _, warning := range findings.Warnings {
		p.note(warnSetup, warning)
	}
	if settings.Moves(placed) {
		p.note(warnMoves, "Management VMs move")
	}
	if err := settingsChanges(p, was, settings); err != nil {
		return nil, &previewRefusal{Status: http.StatusInternalServerError, Message: err.Error()}
	}
	if was != nil {
		weakerGuards(p, was, settings)
	}
	stored := targetKeys(ctx, s.currentKube(), s.Namespace)
	for _, name := range s.droppedTargets(settings) {
		if stored[name] {
			p.lose("Credential", "key of backup target "+name)
		}
	}
	no = s.previewAllClusters(ctx, u, p)
	if no == nil && was != nil {
		no = s.noteProxyRoll(ctx, p, was.Proxy, settings.Proxy)
	}
	if no != nil {
		return nil, no
	}
	return p.done()
}

// noteProxyRoll says how many clusters replace their nodes for another proxy address, user or password.
func (s *Server) noteProxyRoll(ctx context.Context, p *preview, was, is *appliance.Proxy) *previewRefusal {
	login := func(proxy *appliance.Proxy) appliance.Proxy {
		if proxy == nil {
			return appliance.Proxy{}
		}
		return appliance.Proxy{URL: proxy.URL, User: proxy.User, Password: proxy.Password}
	}
	old, next := login(was), login(is)
	kube := s.currentKube()
	same := old.URL == next.URL && old.User == next.User && old.Password == next.Password
	// A user with no saved password may get the first one on the card, after this preview.
	first := same && next.User != "" && next.Password == ""
	if kube == nil || same && !first {
		return nil
	}
	var list clusterv1.ClusterList
	if err := kube.List(ctx, &list); err != nil {
		return s.failed(ctx, err)
	}
	n := provisioner.ProxyInheritors(list.Items, s.ClassNamespace)
	if n == 0 {
		return nil
	}
	clusters := "1 cluster"
	if n > 1 {
		clusters = fmt.Sprintf("%d clusters", n)
	}
	if first {
		p.note(warnRolls, "A proxy password entered on approval replaces nodes of "+clusters)
	} else {
		p.note(warnRolls, "Replaces nodes of "+clusters)
	}
	return nil
}

func weakerGuards(p *preview, was, is *appliance.Settings) {
	if was.ProxmoxHA && !is.ProxmoxHA {
		p.note(warnGuardWeaker, "Proxmox HA off")
	}
	if was.LogsAPIAudit() && !is.LogsAPIAudit() {
		p.note(warnGuardWeaker, "API audit log off")
	}
	for _, t := range was.BackupTargets {
		i := slices.IndexFunc(is.BackupTargets, func(n appliance.BackupTarget) bool { return n.Name == t.Name })
		if i < 0 {
			p.lose("Backup target", t.Name)
			p.note(warnGuardWeaker, "Backup target "+t.Name+" removed")
			continue
		}
		n := is.BackupTargets[i]
		n.NoChecksums = t.NoChecksums
		if n != t {
			p.note(warnGuardWeaker, "Backup target "+t.Name+" changed")
		}
	}
}

// settingsChanges adds each setting that differs, without the secrets the settings hold.
func settingsChanges(p *preview, was, is *appliance.Settings) error {
	fields := func(s *appliance.Settings) (map[string]json.RawMessage, error) {
		out := map[string]json.RawMessage{}
		raw, err := json.Marshal(s.Redacted())
		if err == nil && s != nil {
			err = json.Unmarshal(raw, &out)
		}
		if err != nil {
			return nil, fmt.Errorf("reading the settings: %w", err)
		}
		return out, nil
	}
	before, err := fields(was)
	if err != nil {
		return err
	}
	after, err := fields(is)
	if err != nil {
		return err
	}
	all := maps.Clone(before)
	maps.Copy(all, after)
	for _, name := range slices.Sorted(maps.Keys(all)) {
		if string(before[name]) != string(after[name]) {
			p.change(name, string(before[name]), string(after[name]))
		}
	}
	return nil
}

func vmidPath(vmid int) map[string]string {
	return map[string]string{"vmid": strconv.Itoa(vmid)}
}

func (s *Server) previewBuildTemplate(ctx context.Context, u user, req *templateRequest) (*preview, *previewRefusal) {
	p := &preview{}
	no := ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool {
		build, ok := s.buildable(w, r, u, req)
		if !ok {
			return false
		}
		if err := s.Appliance.Idle(); err != nil {
			writeError(w, http.StatusConflict, err.Error())
			return false
		}
		if build.note != "" {
			p.note(warnUnread, build.note)
		}
		p.touch("Template", build.template.Name)
		p.change("node", "", build.builder.Node)
		return true
	})
	if no != nil {
		return nil, no
	}
	return p.done()
}

func (s *Server) previewRollOut(ctx context.Context, u user, vmid int) (*preview, *previewRefusal) {
	var t *templateView
	var plan provisioner.RolloutPlan
	no := ask(ctx, vmidPath(vmid), func(w http.ResponseWriter, r *http.Request) bool {
		found, move, view := s.rollable(w, r, u)
		t, plan = found, move
		return view != nil
	})
	if no != nil {
		return nil, no
	}
	p := &preview{}
	p.readValue("Template", t.Name, t)
	p.touch("Template", t.Name)
	u.kube = s.currentKube()
	for _, key := range plan.Move {
		c := &clusterv1.Cluster{}
		if err := u.kube.Get(ctx, key, c); err != nil {
			return nil, s.failed(ctx, err)
		}
		s.previewCluster(ctx, u, p, c)
		machines, no := s.previewMachines(ctx, u, p, c)
		if no != nil {
			return nil, no
		}
		for i := range machines {
			p.lose(kindMachine, machines[i].Name)
		}
		p.Effect, p.Replaced = effectAll, p.Replaced+len(machines)
	}
	return p.done()
}

func (s *Server) previewDeleteTemplate(ctx context.Context, u user, vmid int) (*preview, *previewRefusal) {
	var t *templateView
	no := ask(ctx, vmidPath(vmid), func(w http.ResponseWriter, r *http.Request) bool {
		var ok bool
		t, ok = s.deletableTemplate(w, r, u)
		return ok
	})
	if no != nil {
		return nil, no
	}
	p := &preview{}
	p.readValue("Template", t.Name, t)
	p.lose("Template", t.Name)
	return p.done()
}

func (s *Server) previewApplianceBackup(ctx context.Context, u user) (*preview, *previewRefusal) {
	var vmid int
	var covered bool
	no := ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool {
		var ok bool
		if vmid, ok = s.applianceGuest(w, r, u); !ok {
			return false
		}
		var err error
		if covered, err = s.Accounts.BackupCovers(r.Context(), u.ticket, vmid); err != nil {
			s.proxmoxError(w, r, err)
			return false
		}
		return true
	})
	if no != nil {
		return nil, no
	}
	p := &preview{}
	p.readValue("Appliance part", "backup jobs", covered)
	p.touch("Appliance part", "container "+strconv.Itoa(vmid))
	if covered {
		p.note(warnCovered, "A job covers it already")
	}
	return p.done()
}

// previewPins reads the added pins, which a ConfigMap holds once there is one.
func (s *Server) previewPins(ctx context.Context, store *provisioner.PinStore, p *preview) *previewRefusal {
	cm := &corev1.ConfigMap{}
	err := store.Reader.Get(ctx, client.ObjectKey{Namespace: store.Namespace, Name: provisioner.ReleasePinsName}, cm)
	if client.IgnoreNotFound(err) != nil {
		return s.failed(ctx, err)
	}
	if err == nil {
		p.read("ConfigMap", cm)
	}
	return nil
}

func (s *Server) previewAddPin(ctx context.Context, u user, req *releasePinRequest) (*preview, *previewRefusal) {
	var store *provisioner.PinStore
	var pin provisioner.ReleasePin
	no := ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool {
		var ok bool
		if store, ok = s.pinsReady(w, r, u); !ok {
			return false
		}
		if pin, ok = s.digests(w, r, req.Version); !ok || !pinAsShown(w, req, &pin) {
			return false
		}
		if err := store.CheckAdd(ctx, req.Version, pin); err != nil {
			writeError(w, http.StatusUnprocessableEntity, err.Error())
			return false
		}
		return true
	})
	if no != nil {
		return nil, no
	}
	p := &preview{}
	no = s.previewPins(ctx, store, p)
	if no != nil {
		return nil, no
	}
	p.touch("Release pin", req.Version)
	p.change("checksums", "", pin.File)
	p.change("script", "", pin.Script)
	p.note(warnGuardWeaker, "Another release is trusted")
	return p.done()
}

func (s *Server) previewRemovePin(ctx context.Context, u user, version string) (*preview, *previewRefusal) {
	var store *provisioner.PinStore
	no := ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool {
		var ok bool
		if store, ok = s.pinsReady(w, r, u); !ok {
			return false
		}
		return s.pinRemoval(w, r, store.CheckRemove(r.Context(), version))
	})
	if no != nil {
		return nil, no
	}
	p := &preview{}
	no = s.previewPins(ctx, store, p)
	if no != nil {
		return nil, no
	}
	p.touch("Release pin", version)
	p.change("release pin", version, "removed")
	return p.done()
}

func (s *Server) previewRefreshTemplates(ctx context.Context, u user) (*preview, *previewRefusal) {
	p := &preview{}
	no := ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool {
		if !s.templatesReady(w, r, u) {
			return false
		}
		state, err := s.refreshState(r.Context(), s.currentKube())
		if err != nil {
			s.kubeError(w, r, err)
			return false
		}
		if state.schedule == nil {
			return !refuse(w, "template refresh is off. Switch it on in the management cluster settings")
		}
		p.readValue("Appliance part", "template refresh", state.schedule)
		return true
	})
	if no != nil {
		return nil, no
	}
	p.touch("Appliance part", "template refresh")
	p.change("template refresh", "", "now")
	return p.done()
}

func (s *Server) previewStopManagementBackups(ctx context.Context, u user) (*preview, *previewRefusal) {
	p := &preview{}
	no := ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool {
		if !s.mayBackUpManagement(w, r, u) {
			return false
		}
		settings := s.Appliance.EtcdBackups().Settings
		if settings == nil {
			return !refuse(w, appliance.ErrNoEtcdBackups.Error())
		}
		p.readValue("Appliance part", "etcd backups", settings)
		p.change("management cluster backups", settings.Target, switchedOff)
		return true
	})
	if no != nil {
		return nil, no
	}
	p.lose(kindSetting, "management cluster backups")
	return p.done()
}

func (s *Server) previewStopUnattended(ctx context.Context, u user) (*preview, *previewRefusal) {
	no := ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool {
		if s.Appliance == nil || s.Upgrades == nil {
			writeError(w, http.StatusNotFound, "Automatic upgrades run only on the appliance.")
			return false
		}
		return s.require(w, r, u, "/", setupPrivileges...)
	})
	if no != nil {
		return nil, no
	}
	on := s.Appliance.UnattendedOn() != nil && !s.Appliance.UnattendedChoice().Off
	p := &preview{}
	p.readValue("Appliance part", "automatic management cluster upgrades", on)
	p.touch("Appliance part", "automatic management cluster upgrades")
	if on {
		p.note(warnGuardWeaker, "Fewer automatic upgrades")
	}
	p.change("automatic upgrades", onOff(on), onOff(false))
	return p.done()
}

func onOff(on bool) string {
	return map[bool]string{true: "on", false: switchedOff}[on]
}
