package ui

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type siteCARoll struct {
	Inherits int        `json:"inherits"`
	Now      int        `json:"now"`
	Windows  int        `json:"windows"`
	Waiting  int        `json:"waiting"`
	Opens    *time.Time `json:"opens,omitempty"`
	Slow     []string   `json:"slow,omitempty"`
	Proxied  int        `json:"proxied"`
}

func siteCARollOf(ca, zone, classNamespace string, clusters []clusterv1.Cluster, settling map[client.ObjectKey]bool, now time.Time) siteCARoll {
	rolls := provisioner.SiteRollClusters(clusters, classNamespace, settling)
	for i := range rolls {
		if p := rolls[i].Policy; p != nil && p.Window.TimeZone == "" {
			p.Window.TimeZone = zone
		}
	}
	plan := provisioner.PlanSiteRoll(strings.TrimSpace(ca), rolls, provisioner.SiteRollLimit, now)
	out := siteCARoll{Inherits: plan.Inherits, Now: len(plan.Now), Windows: len(plan.Windows), Waiting: len(plan.Waiting)}
	for _, k := range provisioner.SiteRollSlow(clusters, settling, now) {
		out.Slow = append(out.Slow, k.String())
	}
	for _, w := range plan.Windows {
		if out.Opens == nil || w.Opens.Before(*out.Opens) {
			opens := w.Opens.UTC()
			out.Opens = &opens
		}
	}
	return out
}

func (s *Server) siteCAPlaces(ctx context.Context) []appliance.SitePlace {
	places := s.Appliance.SitePlaces()
	kube := s.currentKube()
	if len(places) == 0 || kube == nil {
		return places
	}
	var list clusterv1.ClusterList
	if err := kube.List(ctx, &list); err != nil {
		return places
	}
	now := time.Now()
	saved := s.Appliance.SavedSettings()
	roll := siteCARollOf(s.Appliance.SiteTrustFor(saved.SiteCA), s.SiteZone(), s.ClassNamespace, list.Items, provisioner.SiteRollSettling(ctx, kube, list.Items, now), now)
	return withWorkloadPlace(places, roll)
}

func withWorkloadPlace(places []appliance.SitePlace, roll siteCARoll) []appliance.SitePlace {
	if roll.Inherits == 0 {
		return places
	}
	state := appliance.SiteInUse
	if roll.Now+roll.Windows+roll.Waiting > 0 {
		state = "Rolling out"
	}
	if len(roll.Slow) > 0 {
		state = "Rolling out, slow: " + strings.Join(roll.Slow, ", ")
	}
	return append(places, appliance.SitePlace{Place: "Workload clusters", State: state})
}

func (s *Server) SiteZone() string {
	if s.Appliance != nil {
		if saved := s.Appliance.SavedSettings(); saved != nil && provisioner.CheckTimeZone(saved.TimeZone) == nil {
			return saved.TimeZone
		}
	}
	return provisioner.DefaultTimeZone
}

func (s *Server) timeZoneCheck(w http.ResponseWriter, r *http.Request, u user) {
	if s.Appliance == nil {
		writeError(w, http.StatusNotFound, "this interface does not manage its management cluster")
		return
	}
	var req struct {
		TimeZone string `json:"timeZone"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	if provisioner.CheckTimeZone(req.TimeZone) != nil {
		writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf("Unknown time zone %q. Use an IANA name, such as Europe/Zurich.", req.TimeZone))
		return
	}
	writeJSON(w, http.StatusOK, struct{}{})
}

func (s *Server) siteCARollPreview(w http.ResponseWriter, r *http.Request, u user) {
	if s.Appliance == nil {
		writeError(w, http.StatusNotFound, "this interface does not manage its management cluster")
		return
	}
	var req struct {
		SiteCA string `json:"siteCA"`
	}
	if !readObjectJSON(w, r, &req) {
		return
	}
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	check := appliance.Settings{SiteCA: req.SiteCA}
	if err := check.ValidateSiteDefaults(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	var list clusterv1.ClusterList
	now := time.Now()
	var settling map[client.ObjectKey]bool
	if kube := s.currentKube(); kube != nil {
		if err := kube.List(r.Context(), &list); err != nil {
			s.kubeError(w, r, err)
			return
		}
		settling = provisioner.SiteRollSettling(r.Context(), kube, list.Items, now)
	}
	roll := siteCARollOf(s.Appliance.SiteTrustFor(check.SiteCA), s.SiteZone(), s.ClassNamespace, list.Items, settling, now)
	roll.Proxied = provisioner.ProxyInheritors(list.Items, s.ClassNamespace)
	writeJSON(w, http.StatusOK, roll)
}
