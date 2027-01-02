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
	EtcdRestoreAnnotation       = "kubehenge.dev/etcd-restore"
	EtcdRestoreStatusAnnotation = "kubehenge.dev/etcd-restore-status"
	AutomaticRestoreAnnotation  = "kubehenge.dev/etcd-restore-automatic"

	EtcdRestoreTimeout  = time.Hour
	guestStepTimeout    = 20 * time.Minute
	guestCheckTimeout   = time.Minute
	resetAnswerTimeout  = 30 * time.Second
	restoreLinkLife     = time.Hour
	restoreObjectFolder = "restore"
	restoreObjectID     = 12
	pausedField         = "paused"
	k3sHookName         = "k3s"
)

type RestorePhase string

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

type EtcdRestoreRequest struct {
	Snapshot string    `json:"snapshot,omitempty"`
	Target   string    `json:"target,omitempty"`
	Machine  string    `json:"machine,omitempty"`
	By       string    `json:"by,omitempty"`
	At       time.Time `json:"at"`
}

type EtcdRestoreStatus struct {
	Snapshot    string       `json:"snapshot,omitempty"`
	Reset       bool         `json:"reset,omitempty"`
	Answered    bool         `json:"answered,omitempty"`
	By          string       `json:"by,omitempty"`
	RequestedAt time.Time    `json:"requestedAt"`
	Phase       RestorePhase `json:"phase"`
	FailedIn    RestorePhase `json:"failedIn,omitempty"`
	Machine     string       `json:"machine,omitempty"`
	Node        string       `json:"node,omitempty"`
	Replaced    []string     `json:"replaced,omitempty"`
	Alone       bool         `json:"alone,omitempty"`
	Missing     []string     `json:"missing,omitempty"`
	Before      string       `json:"before,omitempty"`
	NoBefore    string       `json:"noBefore,omitempty"`
	Message     string       `json:"message,omitempty"`
	Started     time.Time    `json:"started"`
	Finished    *time.Time   `json:"finished,omitempty"`
	Recovered   string       `json:"recovered,omitempty"`
	Paused      bool         `json:"paused,omitempty"`
	OwnCopy     string       `json:"ownCopy,omitempty"`
	OwnSHA256   string       `json:"ownSHA256,omitempty"`
}

func RestoreInProgress(c *clusterv1.Cluster) bool {
	_, ok := c.Annotations[EtcdRestoreAnnotation]
	return ok
}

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

type EtcdRestorer struct {
	Client         client.Client
	Reader         client.Reader
	ClassNamespace string
	Targets        *ClusterTargets
	Etcd           EtcdSource
	Guests         Guests
	Talos          TalosDialer
	ScratchDir     string
	APIs           ClusterAPIs
	Workloads      WorkloadClients
	ReceiverImage  string
	poll           time.Duration
	Events         events.EventRecorder
	Now            func() time.Time

	Locations *Installations

	scratchMu      sync.Mutex
	scratchCleared bool

	endedMu    sync.Mutex
	unrecorded map[client.ObjectKey]EtcdRestoreStatus
}

func (r *EtcdRestorer) SetupWithManager(mgr ctrl.Manager) error {
	err := ctrl.NewControllerManagedBy(mgr).
		For(&clusterv1.Cluster{}, builder.WithPredicates(predicate.AnnotationChangedPredicate{})).
		Named("etcd-restores").
		WithOptions(controller.Options{MaxConcurrentReconciles: 1, ReconciliationTimeout: EtcdRestoreTimeout + 5*time.Minute}).
		Complete(r.Locations.Route(r, ClusterKey(mgr.GetClient()), ofEtcdRestore))
	if err != nil {
		return fmt.Errorf("setting up the etcd restorer: %w", err)
	}
	return nil
}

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
		defer run.dropOwn()
		err := run.recover(ctx, errors.New("the controller restarted during the restore"))
		return ctrl.Result{}, run.finish(ctx, err)
	}
	return ctrl.Result{}, run.do(ctx)
}

type restoreRun struct {
	r       *EtcdRestorer
	key     client.ObjectKey
	cluster *clusterv1.Cluster
	request EtcdRestoreRequest
	status  EtcdRestoreStatus

	scripts  RestoreScripts
	target   *ClusterTarget
	snapshot EtcdSnapshot
	nodes    []RestoreNode

	talos         bool
	talosconfig   []byte
	talosSnapshot string
	own           *ownSnapshot
	retried       error
}

func (run *restoreRun) reset() bool { return run.request.Machine != "" }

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
	run.status.Alone = meta.IsStatusConditionTrue(run.cluster.Status.Conditions, EtcdAloneCondition)
	return nil
}

func (run *restoreRun) reachAll(ctx context.Context) error {
	nodes, err := controlPlaneNodes(ctx, run.r.Client, run.cluster)
	if err != nil {
		return err
	}
	for i := range nodes {
		err = run.reach(ctx, &nodes[i])
		if err != nil && run.reset() && nodes[i].Machine != run.request.Machine {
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

func (run *restoreRun) prepareReset(ctx context.Context) error {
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

func (run *restoreRun) reach(ctx context.Context, n *RestoreNode) error {
	if n.VMID == 0 {
		return fmt.Errorf("control-plane machine %s has no VM yet. Restore once all are running", n.Machine)
	}
	running, err := run.r.Guests.Running(ctx, n.VMID)
	if errors.Is(err, ErrVMNotListed) {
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
			ctrl.LoggerFrom(ctx).Info("replacing a node whose guest agent does not answer", "machine", n.Machine, "error", err)
			run.status.Replaced = append(run.status.Replaced, n.Machine)
			return nil
		}
		return fmt.Errorf("the guest agent of %s does not run commands, so its etcd cannot be stopped: %w", n.Machine, err)
	}
	run.nodes = append(run.nodes, *n)
	return nil
}

var volumeWakePoll = 5 * time.Second

const restoreHolder = "restore"

func (r *EtcdRestorer) targets() *ClusterTargets {
	t := *r.Targets
	t.Holder = restoreHolder
	return &t
}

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

func (run *restoreRun) pause(ctx context.Context) error {
	if ptr.Deref(run.cluster.Spec.Paused, false) {
		return nil
	}
	run.status.Paused = true
	if err := run.save(ctx); err != nil {
		return err
	}
	return run.setPaused(ctx, new(true))
}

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

func (run *restoreRun) beforeMessage() string {
	switch {
	case run.status.Before != "":
		return " etcd as it was before is in snapshot " + run.status.Before + "."
	case run.status.NoBefore != "":
		return " No snapshot of etcd as it was could be taken first: " + run.status.NoBefore + "."
	}
	return ""
}

func (run *restoreRun) unpause(ctx context.Context) error {
	if !run.status.Paused {
		return nil
	}
	return run.setPaused(ctx, nil)
}

func (run *restoreRun) setPaused(ctx context.Context, paused *bool) error {
	return run.mergePatch(ctx, map[string]any{"spec": map[string]any{pausedField: paused}}, "pausing or unpausing the cluster")
}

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

type sealedSnapshot struct {
	body io.Reader
	sum  string
	done func()
}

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

type checkedSnapshot struct{ path, sum string }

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

const (
	recoveredRestored  = "restored"
	recoveredUnchanged = "unchanged"
)

func (run *restoreRun) recovered(outcome string, errs []error) error {
	if errors.Join(errs[1:]...) == nil {
		run.status.Recovered = outcome
	}
	return errors.Join(errs...)
}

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

func (run *restoreRun) finishRestored(ctx context.Context) []error {
	var errs []error
	if run.status.Phase != RestoreReplacing {
		errs = append(errs, run.on(ctx, run.nodes[0], "starting the control plane", run.scripts.Start))
	}
	return append(errs, run.replace(ctx))
}

func (run *restoreRun) removeTranscoded(ctx context.Context) error {
	if run.reset() {
		return nil
	}
	t := run.target
	if t == nil {
		var err error
		if t, err = run.r.targets().Open(ctx, run.cluster, run.request.Target, false); err != nil {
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

func (run *restoreRun) save(ctx context.Context) error {
	raw, err := json.Marshal(run.status)
	if err != nil {
		return fmt.Errorf("recording the restore: %w", err)
	}
	return run.mergePatch(ctx, map[string]any{"metadata": map[string]any{annotationsKey: map[string]string{EtcdRestoreStatusAnnotation: string(raw)}}},
		"recording the restore")
}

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

var (
	restoreRequestPath = "/metadata/annotations/" + strings.ReplaceAll(EtcdRestoreAnnotation, "/", "~1")
	restoreStatusPath  = "/metadata/annotations/" + strings.ReplaceAll(EtcdRestoreStatusAnnotation, "/", "~1")
)

const (
	restoreBackoffFactor = 2
	restoreBackoffSteps  = 7
	restoreBackoffCap    = 15 * time.Second
)

var restoreBackoff = wait.Backoff{Duration: time.Second, Factor: restoreBackoffFactor, Steps: restoreBackoffSteps, Cap: restoreBackoffCap}

func transientAPIError(err error) bool {
	return apierrors.IsInternalError(err) || apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err) ||
		apierrors.IsTooManyRequests(err) || apierrors.IsConflict(err)
}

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
