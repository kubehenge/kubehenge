package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

const (
	maxImport      = 64 << 20
	specEvery      = time.Minute
	storedSpecWait = 10 * time.Second
)

func (s *Server) dismissBackupWarning(w http.ResponseWriter, r *http.Request, u user) {
	if !s.mayBackUpManagement(w, r, u) {
		return
	}
	switch err := s.Appliance.DismissEtcdBackupWarning(u.ticket.Username); {
	case errors.Is(err, appliance.ErrNoWarning):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.Log.Warn("management cluster backup warning dismissed", "user", u.ticket.Username)
	writeJSON(w, http.StatusOK, s.managementBackupsOf(r.Context()))
}

func (s *Server) exportManagement(w http.ResponseWriter, r *http.Request, u user) {
	var req struct {
		Passphrase       string `json:"passphrase"`
		ExportPassphrase string `json:"exportPassphrase"`
	}
	if !readJSON(w, r, &req) || !s.mayBackUpManagement(w, r, u) {
		return
	}
	done, ok := s.reservePassphrase(w, u)
	if !ok {
		return
	}
	bundle, err := s.Appliance.ExportState(r.Context(), req.Passphrase, req.ExportPassphrase)
	if errors.Is(err, appliance.ErrNoEtcdBackups) {
		done(false, false)
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if !checkPassphrase(w, done, err) {
		return
	}
	s.Log.Warn("management cluster state exported", "user", u.ticket.Username)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="kubehenge-export.age"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(bundle)
}

func (s *Server) snapshotKey(w http.ResponseWriter, r *http.Request, u user) {
	var req struct {
		Passphrase string `json:"passphrase"`
	}
	if !readJSON(w, r, &req) || !s.mayBackUpManagement(w, r, u) {
		return
	}
	done, ok := s.reservePassphrase(w, u)
	if !ok {
		return
	}
	key, err := s.Appliance.SnapshotKey(r.Context(), req.Passphrase)
	if errors.Is(err, appliance.ErrNoEtcdBackups) {
		done(false, false)
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if !checkPassphrase(w, done, err) {
		return
	}
	s.Log.Warn("management cluster snapshot key downloaded", "user", u.ticket.Username)
	w.Header().Set("Content-Type", "text/plain")
	w.Header().Set("Content-Disposition", `attachment; filename="kubehenge-snapshot-key.txt"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(key)
}

func (s *Server) importManagement(w http.ResponseWriter, r *http.Request, u user) {
	var req struct {
		Bundle           []byte `json:"bundle"`
		ExportPassphrase string `json:"exportPassphrase"`
	}
	if !s.mayBackUpManagement(w, r, u) {
		return
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxImport))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "malformed request: "+decodeProblem(err))
		return
	}
	done, ok := s.reservePassphrase(w, u)
	if !ok {
		return
	}
	unreadable, err := s.Appliance.ImportState(r.Context(), req.Bundle, req.ExportPassphrase)
	done(errors.Is(err, appliance.ErrExportPassphrase), false)
	switch {
	case errors.Is(err, appliance.ErrExportPassphrase):
		writeError(w, http.StatusForbidden, err.Error())
		return
	case jobConflict(err), errors.Is(err, appliance.ErrHasState):
		writeError(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	s.Log.Warn("management cluster state imported", "user", u.ticket.Username, "unreadableSpecs", unreadable)
	v := s.managementBackupsOf(r.Context())
	v.SpecWarning = specsOlderThanImport(unreadable)
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) recreateManagement(w http.ResponseWriter, r *http.Request, u user) {
	var req struct {
		Passphrase string   `json:"passphrase"`
		Nodes      []string `json:"nodes,omitempty"`
	}
	if !readJSON(w, r, &req) || !s.mayBackUpManagement(w, r, u) {
		return
	}
	a := s.Appliance
	placed, ok := s.recreationPlacement(w, r, u, req.Nodes)
	if !ok {
		return
	}
	ticket, adjust, done := s.recreationTicket(w, r, u)
	if done == nil {
		return
	}
	err := a.RecreateManagement(r.Context(), r.PathValue("name"), req.Passphrase, req.Nodes, placed, ticket, s.applied(ticket, req.Passphrase), adjust...)
	if jobConflict(err) {
		done(false, false)
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if !checkPassphrase(w, done, err) {
		return
	}
	s.Log.Warn("management cluster recreation started", "user", u.ticket.Username, "snapshot", r.PathValue("name"))
	writeJSON(w, http.StatusAccepted, a.Current())
}

func (s *Server) recreationPlacement(w http.ResponseWriter, r *http.Request, u user, nodes []string) ([]string, bool) {
	saved := s.Appliance.SavedSettings()
	if saved == nil {
		return nil, true
	}
	sight, err := s.readMembers(r.Context(), u)
	if err != nil {
		s.proxmoxError(w, r, err)
		return nil, false
	}
	if gone := slices.DeleteFunc(slices.Clone(saved.Nodes), func(n string) bool { return len(sight.members) == 0 || slices.Contains(sight.members, n) }); len(gone) > 0 && len(nodes) == 0 {
		writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf("node %s is no longer in the Proxmox VE cluster. Choose the node that replaces it", gone[0]))
		return nil, false
	}
	if len(nodes) > 0 {
		next := *saved
		next.Nodes = nodes
		if err = s.offlineHost(r.Context(), u, sight, &next); err != nil {
			if _, refused := errors.AsType[settingsError](err); refused {
				writeError(w, http.StatusUnprocessableEntity, err.Error())
			} else {
				s.proxmoxError(w, r, err)
			}
			return nil, false
		}
	}
	return appliance.Placement(sight.vms, sight.members, saved.NodeCount()), true
}

func (s *Server) recreationTicket(w http.ResponseWriter, r *http.Request, u user) (*pve.Ticket, []func(*appliance.Settings), func(wrong, right bool)) {
	saved := s.Appliance.SavedSettings()
	if saved == nil {
		writeError(w, http.StatusConflict, "there is no management cluster to recreate")
		return nil, nil, nil
	}
	privs, err := s.Accounts.Privileges(r.Context(), u.ticket, "/")
	if err != nil {
		s.proxmoxError(w, r, err)
		return nil, nil, nil
	}
	run := *saved
	s.leaveEtcdRestoreOff(&run, privs)
	if !s.require(w, r, u, "/", runPrivileges(saved.ProxmoxHA, run.RestoresEtcd())...) {
		return nil, nil, nil
	}
	var adjust []func(*appliance.Settings)
	if run.EtcdRestoreLeftOff() {
		adjust = append(adjust, (*appliance.Settings).LeaveEtcdRestoreOff)
	}
	done, ok := s.reservePassphrase(w, u)
	if !ok {
		return nil, nil, nil
	}
	ticket, err := s.Accounts.Renew(r.Context(), u.ticket)
	if err != nil {
		done(false, false)
		s.proxmoxError(w, r, err)
		return nil, nil, nil
	}
	return ticket, adjust, done
}

func (s *Server) recoverManagement(w http.ResponseWriter, r *http.Request, u user) {
	var req struct {
		Passphrase string   `json:"passphrase"`
		Nodes      []string `json:"nodes,omitempty"`
	}
	if !readJSON(w, r, &req) || !s.mayBackUpManagement(w, r, u) {
		return
	}
	placed, ok := s.recreationPlacement(w, r, u, req.Nodes)
	if !ok {
		return
	}
	ticket, adjust, done := s.recreationTicket(w, r, u)
	if done == nil {
		return
	}
	err := s.Appliance.RecoverManagement(req.Passphrase, req.Nodes, placed, ticket, s.applied(ticket, req.Passphrase), adjust...)
	if jobConflict(err) {
		done(false, false)
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if !checkPassphrase(w, done, err) {
		return
	}
	s.Log.Warn("management cluster recovery from its own backups started", "user", u.ticket.Username)
	writeJSON(w, http.StatusAccepted, s.Appliance.Current())
}

func (s *Server) clusterSpec(w http.ResponseWriter, r *http.Request, u user) {
	c, _, ok := s.cluster(w, r, u)
	if !ok {
		return
	}
	objects, err := provisioner.ClusterSpecObjects(r.Context(), u.kube, c)
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	var lost []provisioner.SpecSecret
	if s.Appliance != nil {
		ctx, cancel := context.WithTimeout(r.Context(), storedSpecWait)
		defer cancel()
		if lost, err = s.lostSecrets(ctx, c, objects); err != nil && !errors.Is(err, appliance.ErrNoEtcdBackups) {
			s.Log.WarnContext(r.Context(), "the spec is handed out without the Secrets only the stored one holds", "cluster", c.Namespace+"/"+c.Name, "error", err)
		}
	}
	raw, err := provisioner.ClusterSpecYAML(c, objects, s.specSealer(), lost...)
	if err == nil {
		raw, err = provisioner.NoteLeftOut(r.Context(), u.kube, c, raw)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/yaml")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", c.Name+".cluster.yaml"))
	_, _ = io.Copy(w, bytes.NewReader(raw))
}

func (s *Server) lostSecrets(ctx context.Context, c *clusterv1.Cluster, objects []client.Object) ([]provisioner.SpecSecret, error) {
	stored, at, err := s.Appliance.StoredClusterSpec(ctx, c.Namespace, c.Name)
	if err != nil {
		return nil, fmt.Errorf("looking for lost Secrets: %w", err)
	}
	return provisioner.LostSpecSecrets(c, objects, stored, at), nil
}

func (s *Server) specSealer() provisioner.SecretSealer {
	if s.Appliance == nil {
		return nil
	}
	return s.Appliance.SealSpecSecret
}

func createRequestOf(c *clusterv1.Cluster) createRequest {
	t := &c.Spec.Topology
	waits := provisioner.NodeTimeoutsOf(&t.ControlPlane.Deletion)
	req := createRequest{
		Namespace: c.Namespace, Name: c.Name, Class: t.ClassRef.Name, Version: t.Version,
		Variables:            map[string]json.RawMessage{},
		ControlPlaneTimeouts: &waits,
		spec:                 c,
	}
	if t.ControlPlane.Replicas != nil {
		req.ControlPlaneReplicas = *t.ControlPlane.Replicas
	}
	for _, v := range t.Variables {
		req.Variables[v.Name] = json.RawMessage(v.Value.Raw)
	}
	return req
}

func keepSpec(c, spec *clusterv1.Cluster) {
	from := spec.DeepCopy()
	c.Labels = from.Labels
	for k, v := range from.Annotations {
		domain, _, named := strings.Cut(k, "/")
		if _, set := c.Annotations[k]; !set && (k == provisioner.AutoSilenceAnnotation || !named || domain != "kubehenge.dev" && !strings.HasSuffix(domain, "cluster.x-k8s.io")) {
			c.Annotations[k] = v
		}
	}
	class := c.Spec.Topology.ClassRef
	c.Spec.ClusterNetwork, c.Spec.AvailabilityGates, c.Spec.Topology = from.Spec.ClusterNetwork, from.Spec.AvailabilityGates, from.Spec.Topology
	c.Spec.Topology.ClassRef = class
}

func (s *Server) specPoolsAllowed(w http.ResponseWriter, r *http.Request, u user, class *clusterv1.ClusterClass, req *createRequest, c *clusterv1.Cluster) bool {
	if req.spec == nil {
		return true
	}
	if !s.overridesAllowed(w, r, u, class, req, "control plane", c.Spec.Topology.ControlPlane.Variables.Overrides) {
		return false
	}
	pools := provisioner.TopologyPools(c)
	for i := range c.Spec.Topology.Workers.MachineDeployments {
		md := c.Spec.Topology.Workers.MachineDeployments[i].DeepCopy()
		waits := provisioner.NodeTimeoutsOfPool(&md.Deletion)
		problem := provisioner.PoolNameProblem(c.Name, provisioner.NodeNamePrefix(c), md.Name)
		if a := autoscalingOf(md.Metadata.Annotations); problem == "" && a != nil && !a.valid() {
			problem = autoscalingCounts
		}
		if problem == "" {
			problem = applyPool(md, &poolChange{Replicas: md.Replicas, Timeouts: &waits}, pools)
		}
		if problem != "" {
			writeError(w, http.StatusUnprocessableEntity, "pool "+md.Name+": "+problem)
			return false
		}
		if !s.overridesAllowed(w, r, u, class, req, "pool "+md.Name, md.Variables.Overrides) {
			return false
		}
	}
	return true
}

func (s *Server) overridesAllowed(w http.ResponseWriter, r *http.Request, u user, class *clusterv1.ClusterClass, req *createRequest, part string, overrides []clusterv1.ClusterVariable) bool {
	if len(overrides) == 0 {
		return true
	}
	of := *req
	of.Variables = maps.Clone(req.Variables)
	for _, v := range overrides {
		if !slices.ContainsFunc(class.Spec.Variables, func(d clusterv1.ClusterClassVariable) bool { return d.Name == v.Name }) {
			writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf("%s: cluster class %s has no setting %s", part, req.Class, v.Name))
			return false
		}
		of.Variables[v.Name] = json.RawMessage(v.Value.Raw)
	}
	got := &capturedResponse{header: w.Header().Clone()}
	if s.mayCreate(got, r, u, class, &of) {
		return true
	}
	var answer struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(got.body.Bytes(), &answer) != nil || answer.Error == "" {
		got.relay(w)
		return false
	}
	writeError(w, got.status, part+": "+answer.Error)
	return false
}

func (s *Server) storeClusterSpecs(ctx context.Context) {
	if s.Appliance == nil {
		return
	}
	stored := map[string]string{}
	for {
		s.storeSpecsOnce(ctx, stored)
		select {
		case <-ctx.Done():
			return
		case <-time.After(specEvery):
		}
	}
}

const shownAfter = 2

type specFailures struct {
	mu        sync.Mutex
	byCluster map[string]specFailure
}

type specFailure struct {
	reason string
	since  time.Time
	looks  int
}

type unstoredSpecs struct {
	Clusters []string  `json:"clusters"`
	Reason   string    `json:"reason"`
	Since    time.Time `json:"since"`
}

func (f *specFailures) keep(failed map[string]error, now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	next := make(map[string]specFailure, len(failed))
	for key, err := range failed {
		was, ok := f.byCluster[key]
		if !ok {
			was.since = now
		}
		next[key] = specFailure{reason: problem(err), since: was.since, looks: was.looks + 1}
	}
	f.byCluster = next
}

func (f *specFailures) shown() *unstoredSpecs {
	f.mu.Lock()
	defer f.mu.Unlock()
	var u unstoredSpecs
	for _, key := range slices.Sorted(maps.Keys(f.byCluster)) {
		failure := f.byCluster[key]
		if failure.looks < shownAfter {
			continue
		}
		if len(u.Clusters) == 0 {
			u.Reason, u.Since = failure.reason, failure.since
		} else if failure.since.Before(u.Since) {
			u.Since = failure.since
		}
		u.Clusters = append(u.Clusters, key)
	}
	if len(u.Clusters) == 0 {
		return nil
	}
	return &u
}

func (s *Server) storeSpecsOnce(ctx context.Context, stored map[string]string) {
	kube := s.currentKube()
	if kube == nil {
		return
	}
	backups := s.Appliance.EtcdBackups().Settings
	if backups == nil {
		s.specFailures.keep(nil, s.now())
		return
	}
	setUp, encodeErr := json.Marshal([]any{backups, s.Appliance.SavedSettings()})
	if encodeErr != nil {
		s.Log.Warn("reading the backups' set-up to store the specs", "error", encodeErr)
		return
	}
	var list clusterv1.ClusterList
	if err := kube.List(ctx, &list); err != nil {
		s.Log.Warn("listing the clusters to store their specs", "error", err)
		return
	}
	failed := map[string]error{}
	for i := range list.Items {
		c := &list.Items[i]
		if !provisioner.Owns(c, s.ClassNamespace) || !c.DeletionTimestamp.IsZero() {
			continue
		}
		key := c.Namespace + "/" + c.Name
		objects, err := provisioner.ClusterSpecObjects(ctx, kube, c)
		if err != nil {
			s.Log.Warn("reading a cluster's spec", "cluster", key, "error", err)
			failed[key] = err
			continue
		}
		sum, err := provisioner.ClusterSpecSum(c, objects)
		if err != nil {
			s.Log.Warn("reading a cluster's spec", "cluster", key, "error", err)
			failed[key] = err
			continue
		}
		sum += "|" + string(setUp)
		if stored[key] == sum {
			continue
		}
		build := func(seal provisioner.SecretSealer) ([]byte, error) {
			lost, err := s.lostSecrets(ctx, c, objects)
			if err != nil {
				return nil, err
			}
			return provisioner.ClusterSpecYAML(c, objects, seal, lost...)
		}
		if err := s.Appliance.StoreClusterSpec(ctx, c.Namespace, c.Name, build); err != nil {
			s.Log.Warn("storing a cluster's spec", "cluster", key, "error", err)
			failed[key] = err
			continue
		}
		stored[key] = sum
	}
	s.specFailures.keep(failed, s.now())
}

// unownedVMs are those of every Proxmox VE, as old as the oldest of their records.
func (s *Server) unownedVMs(ctx context.Context, kube client.Client) *provisioner.UnownedVMs {
	all := s.unownedVMsOf(ctx, kube, "")
	for _, l := range s.allLocations(ctx) {
		u := s.unownedVMsOf(ctx, kube, l.ID)
		if u == nil {
			continue
		}
		if all == nil {
			all = &provisioner.UnownedVMs{Checked: u.Checked}
		}
		if u.Checked.Before(all.Checked) {
			all.Checked = u.Checked
		}
		for _, vm := range u.VMs {
			vm.Location = l.ID
			all.VMs = append(all.VMs, vm)
		}
	}
	return all
}

func (s *Server) unownedVMsOf(ctx context.Context, kube client.Client, location string) *provisioner.UnownedVMs {
	cm := &corev1.ConfigMap{}
	if err := kube.Get(ctx, client.ObjectKey{Namespace: s.ClassNamespace, Name: provisioner.UnownedVMsOf(location)}, cm); err != nil {
		if !apierrors.IsNotFound(err) {
			s.Log.WarnContext(ctx, "reading the VMs no cluster owns", "error", err)
		}
		return nil
	}
	u, err := provisioner.ParseUnownedVMs(cm)
	if err != nil {
		s.Log.WarnContext(ctx, "reading the VMs no cluster owns", "error", err)
		return nil
	}
	return &u
}
