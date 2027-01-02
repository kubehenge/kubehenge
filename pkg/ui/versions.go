package ui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

const kubeadmClassUnread = "the kubeadm cluster class could not be read"

type versionsView struct {
	Versions []string `json:"versions"`
	Older    []string `json:"older,omitempty"`
	Stable   string   `json:"stable,omitempty"`
	Error    string   `json:"error,omitempty"`
}

type releaseCache struct {
	mu   sync.Mutex
	seen map[string]cachedRelease
}

type cachedRelease struct {
	view    versionsView
	fetched time.Time
}

const releaseCacheFor = 10 * time.Minute

func (s *Server) versions(w http.ResponseWriter, r *http.Request, u user) {
	switch d := r.PathValue("distribution"); d {
	case string(templates.Kubeadm):
		nodeOS := templates.DefaultNodeOS
		if q := r.URL.Query().Get("nodeOS"); q != "" {
			o, err := templates.ParseNodeOS(q)
			if err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			nodeOS = o
		}
		writeJSON(w, http.StatusOK, s.kubeadmVersions(r.Context(), s.at(r.Context(), u).id(), nodeOS))
	case string(templates.RKE2), string(templates.K3s), string(templates.Talos):
		writeJSON(w, http.StatusOK, s.publishedVersions(r.Context(), d))
	default:
		writeError(w, http.StatusNotFound, "no such distribution")
	}
}

type talosReleasesView struct {
	Templates  []string            `json:"templates"`
	Releases   []string            `json:"releases"`
	Default    string              `json:"default"`
	Kubernetes map[string][]string `json:"kubernetes"`
	Error      string              `json:"error,omitempty"`
}

const talosReleasesCacheKey = "talos-releases"

func (s *Server) talosReleases(w http.ResponseWriter, r *http.Request, u user) {
	view := talosReleasesView{Templates: []string{}, Releases: []string{}, Default: templates.DefaultTalosVersion}
	if kube := s.currentKube(); kube != nil {
		class := &clusterv1.ClusterClass{}
		err := kube.Get(r.Context(), client.ObjectKey{Namespace: s.ClassNamespace, Name: provisioner.ClassPrefix + string(templates.Talos)}, class)
		if err == nil {
			class, err = s.seenAt(r.Context(), class, s.at(r.Context(), u).id())
		}
		if err == nil {
			view.Templates = append(view.Templates, provisioner.ClassTalosTemplates(class)...)
		}
	}
	releases, err := s.cachedTalosReleases(r.Context())
	if err != nil {
		view.Error = err.Error()
	}
	view.Releases = releases
	view.Kubernetes = map[string][]string{}
	for _, v := range slices.Concat(view.Templates, view.Releases, []string{view.Default}) {
		minors, err := templates.TalosKubernetesMinors(v)
		if err != nil {
			continue
		}
		view.Kubernetes[v] = make([]string, 0, len(minors))
		for _, m := range minors {
			view.Kubernetes[v] = append(view.Kubernetes[v], fmt.Sprintf("1.%d", m))
		}
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) cachedTalosReleases(ctx context.Context) ([]string, error) {
	if s.TalosReleases == nil {
		return []string{}, errors.New("this interface does not read the Talos releases")
	}
	c := &s.releaseCache
	c.mu.Lock()
	cached, ok := c.seen[talosReleasesCacheKey]
	c.mu.Unlock()
	if ok && time.Since(cached.fetched) < releaseCacheFor {
		return cached.view.Versions, nil
	}
	all, err := s.TalosReleases(ctx)
	if err != nil {
		s.Log.WarnContext(ctx, "reading the Talos releases", "error", err)
		return []string{}, fmt.Errorf("the Talos releases could not be read: %w", err)
	}
	known := slices.DeleteFunc(slices.Clone(all), func(v string) bool {
		_, err := templates.TalosKubernetesMinors(v)
		return err != nil
	})
	out := templates.NewestOfEachMinor(known)
	c.mu.Lock()
	if c.seen == nil {
		c.seen = map[string]cachedRelease{}
	}
	c.seen[talosReleasesCacheKey] = cachedRelease{view: versionsView{Versions: out}, fetched: time.Now()}
	c.mu.Unlock()
	return out, nil
}

func (s *Server) publishedVersions(ctx context.Context, distribution string) versionsView {
	if s.Releases == nil {
		return versionsView{Versions: []string{}, Error: "this interface does not read release channels"}
	}
	c := &s.releaseCache
	c.mu.Lock()
	cached, ok := c.seen[distribution]
	c.mu.Unlock()
	if ok && time.Since(cached.fetched) < releaseCacheFor {
		return cached.view
	}
	ch, err := s.Releases.Channels(ctx, distribution, templates.DefaultNodeOS)
	if err != nil {
		s.Log.WarnContext(ctx, "reading release channels", "distribution", distribution, "error", err)
		return versionsView{Versions: []string{}, Error: "the release channels could not be read: " + err.Error()}
	}
	o := ch.Versions()
	view := versionsView{Versions: o.Current, Older: o.Older, Stable: o.Stable}
	c.mu.Lock()
	if c.seen == nil {
		c.seen = map[string]cachedRelease{}
	}
	c.seen[distribution] = cachedRelease{view: view, fetched: time.Now()}
	c.mu.Unlock()
	return view
}

func (s *Server) kubeadmVersions(ctx context.Context, location string, nodeOS templates.NodeOS) versionsView {
	kube := s.currentKube()
	if kube == nil {
		return versionsView{Versions: []string{}, Error: "the management cluster is not set up yet"}
	}
	class := &clusterv1.ClusterClass{}
	if err := kube.Get(ctx, client.ObjectKey{Namespace: s.ClassNamespace, Name: provisioner.ClassPrefix + string(templates.Kubeadm)}, class); err != nil {
		s.Log.WarnContext(ctx, "reading the kubeadm ClusterClass", "error", err)
		return versionsView{Versions: []string{}, Error: kubeadmClassUnread}
	}
	class, err := s.seenAt(ctx, class, location)
	if err != nil {
		s.Log.WarnContext(ctx, "reading the kubeadm ClusterClass", "error", err)
		return versionsView{Versions: []string{}, Error: kubeadmClassUnread}
	}
	raw, ok := class.Annotations[provisioner.KubeadmVersionsAnnotation]
	if !ok {
		return versionsView{Versions: []string{}, Error: "templates not checked yet. Try again in a minute"}
	}
	recorded, err := provisioner.ParseKubeadmVersions(raw)
	if err != nil {
		s.Log.WarnContext(ctx, "reading the kubeadm ClusterClass", "error", err)
		return versionsView{Versions: []string{}, Error: kubeadmClassUnread}
	}
	view := versionsView{Versions: templates.NewestOfEachMinor(recorded[nodeOS.String()])}
	if len(view.Versions) == 0 {
		view.Error = "no kubeadm VM template on " + provisioner.NodeOSTitle(nodeOS) + " yet. An administrator builds it in Administration"
	}
	return view
}
