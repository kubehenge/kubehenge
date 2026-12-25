package provisioner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

const (
	// EtcdRestoreAnnotation asks for a cluster's etcd to be restored, as an EtcdRestoreRequest in
	// JSON. While it is there the cluster is being restored, and nothing else of Kubehenge's changes
	// it. The controller takes it away once the restore has ended.
	EtcdRestoreAnnotation = "kubehenge.dev/etcd-restore"
	// EtcdRestoreStatusAnnotation records where the cluster's last restore is, or how it ended, as an
	// EtcdRestoreStatus in JSON.
	EtcdRestoreStatusAnnotation = "kubehenge.dev/etcd-restore-status"
	// AutomaticRestoreAnnotation on a ClusterClass says whether the controller restores etcd
	// through the guest agent, "true" or "false"; else restores are done by hand.
	AutomaticRestoreAnnotation = "kubehenge.dev/etcd-restore-automatic"

	// EtcdRestoreTimeout bounds a whole restore. Each step on a node has guestStepTimeout.
	EtcdRestoreTimeout = time.Hour
	guestStepTimeout   = 20 * time.Minute
	guestCheckTimeout  = time.Minute
	// resetAnswerTimeout bounds asking whether the API answers before a reset.
	resetAnswerTimeout = 30 * time.Second
	// restoreLinkLife is how long the node has to fetch the snapshot.
	restoreLinkLife = time.Hour
	// restoreObjectFolder holds, within a cluster's snapshot folder, the snapshot transcoded for the
	// node for the restore's duration.
	restoreObjectFolder = "restore"
	restoreObjectID     = 12
	// pausedField is the Cluster's spec.paused, in a patch.
	pausedField = "paused"
	k3sHookName = "k3s"
)

// RestorePhase is where a restore is.
type RestorePhase string

// The phases of a restore, in their order.
const (
	RestorePreparing RestorePhase = "Preparing"
	RestoreFetching  RestorePhase = "Fetching"
	RestoreStopping  RestorePhase = "Stopping"
	RestoreRestoring RestorePhase = "Restoring"
	RestoreStarting  RestorePhase = "Starting"
	RestoreReplacing RestorePhase = "Replacing"
	RestoreSucceeded RestorePhase = "Succeeded"
	RestoreFailed    RestorePhase = "Failed"
)

// EtcdRestoreRequest asks for a restore from one of a cluster's snapshots, or for a reset of its
// etcd to one control-plane machine's own.
type EtcdRestoreRequest struct {
	Snapshot string `json:"snapshot,omitempty"`
	// Target is the backup target the snapshot is in, empty for the backup volume.
	Target string `json:"target,omitempty"`
	// Machine asks, in place of a snapshot, for etcd to be reset to what this control-plane
	// machine's own member holds, as a cluster of one, and the other control-plane machines to be
	// made again: the way out of a roll whose new control plane never came up beside the only old
	// one, when the two members each wait for the other.
	Machine string    `json:"machine,omitempty"`
	By      string    `json:"by,omitempty"`
	At      time.Time `json:"at"`
}

// EtcdRestoreStatus is where a restore is, or how it ended.
type EtcdRestoreStatus struct {
	// Snapshot is empty for a reset to a control-plane machine's own etcd (Reset).
	Snapshot string `json:"snapshot,omitempty"`
	Reset    bool   `json:"reset,omitempty"`
	// Answered is set for a reset that found the cluster's API answering, which so only replaced the
	// other control-plane machines and reset nothing.
	Answered    bool         `json:"answered,omitempty"`
	By          string       `json:"by,omitempty"`
	RequestedAt time.Time    `json:"requestedAt"`
	Phase       RestorePhase `json:"phase"`
	// FailedIn is the phase a failed restore had got to.
	FailedIn RestorePhase `json:"failedIn,omitempty"`
	// Machine and Node are the control-plane machine etcd is restored on, and its node.
	Machine string `json:"machine,omitempty"`
	Node    string `json:"node,omitempty"`
	// Replaced are the other control-plane machines, which Cluster API makes again. A restore that
	// failed before it replaced them lists none.
	Replaced []string `json:"replaced,omitempty"`
	// Alone is set once etcd on Machine was reset to a cluster of that node alone, which a restore
	// from the backup volume does where the cluster's API server does not answer. From then on the
	// other control planes never start again with their etcd members from before.
	Alone bool `json:"alone,omitempty"`
	// Missing are those of Replaced whose VM no longer exists in Proxmox VE.
	Missing []string `json:"missing,omitempty"`
	// Before is the snapshot of etcd as it was, taken into the restore's target before anything
	// of it was stopped or wiped. NoBefore says why none could be taken.
	Before   string     `json:"before,omitempty"`
	NoBefore string     `json:"noBefore,omitempty"`
	Message  string     `json:"message,omitempty"`
	Started  time.Time  `json:"started"`
	Finished *time.Time `json:"finished,omitempty"`
	// Recovered says what recovery did to a restore that failed: "restored" when it finished the
	// restore, "unchanged" when it put the nodes back as they were. Empty when it did neither.
	Recovered string `json:"recovered,omitempty"`
	// Paused is set before the restore pauses the cluster, and so unpauses it.
	Paused bool `json:"paused,omitempty"`
	// OwnCopy and OwnSHA256 are the file and checksum of a Talos reset's copy of the kept node's
	// etcd, so that a restarted controller can go on with it.
	OwnCopy   string `json:"ownCopy,omitempty"`
	OwnSHA256 string `json:"ownSHA256,omitempty"`
}

// RestoreInProgress tells whether a cluster is being restored.
func RestoreInProgress(c *clusterv1.Cluster) bool {
	_, ok := c.Annotations[EtcdRestoreAnnotation]
	return ok
}

// EtcdRestoreRequestOf reads the restore a cluster is asked for.
func EtcdRestoreRequestOf(c *clusterv1.Cluster) (EtcdRestoreRequest, bool, error) {
	raw, ok := c.Annotations[EtcdRestoreAnnotation]
	if !ok {
		return EtcdRestoreRequest{}, false, nil
	}
	var r EtcdRestoreRequest
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return EtcdRestoreRequest{}, true, fmt.Errorf("the restore request is not JSON: %w", err)
	}
	switch {
	case r.At.IsZero():
		return r, true, errors.New("the restore request names no time (at)")
	case r.Machine != "" && (r.Snapshot != "" || r.Target != ""):
		return r, true, errors.New("the restore request names both a control-plane machine and a snapshot: name one")
	case r.Machine == "" && !ValidSnapshotName(r.Snapshot):
		return r, true, errors.New("the restore request names neither a snapshot nor a control-plane machine")
	}
	return r, true, nil
}

// EtcdRestoreStatusOf reads where a cluster's last restore is.
func EtcdRestoreStatusOf(c *clusterv1.Cluster) (EtcdRestoreStatus, bool) {
	raw, ok := c.Annotations[EtcdRestoreStatusAnnotation]
	if !ok {
		return EtcdRestoreStatus{}, false
	}
	var s EtcdRestoreStatus
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return EtcdRestoreStatus{}, false
	}
	return s, true
}

// EtcdRestorer restores clusters' etcd from their snapshots when asked through
// EtcdRestoreAnnotation. It runs the restore on the control-plane nodes through the guest agent.
//
// It pauses the cluster, so that Cluster API replaces no machine meanwhile. It has the first
// control-plane node fetch the snapshot. It stops etcd and the API server on every control-plane node.
// It restores etcd on the first as a cluster of one. It starts its control plane again. It deletes the
// other control-plane machines, whose etcd still holds the cluster from before, for Cluster API to
// make again once the cluster is unpaused. A restore that fails before etcd was restored starts the
// control plane again as it was.
//
// A Talos cluster is restored through the nodes' Talos API instead, as Talos recovers etcd: every
// control-plane node is reset with its EPHEMERAL partition wiped, the first is bootstrapped from the
// snapshot, and the restore waits until the others have joined it again.
type EtcdRestorer struct {
	Client client.Client
	// Reader reads the cluster past any cache: a reconcile queued while a restore ran can start
	// before the cache has the restore's end, and would take it for one the controller was stopped
	// in. It would then run its recovery again and overwrite how it ended.
	Reader         client.Reader
	ClassNamespace string
	Targets        *ClusterTargets
	// Etcd snapshots the cluster's etcd as it is before a restore stops or wipes any of it.
	Etcd EtcdSource
	// Guests runs the restore on the nodes. It is nil when the management cluster has no restore token,
	// and every restore but a Talos cluster's fails, to be done by hand.
	Guests Guests
	// Talos reaches the nodes of Talos clusters.
	Talos TalosDialer
	// ScratchDir holds a snapshot whose revision a restore moves on: the one a Talos restore uploads,
	// for as long as the restore runs, and an RKE2 or k3s restore's while it is encrypted for the
	// node. It is the system's temporary directory when empty.
	ScratchDir string
	// APIs asks the restored cluster's API server whether it answers on the cluster's address.
	APIs ClusterAPIs
	// Workloads reaches the clusters' API servers, through which a snapshot on the backup volume
	// reaches the node a kubeadm, RKE2 or k3s restore runs on. Nil restores those from buckets only.
	Workloads WorkloadClients
	// ReceiverImage is Kubehenge's own image by digest, which receives such a snapshot on the node.
	// Empty restores those from buckets only.
	ReceiverImage string
	// poll is how often a restore looks at what it waits for. It is talosRestorePoll when 0.
	poll time.Duration
	// Events reports on a Cluster how its restore went. It may be nil.
	Events events.EventRecorder
	Now    func() time.Time

	scratchMu      sync.Mutex
	scratchCleared bool

	endedMu sync.Mutex
	// unrecorded are the restores this process ended but could not record yet, by cluster.
	unrecorded map[client.ObjectKey]EtcdRestoreStatus
}

// SetupWithManager registers the restorer. One restore runs at a time.
func (r *EtcdRestorer) SetupWithManager(mgr ctrl.Manager) error {
	err := ctrl.NewControllerManagedBy(mgr).
		For(&clusterv1.Cluster{}, builder.WithPredicates(predicate.AnnotationChangedPredicate{})).
		Named("etcd-restores").
		WithOptions(controller.Options{MaxConcurrentReconciles: 1, ReconciliationTimeout: EtcdRestoreTimeout + 5*time.Minute}).
		Complete(r)
	if err != nil {
		return fmt.Errorf("setting up the etcd restorer: %w", err)
	}
	return nil
}

// Reconcile implements reconcile.Reconciler.
func (r *EtcdRestorer) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if err := r.clearScratch(ctx); err != nil {
		return ctrl.Result{}, err
	}
	cluster := &clusterv1.Cluster{}
	if err := r.Reader.Get(ctx, req.NamespacedName, cluster); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("reading the cluster: %w", err)
	}
	if !Owns(cluster, r.ClassNamespace) {
		return ctrl.Result{}, nil
	}
	request, ok, err := EtcdRestoreRequestOf(cluster)
	if !ok {
		return ctrl.Result{}, nil
	}
	run := &restoreRun{r: r, key: client.ObjectKeyFromObject(cluster), cluster: cluster, request: request, talos: isTalos(cluster)}
	defer run.dropTalosSnapshot()
	run.status = EtcdRestoreStatus{
		Snapshot: request.Snapshot, Reset: request.Machine != "", By: request.By, RequestedAt: request.At, Phase: RestorePreparing, Started: r.now(),
	}
	if err != nil {
		return ctrl.Result{}, run.finish(ctx, err)
	}
	if ended, ok := r.unrecordedEnd(run.key); ok && ended.RequestedAt.Equal(request.At) && ended.Snapshot == request.Snapshot {
		run.status = ended
		return ctrl.Result{}, run.saveFinal(ctx)
	}
	if was, ok := EtcdRestoreStatusOf(cluster); ok && was.RequestedAt.Equal(request.At) && was.Snapshot == request.Snapshot {
		run.status = was
		if was.Finished != nil {
			return ctrl.Result{}, run.saveFinal(ctx)
		}
		if was.Answered {
			return ctrl.Result{}, run.finish(ctx, run.replace(ctx))
		}
		// The controller stopped during this restore, so what it did is finished or undone now.
		defer run.dropOwn()
		err := run.recover(ctx, errors.New("the controller restarted during the restore"))
		return ctrl.Result{}, run.finish(ctx, err)
	}
	return ctrl.Result{}, run.do(ctx)
}

// restoreRun is one restore.
type restoreRun struct {
	r       *EtcdRestorer
	key     client.ObjectKey
	cluster *clusterv1.Cluster
	request EtcdRestoreRequest
	status  EtcdRestoreStatus

	scripts  RestoreScripts
	target   *ClusterTarget
	snapshot EtcdSnapshot
	// nodes are the control-plane nodes whose VMs run, the one restored on first.
	nodes []RestoreNode

	// talos restores through the Talos API, with the cluster's talosconfig.
	talos       bool
	talosconfig []byte
	// talosSnapshot is the file of the snapshot to upload, its revision moved on.
	talosSnapshot string
	// own is the copy of the kept machine's etcd a Talos reset restores from.
	own *ownSnapshot
	// retried is why a Talos restore's first attempt failed, when a second restored etcd.
	retried error
}

// reset tells a reset to a control-plane machine's own etcd from a restore from a snapshot.
func (run *restoreRun) reset() bool { return run.request.Machine != "" }

// source names what etcd is restored from, for messages.
func (run *restoreRun) source() string {
	if run.reset() {
		return run.request.Machine + "'s own etcd"
	}
	return run.request.Snapshot
}

func (run *restoreRun) do(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, EtcdRestoreTimeout)
	defer cancel()
	if err := run.save(ctx); err != nil {
		return err
	}
	defer run.dropOwn()
	defer func() {
		if run.target != nil {
			_ = run.target.Release(ctx)
		}
	}()
	ctrl.LoggerFrom(ctx).Info("restoring etcd", "from", run.source(), "by", run.request.By)
	err := run.prepare(ctx)
	if err == nil && run.status.Answered {
		return run.finish(context.WithoutCancel(ctx), run.replace(ctx))
	}
	for _, step := range []func(context.Context) error{run.pause, run.saveBefore, run.fetch, run.stop, run.restore, run.start, run.answer} {
		if err != nil {
			break
		}
		err = step(ctx)
	}
	if err != nil {
		err = run.recover(context.WithoutCancel(ctx), err)
	} else {
		err = errors.Join(run.replace(ctx), run.unpause(ctx))
	}
	return run.finish(context.WithoutCancel(ctx), err)
}

// prepare checks the snapshot and the nodes, and changes nothing.
func (run *restoreRun) prepare(ctx context.Context) error {
	if !run.cluster.DeletionTimestamp.IsZero() {
		return errors.New("the cluster is being deleted")
	}
	if run.reset() {
		if err := run.prepareReset(ctx); err != nil || run.status.Answered {
			return err
		}
	}
	if run.r.Guests == nil && !run.talos {
		return errors.New("automatic restore is off. Restore by hand as the steps say")
	}
	if run.talos {
		return run.prepareTalos(ctx)
	}
	scripts, err := restoreScriptsFor(distributionOf(run.cluster))
	if err != nil {
		return err
	}
	run.scripts = scripts
	if !run.reset() {
		if err = run.readSnapshot(ctx); err != nil {
			return err
		}
	}
	if err := run.reachAll(ctx); err != nil {
		return err
	}
	if err := run.keepFirst(); err != nil {
		return err
	}
	if len(run.nodes) == 0 {
		if len(run.status.Missing) > 0 {
			return fmt.Errorf("no control-plane VM of the cluster exists in Proxmox VE (missing: %s), so there is no node to restore etcd on. Rebuild it from its saved file with `kubehenge cluster create --from <file>`",
				strings.Join(run.status.Missing, ", "))
		}
		return errors.New("no control-plane VM of the cluster runs. Start it in Proxmox VE and ask again")
	}
	run.status.Machine, run.status.Node = run.nodes[0].Machine, run.nodes[0].Node
	for _, n := range run.nodes[1:] {
		run.status.Replaced = append(run.status.Replaced, n.Machine)
	}
	// After a restore that failed past its reset, etcd runs on the first node alone: the others stay
	// stopped whatever this one does.
	run.status.Alone = meta.IsStatusConditionTrue(run.cluster.Status.Conditions, EtcdAloneCondition)
	return nil
}

// reachAll reaches every control-plane node's guest agent.
func (run *restoreRun) reachAll(ctx context.Context) error {
	nodes, err := controlPlaneNodes(ctx, run.r.Client, run.cluster)
	if err != nil {
		return err
	}
	for i := range nodes {
		err = run.reach(ctx, &nodes[i])
		if err != nil && run.reset() && nodes[i].Machine != run.request.Machine {
			// A node a reset does not keep is replaced whatever it runs: its etcd member, should it
			// run, belongs to the cluster from before the reset, which the reset one does not let in.
			ctrl.LoggerFrom(ctx).Info("left out of the reset", "machine", nodes[i].Machine, "error", err)
			run.status.Replaced = append(run.status.Replaced, nodes[i].Machine)
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// prepareReset checks the machine a reset keeps, and asks whether the cluster's API answers on its
// address. If it does, etcd has its quorum, so nothing is reset or stopped. Each other machine's
// member leaves etcd as it is deleted, on k3s only with the hook replace sets.
func (run *restoreRun) prepareReset(ctx context.Context) error {
	// The one guard of a reset: the interface, the CLI, GitOps and kubectl all arrive here, and a
	// reset of a healthy control plane would throw away what the other members hold.
	if !NeedsRecovery(run.cluster) {
		return errors.New("the control plane's roll has not stalled and it has not lost its quorum, so there is nothing to reset. Restore from a snapshot instead")
	}
	machines, err := controlPlaneMachines(ctx, run.r.Client, run.cluster)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(machines, func(n RestoreNode) bool { return n.Machine == run.request.Machine })
	if i < 0 {
		return fmt.Errorf("%s is not one of the cluster's control-plane machines, or is being deleted", run.request.Machine)
	}
	run.status.Machine, run.status.Node = machines[i].Machine, machines[i].Node
	if run.r.APIs == nil {
		return nil
	}
	actx, cancel := context.WithTimeout(ctx, resetAnswerTimeout)
	defer cancel()
	if run.r.APIs.Ready(actx, run.cluster) != nil {
		return nil
	}
	run.status.Answered = true
	for _, n := range machines {
		if n.Machine != run.request.Machine {
			run.status.Replaced = append(run.status.Replaced, n.Machine)
		}
	}
	return nil
}

// keepFirst puts the machine a reset keeps first among the nodes, where a restore restores etcd.
func (run *restoreRun) keepFirst() error {
	if !run.reset() {
		return nil
	}
	i := slices.IndexFunc(run.nodes, func(n RestoreNode) bool { return n.Machine == run.request.Machine })
	if i < 0 {
		return fmt.Errorf("%s's VM does not run or cannot be reached, so its etcd cannot be kept: keep another machine, or restore from a snapshot", run.request.Machine)
	}
	kept := run.nodes[i]
	run.nodes = append([]RestoreNode{kept}, slices.Delete(slices.Clone(run.nodes), i, i+1)...)
	return nil
}

// reach checks that a control-plane node's guest agent runs commands, so that its etcd can be
// stopped. A VM that is off runs no etcd to stop, and Cluster API makes its machine again.
func (run *restoreRun) reach(ctx context.Context, n *RestoreNode) error {
	if n.VMID == 0 {
		return fmt.Errorf("control-plane machine %s has no VM yet. Restore once all are running", n.Machine)
	}
	running, err := run.r.Guests.Running(ctx, n.VMID)
	if errors.Is(err, ErrVMNotListed) {
		// Cluster API makes the machine again once it is deleted, as for a VM that is off.
		run.status.Replaced = append(run.status.Replaced, n.Machine)
		run.status.Missing = append(run.status.Missing, n.Machine)
		return nil
	}
	if err != nil {
		return fmt.Errorf("control-plane machine %s: %w", n.Machine, err)
	}
	if !running {
		run.status.Replaced = append(run.status.Replaced, n.Machine)
		return nil
	}
	if _, err := run.r.Guests.Run(ctx, n.VMID, "true\n", guestCheckTimeout); err != nil {
		if !run.reset() {
			// Its etcd cannot be stopped, and the restored one has a cluster ID its member cannot join,
			// so the machine is replaced as one whose VM is off.
			ctrl.LoggerFrom(ctx).Info("replacing a node whose guest agent does not answer", "machine", n.Machine, "error", err)
			run.status.Replaced = append(run.status.Replaced, n.Machine)
			return nil
		}
		return fmt.Errorf("the guest agent of %s does not run commands, so its etcd cannot be stopped: %w", n.Machine, err)
	}
	run.nodes = append(run.nodes, *n)
	return nil
}

// volumeWakePoll is how often a restore looks whether the appliance has woken the backup volume.
var volumeWakePoll = 5 * time.Second

// restoreHolder is the restorer's hold on the backup volume, apart from the snapshotter's, which
// runs beside it.
const restoreHolder = "restore"

// targets are r's targets, holding the volume as the restorer.
func (r *EtcdRestorer) targets() *ClusterTargets {
	t := *r.Targets
	t.Holder = restoreHolder
	return &t
}

// openTarget opens the restore's target. The backup volume is waited for while it sleeps, within
// the restore's time.
func (run *restoreRun) openTarget(ctx context.Context) (*ClusterTarget, error) {
	for waited := false; ; waited = true {
		t, err := run.r.targets().Open(ctx, run.cluster, run.request.Target, false)
		if !errors.Is(err, ErrVolumeAsleep) {
			return t, err
		}
		if !waited {
			run.status.Message = volumeWakingMessage
			if serr := run.save(ctx); serr != nil {
				return nil, serr
			}
			if run.r.Events != nil {
				run.r.Events.Eventf(run.cluster, nil, corev1.EventTypeNormal, "EtcdRestoreWaitingForVolume", "RestoreEtcd", "restore from %s: %s", run.source(), volumeWakingMessage)
			}
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: %w", err, ctx.Err())
		case <-time.After(volumeWakePoll):
		}
	}
}

// readSnapshot opens the target and checks that the cluster can be restored from the snapshot.
func (run *restoreRun) readSnapshot(ctx context.Context) error {
	t, err := run.openTarget(ctx)
	if err != nil {
		return err
	}
	if t.OnVolume() && !run.talos && (run.r.Workloads == nil || run.r.ReceiverImage == "") {
		_ = t.Release(ctx)
		return errVolumeUnreached
	}
	s, err := ReadEtcdSnapshot(ctx, t.Store, t.Folder, run.request.Snapshot)
	if err != nil {
		return err
	}
	if s.SHA256 == "" {
		return fmt.Errorf("%s is not a whole snapshot: it has no checksum", run.request.Snapshot)
	}
	if err := Restorable(run.cluster, &s); err != nil {
		return err
	}
	run.target, run.snapshot = t, s
	return nil
}

// pause pauses the cluster, unless it is paused already.
func (run *restoreRun) pause(ctx context.Context) error {
	if ptr.Deref(run.cluster.Spec.Paused, false) {
		return nil
	}
	// The intent is saved first, so that a restart between the two writes still unpauses.
	run.status.Paused = true
	if err := run.save(ctx); err != nil {
		return err
	}
	return run.setPaused(ctx, new(true))
}

// saveBefore snapshots etcd as it is into the restore's target, so that a restore from the wrong
// snapshot can be undone by another. A cluster whose etcd does not answer, often the reason it is
// restored, is restored without one, and its status says why. A reset keeps the machine's own etcd,
// so there is nothing for one to undo, and it reads no target.
func (run *restoreRun) saveBefore(ctx context.Context) error {
	if run.reset() {
		return nil
	}
	sctx, cancel := context.WithTimeout(ctx, EtcdSnapshotTimeout)
	defer cancel()
	taken, err := takeEtcdSnapshot(sctx, run.r.Etcd, run.r.now(), run.cluster, run.target)
	if err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "snapshotting etcd as it is before the restore")
		run.status.NoBefore = err.Error()
	} else {
		ctrl.LoggerFrom(ctx).Info("snapshotted etcd as it is before the restore", "snapshot", taken.Name)
		run.status.Before = taken.Name
	}
	return run.save(ctx)
}

// beforeMessage says where etcd as it was before the restore is, or why it is nowhere.
func (run *restoreRun) beforeMessage() string {
	switch {
	case run.status.Before != "":
		return " etcd as it was before is in snapshot " + run.status.Before + "."
	case run.status.NoBefore != "":
		return " No snapshot of etcd as it was could be taken first: " + run.status.NoBefore + "."
	}
	return ""
}

// unpause gives the cluster back to Cluster API, if the restore paused it.
func (run *restoreRun) unpause(ctx context.Context) error {
	if !run.status.Paused {
		return nil
	}
	return run.setPaused(ctx, nil)
}

// setPaused sets the cluster's spec.paused, or takes it away when nil.
func (run *restoreRun) setPaused(ctx context.Context, paused *bool) error {
	return run.mergePatch(ctx, map[string]any{"spec": map[string]any{pausedField: paused}}, "pausing or unpausing the cluster")
}

// fetch has the node restored on download the snapshot, transcoded to what openssl decrypts, from
// a link that expires, and check it. The transcoded copy is deleted once fetched.
func (run *restoreRun) fetch(ctx context.Context) error {
	if err := run.phase(ctx, RestoreFetching); err != nil {
		return err
	}
	switch {
	case run.reset() && run.talos:
		if err := run.copyOwnTalos(ctx); err != nil {
			return err
		}
		return run.fetchTalosSnapshot(ctx)
	case run.reset():
		// The reset reads the kept node's own database where etcd keeps it.
		return nil
	case run.talos:
		return run.fetchTalosSnapshot(ctx)
	}
	password, err := newRestorePassword()
	if err != nil {
		return err
	}
	if run.target.OnVolume() {
		var bump uint64
		if !run.scripts.Bumps {
			bump = etcdRevisionBump
		}
		staged, cerr := run.checkedForNode(ctx, bump)
		if cerr != nil {
			return cerr
		}
		defer func() { _ = os.Remove(staged.path) }()
		if run.answers(ctx) {
			return run.handOver(ctx, password, staged)
		}
		return run.handOverAlone(ctx, password, staged)
	}
	id := make([]byte, restoreObjectID)
	if _, err = rand.Read(id); err != nil {
		return fmt.Errorf("naming the transcoded snapshot: %w", err)
	}
	key := run.target.Folder + "/" + restoreObjectFolder + "/" + hex.EncodeToString(id) + ".enc"
	sum, err := run.transcode(ctx, key, password)
	if err != nil {
		return err
	}
	defer func() { _ = run.target.Store.Remove(context.WithoutCancel(ctx), key) }()
	link, err := run.target.Store.PresignGet(ctx, key, restoreLinkLife)
	if err != nil {
		return fmt.Errorf("signing a link to the transcoded snapshot: %w", err)
	}
	return run.on(ctx, run.nodes[0], "fetching the snapshot", fetchScriptFor(link, password, sum, run.target.CACertificate))
}

// sealedSnapshot is the snapshot as the node gets it, and the SHA-256 the node checks it by. done
// lets go of what it reads from.
type sealedSnapshot struct {
	body io.Reader
	sum  string
	done func()
}

// sealedForNode is the snapshot encrypted with password.
func (run *restoreRun) sealedForNode(ctx context.Context, password string) (sealedSnapshot, error) {
	var plain io.ReadCloser
	sum := run.snapshot.SHA256
	remove := func() {}
	if run.scripts.Bumps {
		r, err := run.target.OpenEtcdSnapshot(ctx, run.snapshot.Name)
		if err != nil {
			return sealedSnapshot{}, err
		}
		plain = r
	} else {
		checked, err := run.checkedForNode(ctx, etcdRevisionBump)
		if err != nil {
			return sealedSnapshot{}, err
		}
		remove = func() { _ = os.Remove(checked.path) }
		f, err := os.Open(checked.path)
		if err != nil {
			remove()
			return sealedSnapshot{}, fmt.Errorf("reading the snapshot: %w", err)
		}
		plain, sum = f, checked.sum
	}
	done := func() { _ = plain.Close(); remove() }
	body, err := opensslSeal(plain, password)
	if err != nil {
		done()
		return sealedSnapshot{}, err
	}
	return sealedSnapshot{body: body, sum: sum, done: done}, nil
}

// transcode stores the snapshot under key encrypted with password, and returns the SHA-256 the
// node checks it by. Where the node's restore keeps the snapshot's revision, what is stored has its
// revision moved on (bumpedForNode). Otherwise the snapshot is encrypted as it is read.
func (run *restoreRun) transcode(ctx context.Context, key, password string) (string, error) {
	sealed, err := run.sealedForNode(ctx, password)
	if err != nil {
		return "", err
	}
	defer sealed.done()
	if _, err := run.target.Store.Put(ctx, key, sealed.body, nil); err != nil {
		return "", fmt.Errorf("storing the transcoded snapshot: %w", err)
	}
	return sealed.sum, nil
}

// checkedSnapshot is a file of the snapshot as the node gets it, and the SHA-256 the node checks it
// by.
type checkedSnapshot struct{ path, sum string }

// checkedForNode keeps the snapshot in a file of ScratchDir, checked against the checksum it was
// stored with and as etcd's database (checkedEtcdSnapshot), with etcd's checksum at its end. A bump
// above 0 moves its revision on, for the restores that keep it.
func (run *restoreRun) checkedForNode(ctx context.Context, bump uint64) (checkedSnapshot, error) {
	var path string
	err := run.withSnapshot(ctx, func(r io.Reader) error {
		var err error
		path, err = checkedEtcdSnapshot(run.r.ScratchDir, r, bump)
		return err
	})
	var sum string
	if err == nil {
		sum, err = appendEtcdChecksum(path)
	}
	if err != nil {
		if path != "" {
			_ = os.Remove(path)
		}
		return checkedSnapshot{}, err
	}
	return checkedSnapshot{path: path, sum: sum}, nil
}

// stop stops etcd and the API server on every control-plane node.
func (run *restoreRun) stop(ctx context.Context) error {
	if err := run.phase(ctx, RestoreStopping); err != nil {
		return err
	}
	if run.talos {
		return run.wipeTalos(ctx)
	}
	for _, n := range run.nodes {
		if err := run.on(ctx, n, "stopping the control plane", run.scripts.Stop); err != nil {
			return err
		}
	}
	return nil
}

func (run *restoreRun) restore(ctx context.Context) error {
	if err := run.phase(ctx, RestoreRestoring); err != nil {
		return err
	}
	if run.talos {
		return run.recoverTalosEtcd(ctx)
	}
	if run.reset() {
		return run.on(ctx, run.nodes[0], "resetting etcd to this node alone", run.scripts.Reset)
	}
	return run.on(ctx, run.nodes[0], "restoring etcd", run.scripts.Restore)
}

func (run *restoreRun) start(ctx context.Context) error {
	if err := run.phase(ctx, RestoreStarting); err != nil {
		return err
	}
	if run.talos {
		return run.waitTalosEtcd(ctx)
	}
	return run.on(ctx, run.nodes[0], "starting the control plane", run.scripts.Start)
}

// answer waits, for at most guestStepTimeout, until the cluster's API server answers on the
// cluster's address, where Cluster API, the interface and the cluster's users reach it. The
// restored node's own API server answering is not enough: the address moves by a leader election
// that lapsed while etcd was stopped, and comes back only once the restored API server lets its
// holder take it again.
func (run *restoreRun) answer(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, guestStepTimeout)
	defer cancel()
	poll := run.r.poll
	if poll == 0 {
		poll = talosRestorePoll
	}
	for {
		err := run.r.APIs.Ready(ctx, run.cluster)
		if err == nil {
			ctrl.LoggerFrom(ctx).Info("the cluster answers on its address")
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the cluster's API server does not answer on its address: %w", err)
		case <-time.After(poll):
		}
	}
}

// replace deletes the control-plane machines etcd was not restored on, for Cluster API to make
// again: their etcd holds the cluster from before, which the restored one does not take back.
func (run *restoreRun) replace(ctx context.Context) error {
	if err := run.phase(ctx, RestoreReplacing); err != nil {
		return err
	}
	var errs []error
	hook := run.status.Answered && distributionOf(run.cluster) == templates.K3s
	for _, name := range run.status.Replaced {
		m := &clusterv1.Machine{Namespace: run.key.Namespace, Name: name}
		if hook {
			if err := run.hookMemberRemoval(ctx, name); err != nil {
				errs = append(errs, fmt.Errorf("setting the etcd removal hook on control-plane machine %s: %w", name, err))
				continue
			}
		}
		if err := run.r.Client.Delete(ctx, m); err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("deleting control-plane machine %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

func (run *restoreRun) hookMemberRemoval(ctx context.Context, name string) error {
	m := &clusterv1.Machine{}
	if err := run.r.Reader.Get(ctx, client.ObjectKey{Namespace: run.key.Namespace, Name: name}, m); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("reading it: %w", err)
	}
	if !m.DeletionTimestamp.IsZero() {
		return nil
	}
	was := m.DeepCopy()
	metav1.SetMetaDataAnnotation(&m.ObjectMeta, clusterv1.PreTerminateDeleteHookAnnotationPrefix, k3sHookName)
	if err := run.r.Client.Patch(ctx, m, client.MergeFrom(was)); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("patching it: %w", err)
	}
	return nil
}

// What recovery did to a failed restore (EtcdRestoreStatus.Recovered).
const (
	recoveredRestored  = "restored"
	recoveredUnchanged = "unchanged"
)

// recovered joins the errors of a recovery, whose first is the cause, and records what it did when
// nothing else failed.
func (run *restoreRun) recovered(outcome string, errs []error) error {
	if errors.Join(errs[1:]...) == nil {
		run.status.Recovered = outcome
	}
	return errors.Join(errs...)
}

// recover finishes or undoes what a restore that failed did, by the phase it got to: before etcd
// was restored, it starts every control-plane node again as it was. After, it finishes the
// restore, since the other nodes' etcd would take back the cluster from before. Past a reset of
// etcd to the first node alone (Alone), it keeps the others stopped (keepAlone).
func (run *restoreRun) recover(ctx context.Context, cause error) error {
	if run.talos {
		return run.recoverTalos(ctx, cause)
	}
	errs := []error{cause, run.removeTranscoded(ctx)}
	if run.status.Phase == RestorePreparing {
		run.status.Replaced = nil
		return run.recovered(recoveredUnchanged, append(errs, run.unpause(ctx)))
	}
	if err := run.knowNodes(ctx); err != nil {
		return errors.Join(append(errs, err, errors.New("control-plane nodes left unchanged. Restore by hand as the steps say"))...)
	}
	restored := false
	switch run.status.Phase {
	case RestoreFetching:
		run.status.Replaced = nil
		errs = append(errs, run.dropReceivers(ctx), run.on(ctx, run.nodes[0], "removing the fetched snapshot", run.scripts.Clean))
		return run.recovered(recoveredUnchanged, append(errs, run.unpause(ctx)))
	case RestoreRestoring:
		_, err := run.r.Guests.Run(ctx, run.nodes[0].VMID, run.scripts.Restored, guestStepTimeout)
		restored = err == nil
	case RestoreStarting, RestoreReplacing:
		restored = true
	case RestorePreparing, RestoreStopping, RestoreSucceeded, RestoreFailed:
	}
	outcome := ""
	switch {
	case restored:
		errs = append(errs, run.finishRestored(ctx)...)
		outcome = recoveredRestored
	case run.status.Alone:
		errs = append(errs, run.keepAlone(ctx)...)
	default:
		run.status.Replaced = nil
		for _, n := range run.nodes {
			errs = append(errs, run.on(ctx, n, "starting the control plane as it was", run.scripts.StartNoWait))
		}
		outcome = recoveredUnchanged
	}
	return run.recovered(outcome, append(errs, run.unpause(ctx)))
}

// finishRestored starts the restored node's control plane, if it may not be running, and replaces
// the other control-plane machines.
func (run *restoreRun) finishRestored(ctx context.Context) []error {
	var errs []error
	if run.status.Phase != RestoreReplacing {
		errs = append(errs, run.on(ctx, run.nodes[0], "starting the control plane", run.scripts.Start))
	}
	return append(errs, run.replace(ctx))
}

// removeTranscoded deletes what is left of the snapshots transcoded for restores of the cluster.
func (run *restoreRun) removeTranscoded(ctx context.Context) error {
	if run.reset() {
		return nil
	}
	t := run.target
	if t == nil {
		var err error
		if t, err = run.r.targets().Open(ctx, run.cluster, run.request.Target, false); err != nil {
			// Without its target, the restore stored nothing there either.
			return nil
		}
		defer func() { _ = t.Release(ctx) }()
	}
	objects, err := t.Store.List(ctx, t.Folder+"/"+restoreObjectFolder+"/")
	if err != nil {
		return fmt.Errorf("listing transcoded snapshots: %w", err)
	}
	var errs []error
	for _, o := range objects {
		errs = append(errs, t.Store.Remove(ctx, o.Key))
	}
	return errors.Join(errs...)
}

// knowNodes reads the nodes again for a restore the controller restarted in.
func (run *restoreRun) knowNodes(ctx context.Context) error {
	if run.nodes != nil {
		return nil
	}
	if run.r.Guests == nil {
		return errors.New("this management cluster does not restore through the guest agent")
	}
	scripts, err := restoreScriptsFor(distributionOf(run.cluster))
	if err != nil {
		return err
	}
	run.scripts = scripts
	nodes, err := controlPlaneNodes(ctx, run.r.Client, run.cluster)
	if err != nil {
		return err
	}
	replaced := map[string]bool{}
	for _, m := range run.status.Replaced {
		replaced[m] = true
	}
	for _, n := range nodes {
		switch {
		case n.Machine == run.status.Machine:
			run.nodes = append([]RestoreNode{n}, run.nodes...)
		case replaced[n.Machine]:
			if running, err := run.r.Guests.Running(ctx, n.VMID); err == nil && running {
				run.nodes = append(run.nodes, n)
			}
		}
	}
	if len(run.nodes) == 0 || run.nodes[0].Machine != run.status.Machine {
		return fmt.Errorf("control-plane machine %s, which etcd was restored on, is gone", run.status.Machine)
	}
	return nil
}

// on runs a script on a node and logs what it printed.
func (run *restoreRun) on(ctx context.Context, n RestoreNode, what, s string) error {
	out, err := run.r.Guests.Run(ctx, n.VMID, s, guestStepTimeout)
	ctrl.LoggerFrom(ctx).Info(what, "machine", n.Machine, "output", tail(out, outputTail), "failed", err != nil)
	if err != nil {
		return fmt.Errorf("%s on %s: %w", what, n.Machine, err)
	}
	return nil
}

func (run *restoreRun) phase(ctx context.Context, p RestorePhase) error {
	run.status.Phase = p
	return run.save(ctx)
}

// finish records how the restore ended and takes the request away.
func (run *restoreRun) finish(ctx context.Context, err error) error {
	at := run.r.now()
	run.status.Finished = &at
	kind, reason := corev1.EventTypeNormal, "EtcdRestored"
	if run.reset() {
		reason = "ControlPlaneRecovered"
	}
	if err != nil {
		run.status.FailedIn = run.status.Phase
		run.status.Phase, run.status.Message = RestoreFailed, err.Error()
		switch run.status.Recovered {
		case recoveredRestored:
			run.status.Message = strings.TrimSuffix(run.status.Message, ".") + ". etcd was restored, the cluster runs again."
		case recoveredUnchanged:
			run.status.Message = strings.TrimSuffix(run.status.Message, ".") + ". etcd was not changed, every control plane runs as before."
		}
		kind, reason = corev1.EventTypeWarning, "EtcdRestoreFailed"
		if run.reset() {
			reason = "ControlPlaneRecoveryFailed"
		}
	} else {
		run.status.Phase, run.status.Message = RestoreSucceeded, run.succeededMessage()
		if _, cerr := setClusterCondition(ctx, run.r.Client, run.r.Reader, run.key, EtcdAloneCondition, nil); cerr != nil {
			ctrl.LoggerFrom(ctx).Error(cerr, "taking the condition of etcd left on one node away")
		}
	}
	ctrl.LoggerFrom(ctx).Info("etcd restore ended", "phase", run.status.Phase, "message", run.status.Message,
		"before", run.status.Before, "noBefore", run.status.NoBefore)
	if run.r.Events != nil {
		note := run.status.Message
		if before := run.beforeMessage(); before != "" {
			note = strings.TrimSuffix(note, ".") + "." + before
		}
		run.r.Events.Eventf(run.cluster, nil, kind, reason, "RestoreEtcd", "restore from %s: %s", run.source(), note)
	}
	return run.saveFinal(ctx)
}

func (run *restoreRun) succeededMessage() string {
	s := &run.status
	if s.Answered {
		if len(s.Replaced) == 0 {
			return "The cluster's API answers, so its etcd has its quorum, and no other control-plane machine is left: nothing was changed."
		}
		return fmt.Sprintf("The cluster's API answered, so its etcd had its quorum and nothing was reset: Cluster API removes %s and makes it again.",
			strings.Join(s.Replaced, ", "))
	}
	m := "Restored etcd from " + s.Snapshot + " on " + s.Machine + "."
	if run.reset() {
		m = "Reset etcd to " + s.Machine + "'s own, as a cluster of one."
	}
	if run.retried != nil {
		m += " The first attempt failed, " + run.retried.Error() + ", and a second restored it."
	}
	if run.talos && len(run.nodes) > 1 {
		joined := "The other control-plane node joined"
		if others := len(run.nodes) - 1; others != 1 {
			joined = fmt.Sprintf("The other %d control-plane nodes joined", others)
		}
		m += " " + joined + " it again."
	}
	switch {
	case len(s.Replaced) == 0:
	case run.talos && !run.reset():
		m += fmt.Sprintf(" Cluster API makes the %d control-plane machines whose Talos API did not answer again.", len(s.Replaced))
	default:
		m += fmt.Sprintf(" Cluster API makes the other %d control-plane machines again.", len(s.Replaced))
	}
	if len(s.Missing) > 0 {
		m += " No VM existed in Proxmox VE for " + strings.Join(s.Missing, ", ") + "."
	}
	if ptr.Deref(run.cluster.Spec.Paused, false) && !s.Paused {
		m += " The cluster was paused before the restore and stays paused until it is unpaused."
	}
	return m + " Volume data is not restored, and disks and volumes made after the snapshot stay as they are."
}

// The restorer writes only what it owns of the cluster, with no read first: the status annotation,
// the request annotation it takes away and spec.paused. A read-then-patch under the resource
// version would read its own last write back from a cache that may not have it yet. Cluster API
// writing the cluster as it is unpaused makes that likelier still.

// save records the status on the cluster.
func (run *restoreRun) save(ctx context.Context) error {
	raw, err := json.Marshal(run.status)
	if err != nil {
		return fmt.Errorf("recording the restore: %w", err)
	}
	return run.mergePatch(ctx, map[string]any{"metadata": map[string]any{annotationsKey: map[string]string{EtcdRestoreStatusAnnotation: string(raw)}}},
		"recording the restore")
}

// saveFinal records the status on the cluster and takes the request away, unless another has
// taken its place.
func (run *restoreRun) saveFinal(ctx context.Context) error {
	r := run.r
	r.ended(run.key, &run.status)
	raw, err := json.Marshal(run.status)
	if err != nil {
		return fmt.Errorf("recording the restore: %w", err)
	}
	asked := run.cluster.Annotations[EtcdRestoreAnnotation]
	ops, err := json.Marshal([]map[string]string{
		{"op": "test", "path": restoreRequestPath, "value": asked},
		{"op": "remove", "path": restoreRequestPath},
		{"op": jsonPatchAdd, "path": restoreStatusPath, "value": string(raw)},
	})
	if err != nil {
		return fmt.Errorf("recording the restore: %w", err)
	}
	if err = r.Client.Patch(ctx, &clusterv1.Cluster{Namespace: run.key.Namespace, Name: run.key.Name}, client.RawPatch(types.JSONPatchType, ops)); err != nil {
		// The test refuses the patch when another request has taken this one's place, or when it is
		// gone. The status alone is recorded then. Any other refusal is tried again.
		now := &clusterv1.Cluster{}
		if rerr := r.Reader.Get(ctx, run.key, now); rerr != nil || now.Annotations[EtcdRestoreAnnotation] == asked {
			return fmt.Errorf("recording the restore: %w", err)
		}
		if err = run.save(ctx); err != nil {
			return err
		}
	}
	r.ended(run.key, nil)
	return nil
}

// The JSON pointers of the restore's annotations, with the slash in their names escaped.
var (
	restoreRequestPath = "/metadata/annotations/" + strings.ReplaceAll(EtcdRestoreAnnotation, "/", "~1")
	restoreStatusPath  = "/metadata/annotations/" + strings.ReplaceAll(EtcdRestoreStatusAnnotation, "/", "~1")
)

// restoreBackoff bounds how long a merge patch is tried again when the API server is briefly slow:
// about 45 seconds of waiting in all, inside the restore's own context.
const (
	restoreBackoffFactor = 2
	restoreBackoffSteps  = 7
	restoreBackoffCap    = 15 * time.Second
)

var restoreBackoff = wait.Backoff{Duration: time.Second, Factor: restoreBackoffFactor, Steps: restoreBackoffSteps, Cap: restoreBackoffCap}

// transientAPIError is a refusal that a later try may not meet: a webhook that missed its timeout
// comes back as an internal error.
func transientAPIError(err error) bool {
	return apierrors.IsInternalError(err) || apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err) ||
		apierrors.IsTooManyRequests(err) || apierrors.IsConflict(err)
}

// mergePatch merges patch into the cluster, trying again while the API server is briefly slow. A
// restore that ends on one such answer would otherwise leave the cluster paused.
func (run *restoreRun) mergePatch(ctx context.Context, patch any, doing string) error {
	raw, err := json.Marshal(patch)
	if err != nil {
		return fmt.Errorf("%s: %w", doing, err)
	}
	var last error
	werr := wait.ExponentialBackoffWithContext(ctx, restoreBackoff, func(ctx context.Context) (bool, error) {
		last = run.r.Client.Patch(ctx, &clusterv1.Cluster{Namespace: run.key.Namespace, Name: run.key.Name}, client.RawPatch(types.MergePatchType, raw))
		if last != nil && transientAPIError(last) {
			ctrl.LoggerFrom(ctx).Info("the API server refused a patch of the cluster, trying again", "doing", doing, "error", last.Error())
			return false, nil
		}
		return true, nil
	})
	if last != nil {
		return fmt.Errorf("%s: %w", doing, last)
	}
	if werr != nil {
		return fmt.Errorf("%s: %w", doing, werr)
	}
	return nil
}

// ended keeps how a restore ended until it is recorded, or forgets it when status is nil. A
// reconcile that finds the request still there then records it again. Without it the
// reconcile would take the restore for one the controller was stopped in.
func (r *EtcdRestorer) ended(key client.ObjectKey, status *EtcdRestoreStatus) {
	r.endedMu.Lock()
	defer r.endedMu.Unlock()
	if status == nil {
		delete(r.unrecorded, key)
		return
	}
	if r.unrecorded == nil {
		r.unrecorded = map[client.ObjectKey]EtcdRestoreStatus{}
	}
	r.unrecorded[key] = *status
}

// unrecordedEnd is how this process saw the restore of key end, if it could not record it yet.
func (r *EtcdRestorer) unrecordedEnd(key client.ObjectKey) (EtcdRestoreStatus, bool) {
	r.endedMu.Lock()
	defer r.endedMu.Unlock()
	s, ok := r.unrecorded[key]
	return s, ok
}

func (r *EtcdRestorer) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// clearScratch removes, once per process, the files restores of an earlier one left in
// ScratchDir, except the copy an unfinished restore's status names.
func (r *EtcdRestorer) clearScratch(ctx context.Context) error {
	r.scratchMu.Lock()
	defer r.scratchMu.Unlock()
	if r.scratchCleared {
		return nil
	}
	var clusters clusterv1.ClusterList
	if err := r.Reader.List(ctx, &clusters); err != nil {
		return fmt.Errorf("listing the clusters to clear old restore files: %w", err)
	}
	keep := map[string]bool{}
	for i := range clusters.Items {
		if s, ok := EtcdRestoreStatusOf(&clusters.Items[i]); ok && s.Finished == nil && s.OwnCopy != "" {
			keep[filepath.Clean(s.OwnCopy)] = true
		}
	}
	dir := r.ScratchDir
	if dir == "" {
		dir = os.TempDir()
	}
	for _, pattern := range []string{ownCopyPattern, scratchSnapshotPattern} {
		old, _ := filepath.Glob(filepath.Join(dir, pattern))
		for _, name := range old {
			if !keep[filepath.Clean(name)] {
				_ = os.Remove(name)
			}
		}
	}
	r.scratchCleared = true
	return nil
}
