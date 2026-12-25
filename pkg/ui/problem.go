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

// problemRequest is a failure to report: the step that failed and its error.
type problemRequest struct {
	Step  string `json:"step"`
	Error string `json:"error"`
}

// problemErrorMost bounds the error a request carries. The address cuts it further.
const problemErrorMost = 20000

// clusterProblem answers a failure of a cluster: the cause, when a check knows it, else the bug
// form prefilled. Kubehenge sends nothing itself.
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

// setupProblem is clusterProblem for a run or upgrade of the management cluster or the appliance.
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
	// A finding the run's error does not name stands beside the report, never in place of it.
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

// settingsCause is the first thing the setup's own checks refuse in the saved settings: an address
// taken, a name that does not resolve, a full storage, a Site CA that does not hold. Named tells
// whether the failed run's error holds it, so that it is the run's cause.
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

// nodeAddressCause finds a node address of the cluster that another machine holds: a Proxmox VE
// node, the appliance or the management cluster, or a host that answers while no node of the
// cluster has it.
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
		// Only a MAC that is not one of the cluster's VMs names another machine. A cluster's own VM
		// that booted and did not join answers too, and no MAC known, off this layer 2, says nothing.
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

// clusterMACs are the MAC addresses of the cluster's VMs' network cards, read from Proxmox VE. It
// is not ok when they cannot be read, as then no address can be told from the cluster's own.
func (s *Server) clusterMACs(ctx context.Context, u user, c *clusterv1.Cluster) ([]string, bool) {
	pool, err := s.poolPath(c.Namespace, c.Name)
	if err != nil {
		return nil, false
	}
	members, err := s.Accounts.PoolMembers(ctx, u.ticket, strings.TrimPrefix(pool, "/pool/"))
	if err != nil {
		return nil, false
	}
	var macs []string
	for i := range members {
		found, err := s.Accounts.VMMACs(ctx, u.ticket, members[i].Node, members[i].VMID)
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

// nodeAddressList are the addresses the cluster's nodes are given, as many as a check reads.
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

// ownAddresses are the addresses the cluster's machines report.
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

// managementBundle hands out the management cluster's support bundle: the run's log, why the
// cluster is not ready, the warnings and the logs. It holds the logs whole, so it needs what the
// setup does.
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
