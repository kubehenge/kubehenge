package ui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/plugin"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

type pluginIndexListed struct {
	Name    string     `json:"name"`
	URL     string     `json:"url"`
	Read    *time.Time `json:"read,omitempty"`
	Message string     `json:"message,omitempty"`
}

type pluginOfferView struct {
	Name      string `json:"name"`
	Publisher string `json:"publisher"`
	Version   string `json:"version"`
	Index     string `json:"index"`
}

// pluginFrom says where an outside plugin to install comes from: an added index, or a signed file.
type pluginFrom struct {
	Index     string `json:"index,omitempty"`
	File      string `json:"file,omitempty"`
	Signature string `json:"signature,omitempty"`
	PublicKey string `json:"publicKey,omitempty"`
	// Version and SHA256 are those of the index's file as it was reviewed.
	Version string `json:"version,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
}

func (f *pluginFrom) spec() *provisioner.PluginSpec {
	return &provisioner.PluginSpec{Index: f.Index, PublicKey: f.PublicKey}
}

func (s *Server) outsidePluginRoutes(mux router) {
	mux.HandleFunc("POST /api/plugins/{plugin}/review", s.managed(s.reviewPlugin))
	mux.HandleFunc("POST /api/plugins/{plugin}/install", s.managed(s.installPlugin))
	mux.HandleFunc("POST /api/plugins/{plugin}/remove", s.managed(s.removePlugin))
	mux.HandleFunc("POST /api/plugin-indexes/{plugin}/add", s.managed(s.addPluginIndex))
	mux.HandleFunc("POST /api/plugin-indexes/{plugin}/remove", s.managed(s.removePluginIndex))
}

func (s *Server) pluginStore(kube client.Client) provisioner.PluginStore {
	return provisioner.PluginStore{Kube: kube, Namespace: s.ClassNamespace}
}

// outsidePlugins adds the added indexes and what they list that is not installed.
func (s *Server) outsidePlugins(ctx context.Context, kube client.Client, v *pluginsView, installed []*provisioner.Plugin) error {
	indexes, err := provisioner.ListPluginIndexes(ctx, kube, s.ClassNamespace)
	if err != nil {
		return err //nolint:wrapcheck // says what failed
	}
	for _, index := range indexes {
		listed := pluginIndexListed{Name: index.Metadata.Name, URL: index.Spec.URL, Message: index.Status.Message}
		if index.Status.Read != nil {
			listed.Read = &index.Status.Read.Time
		}
		v.Indexes = append(v.Indexes, listed)
		offers, err := s.pluginStore(kube).Offers(ctx, index.Metadata.Name)
		if err != nil {
			return err //nolint:wrapcheck // says what failed
		}
		for _, e := range offers {
			here := func(p *provisioner.Plugin) bool { return p.Metadata.Name == e.Name }
			if len(e.Versions) == 0 || !strings.Contains(e.Name, ".") || slices.ContainsFunc(installed, here) {
				continue
			}
			v.Offers = append(v.Offers, pluginOfferView{
				Name: e.Name, Publisher: e.Publisher, Version: provisioner.NewestListed(e).Version, Index: index.Metadata.Name,
			})
		}
	}
	return nil
}

// exportIn is the exported plugin the request's file is, if it is one of the plugin asked for.
func exportIn(name string, from *pluginFrom) (*plugin.Export, bool, error) {
	if from.Index != "" {
		return nil, false, nil
	}
	e, ok, err := plugin.ParseExport([]byte(from.File))
	if ok && err == nil && e.Name != name {
		err = fmt.Errorf("the file is of %s, not %s", e.Name, name)
	}
	return e, ok, err
}

// chartVia reaches the charts through the mirrors the management cluster uses.
func (s *Server) chartVia(ctx context.Context, store provisioner.PluginStore) plugin.Via {
	authority := ""
	if s.Appliance != nil {
		if saved := s.Appliance.SavedSettings(); saved != nil && saved.ChartRepositories != nil {
			authority = saved.ChartRepositories.CABundle
		}
	}
	return store.ChartVia(ctx, authority)
}

// reviewed reads the file the request names and what it would put into a cluster.
func (s *Server) reviewed(ctx context.Context, kube client.Client, name string, from *pluginFrom) (provisioner.PluginReview, error) {
	store := s.pluginStore(kube)
	if e, ok, err := exportIn(name, from); ok {
		if err != nil {
			return provisioner.PluginReview{}, err
		}
		return store.ReviewExport(ctx, e, s.chartVia(ctx, store)) //nolint:wrapcheck // says what failed
	}
	raw, source := []byte(from.File), "a signed file"
	if from.Index != "" {
		var err error
		if raw, err = store.Listed(ctx, from.Index, name); err != nil {
			return provisioner.PluginReview{}, err //nolint:wrapcheck // says what failed
		}
		source = "the index " + from.Index
	}
	found, err := provisioner.ReviewPlugin(ctx, raw, source, s.chartVia(ctx, store))
	if err == nil && found.Name != name {
		err = fmt.Errorf("the file is of %s, not %s", found.Name, name)
	}
	if err != nil {
		return found, err
	}
	err = store.Compare(ctx, &found, raw, from.Signature, from.spec())
	return found, err //nolint:wrapcheck // says what failed
}

func (s *Server) install(ctx context.Context, kube client.Client, name string, from *pluginFrom) error {
	store := s.pluginStore(kube)
	if from.Index != "" {
		return store.InstallListed(ctx, from.Index, name, provisioner.Reviewed{Version: from.Version, SHA256: from.SHA256}) //nolint:wrapcheck // says what failed
	}
	if e, ok, err := exportIn(name, from); ok {
		if err == nil {
			_, err = store.InstallExport(ctx, e)
		}
		return err //nolint:wrapcheck // says what failed
	}
	if _, err := provisioner.ReviewedName([]byte(from.File), name); err != nil {
		return err //nolint:wrapcheck // says what failed
	}
	_, err := store.InstallFile(ctx, []byte(from.File), from.Signature, from.PublicKey)
	return err //nolint:wrapcheck // says what failed
}

func (s *Server) reviewPlugin(w http.ResponseWriter, r *http.Request, u user) {
	var from pluginFrom
	if !s.require(w, r, u, "/", setupPrivileges...) || !readObjectJSON(w, r, &from) {
		return
	}
	found, err := s.reviewed(r.Context(), u.kube, r.PathValue("plugin"), &from)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, found)
}

func (s *Server) installPlugin(w http.ResponseWriter, r *http.Request, u user) {
	var from pluginFrom
	if !s.require(w, r, u, "/", setupPrivileges...) || !readObjectJSON(w, r, &from) {
		return
	}
	name := r.PathValue("plugin")
	s.pluginDone(w, r, s.install(r.Context(), u.kube, name, &from), "Installed "+name)
}

func (s *Server) removePlugin(w http.ResponseWriter, r *http.Request, u user) {
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	name := r.PathValue("plugin")
	s.pluginDone(w, r, s.pluginStore(u.kube).Remove(r.Context(), name), "Removed "+name)
}

func (s *Server) addPluginIndex(w http.ResponseWriter, r *http.Request, u user) {
	var req struct {
		URL       string `json:"url"`
		PublicKey string `json:"publicKey"`
	}
	if !s.require(w, r, u, "/", setupPrivileges...) || !readJSON(w, r, &req) {
		return
	}
	name := r.PathValue("plugin")
	s.pluginDone(w, r, s.pluginStore(u.kube).AddIndex(r.Context(), name, req.URL, req.PublicKey), "Added "+name)
}

func (s *Server) removePluginIndex(w http.ResponseWriter, r *http.Request, u user) {
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	name := r.PathValue("plugin")
	s.pluginDone(w, r, s.pluginStore(u.kube).RemoveIndex(r.Context(), name), "Removed "+name)
}

func (s *Server) pluginDone(w http.ResponseWriter, r *http.Request, err error, said string) {
	var status interface{ Status() metav1.Status }
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]string{"message": said})
	case errors.As(err, &status):
		s.kubeError(w, r, err)
	default:
		writeError(w, http.StatusConflict, err.Error())
	}
}
