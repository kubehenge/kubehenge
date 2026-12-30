package ui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

const (
	privStorage = "Datastore.AllocateSpace"
	privBridge  = "SDN.Use"
)

func storagePath(storage string) string { return "/storage/" + storage }

func bridgePath(zone, bridge, vlan string) string {
	p := "/sdn/zones/" + zone + "/" + bridge
	if vlan != "" {
		p += "/" + vlan
	}
	return p
}

type storageView struct {
	pve.Storage

	Usable bool `json:"usable"`
}

func (s *Server) storages(w http.ResponseWriter, r *http.Request, u user) {
	views, err := s.userStorages(r.Context(), u)
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, views)
}

func (s *Server) userStorages(ctx context.Context, u user) ([]storageView, error) {
	storages, err := s.Accounts.Storages(ctx, u.ticket)
	if err != nil {
		return nil, fmt.Errorf("listing the storages: %w", err)
	}
	var paths []string
	for i := range storages {
		if p := storagePath(storages[i].Storage); !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	asked, err := s.privilegesOn(ctx, u, paths)
	if err != nil {
		return nil, err
	}
	views := make([]storageView, 0, len(storages))
	for i := range storages {
		st := storages[i]
		privs := asked[slices.Index(paths, storagePath(st.Storage))]
		usable := privs.Has(privStorage) && slices.Contains(st.Content, "images")
		views = append(views, storageView{Storage: st, Usable: usable})
	}
	return views, nil
}

func (s *Server) nodes(w http.ResponseWriter, r *http.Request, u user) {
	nodes, err := s.Accounts.Nodes(r.Context(), u.ticket)
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, nodes)
}

type datacenterFirewallView struct {
	State string `json:"state"`
}

func (s *Server) datacenterFirewall(w http.ResponseWriter, r *http.Request, u user) {
	reach, err := s.Accounts.APIReach(r.Context(), u.ticket)
	switch {
	case errors.Is(err, pve.ErrForbidden):
		writeJSON(w, http.StatusOK, datacenterFirewallView{State: "unknown"})
	case err != nil:
		s.proxmoxError(w, r, err)
	case reach.Enabled:
		writeJSON(w, http.StatusOK, datacenterFirewallView{State: "on"})
	default:
		writeJSON(w, http.StatusOK, datacenterFirewallView{State: switchedOff})
	}
}

type haRulesView struct {
	Readable bool            `json:"readable"`
	Offered  bool            `json:"offered,omitempty"`
	Rules    []placementRule `json:"rules"`
}

type placementRule struct {
	pve.HARule

	Allowed []string `json:"allowed"`
}

func (s *Server) haRules(w http.ResponseWriter, r *http.Request, u user) {
	view := haRulesView{Readable: true, Rules: []placementRule{}}
	rules, err := s.Accounts.NodeAffinityRules(r.Context(), u.ticket)
	if errors.Is(err, pve.ErrForbidden) {
		rules, view.Offered, err = s.offeredRules(r.Context(), u)
		view.Readable = view.Offered
	}
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	if !view.Readable {
		writeJSON(w, http.StatusOK, view)
		return
	}
	nodes, err := s.Accounts.Nodes(r.Context(), u.ticket)
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	names := make([]string, 0, len(nodes))
	for _, n := range nodes {
		names = append(names, n.Node)
	}
	for _, rule := range rules {
		if allowed := rule.Allowed(names); len(allowed) > 0 {
			view.Rules = append(view.Rules, placementRule{HARule: rule, Allowed: allowed})
		}
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) offeredRules(ctx context.Context, u user) ([]pve.HARule, bool, error) {
	kube := s.currentKube()
	if kube == nil {
		return nil, false, nil
	}
	cm := &corev1.ConfigMap{}
	err := kube.Get(ctx, client.ObjectKey{Namespace: s.ClassNamespace, Name: provisioner.HARulesName}, cm)
	switch {
	case apierrors.IsNotFound(err) || apierrors.IsForbidden(err):
		return nil, false, nil
	case err != nil:
		s.Log.WarnContext(ctx, "reading the HA rules offered", "error", err)
		return nil, false, nil
	}
	offered, err := provisioner.ParseOfferedRules(cm)
	if err != nil {
		s.Log.WarnContext(ctx, "reading the HA rules offered", "error", err)
		return nil, false, nil
	}
	if may, err := s.placesClusters(ctx, u); err != nil || !may {
		return nil, false, err
	}
	rules := make([]pve.HARule, 0, len(offered))
	for _, o := range offered {
		rules = append(rules, pve.HARule{Rule: o.Rule, Nodes: o.Nodes})
	}
	return rules, true, nil
}

func (s *Server) placesClusters(ctx context.Context, u user) (bool, error) {
	return s.holdsInPool(ctx, u, privChange)
}

func (s *Server) holdsInPool(ctx context.Context, u user, wanted ...string) (bool, error) {
	holds := func(privs pve.Privileges) bool {
		return slices.ContainsFunc(wanted, func(p string) bool { return privs.Has(p) })
	}
	all, err := s.Accounts.AllPrivileges(ctx, u.ticket)
	if err != nil {
		return false, fmt.Errorf("reading the user's privileges: %w", err)
	}
	pool := s.workloadPoolPath()
	for path, privs := range all {
		if (path == pool || strings.HasPrefix(path, pool+"/")) && holds(privs) {
			return true, nil
		}
	}
	// Proxmox VE's full listing names only paths with an ACL entry of their own, so an inherited
	// privilege is asked for by path.
	privs, err := s.Accounts.Privileges(ctx, u.ticket, pool)
	if err != nil {
		return false, fmt.Errorf("reading the user's privileges on %s: %w", pool, err)
	}
	return holds(privs), nil
}

type bridgeView struct {
	pve.Bridge

	Usable bool `json:"usable"`
}

func (s *Server) dns(w http.ResponseWriter, r *http.Request, u user) {
	dns, err := s.Accounts.DNS(r.Context(), u.ticket, r.PathValue("node"))
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, dns)
}

func (s *Server) nodeTimeZone(w http.ResponseWriter, r *http.Request, u user) {
	zone, err := s.Accounts.NodeTimeZone(r.Context(), u.ticket, r.PathValue("node"))
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"timeZone": zone})
}

func (s *Server) bridges(w http.ResponseWriter, r *http.Request, u user) {
	views, err := s.userBridges(r.Context(), u, r.PathValue("node"))
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, views)
}

func (s *Server) userBridges(ctx context.Context, u user, node string) ([]bridgeView, error) {
	bridges, err := s.Accounts.Bridges(ctx, u.ticket, node)
	if err != nil {
		return nil, fmt.Errorf("listing the bridges of %s: %w", node, err)
	}
	paths := make([]string, len(bridges))
	for i := range bridges {
		paths[i] = bridgePath(bridges[i].InZone(), bridges[i].Bridge, "")
	}
	asked, err := s.privilegesOn(ctx, u, paths)
	if err != nil {
		return nil, err
	}
	views := make([]bridgeView, 0, len(bridges))
	for i := range bridges {
		views = append(views, bridgeView{Bridge: bridges[i], Usable: asked[i].Has(privBridge)})
	}
	return views, nil
}
