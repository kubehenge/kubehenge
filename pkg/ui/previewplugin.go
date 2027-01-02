package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"path"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func (s *Server) previewPlugin(ctx context.Context, u user, rep *assist.Replay) (*preview, *previewRefusal) {
	if step := path.Base(rep.Route); step == "install" || step == "remove" || step == "add" {
		return s.previewOutsidePlugin(ctx, u, rep)
	}
	var req struct {
		Version string `json:"version"`
		Updates string `json:"updates"`
	}
	if len(rep.Body) > 0 && json.Unmarshal(rep.Body, &req) != nil {
		return nil, unprocessable("the version cannot be read")
	}
	name := provisioner.OfficialPlugin(rep.Values["plugin"])
	p := &preview{}
	no := ask(ctx, nil, func(w http.ResponseWriter, r *http.Request) bool {
		if !s.require(w, r, u, "/", setupPrivileges...) {
			return false
		}
		kube := s.currentKube()
		if kube == nil {
			return !refuse(w, "the management cluster is not set up yet")
		}
		obj, err := provisioner.ReadPlugin(r.Context(), kube, s.ClassNamespace, name)
		if err != nil {
			s.kubeError(w, r, err)
			return false
		}
		st := &obj.Status
		edits := map[string]provisioner.PluginEdit{
			pluginHold: provisioner.HoldPlugin(r.Context(), kube, req.Version), pluginUnhold: provisioner.UnholdPlugin,
			pluginUpdate: provisioner.UpdatePlugin, pluginRetry: provisioner.RetryPlugin, pluginRollBack: provisioner.RollBackPlugin,
			pluginUpdates: provisioner.SetPluginUpdates(req.Updates),
		}
		p.readValue("Plugin", name, []any{obj.Spec.Version, st.Version, st.Previous, st.Candidate, st.Available, st.Held, obj.Updates()})
		was, updates := obj.Spec.Version, obj.Updates()
		if _, err = edits[path.Base(rep.Route)](obj); err != nil {
			return !refuse(w, err.Error())
		}
		p.touch("Plugin", name)
		switch tried := obj.Metadata.Annotations[provisioner.PluginTryAnnotation]; {
		case tried != "":
			p.change("plugin version", st.Version, tried)
		case path.Base(rep.Route) == pluginUpdates:
			p.change("plugin updates", updates, obj.Updates())
		default:
			p.change("held version", was, obj.Spec.Version)
		}
		return true
	})
	if no != nil {
		return nil, no
	}
	return p.done()
}
