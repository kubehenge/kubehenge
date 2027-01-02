package ui

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

const locationQuery = "location"

// place is the Proxmox VE a request is about, and who asks it there.
type place struct {
	accounts Accounts
	ticket   *pve.Ticket
	url      string
	location *provisioner.Location
	pool     string
}

func (p place) id() string {
	if p.location == nil {
		return ""
	}
	return p.location.ID
}

type placeKey struct{}

func (s *Server) at(ctx context.Context, u user) place {
	if p, ok := ctx.Value(placeKey{}).(place); ok {
		return p
	}
	return place{accounts: s.Accounts, ticket: u.ticket, url: s.ProxmoxURL}
}

func added(location string) bool {
	return location != "" && location != provisioner.FirstLocation
}

// reach reads an added Proxmox VE with its own token: the person's ticket never leaves the first one.
func (s *Server) placeAt(ctx context.Context, id string) (place, error) {
	kube := s.currentKube()
	if kube == nil {
		return place{}, fmt.Errorf("location %s: there is no management cluster", id)
	}
	l, err := provisioner.ReadLocation(ctx, kube, s.ClassNamespace, id)
	if err != nil {
		return place{}, err //nolint:wrapcheck // names the location
	}
	secret := &corev1.Secret{}
	name := provisioner.SecretOfLocation(id, "")
	if err = client.IgnoreNotFound(kube.Get(ctx, client.ObjectKey{Namespace: s.ClassNamespace, Name: name}, secret)); err != nil {
		return place{}, fmt.Errorf("location %s: %w", id, err)
	}
	token := string(secret.Data[provisioner.LocationTokenKey])
	if token == "" {
		return place{}, fmt.Errorf("location %s: the Secret %s holds no token", id, name)
	}
	cfg := provisioner.LocationAccess{Location: l}.Config(token)
	accounts, err := s.locationAccounts(cfg)
	if err != nil {
		return place{}, fmt.Errorf("location %s: %w", id, err)
	}
	return place{accounts: accounts, ticket: &pve.Ticket{Token: token}, url: cfg.URL, location: l}, nil
}

func (s *Server) locationAccounts(cfg pve.Config) (Accounts, error) { //nolint:ireturn // tests supply their own accounts
	if s.LocationAccounts != nil {
		return s.LocationAccounts(cfg)
	}
	return pve.NewAccounts(cfg) //nolint:wrapcheck // says what failed
}

// onLocation makes the rest of the request read the Proxmox VE it names, for a person with rights on its pool.
func (s *Server) onLocation(ctx context.Context, w http.ResponseWriter, r *http.Request, u user, id string) (context.Context, bool) {
	if !added(id) || s.at(ctx, u).id() == id {
		return ctx, true
	}
	if !s.require(w, r, u, s.poolsOf(id), privSee) {
		return ctx, false
	}
	p, err := s.placeAt(ctx, id)
	switch {
	case apierrors.IsNotFound(err):
		writeError(w, http.StatusNotFound, "no location "+id+" exists")
	case err != nil:
		writeError(w, http.StatusConflict, err.Error())
	default:
		ctx = context.WithValue(ctx, placeKey{}, p)
		return context.WithValue(ctx, nodesReadKey{}, &nodesRead{}), true
	}
	return ctx, false
}

// located answers for the Proxmox VE of the query's location, the first one where it names none.
func (s *Server) located(next func(http.ResponseWriter, *http.Request, user)) func(http.ResponseWriter, *http.Request, user) {
	return func(w http.ResponseWriter, r *http.Request, u user) {
		if ctx, ok := s.onLocation(r.Context(), w, r, u, r.URL.Query().Get(locationQuery)); ok {
			next(w, r.WithContext(ctx), u)
		}
	}
}

func locationVariableOf(variables map[string]json.RawMessage) string {
	id, _ := stringVariable(variables[provisioner.LocationVariable])
	return id
}

// poolsOf is the ACL path on the first Proxmox VE that says who may use a location.
func (s *Server) poolsOf(location string) string {
	if !added(location) {
		return s.workloadPoolPath()
	}
	return s.workloadPoolPath() + "/" + location
}

func (s *Server) poolOn(location, namespace, name string) (string, error) {
	pool, err := s.poolPath(namespace, name)
	if err != nil || !added(location) {
		return pool, err
	}
	return "/pool/" + provisioner.LocationPool(s.WorkloadPool, location, strings.TrimPrefix(pool, "/pool/")), nil
}

func (s *Server) clusterPool(c *clusterv1.Cluster) (string, error) {
	location, err := provisioner.LocationOf(c)
	if err != nil {
		return "", fmt.Errorf("cluster %s/%s: %w", c.Namespace, c.Name, err)
	}
	return s.poolOn(location, c.Namespace, c.Name)
}

// namedPool is clusterPool for a name alone: a cluster that is gone counts as the first Proxmox VE's.
func (s *Server) namedPool(ctx context.Context, namespace, name string) (string, error) {
	if kube := s.currentKube(); kube != nil {
		c := &clusterv1.Cluster{}
		if err := kube.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, c); err == nil {
			return s.clusterPool(c)
		}
	}
	return s.poolPath(namespace, name)
}

// onCluster makes what follows read the Proxmox VE the cluster's VMs are on.
func (s *Server) onCluster(ctx context.Context, c *clusterv1.Cluster) (context.Context, error) {
	location, err := provisioner.LocationOf(c)
	if err != nil || !added(location) {
		return ctx, err //nolint:wrapcheck // names the variable
	}
	p, err := s.placeAt(ctx, location)
	if err != nil {
		return ctx, err
	}
	names, err := provisioner.NamesFor(p.location.Spec.WorkloadPool, c.Namespace, c.Name)
	if err != nil {
		return ctx, fmt.Errorf("cluster %s/%s: %w", c.Namespace, c.Name, err)
	}
	p.pool = names.Pool
	return context.WithValue(ctx, placeKey{}, p), nil
}

// poolMembers reads a cluster's pool where its VMs are, which on an added Proxmox VE has another path than on the first.
func (s *Server) poolMembers(ctx context.Context, u user, poolPath string) ([]pve.Member, error) {
	p := s.at(ctx, u)
	return p.accounts.PoolMembers(ctx, p.ticket, cmp.Or(p.pool, strings.TrimPrefix(poolPath, "/pool/"))) //nolint:wrapcheck // says what it read
}

// membersByPool are the VMs a Proxmox VE has, by pool.
func membersByPool(ctx context.Context, p place) (map[string][]pve.Member, error) {
	vms, err := p.accounts.VMs(ctx, p.ticket)
	if err != nil {
		return nil, fmt.Errorf("listing the VMs: %w", err)
	}
	pools := map[string][]pve.Member{}
	for i := range vms {
		pools[vms[i].Pool] = append(pools[vms[i].Pool], vms[i])
	}
	return pools, nil
}

// seenAt is the class as a Proxmox VE sees it: its templates, storages and bridges.
func (s *Server) seenAt(ctx context.Context, class *clusterv1.ClusterClass, location string) (*clusterv1.ClusterClass, error) {
	kube := s.currentKube()
	if !added(location) || kube == nil {
		return class, nil
	}
	return provisioner.ClassOn(ctx, kube, class, location) //nolint:wrapcheck // names the location
}

func (s *Server) allLocations(ctx context.Context) []*provisioner.Location {
	kube := s.currentKube()
	if kube == nil {
		return nil
	}
	locations, err := provisioner.Locations(ctx, kube, s.ClassNamespace)
	if err != nil {
		s.Log.WarnContext(ctx, "listing the locations", "error", err)
		return nil
	}
	return slices.DeleteFunc(locations, func(l *provisioner.Location) bool {
		return strings.HasPrefix(l.ID, appliance.LocationProbeName)
	})
}

type placeChoice struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	NotReady  string    `json:"notReady,omitempty"`
	AwaySince time.Time `json:"awaySince,omitzero"`
	Create    bool      `json:"create"`
}

// places are the Proxmox VEs a person chooses among, none where there is only the first.
func (s *Server) places(w http.ResponseWriter, r *http.Request, u user) {
	choices := []placeChoice{}
	locations := s.allLocations(r.Context())
	if len(locations) == 0 {
		writeJSON(w, http.StatusOK, choices)
		return
	}
	paths := []string{s.workloadPoolPath()}
	for _, l := range locations {
		paths = append(paths, s.poolsOf(l.ID))
	}
	held, err := s.privilegesOn(r.Context(), u, paths)
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	choices = append(choices, placeChoice{ID: provisioner.FirstLocation, Name: s.firstName(), Create: held[0].Has(privChange)})
	for i, l := range locations {
		if !held[i+1].Has(privSee) {
			continue
		}
		c := placeChoice{ID: l.ID, Name: l.Name(), NotReady: l.NotReady(), Create: held[i+1].Has(privChange)}
		c.AwaySince, _ = l.UnreachableSince(s.now())
		choices = append(choices, c)
	}
	writeJSON(w, http.StatusOK, choices)
}

func (s *Server) firstName() string {
	if u, err := url.Parse(s.ProxmoxURL); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return "First"
}
