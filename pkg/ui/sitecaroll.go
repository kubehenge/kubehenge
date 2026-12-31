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

// siteCARoll is what saving a site CA does to the clusters: how many take it, how many replace
// their nodes at once, how many wait for their upgrade window and how many for a free place.
type siteCARoll struct {
	Inherits int `json:"inherits"`
	Now      int `json:"now"`
	Windows  int `json:"windows"`
	Waiting  int `json:"waiting"`
	// Opens is when the first waiting window opens.
	Opens *time.Time `json:"opens,omitempty"`
	// Slow names the clusters that have held their place for over an hour.
	Slow []string `json:"slow,omitempty"`
	// Proxied is how many clusters take the management proxy, and replace their nodes when it changes.
	Proxied int `json:"proxied"`
}

// siteCARollOf plans the rollout of the site CA ca over the clusters, settling being the clusters
// still taking up an earlier one. An upgrade window that names no zone opens in zone, the site's,
// as the controller reads it.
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

// siteCAPlaces tells where the saved Site CA is in force: the appliance and the management nodes from
// what the appliance recorded, the workload clusters from the plan of the rollout against them. A
// place whose state cannot be read is left out.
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

// withWorkloadPlace adds the workload clusters to places: none is left out where no cluster takes the
// Site CA, and those that still replace nodes for it are told as rolling out.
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

// SiteZone is the time zone the controller runs schedules naming none in: the saved site time zone
// when it is one, else UTC.
func (s *Server) SiteZone() string {
	if s.Appliance != nil {
		if saved := s.Appliance.SavedSettings(); saved != nil && provisioner.CheckTimeZone(saved.TimeZone) == nil {
			return saved.TimeZone
		}
	}
	return provisioner.DefaultTimeZone
}

// timeZoneCheck answers whether the server's time zone database knows a time zone name, which is
// the one the controller and the appliance read it with, so that Setup agrees with what saving does.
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

// siteCARollPreview answers what saving a site CA would do to the clusters, so that the interface
// says so before it saves. It validates the authority as saving does, and compares what the
// clusters would get, the saved bundle for the saved Site CA, with what they run.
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
	// Before the first setup there is no management cluster, so no cluster rolls.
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
