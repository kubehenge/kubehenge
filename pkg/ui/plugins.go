package ui

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/charts/kubehenge/plugins"
	"github.com/kubehenge/kubehenge/pkg/plugin"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/release"
)

const (
	pluginHold     = "hold"
	pluginUnhold   = "unhold"
	pluginUpdate   = "update"
	pluginRetry    = "retry"
	pluginRollBack = "rollback"
	pluginUpdates  = "updates"

	toneOK      = "ok"
	toneRunning = "running"
	toneWarn    = "warn"
	toneError   = "error"

	unseenCluster = "another cluster"
)

type pluginsView struct {
	Plugins []pluginView     `json:"plugins"`
	Index   *pluginIndexView `json:"index,omitempty"`
	Blocked string           `json:"blocked,omitempty"`
	// Indexes are those added, and Offers what they list that is not installed.
	Indexes []pluginIndexListed `json:"indexes"`
	Offers  []pluginOfferView   `json:"offers"`
}

// pluginIndexView is nil until the index was looked for.
type pluginIndexView struct {
	Read   *time.Time `json:"read,omitempty"`
	Failed bool       `json:"failed"`
	Error  string     `json:"error,omitempty"`
}

type pluginView struct {
	Name        string                   `json:"name"`
	Title       string                   `json:"title"`
	Description string                   `json:"description,omitempty"`
	State       string                   `json:"state"`
	Tone        string                   `json:"tone"`
	Version     string                   `json:"version,omitempty"`
	Previous    string                   `json:"previous,omitempty"`
	HeldAt      string                   `json:"heldAt,omitempty"`
	Available   string                   `json:"available,omitempty"`
	RollBack    string                   `json:"rollBack,omitempty"`
	Clusters    []pluginClusterView      `json:"clusters"`
	Unseen      int                      `json:"unseen,omitempty"`
	Stopped     []provisioner.PluginHold `json:"stopped,omitempty"`
	Message     string                   `json:"message,omitempty"`
	On          string                   `json:"on,omitempty"`
	Look        string                   `json:"look,omitempty"`
	Actions     []string                 `json:"actions"`
	// Updates is the patch setting of a plugin from an index, Note what a patch of it adds.
	Updates string `json:"updates,omitempty"`
	Note    string `json:"note,omitempty"`
	// Outside plugins are the ones people add and remove. Schema is what their settings form is
	// drawn from.
	Outside bool           `json:"outside,omitempty"`
	Source  string         `json:"source,omitempty"`
	Addon   bool           `json:"addon,omitempty"`
	Schema  map[string]any `json:"schema,omitempty"`
	missing bool
	broken  bool
}

type pluginClusterView struct {
	Cluster string `json:"cluster"`
	Version string `json:"version,omitempty"`
}

func (s *Server) pluginRoutes(mux router) {
	mux.HandleFunc("GET /api/plugins", s.managed(s.listPlugins))
	mux.HandleFunc("POST /api/plugins/{plugin}/hold", s.managed(s.holdPlugin))
	mux.HandleFunc("POST /api/plugins/{plugin}/unhold", s.managed(s.changePlugin(provisioner.UnholdPlugin)))
	mux.HandleFunc("POST /api/plugins/{plugin}/update", s.managed(s.changePlugin(provisioner.UpdatePlugin)))
	mux.HandleFunc("POST /api/plugins/{plugin}/retry", s.managed(s.changePlugin(provisioner.RetryPlugin)))
	mux.HandleFunc("POST /api/plugins/{plugin}/rollback", s.managed(s.changePlugin(provisioner.RollBackPlugin)))
	mux.HandleFunc("POST /api/plugins/{plugin}/updates", s.managed(s.setPluginUpdates))
}

func (s *Server) listPlugins(w http.ResponseWriter, r *http.Request, u user) {
	shown, ok := s.shownClusters(w, r, u)
	if !ok {
		return
	}
	held, err := s.Accounts.Privileges(r.Context(), u.ticket, "/")
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	v := pluginsView{Plugins: []pluginView{}, Indexes: []pluginIndexListed{}, Offers: []pluginOfferView{}}
	if i := slices.IndexFunc(setupPrivileges, func(p string) bool { return !held[p] }); i >= 0 {
		v.Blocked = missingPrivilege(u, setupPrivileges[i], "/")
	}
	stored, err := provisioner.ListPlugins(r.Context(), u.kube, s.ClassNamespace)
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	for _, p := range stored {
		one, unread := s.pluginView(r.Context(), u.kube, p, shown)
		if unread != nil {
			s.kubeError(w, r, unread)
			return
		}
		v.Plugins = append(v.Plugins, one)
	}
	slices.SortFunc(v.Plugins, func(a, b pluginView) int {
		return cmp.Or(cmp.Compare(toneRank(a.Tone), toneRank(b.Tone)), cmp.Compare(a.Title, b.Title))
	})
	v.Index = pluginIndex(stored)
	if err = s.outsidePlugins(r.Context(), u.kube, &v, stored); err != nil {
		s.kubeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

const (
	rankError = iota
	rankWarn
	rankRest
)

// toneRank puts the plugins that need someone first.
func toneRank(tone string) int {
	switch tone {
	case toneError:
		return rankError
	case toneWarn:
		return rankWarn
	}
	return rankRest
}

func pluginIndex(stored []*provisioner.Plugin) *pluginIndexView {
	var looked, read *metav1.Time
	look := ""
	for _, p := range stored {
		if s := &p.Status; s.Checked != nil && (looked == nil || looked.Before(s.Checked)) {
			looked, look = s.Checked, s.Look
		}
		if s := &p.Status; s.Read != nil && (read == nil || read.Before(s.Read)) {
			read = s.Read
		}
	}
	if looked == nil {
		return nil
	}
	v := &pluginIndexView{}
	if read != nil {
		v.Read = &read.Time
	}
	if read == nil || read.Before(looked) {
		v.Failed, v.Error = true, look
	}
	return v
}

func (s *Server) pluginView(ctx context.Context, kube client.Client, p *provisioner.Plugin, shown []*clusterv1.Cluster) (pluginView, error) {
	st := &p.Status
	title, description := pluginAbout(p.Metadata.Name)
	v := pluginView{
		Name: p.Metadata.Name, Title: title, Description: description, Version: st.Version, Previous: st.Previous,
		HeldAt: p.Spec.Version, Available: st.Available, Message: st.Message, Look: st.Look,
		Clusters: []pluginClusterView{}, Actions: pluginActions(p),
	}
	s.describePlugin(ctx, kube, p, &v)
	if !st.Checked.Equal(st.Read) {
		v.Look = ""
	}
	if slices.Contains(v.Actions, pluginRollBack) {
		v.RollBack = provisioner.RollBackVersion(p)
	}
	seen := map[string]bool{}
	for _, c := range shown {
		seen[client.ObjectKeyFromObject(c).String()] = true
	}
	users, err := provisioner.PluginUsers(ctx, kube, s.ClassNamespace, strings.TrimPrefix(p.Metadata.Name, plugin.ReservedPrefix))
	if err != nil {
		return v, err //nolint:wrapcheck // says what failed
	}
	for i := range users {
		if !seen[users[i].Cluster()] {
			v.Unseen++
			continue
		}
		v.Clusters = append(v.Clusters, pluginClusterView{Cluster: users[i].Cluster(), Version: users[i].Runs()})
	}
	for _, h := range st.Held {
		if !seen[h.Cluster] {
			h.Cluster, h.Reason = unseenCluster, ""
		}
		v.Stopped = append(v.Stopped, h)
	}
	first := st.FirstCluster
	if first != "" && !seen[first] {
		first = unseenCluster
	}
	if pin := p.Spec.Version; pin != "" && pin != st.Version {
		known, err := provisioner.PluginVersions(ctx, kube, p)
		if err != nil {
			return v, err //nolint:wrapcheck // says what failed
		}
		v.missing = !slices.Contains(known, pin)
	}
	v.State, v.Tone = pluginState(p, &v, first)
	return v, nil
}

// describePlugin adds what the plugin's file says: its settings, and for one from outside its name.
func (s *Server) describePlugin(ctx context.Context, kube client.Client, p *provisioner.Plugin, v *pluginView) {
	v.Outside = !strings.HasPrefix(p.Metadata.Name, plugin.ReservedPrefix)
	if !v.Outside {
		return
	}
	v.Source = "Signed file"
	if p.Spec.Index != "" {
		v.Source = "Index " + p.Spec.Index
		v.Updates, v.Note = p.Updates(), p.Status.ChangeNote()
	}
	f, err := s.pluginStore(kube).File(ctx, p)
	if err != nil {
		// One plugin's file never takes the others off the page.
		v.broken, v.Message = true, err.Error()
	}
	if f == nil {
		return
	}
	v.Title, v.Description = f.Title, f.Description
	if f.Addon != nil {
		v.Addon, v.Schema = true, f.Addon.Settings
	}
}

// pluginState is the one thing to say about a plugin, the most pressing first.
func pluginState(p *provisioner.Plugin, v *pluginView, first string) (string, string) {
	st := &p.Status
	switch {
	case v.broken:
		return "Cannot be read", toneError
	case st.Step == provisioner.PluginStepHeld:
		on := ""
		if i := slices.IndexFunc(v.Stopped, func(h provisioner.PluginHold) bool { return h.Version == st.Candidate }); i >= 0 {
			on, v.On = " on "+v.Stopped[i].Cluster, v.Stopped[i].Cluster
		}
		return "Stopped" + on, toneError
	case st.Unusable != "":
		return "No longer usable", toneWarn
	case st.Step == provisioner.PluginStepFirst && first == "":
		return "Waiting for a cluster", toneRunning
	case st.Step == provisioner.PluginStepFirst:
		v.On = first
		return "Trying on " + first, toneRunning
	case st.Step == provisioner.PluginStepOthers:
		return "Going to the others", toneRunning
	case v.missing:
		return notThere(p.Spec.Version, st.Version), toneWarn
	case p.Spec.Version != "":
		return "Staying on " + p.Spec.Version, toneOK
	case majorAbove(st.Available, st.Version):
		return "Major version " + st.Available + " available", toneWarn
	case st.Available != "":
		return st.Available + " available", toneOK
	case st.Version == "":
		return "No version yet", toneRunning
	case st.Read != nil:
		return "Up to date", toneOK
	case len(v.Clusters)+v.Unseen > 0:
		return "Installed", toneOK
	}
	return "Not in use", toneOK
}

func notThere(pin, runs string) string {
	if runs == "" {
		return "Version " + pin + " is not there"
	}
	return "Version " + pin + " is not there, " + runs + " runs"
}

func majorAbove(available, runs string) bool {
	a, aerr := release.ParseVersion(available)
	b, berr := release.ParseVersion(runs)
	return aerr == nil && berr == nil && a.Major > b.Major
}

// pluginActions are the changes that would do something now.
func pluginActions(p *provisioner.Plugin) []string {
	st := &p.Status
	out := []string{}
	if st.Available != "" {
		out = append(out, pluginUpdate)
	}
	newer := func(h provisioner.PluginHold) bool { return provisioner.NewerVersion(h.Version, st.Version) }
	if p.Spec.Version == "" && slices.ContainsFunc(st.Held, newer) {
		out = append(out, pluginRetry)
	}
	if back := provisioner.RollBackVersion(p); back != "" && back != p.Spec.Version &&
		(st.Candidate != "" || provisioner.NewerVersion(st.Version, back)) {
		out = append(out, pluginRollBack)
	}
	switch {
	case p.Spec.Version != "":
		out = append(out, pluginUnhold)
	case st.Version != "":
		out = append(out, pluginHold)
	}
	return out
}

// pluginAbout is the title and purpose the bundled file of an official plugin gives.
func pluginAbout(name string) (string, string) {
	short := strings.TrimPrefix(name, plugin.ReservedPrefix)
	raw, err := plugins.Files.ReadFile(short + ".yaml")
	if err != nil {
		return short, ""
	}
	f, faults := plugin.Check(raw, plugin.Official)
	if len(faults) > 0 {
		return short, ""
	}
	return f.Title, f.Description
}

func (s *Server) holdPlugin(w http.ResponseWriter, r *http.Request, u user) {
	var req struct {
		Version string `json:"version"`
	}
	if r.ContentLength != 0 && !readJSON(w, r, &req) {
		return
	}
	s.changePlugin(provisioner.HoldPlugin(r.Context(), u.kube, req.Version))(w, r, u)
}

func (s *Server) setPluginUpdates(w http.ResponseWriter, r *http.Request, u user) {
	var req struct {
		Updates string `json:"updates"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	s.changePlugin(provisioner.SetPluginUpdates(req.Updates))(w, r, u)
}

func (s *Server) changePlugin(edit provisioner.PluginEdit) func(http.ResponseWriter, *http.Request, user) {
	return func(w http.ResponseWriter, r *http.Request, u user) {
		if !s.require(w, r, u, "/", setupPrivileges...) {
			return
		}
		said, err := provisioner.ChangePlugin(r.Context(), u.kube, s.ClassNamespace, r.PathValue("plugin"), edit)
		if why, refused := provisioner.PluginRefusal(err); refused {
			writeError(w, http.StatusConflict, why)
			return
		}
		if err != nil {
			s.kubeError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"message": said})
	}
}
