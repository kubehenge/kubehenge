package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/util/retry"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/backupstore"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const etcdStoreTimeout = 30 * time.Second

type etcdSnapshotsView struct {
	Enabled            bool                           `json:"enabled"`
	Target             string                         `json:"target,omitempty"`
	Schedule           string                         `json:"schedule,omitempty"`
	TimeZone           string                         `json:"timeZone,omitempty"`
	Keep               int                            `json:"keep,omitempty"`
	DistributionUpload bool                           `json:"distributionUpload,omitempty"`
	Last               *provisioner.EtcdSnapshot      `json:"last,omitempty"`
	Condition          *conditionView                 `json:"condition,omitempty"`
	Requested          bool                           `json:"requested"`
	Snapshots          []provisioner.EtcdSnapshot     `json:"snapshots"`
	Message            string                         `json:"message,omitempty"`
	Overdue            bool                           `json:"overdue,omitempty"`
	Restore            *provisioner.EtcdRestoreStatus `json:"restore,omitempty"`
	Restoring          bool                           `json:"restoring"`
	Automatic          bool                           `json:"automatic"`
	CanSnapshot        bool                           `json:"canSnapshot"`
	CanRestore         bool                           `json:"canRestore"`
}

func (s *Server) etcdSnapshots(w http.ResponseWriter, r *http.Request, u user) {
	c, access, ok := s.cluster(w, r, u)
	if !ok {
		return
	}
	settings, _ := provisioner.EtcdSnapshotsOf(c)
	view := etcdSnapshotsView{
		Enabled: settings.Enabled, Target: settings.Target, Schedule: settings.Schedule, TimeZone: settings.TimeZone, Keep: settings.Keep,
		DistributionUpload: settings.Enabled && settings.DistributionUpload, Restoring: provisioner.RestoreInProgress(c),
		Snapshots: []provisioner.EtcdSnapshot{}, CanSnapshot: access.held.Has(privChange), CanRestore: access.held.Has(privKubeconfig),
	}
	_, view.Requested = c.Annotations[provisioner.EtcdSnapshotRequestAnnotation]
	if last, ok := provisioner.LastEtcdSnapshot(c); ok {
		view.Last = &last
	}
	if cond := meta.FindStatusCondition(c.Status.Conditions, provisioner.EtcdSnapshotCondition); cond != nil {
		view.Condition = &conditionView{
			Type: cond.Type, Status: string(cond.Status), Reason: cond.Reason, Message: cond.Message, Since: cond.LastTransitionTime.Time,
		}
	}
	if st, ok := provisioner.EtcdRestoreStatusOf(c); ok {
		view.Restore = &st
	}
	ctx, cancel := context.WithTimeout(r.Context(), etcdStoreTimeout)
	defer cancel()
	automatic, err := s.automaticRestore(ctx, u, c)
	if err != nil {
		s.kubeError(w, r, err)
		return
	}
	view.Automatic = automatic
	if c.Namespace != s.Namespace {
		view.Message = "etcd snapshots show only for clusters in namespace " + s.Namespace + "."
		writeJSON(w, http.StatusOK, view)
		return
	}
	t, err := s.etcdTarget(ctx, u, c, settings.Target)
	if err == nil {
		view.Snapshots, err = provisioner.ListEtcdSnapshots(ctx, t.Store, t.Folder)
	}
	switch {
	case errors.Is(err, provisioner.ErrVolumeAsleep):
		view.Snapshots = []provisioner.EtcdSnapshot{}
		view.Message = "The backup volume is waking. The snapshots show in a minute."
	case errors.Is(err, provisioner.ErrNoBackupKeys):
		view.Snapshots = []provisioner.EtcdSnapshot{}
	case err != nil && settings.Target == provisioner.VolumeTarget:
		s.Log.InfoContext(r.Context(), "reading a cluster's etcd snapshots", "cluster", c.Namespace+"/"+c.Name, "error", err)
		view.Snapshots = []provisioner.EtcdSnapshot{}
		view.Message = "The backup volume could not be read: " + err.Error()
	case err != nil:
		s.Log.InfoContext(r.Context(), "reading a cluster's etcd snapshots", "cluster", c.Namespace+"/"+c.Name, "error", err)
		view.Snapshots = []provisioner.EtcdSnapshot{}
		view.Message = "Target " + settings.Target + " could not be read: " + err.Error()
	}
	view.Overdue = firstSnapshotOverdue(c, &settings, &view, s.now())
	writeJSON(w, http.StatusOK, view)
}

func firstSnapshotOverdue(c *clusterv1.Cluster, settings *provisioner.EtcdSnapshots, v *etcdSnapshotsView, now time.Time) bool {
	if !v.Enabled || v.Last != nil || len(v.Snapshots) > 0 || v.Message != "" {
		return false
	}
	since, err := time.Parse(time.RFC3339, c.Annotations[provisioner.EtcdSnapshotsSinceAnnotation])
	if err != nil {
		return false
	}
	due, err := provisioner.SecondEtcdSnapshotRun(settings, since)
	return err == nil && now.After(due)
}

func (s *Server) etcdTarget(ctx context.Context, u user, c *clusterv1.Cluster, target string) (*provisioner.ClusterTarget, error) {
	open := s.OpenStore
	if open == nil {
		open = provisioner.OpenTarget
		if s.Appliance != nil {
			open = s.Appliance.OpenTarget
		}
	}
	targets := &provisioner.ClusterTargets{Client: u.kube, ClassNamespace: s.ClassNamespace, OpenStore: open, CredentialNamespace: s.Namespace}
	if target == provisioner.VolumeTarget {
		volume, err := s.snapshotVolume()
		if err != nil {
			return nil, err
		}
		targets.Volume = volume
		t, err := targets.Open(ctx, c, target, false)
		if err != nil {
			return nil, fmt.Errorf("opening the backup volume: %w", err)
		}
		return t, nil
	}
	t, err := targets.Open(ctx, c, target, false)
	if err != nil {
		return nil, fmt.Errorf("opening target %s: %w", target, err)
	}
	return t, nil
}

func (s *Server) snapshotVolume() (provisioner.BackupVolume, error) { //nolint:ireturn // tests stand in for the volume
	if s.Volume != nil {
		return s.Volume, nil
	}
	if s.Appliance == nil {
		return nil, errors.New("the interface does not reach the backup volume")
	}
	return s.Appliance.SnapshotVolume() //nolint:wrapcheck // the appliance names what failed
}

func (s *Server) automaticRestore(ctx context.Context, u user, c *clusterv1.Cluster) (bool, error) {
	class := &clusterv1.ClusterClass{}
	if err := u.kube.Get(ctx, client.ObjectKey{Namespace: s.ClassNamespace, Name: c.Spec.Topology.ClassRef.Name}, class); err != nil {
		return false, fmt.Errorf("reading the cluster's class: %w", err)
	}
	return class.Annotations[provisioner.AutomaticRestoreAnnotation] == "true", nil
}

func (s *Server) takeEtcdSnapshot(w http.ResponseWriter, r *http.Request, u user) {
	c, ok := s.liveCluster(w, r, u, privChange)
	if !ok {
		return
	}
	if msg := snapshotRefusal(c); msg != "" {
		writeError(w, http.StatusConflict, msg)
		return
	}
	req := provisioner.EtcdSnapshotRequest{By: u.ticket.Username, At: s.now().UTC()}
	if !s.annotate(w, r, u, c, provisioner.EtcdSnapshotRequestAnnotation, req, snapshotRefusal) {
		return
	}
	s.Log.InfoContext(r.Context(), "asked for an etcd snapshot", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name)
	writeJSON(w, http.StatusAccepted, req)
}

const looksPerLife = 3

func (s *Server) holdVolume(ctx context.Context, u user, c *clusterv1.Cluster) func() {
	every := s.volumeHold
	if every == 0 {
		every = backupstore.LookLife / looksPerLife
	}
	ctx, cancel := context.WithCancel(ctx)
	var done sync.WaitGroup
	done.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(every):
			}
			if _, err := s.etcdTarget(ctx, u, c, provisioner.VolumeTarget); err != nil && ctx.Err() == nil {
				s.Log.WarnContext(ctx, "keeping the backup volume awake for a download", "cluster", c.Namespace+"/"+c.Name, "error", err)
			}
		}
	})
	return func() {
		cancel()
		done.Wait()
	}
}

func (s *Server) downloadEtcdSnapshot(w http.ResponseWriter, r *http.Request, u user) {
	c, _, ok := s.cluster(w, r, u, privKubeconfig)
	if !ok {
		return
	}
	name := r.PathValue("snapshot")
	target, ok := snapshotTarget(w, c, name)
	if !ok {
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	limit := time.AfterFunc(etcdStoreTimeout, cancel)
	t, err := s.etcdTarget(ctx, u, c, target)
	var plain io.ReadCloser
	if err == nil {
		plain, err = t.OpenEtcdSnapshot(ctx, name)
	}
	if plain != nil {
		defer func() { _ = plain.Close() }()
	}
	if !limit.Stop() {
		err = fmt.Errorf("backup target %s did not answer in time. Check that it is reachable, then download the snapshot again", target)
	}
	if err != nil {
		s.snapshotError(w, r, c, err)
		return
	}
	if t.OnVolume() {
		release := s.holdVolume(ctx, u, c)
		defer release()
	}
	s.Log.InfoContext(r.Context(), "downloading an etcd snapshot", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name, "snapshot", name)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+c.Name+"-"+strings.TrimSuffix(name, ".age")+`"`)
	w.Header().Set("Cache-Control", "no-store")
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	if _, err := io.Copy(w, plain); err != nil {
		s.Log.InfoContext(r.Context(), "an etcd snapshot download ended early", "cluster", c.Namespace+"/"+c.Name, "snapshot", name, "error", err)
		panic(http.ErrAbortHandler)
	}
}

func (s *Server) etcdRestorePlan(w http.ResponseWriter, r *http.Request, u user) {
	c, _, ok := s.cluster(w, r, u, privKubeconfig)
	if !ok {
		return
	}
	snapshot, ok := s.findSnapshot(w, r, u, c, r.PathValue("snapshot"))
	if !ok {
		return
	}
	plan, err := provisioner.PlanEtcdRestore(r.Context(), u.kube, c, snapshot)
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, plan)
}

type etcdRestoreRequest struct {
	Snapshot string `json:"snapshot"`
	Confirm  string `json:"confirm"`
}

func (s *Server) etcdRestorable(w http.ResponseWriter, r *http.Request, u user, c *clusterv1.Cluster, name string) (*provisioner.EtcdSnapshot, bool) {
	if msg := restoreRefusal(c); msg != "" {
		writeError(w, http.StatusConflict, msg)
		return nil, false
	}
	automatic, err := s.automaticRestore(r.Context(), u, c)
	if err != nil {
		s.kubeError(w, r, err)
		return nil, false
	}
	if !automatic {
		writeError(w, http.StatusConflict, "automatic restore is off. Restore by hand as the steps say")
		return nil, false
	}
	snapshot, ok := s.findSnapshot(w, r, u, c, name)
	if !ok {
		return nil, false
	}
	if err := provisioner.Restorable(c, snapshot); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return nil, false
	}
	return snapshot, true
}

func (s *Server) listSnapshots(ctx context.Context, u user, c *clusterv1.Cluster, target string) ([]provisioner.EtcdSnapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, etcdStoreTimeout)
	defer cancel()
	t, err := s.etcdTarget(ctx, u, c, target)
	if err != nil {
		return nil, err
	}
	return provisioner.ListEtcdSnapshots(ctx, t.Store, t.Folder) //nolint:wrapcheck // findSnapshot answers it as it is
}

func (s *Server) restoreEtcd(w http.ResponseWriter, r *http.Request, u user) {
	c, ok := s.liveCluster(w, r, u, privKubeconfig)
	if !ok {
		return
	}
	var req etcdRestoreRequest
	if !readJSON(w, r, &req) || !confirmed(w, c, req.Confirm) {
		return
	}
	snapshot, ok := s.etcdRestorable(w, r, u, c, req.Snapshot)
	if !ok {
		return
	}
	settings, _ := provisioner.EtcdSnapshotsOf(c)
	restore := provisioner.EtcdRestoreRequest{Snapshot: snapshot.Name, Target: settings.Target, By: u.ticket.Username, At: time.Now().UTC()}
	if !s.annotate(w, r, u, c, provisioner.EtcdRestoreAnnotation, restore, restoreRefusal) {
		return
	}
	s.Log.InfoContext(r.Context(), "asked for an etcd restore", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name, "snapshot", snapshot.Name)
	writeJSON(w, http.StatusAccepted, restore)
}

func (s *Server) findSnapshot(w http.ResponseWriter, r *http.Request, u user, c *clusterv1.Cluster, name string) (*provisioner.EtcdSnapshot, bool) {
	target, ok := snapshotTarget(w, c, name)
	if !ok {
		return nil, false
	}
	all, err := s.listSnapshots(r.Context(), u, c, target)
	if errors.Is(err, provisioner.ErrVolumeAsleep) {
		writeError(w, http.StatusConflict, "the backup volume is waking. Try again in a minute")
		return nil, false
	}
	if err != nil {
		s.snapshotError(w, r, c, err)
		return nil, false
	}
	for i := range all {
		if all[i].Name == name {
			return &all[i], true
		}
	}
	writeError(w, http.StatusNotFound, "no such snapshot")
	return nil, false
}

func snapshotTarget(w http.ResponseWriter, c *clusterv1.Cluster, name string) (string, bool) {
	if !provisioner.ValidSnapshotName(name) {
		writeError(w, http.StatusNotFound, "no such snapshot")
		return "", false
	}
	settings, _ := provisioner.EtcdSnapshotsOf(c)
	return settings.Target, true
}

func (s *Server) snapshotError(w http.ResponseWriter, r *http.Request, c *clusterv1.Cluster, err error) {
	if errors.Is(err, provisioner.ErrNoObject) {
		writeError(w, http.StatusNotFound, "no such snapshot")
		return
	}
	s.Log.InfoContext(r.Context(), "reading a cluster's etcd snapshot", "cluster", c.Namespace+"/"+c.Name, "error", err)
	writeError(w, http.StatusBadGateway, err.Error())
}

func (s *Server) annotate(w http.ResponseWriter, r *http.Request, u user, c *clusterv1.Cluster, key string, value any, refusal func(*clusterv1.Cluster) string) bool {
	raw, err := json.Marshal(value)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "the request could not be encoded")
		return false
	}
	refused, err := setRequest(r.Context(), u.kube, client.ObjectKeyFromObject(c), key, string(raw), refusal)
	switch {
	case refused != "":
		writeError(w, http.StatusConflict, refused)
		return false
	case err != nil:
		s.kubeError(w, r, err)
		return false
	}
	return true
}

func setRequest(ctx context.Context, kube client.Client, cluster client.ObjectKey, key, value string, refusal func(*clusterv1.Cluster) string) (string, error) {
	refused := ""
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		fresh := &clusterv1.Cluster{}
		if err := kube.Get(ctx, cluster, fresh); err != nil {
			return fmt.Errorf("reading the cluster: %w", err)
		}
		if refused = refusal(fresh); refused != "" {
			return nil
		}
		patch := client.MergeFromWithOptions(fresh.DeepCopy(), client.MergeFromWithOptimisticLock{})
		if fresh.Annotations == nil {
			fresh.Annotations = map[string]string{}
		}
		fresh.Annotations[key] = value
		if err := kube.Patch(ctx, fresh, patch); err != nil {
			return fmt.Errorf("asking the cluster: %w", err)
		}
		return nil
	})
	return refused, err //nolint:wrapcheck // kubeError answers as the API server did
}

func snapshotRefusal(c *clusterv1.Cluster) string {
	if settings, _ := provisioner.EtcdSnapshotsOf(c); !settings.Enabled {
		return "etcd snapshots are off for this cluster"
	}
	if provisioner.RestoreInProgress(c) {
		return "an etcd restore is running"
	}
	return ""
}

func restoreRefusal(c *clusterv1.Cluster) string {
	if provisioner.RestoreInProgress(c) {
		return "an etcd restore is already running"
	}
	return provisioner.RestoreBlocker(c)
}
