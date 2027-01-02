package ui

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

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

	toneOK      = "ok"
	toneRunning = "running"
	toneWarn    = "warn"
	toneError   = "error"

	unseenCluster = "another cluster"
)

type pluginsView struct {
	Plugins []pluginView `json:"plugins"`
	Blocked string       `json:"blocked,omitempty"`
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
	Checked     *time.Time               `json:"checked,omitempty"`
	Look        string                   `json:"look,omitempty"`
	Actions     []string                 `json:"actions"`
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
	v := pluginsView{Plugins: []pluginView{}}
	if i := slices.IndexFunc(setupPrivileges, func(p string) bool { return !held[p] }); i >= 0 {
		v.Blocked = missingPrivilege(u, setupPrivileges[i], "/")
	}
	stored, err := provisioner.ListPlugins(r.Context(), u.kube, s.ClassNamespace)
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	for _, p := range stored {
		one, err := s.pluginView(r.Context(), u.kube, p, shown)
		if err != nil {
			s.kubeError(w, r, err)
			return
		}
		v.Plugins = append(v.Plugins, one)
	}
	slices.SortFunc(v.Plugins, func(a, b pluginView) int { return cmp.Compare(a.Title, b.Title) })
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) pluginView(ctx context.Context, kube client.Client, p *provisioner.Plugin, shown []*clusterv1.Cluster) (pluginView, error) {
	st := &p.Status
	title, description := pluginAbout(p.Metadata.Name)
	v := pluginView{
		Name: p.Metadata.Name, Title: title, Description: description, Version: st.Version, Previous: st.Previous,
		HeldAt: p.Spec.Version, Available: st.Available, Message: st.Message, Look: st.Look,
		Clusters: []pluginClusterView{}, Actions: pluginActions(p),
	}
	if st.Checked != nil {
		v.Checked = &st.Checked.Time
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
	v.State, v.Tone = pluginState(p, &v, first)
	return v, nil
}

// pluginState is the one thing to say about a plugin, the most pressing first.
func pluginState(p *provisioner.Plugin, v *pluginView, first string) (string, string) {
	st := &p.Status
	switch {
	case st.Step == provisioner.PluginStepHeld:
		on := ""
		if i := slices.IndexFunc(v.Stopped, func(h provisioner.PluginHold) bool { return h.Version == st.Candidate }); i >= 0 {
			on = " on " + v.Stopped[i].Cluster
		}
		return "Stopped" + on, toneError
	case st.Unusable != "":
		return "No longer usable", toneWarn
	case st.Step == provisioner.PluginStepFirst && first == "":
		return "Waiting for a cluster", toneRunning
	case st.Step == provisioner.PluginStepFirst:
		return "Trying on " + first, toneRunning
	case st.Step == provisioner.PluginStepOthers:
		return "Going to the others", toneRunning
	case p.Spec.Version != "":
		return "Held at " + p.Spec.Version, toneOK
	case majorAbove(st.Available, st.Version):
		return "Major version available", toneOK
	case st.Available != "":
		return st.Available + " available", toneOK
	case st.Version == "":
		return "No version yet", toneRunning
	}
	return "Up to date", toneOK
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
	if slices.ContainsFunc(st.Held, func(h provisioner.PluginHold) bool { return provisioner.NewerVersion(h.Version, st.Version) }) {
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
	s.changePlugin(provisioner.HoldPlugin(req.Version))(w, r, u)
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
