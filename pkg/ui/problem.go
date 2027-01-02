package ui

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/diagnose"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/release"
)

type problemRequest struct {
	Step  string `json:"step"`
	Error string `json:"error"`
}

const problemErrorMost = 20000

func (s *Server) clusterProblem(w http.ResponseWriter, r *http.Request, u user) {
	c, _, ok := s.cluster(w, r, u)
	if !ok {
		return
	}
	var req problemRequest
	if !readJSON(w, r, &req) {
		return
	}
	if cause := s.nodeAddressCause(r.Context(), u, c); cause != nil {
		writeJSON(w, http.StatusOK, diagnose.Outcome{Cause: cause})
		return
	}
	dist := strings.TrimPrefix(c.Spec.Topology.ClassRef.Name, provisioner.ClassPrefix)
	writeJSON(w, http.StatusOK, diagnose.Outcome{URL: s.report(r.Context(), u, dist, req).URL()})
}

func (s *Server) setupProblem(w http.ResponseWriter, r *http.Request, u user) {
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	var req problemRequest
	if !readJSON(w, r, &req) {
		return
	}
	cause, named := s.settingsCause(r.Context(), u, req.Error)
	if named {
		writeJSON(w, http.StatusOK, diagnose.Outcome{Cause: cause})
		return
	}
	writeJSON(w, http.StatusOK, diagnose.Outcome{Cause: cause, URL: s.report(r.Context(), u, "", req).URL()})
}

func (s *Server) report(ctx context.Context, u user, distribution string, req problemRequest) *diagnose.Report {
	proxmox, err := s.Accounts.Version(ctx, u.ticket)
	if err != nil {
		proxmox = "unknown"
	}
	return &diagnose.Report{
		Kubehenge: release.Version, Proxmox: proxmox, Distribution: distribution,
		Step: req.Step, Error: req.Error[:min(len(req.Error), problemErrorMost)],
	}
}

func (s *Server) settingsCause(ctx context.Context, u user, runError string) (*diagnose.Cause, bool) {
	if s.Appliance == nil {
		return nil, false
	}
	saved := s.Appliance.SavedSettings()
	if saved == nil {
		return nil, false
	}
	findings, _, err := s.setupPreflight(ctx, u, saved)
	if err != nil {
		return nil, false
	}
	return namedCause(findings.Errors, runError)
}

func namedCause(findings []string, runError string) (*diagnose.Cause, bool) {
	if len(findings) == 0 {
		return nil, false
	}
	const fix = "Correct it in the settings on the Administration page, then run again."
	for _, f := range findings {
		if f != "" && strings.Contains(runError, f) {
			return &diagnose.Cause{What: f, Fix: fix}, true
		}
	}
	return &diagnose.Cause{What: "The saved settings also fail a check: " + findings[0], Fix: fix}, false
}

func (s *Server) nodeAddressCause(ctx context.Context, u user, c *clusterv1.Cluster) *diagnose.Cause {
	check := nodeAddressList(c)
	own, ok := ownAddresses(ctx, u, c)
	if !ok {
		return nil
	}
	known := s.knownHosts(ctx, u)
	for _, a := range check {
		if slices.ContainsFunc(known, func(k [2]netip.Addr) bool { return k[0].Compare(a) <= 0 && a.Compare(k[1]) <= 0 }) {
			return addressCause(fmt.Sprintf("%s is the address of a Proxmox VE node, the appliance or the management cluster", a))
		}
	}
	var unclaimed []netip.Addr
	for _, a := range check {
		if !own[a.String()] {
			unclaimed = append(unclaimed, a)
		}
	}
	ownMACs, ok := s.clusterMACs(ctx, u, c)
	if !ok {
		return nil
	}
	for _, a := range slices.SortedFunc(maps.Keys(s.probe(ctx, unclaimed)), netip.Addr.Compare) {
		if mac := s.neighbourMAC(a); mac != "" && !slices.Contains(ownMACs, mac) {
			return addressCause(fmt.Sprintf("%s answers, and no node of %s has it. Another machine holds it", a, c.Name))
		}
	}
	return nil
}

func (s *Server) neighbourMAC(a netip.Addr) string {
	if s.Neighbour != nil {
		return strings.ToLower(s.Neighbour(a))
	}
	return appliance.NeighbourMAC(a)
}

func (s *Server) clusterMACs(ctx context.Context, u user, c *clusterv1.Cluster) ([]string, bool) {
	pool, err := s.clusterPool(c)
	if err != nil {
		return nil, false
	}
	if ctx, err = s.onCluster(ctx, c); err != nil {
		return nil, false
	}
	members, err := s.poolMembers(ctx, u, pool)
	if err != nil {
		return nil, false
	}
	var macs []string
	for i := range members {
		p := s.at(ctx, u)
		found, err := p.accounts.VMMACs(ctx, p.ticket, members[i].Node, members[i].VMID)
		if err != nil {
			return nil, false
		}
		for _, mac := range found {
			macs = append(macs, strings.ToLower(mac))
		}
	}
	return macs, true
}

func addressCause(what string) *diagnose.Cause {
	return &diagnose.Cause{What: what, Fix: "Give the cluster's nodes free addresses, or stop the other machine, then create the nodes again."}
}

func nodeAddressList(c *clusterv1.Cluster) []netip.Addr {
	spans, err := provisioner.NodeAddresses(c)
	if err != nil {
		return nil
	}
	var check []netip.Addr
	for _, span := range spans {
		for a := span[0]; a.IsValid() && a.Compare(span[1]) <= 0 && len(check) < checkMost; a = a.Next() {
			check = append(check, a)
		}
	}
	return check
}

func ownAddresses(ctx context.Context, u user, c *clusterv1.Cluster) (map[string]bool, bool) {
	var machines clusterv1.MachineList
	if err := u.kube.List(ctx, &machines, client.InNamespace(c.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name}); err != nil {
		return nil, false
	}
	own := map[string]bool{}
	for i := range machines.Items {
		for _, a := range machines.Items[i].Status.Addresses {
			own[a.Address] = true
		}
	}
	return own, true
}

func (s *Server) managementBundle(w http.ResponseWriter, r *http.Request, u user) {
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	kube := s.currentKube()
	if kube == nil {
		writeError(w, http.StatusServiceUnavailable, "the management cluster is not set up yet")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), supportBundleDeadline)
	defer cancel()
	src := &diagnose.Source{Kube: kube, ControllerNamespace: s.ClassNamespace, Now: s.now}
	if s.NewClientset != nil {
		cs, err := s.NewClientset()
		if err != nil {
			s.Log.ErrorContext(ctx, "a client for a management bundle", "error", err)
			writeError(w, http.StatusBadGateway, kubeCause(err))
			return
		}
		src.Clientset = cs
		src.Explain = func(ctx context.Context) []string { return appliance.ExplainFailure(ctx, cs, kube) }
	}
	if s.Appliance != nil {
		src.Journal = diagnose.ApplianceJournal
		if job := s.Appliance.Current(); job != nil {
			src.RunLog = func() []string { return job.Log }
		}
	}
	s.updaterSource(ctx, src, u)
	var buf bytes.Buffer
	if err := diagnose.WriteManagement(ctx, &buf, src); err != nil {
		s.Log.ErrorContext(ctx, "writing a management bundle", "error", err)
		writeError(w, http.StatusBadGateway, "the support bundle could not be written")
		return
	}
	s.Log.InfoContext(ctx, "handed out management support bundle", "user", u.ticket.Username)
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", diagnose.ManagementName(s.now())))
	_, _ = w.Write(buf.Bytes())
}
