package ui

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// liveFor is the check of a handler that changes a cluster.
func (s *Server) liveFor(u user, priv string) func(http.ResponseWriter, *http.Request) (*clusterv1.Cluster, bool) {
	return func(w http.ResponseWriter, r *http.Request) (*clusterv1.Cluster, bool) {
		return s.liveCluster(w, r, u, priv)
	}
}

// calmFor is liveFor for a handler that waits for the cluster's change under way.
func (s *Server) calmFor(u user, priv string) func(http.ResponseWriter, *http.Request) (*clusterv1.Cluster, bool) {
	return func(w http.ResponseWriter, r *http.Request) (*clusterv1.Cluster, bool) {
		c, ok := s.liveCluster(w, r, u, priv)
		return c, ok && !s.refuseWhileChanging(w, c)
	}
}

func (s *Server) previewCordon(ctx context.Context, u user, key client.ObjectKey, machine string, cordoned bool) (*preview, *previewRefusal) { //nolint:revive // the state asked for, which the preview shows
	var m *clusterv1.Machine
	path := clusterPath(key)
	path["machine"] = machine
	p, c, no := s.previewOn(ctx, u, path, func(w http.ResponseWriter, r *http.Request) (*clusterv1.Cluster, bool) {
		c, found, wl := s.cordonTarget(r.Context(), w, r, u)
		m = found
		return c, wl != nil
	})
	if no != nil {
		return nil, no
	}
	p.read(kindMachine, m)
	p.touch(kindMachine, m.Name)
	p.change("cordoned", "", strconv.FormatBool(cordoned))
	if cordoned {
		s.previewOtherCordons(ctx, u, p, c, m.Status.NodeRef.Name)
	}
	return p.done()
}

func (s *Server) previewOtherCordons(ctx context.Context, u user, p *preview, c *clusterv1.Cluster, node string) {
	ctx, cancel := context.WithTimeout(ctx, healthDeadline)
	defer cancel()
	wl, why, err := s.healthWorkload(ctx, u.kube, c, provisioner.IdentityHealth)
	var nodes *corev1.NodeList
	if err == nil && why == "" {
		nodes, err = wl.Kube.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	}
	if err != nil || why != "" {
		p.note(warnUnread, "Nodes not read")
		return
	}
	if slices.ContainsFunc(nodes.Items, func(n corev1.Node) bool { return n.Name != node && n.Spec.Unschedulable }) {
		p.note(warnCordoned, "Another node is cordoned")
	}
}

// previewSilence previews a silence of the cluster, or of one machine when it is named. A nil
// request lifts the silence.
func (s *Server) previewSilence(ctx context.Context, u user, key client.ObjectKey, machine string, q *silenceRequest) (*preview, *previewRefusal) {
	var obj client.Object
	path := clusterPath(key)
	path["machine"] = machine
	p, _, no := s.previewOn(ctx, u, path, func(w http.ResponseWriter, r *http.Request) (*clusterv1.Cluster, bool) {
		var c *clusterv1.Cluster
		var ok bool
		if machine == "" {
			c, _, ok = s.cluster(w, r, u, privChange)
			obj = c
		} else {
			c, obj, ok = s.clusterMachine(w, r, u, privChange)
		}
		if !ok || refuseSilenceDeleting(w, c) {
			return nil, false
		}
		if q != nil {
			if _, ok = s.silenceValue(w, r, u, c, *q); !ok {
				return nil, false
			}
		}
		return c, true
	})
	if no != nil {
		return nil, no
	}
	kind := kindCluster
	if m, ok := obj.(*clusterv1.Machine); ok {
		kind = kindMachine
		p.read(kind, m)
		p.touch(kind, m.Name)
	}
	is := ""
	if q != nil {
		is = "until lifted"
		if q.Change {
			is = "while the change runs"
		} else if !q.Until.IsZero() {
			is = q.Until.UTC().Format(time.RFC3339)
		}
	}
	p.change(kind+" silence", obj.GetAnnotations()[provisioner.SilenceAnnotation], is)
	return p.done()
}

func (s *Server) previewDefrag(ctx context.Context, u user, key client.ObjectKey) (*preview, *previewRefusal) {
	p, _, no := s.previewOn(ctx, u, clusterPath(key), func(w http.ResponseWriter, r *http.Request) (*clusterv1.Cluster, bool) {
		c, ok := s.liveCluster(w, r, u, privChange)
		return c, ok && !refuse(w, defragRefusal(c))
	})
	if no != nil {
		return nil, no
	}
	return p.done()
}

func (s *Server) previewBackUp(ctx context.Context, u user, key client.ObjectKey) (*preview, *previewRefusal) {
	var schedule client.Object
	p, c, no := s.previewOn(ctx, u, clusterPath(key), func(w http.ResponseWriter, r *http.Request) (*clusterv1.Cluster, bool) {
		ctx, cancel := context.WithTimeout(r.Context(), veleroTimeout)
		defer cancel()
		c, ok := s.liveCluster(w, r, u, privChange)
		if !ok {
			return nil, false
		}
		_, found, ok := s.backUpChecks(ctx, w, r, u, c)
		schedule = found
		return c, ok
	})
	if no != nil {
		return nil, no
	}
	p.read("Schedule", schedule)
	p.touch("Backup", "new backup of "+c.Name)
	return p.done()
}

func (s *Server) previewEtcdSnapshot(ctx context.Context, u user, key client.ObjectKey) (*preview, *previewRefusal) {
	p, c, no := s.previewOn(ctx, u, clusterPath(key), func(w http.ResponseWriter, r *http.Request) (*clusterv1.Cluster, bool) {
		c, ok := s.liveCluster(w, r, u, privChange)
		return c, ok && !refuse(w, snapshotRefusal(c))
	})
	if no != nil {
		return nil, no
	}
	p.touch("Snapshot", "new etcd snapshot of "+c.Name)
	return p.done()
}

func (s *Server) previewRetryTalosUpgrade(ctx context.Context, u user, key client.ObjectKey) (*preview, *previewRefusal) {
	p, c, no := s.previewOn(ctx, u, clusterPath(key), s.liveFor(u, privChange))
	if no != nil {
		return nil, no
	}
	version := c.Spec.Topology.Version
	found := s.checkUpgrade(ctx, u, c, version)
	found.Unacknowledged(c, version)
	if !found.Clean() {
		p.stop(warnFindings, strings.Join(found.Lines(), " "))
	}
	p.change("Talos upgrade", c.Annotations[provisioner.TalosUpgradeFailedAnnotation], "retry")
	return p.done()
}

func (s *Server) previewAddonChanges(ctx context.Context, u user, key client.ObjectKey) (*preview, *previewRefusal) {
	p, c, no := s.previewOn(ctx, u, clusterPath(key), s.calmFor(u, privChange))
	if no != nil {
		return nil, no
	}
	if status := addonChangesOf(c); status != nil {
		for _, a := range status.Changes {
			p.touch("Add-on", a.Addon)
			p.change(a.Addon+" "+a.Chart, a.From, a.To)
		}
	}
	return p.done()
}

// machines adds the cluster's machines to the preview and returns them.
func (s *Server) previewMachines(ctx context.Context, u user, p *preview, c *clusterv1.Cluster, opts ...client.ListOption) ([]clusterv1.Machine, *previewRefusal) {
	var list clusterv1.MachineList
	opts = append(opts, client.InNamespace(c.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name})
	if err := u.kube.List(ctx, &list, opts...); err != nil {
		return nil, s.failed(ctx, err)
	}
	for i := range list.Items {
		p.read(kindMachine, &list.Items[i])
	}
	return list.Items, nil
}

// lastWorker tells whether losing m leaves the cluster no worker.
func lastWorker(c *clusterv1.Cluster, m *clusterv1.Machine) bool {
	if _, cp := m.Labels[clusterv1.MachineControlPlaneLabel]; cp {
		return false
	}
	var workers int32
	for i := range c.Spec.Topology.Workers.MachineDeployments {
		workers += ptr.Deref(c.Spec.Topology.Workers.MachineDeployments[i].Replicas, 1)
	}
	return workers <= 1
}

func (s *Server) previewRemoveMachine(ctx context.Context, u user, key client.ObjectKey, machine string) (*preview, *previewRefusal) {
	var m *clusterv1.Machine
	path := clusterPath(key)
	path["machine"] = machine
	p, c, no := s.previewOn(ctx, u, path, func(w http.ResponseWriter, r *http.Request) (*clusterv1.Cluster, bool) {
		c, found, ok := s.deletableMachine(w, r, u)
		m = found
		return c, ok
	})
	if no != nil {
		return nil, no
	}
	p.read(kindMachine, m)
	p.lose(kindMachine, m.Name)
	pool := m.Labels[clusterv1.ClusterTopologyMachineDeploymentNameLabel]
	if i, _ := deletablePool(c, pool); i >= 0 {
		was := ptr.Deref(c.Spec.Topology.Workers.MachineDeployments[i].Replicas, 1)
		p.change("pool "+pool, strconv.Itoa(int(was)), strconv.Itoa(int(max(was-1, 0))))
	}
	if lastWorker(c, m) {
		p.note(warnEveryWorker, "No worker left")
	}
	return p.done()
}

func (s *Server) previewReplaceMachine(ctx context.Context, u user, key client.ObjectKey, machine string) (*preview, *previewRefusal) {
	var m *clusterv1.Machine
	path := clusterPath(key)
	path["machine"] = machine
	p, c, no := s.previewOn(ctx, u, path, func(w http.ResponseWriter, r *http.Request) (*clusterv1.Cluster, bool) {
		c, found, ok := s.replaceableMachine(w, r, u)
		m = found
		return c, ok
	})
	if no != nil {
		return nil, no
	}
	p.read(kindMachine, m)
	p.lose(kindMachine, m.Name)
	_, controlPlane := m.Labels[clusterv1.MachineControlPlaneLabel]
	p.oneWorker, p.ControlPlane = !controlPlane, controlPlane
	if lastWorker(c, m) {
		p.note(warnEveryWorker, "No worker while it is replaced")
	}
	return p.done()
}

func (s *Server) previewRebootMachine(ctx context.Context, u user, key client.ObjectKey, machine string) (*preview, *previewRefusal) {
	var m *clusterv1.Machine
	path := clusterPath(key)
	path["machine"] = machine
	p, _, no := s.previewOn(ctx, u, path, func(w http.ResponseWriter, r *http.Request) (*clusterv1.Cluster, bool) {
		c, found, vm := s.rebootTarget(w, r, u)
		m = found
		return c, vm != nil
	})
	if no != nil {
		return nil, no
	}
	p.read(kindMachine, m)
	p.touch(kindMachine, m.Name)
	return p.done()
}

func (s *Server) previewForgetMachine(ctx context.Context, u user, key client.ObjectKey, machine string) (*preview, *previewRefusal) {
	var m *clusterv1.Machine
	path := clusterPath(key)
	path["machine"] = machine
	p, _, no := s.previewOn(ctx, u, path, func(w http.ResponseWriter, r *http.Request) (*clusterv1.Cluster, bool) {
		c, found, ok := s.clusterMachine(w, r, u, privKubeconfig)
		m = found
		return c, ok && !refuse(w, forgetRefusal(found))
	})
	if no != nil {
		return nil, no
	}
	p.read(kindMachine, m)
	p.lose(kindMachine, m.Name)
	return p.done()
}

func (s *Server) previewDeleteCluster(ctx context.Context, u user, key client.ObjectKey, req *confirmRequest) (*preview, *previewRefusal) {
	p, c, no := s.previewOn(ctx, u, clusterPath(key), s.calmFor(u, privChange))
	if no != nil {
		return nil, no
	}
	p.lose(kindCluster, c.Namespace+"/"+c.Name)
	machines, no := s.previewMachines(ctx, u, p, c)
	if no != nil {
		return nil, no
	}
	for i := range machines {
		p.lose(kindMachine, machines[i].Name)
	}
	s.previewVolumes(ctx, u, p, c)
	s.previewClusterBackups(ctx, u, p, c)
	settings, _ := provisioner.EtcdSnapshotsOf(c)
	// The deletion empties the cluster's folder on the backup volume, whatever the settings say now.
	if req.DeleteEtcdSnapshots {
		s.previewSnapshots(ctx, u, p, c, provisioner.VolumeTarget, p.lose)
	}
	if settings.Enabled && (!req.DeleteEtcdSnapshots || settings.Target != provisioner.VolumeTarget) {
		s.previewSnapshots(ctx, u, p, c, settings.Target, p.keep)
	}
	return p.done()
}

// previewSnapshots lists one target's snapshots and gives each its fate.
func (s *Server) previewSnapshots(ctx context.Context, u user, p *preview, c *clusterv1.Cluster, target string, fate func(kind, name string)) {
	snapshots, err := s.listSnapshots(ctx, u, c, target)
	// The keys are made with the first snapshot.
	if err != nil && !errors.Is(err, provisioner.ErrNoBackupKeys) {
		p.note(warnUnread, "Etcd snapshots not read")
	}
	for i := range snapshots {
		p.readValue("Snapshot", snapshots[i].Name, snapshots[i])
		fate("Snapshot", snapshots[i].Name)
	}
}

func (s *Server) previewVolumes(ctx context.Context, u user, p *preview, c *clusterv1.Cluster) {
	ctx, cancel := context.WithTimeout(ctx, healthDeadline)
	defer cancel()
	wl, why, err := s.healthWorkload(ctx, u.kube, c, provisioner.IdentityHealth)
	var claims *corev1.PersistentVolumeClaimList
	if err == nil && why == "" {
		claims, err = wl.Kube.CoreV1().PersistentVolumeClaims("").List(ctx, metav1.ListOptions{})
	}
	if err != nil || why != "" {
		p.note(warnUnread, "Volumes not read")
		return
	}
	for i := range claims.Items {
		p.read("Volume", &claims.Items[i])
		p.lose("Volume", claims.Items[i].Namespace+"/"+claims.Items[i].Name)
	}
}

func (s *Server) previewClusterBackups(ctx context.Context, u user, p *preview, c *clusterv1.Cluster) {
	if !backupsOf(c).Enabled {
		p.note(warnNoBackup, "No backup")
		return
	}
	ctx, cancel := context.WithTimeout(ctx, veleroTimeout)
	defer cancel()
	v, why, err := s.velero(ctx, u, c, provisioner.IdentityBackups)
	if err == nil && why == "" {
		var list *unstructured.UnstructuredList
		if list, err = v.Resource(veleroBackups).Namespace(provisioner.VeleroNamespace).List(ctx, metav1.ListOptions{Limit: veleroListLimit}); err == nil {
			for i := range list.Items {
				p.read("Backup", &list.Items[i])
				p.keep("Backup", list.Items[i].GetName())
			}
			return
		}
	}
	p.note(warnUnread, "Backups not read")
}

func (s *Server) previewDeleteBackup(ctx context.Context, u user, key client.ObjectKey, name string) (*preview, *previewRefusal) {
	var backup client.Object
	path := clusterPath(key)
	p, _, no := s.previewOn(ctx, u, path, func(w http.ResponseWriter, r *http.Request) (*clusterv1.Cluster, bool) {
		ctx, cancel := context.WithTimeout(r.Context(), veleroTimeout)
		defer cancel()
		c, ok := s.liveCluster(w, r, u, privChange)
		if !ok {
			return nil, false
		}
		_, found, _ := s.backupToDelete(ctx, w, r, u, c, name)
		if found == nil {
			return nil, false
		}
		backup = found
		return c, true
	})
	if no != nil {
		return nil, no
	}
	p.read("Backup", backup)
	p.lose("Backup", name)
	return p.done()
}

func (s *Server) previewDeleteRemovedSnapshots(ctx context.Context, u user, key client.ObjectKey) (*preview, *previewRefusal) {
	var removed provisioner.RemovedCluster
	no := ask(ctx, clusterPath(key), func(w http.ResponseWriter, r *http.Request) bool {
		if !s.mayDeleteRemoved(w, r, u) || !s.stillRemoved(w, r, u) {
			return false
		}
		var ok bool
		removed, ok = s.removedCluster(w, r, u)
		return ok
	})
	if no != nil {
		return nil, no
	}
	p := &preview{}
	for i := range removed.Snapshots {
		p.readValue("Snapshot", removed.Snapshots[i].Name, removed.Snapshots[i])
		p.lose("Snapshot", removed.Snapshots[i].Name)
	}
	return p.done()
}

func (s *Server) previewRestoreBackup(ctx context.Context, u user, key client.ObjectKey, req *restoreRequest) (*preview, *previewRefusal) {
	var backup client.Object
	var from string
	p, c, no := s.previewOn(ctx, u, clusterPath(key), func(w http.ResponseWriter, r *http.Request) (*clusterv1.Cluster, bool) {
		ctx, cancel := context.WithTimeout(r.Context(), veleroTimeout)
		defer cancel()
		c, ok := s.liveCluster(w, r, u, privKubeconfig)
		if !ok {
			return nil, false
		}
		v, found, source := s.restoreChecks(ctx, w, r, u, c, req)
		if v == nil {
			return nil, false
		}
		backup, from = found, source
		return c, true
	})
	if no != nil {
		return nil, no
	}
	p.read("Backup", backup)
	p.touch("Backup", req.Backup)
	if from != "" {
		p.note(warnOtherData, "Backup of "+c.Namespace+"/"+from)
	}
	p.change("namespaces", "", cmp.Or(strings.Join(req.Namespaces, ", "), "*"))
	for _, list := range []struct {
		name  string
		items []string
	}{
		{"excluded namespaces", req.ExcludedNamespaces},
		{"resources", req.Resources},
		{"excluded resources", req.ExcludedResources},
	} {
		if len(list.items) > 0 {
			p.change(list.name, "", strings.Join(list.items, ", "))
		}
	}
	p.change("volume data", "", onOff(req.volumeData()))
	return p.done()
}

func (s *Server) previewRestoreEtcd(ctx context.Context, u user, key client.ObjectKey, name string) (*preview, *previewRefusal) {
	var snapshot *provisioner.EtcdSnapshot
	p, c, no := s.previewOn(ctx, u, clusterPath(key), func(w http.ResponseWriter, r *http.Request) (*clusterv1.Cluster, bool) {
		c, ok := s.liveCluster(w, r, u, privKubeconfig)
		if !ok {
			return nil, false
		}
		snapshot, ok = s.etcdRestorable(w, r, u, c, name)
		return c, ok
	})
	if no != nil {
		return nil, no
	}
	p.readValue("Snapshot", snapshot.Name, snapshot)
	p.touch("Snapshot", snapshot.Name)
	p.lose("Cluster state", "changes since "+snapshot.Time.UTC().Format(time.RFC3339))
	machines, no := s.previewMachines(ctx, u, p, c, client.HasLabels{clusterv1.MachineControlPlaneLabel})
	if no != nil {
		return nil, no
	}
	for i := range machines {
		p.touch(kindMachine, machines[i].Name)
	}
	return p.done()
}

func (s *Server) previewRecoverControlPlane(ctx context.Context, u user, key client.ObjectKey, machine string) (*preview, *previewRefusal) {
	p, c, no := s.previewOn(ctx, u, clusterPath(key), func(w http.ResponseWriter, r *http.Request) (*clusterv1.Cluster, bool) {
		c, ok := s.liveCluster(w, r, u, privKubeconfig)
		return c, ok && s.recoverable(w, r, u, c, machine)
	})
	if no != nil {
		return nil, no
	}
	machines, no := s.previewMachines(ctx, u, p, c, client.HasLabels{clusterv1.MachineControlPlaneLabel})
	if no != nil {
		return nil, no
	}
	for i := range machines {
		if machines[i].Name == machine {
			p.touch(kindMachine, machine)
		} else {
			p.lose(kindMachine, machines[i].Name)
		}
	}
	return p.done()
}

func (s *Server) previewAbandonDeletion(ctx context.Context, u user, key client.ObjectKey) (*preview, *previewRefusal) {
	p, c, no := s.previewOn(ctx, u, clusterPath(key), func(w http.ResponseWriter, r *http.Request) (*clusterv1.Cluster, bool) {
		c, _, ok := s.cluster(w, r, u, privChange)
		return c, ok && !refuse(w, abandonRefusal(c))
	})
	if no != nil {
		return nil, no
	}
	p.lose(kindCluster, c.Namespace+"/"+c.Name)
	machines, no := s.previewMachines(ctx, u, p, c)
	if no != nil {
		return nil, no
	}
	for i := range machines {
		p.touch(kindMachine, machines[i].Name)
		p.keep(kindMachine, machines[i].Name)
	}
	return p.done()
}

func (s *Server) previewRotateDeployKey(ctx context.Context, u user, key client.ObjectKey) (*preview, *previewRefusal) {
	secret := &corev1.Secret{}
	p, _, no := s.previewOn(ctx, u, clusterPath(key), func(w http.ResponseWriter, r *http.Request) (*clusterv1.Cluster, bool) {
		c, _, ok := s.rotatable(w, r, u)
		if !ok {
			return nil, false
		}
		err := u.kube.Get(r.Context(), client.ObjectKey{Namespace: c.Namespace, Name: provisioner.GitOpsSecretName(c.Name)}, secret)
		switch {
		case apierrors.IsNotFound(err):
			return nil, !refuse(w, noDeployKeyYet)
		case err != nil:
			s.kubeError(w, r, err)
			return nil, false
		}
		return c, true
	})
	if no != nil {
		return nil, no
	}
	p.read("Secret", secret)
	p.touch("Deploy key", secret.Name)
	return p.done()
}

func (s *Server) previewKeepMachine(ctx context.Context, u user, key client.ObjectKey, machine string) (*preview, *previewRefusal) {
	var m *clusterv1.Machine
	path := clusterPath(key)
	path["machine"] = machine
	p, _, no := s.previewOn(ctx, u, path, func(w http.ResponseWriter, r *http.Request) (*clusterv1.Cluster, bool) {
		c, found, ok := s.liveMachine(w, r, u, privChange)
		if !ok {
			return nil, false
		}
		if _, marked := found.Annotations[clusterv1.RemediateMachineAnnotation]; !marked {
			return nil, !refuse(w, "no replacement is asked for this machine")
		}
		m = found
		return c, true
	})
	if no != nil {
		return nil, no
	}
	p.read(kindMachine, m)
	p.touch(kindMachine, m.Name)
	p.change("replacement", "asked for", "cancelled")
	return p.done()
}
