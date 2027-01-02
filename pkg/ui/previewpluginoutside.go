package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"path"
	"strings"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// previewOutsidePlugin shows a person what the page before an install shows.
func (s *Server) previewOutsidePlugin(ctx context.Context, u user, rep *assist.Replay) (*preview, *previewRefusal) {
	var req struct {
		pluginFrom

		URL string `json:"url"`
	}
	if len(rep.Body) > 0 && json.Unmarshal(rep.Body, &req) != nil {
		return nil, unprocessable("the request cannot be read")
	}
	name, step := rep.Values["plugin"], path.Base(rep.Route)
	index := strings.HasPrefix(rep.Route, "POST /api/plugin-indexes/")
	p := &preview{}
	no := ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool {
		if !s.require(w, r, u, "/", setupPrivileges...) {
			return false
		}
		kube := s.currentKube()
		if kube == nil {
			return !refuse(w, "the management cluster is not set up yet")
		}
		switch {
		case index && step == "add":
			p.touch("PluginIndex", name)
			p.change("plugin index", "", req.URL)
		case index:
			p.touch("PluginIndex", name)
			p.change("plugin index", name, "")
		case step == "remove":
			p.touch("Plugin", name)
			p.change("plugin", name, "")
		default:
			found, err := s.reviewed(r.Context(), kube, name, &req.pluginFrom)
			if err != nil {
				return !refuse(w, err.Error())
			}
			p.touch("Plugin", name)
			p.note("plugin", found.Warning)
			installReview(p, &found)
			// What the person approves is what installs: a moved index asks again.
			req.Version, req.SHA256 = found.Version, found.SHA256
			p.readValue("PluginFile", name, found.SHA256)
			body, err := json.Marshal(req.pluginFrom)
			if err != nil {
				return !refuse(w, err.Error())
			}
			rep.Body = body
		}
		return true
	})
	if no != nil {
		return nil, no
	}
	return p.done()
}

func installReview(p *preview, found *provisioner.PluginReview) {
	p.change("plugin", found.Replaces, found.Name+" "+found.Version+" from "+found.Source)
	if found.KeyChanged {
		p.note("plugin", "Another key signs it than the installed one.")
	}
	if found.Dashboard {
		p.note("plugin", provisioner.DashboardReview)
	}
	for _, line := range []struct {
		name   string
		values []string
	}{
		{"namespaces", found.Namespaces},
		{"cluster-wide roles", found.Roles},
		{"privileged or host access", found.Privileged},
		{"downloads from", found.Hosts},
	} {
		if len(line.values) > 0 {
			p.change(line.name, "", strings.Join(line.values, ", "))
		}
	}
}
