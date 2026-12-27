package provisioner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/events"
	"k8s.io/kubectl/pkg/drain"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

// TalosUpgradeFailedAnnotation records why the last node upgrade failed: "<node> to <release> at
// <time>: <why>". While it is there no node of the cluster is upgraded. Removing it tries again.
const TalosUpgradeFailedAnnotation = "kubehenge.dev/talos-upgrade-failed"

// talosSkipRemediation is the value of Cluster API's skip-remediation annotation on the Machine of a
// node that reboots for its upgrade, so that the health check does not replace it while it boots.
// Only a value of this is ever removed by the upgrader, a host hold's or an administrator's stays.
const talosSkipRemediation = "kubehenge.dev/talos-upgrade"

const kindDaemonSet = "DaemonSet"

const (
	// talosWaitInterval is how often a held drain, or the wait for StatefulSets, looks again.
	talosWaitInterval = 10 * time.Second
	// talosInstallTimeout bounds pulling the installer and writing it to disk, however steadily
	// the node reports progress.
	talosInstallTimeout = 15 * time.Minute
	// talosInstallTries is how often a node's install is tried before its upgrade fails, when it
	// fails as a network or a busy node may: before the reboot nothing on the node has changed.
	talosInstallTries = 4
	// talosRetryAfter is the wait before an install's second try, doubled for each try after.
	talosRetryAfter = time.Minute
	// talosMachineCheck is how often the machine of a node being installed is checked for still
	// being there.
	talosMachineCheck = 5 * time.Second
	// talosBootTimeout is how long a rebooted node has to come up Ready on the new release. Talos
	// boots the release before when the new one fails to, so one Ready on the old release past
	// this has been rolled back.
	talosBootTimeout = 15 * time.Minute
	// talosQuorumWait is how long one node's upgrade waits for etcd before it fails.
	talosQuorumWait = time.Hour
)

// TalosImages are where Talos releases come from.
type TalosImages interface {
	TalosInstaller(ctx context.Context, version string) (string, error)
	TalosReleases(ctx context.Context) ([]string, error)
}

// NodeDrainer moves a workload cluster's pods off a node and lets them back.
type NodeDrainer interface {
	// Drain cordons the node and evicts its pods. It returns ErrDrainTimeout once o.Timeout has run
	// out with pods left.
	Drain(ctx context.Context, c *clusterv1.Cluster, node string, o DrainOptions) error
	Uncordon(ctx context.Context, c *clusterv1.Cluster, node string) error
	// ShortStatefulSets names each StatefulSet with a ready pod on the node and fewer ready replicas
	// than it wants.
	ShortStatefulSets(ctx context.Context, c *clusterv1.Cluster, node string) ([]string, error)
}

// TalosUpgrader upgrades the nodes of Talos clusters in place to their talosVersion, one node at a
// time, the control plane first, through Talos's own upgrade: the installer of the release is
// written to the node's disk, the node is drained and reboots into it, and Talos boots the release
// before if the new one fails to come up. A node more than one minor version behind steps through
// the newest release of each minor version between. Only a settled cluster starts a node's
// upgrade, and BeforeClusterUpgrade holds a Kubernetes upgrade while one is under way.
type TalosUpgrader struct {
	Client client.Client
	// Reader reads the talosconfig Secrets, past any cache.
	Reader         client.Reader
	ClassNamespace string
	Images         TalosImages
	Dial           TalosDialer
	Nodes          NodeDrainer
	// Events reports each node's upgrade on its Cluster. It may be nil.
	Events   events.EventRecorder
	Interval time.Duration
	Now      func() time.Time
	// MachineCheck is how often a node's machine is checked while the node installs. Zero is
	// talosMachineCheck.
	MachineCheck time.Duration
	// WaitInterval is how often a held drain, or the wait for StatefulSets, looks again. Zero is
	// talosWaitInterval.
	WaitInterval time.Duration

	mu   sync.Mutex
	busy map[types.NamespacedName]bool
}

// NeedLeaderElection implements manager.LeaderElectionRunnable: one replica upgrades.
func (*TalosUpgrader) NeedLeaderElection() bool { return true }

// Start implements manager.Runnable.
func (u *TalosUpgrader) Start(ctx context.Context) error {
	t := time.NewTicker(u.Interval)
	defer t.Stop()
	var running sync.WaitGroup
	defer running.Wait()
	for {
		u.RunOnce(ctx, &running)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// RunOnce looks at every Talos cluster once. A node's upgrade runs on beside the next looks, which
// pass over its cluster until it is done, and running counts the upgrades started.
func (u *TalosUpgrader) RunOnce(ctx context.Context, running *sync.WaitGroup) {
	log := ctrl.LoggerFrom(ctx).WithName("talos-upgrader")
	var list clusterv1.ClusterList
	if err := u.Client.List(ctx, &list); err != nil {
		log.Error(err, "listing clusters")
		return
	}
	for i := range list.Items {
		c := &list.Items[i]
		if !ownedAndLive(c, u.ClassNamespace) || !isTalos(c) || u.isBusy(c) {
			continue
		}
		step, err := u.look(ctx, c)
		if err != nil {
			logFailure(log, err, "Talos upgrade", "cluster", client.ObjectKeyFromObject(c))
			continue
		}
		if step == nil {
			continue
		}
		u.markBusy(c)
		running.Go(func() {
			defer u.markDone(c)
			if err := u.upgrade(ctx, c, step); err != nil {
				logFailure(log, err, "Talos upgrade", "cluster", client.ObjectKeyFromObject(c), "node", step.node)
			}
		})
	}
}

func (u *TalosUpgrader) isBusy(c *clusterv1.Cluster) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.busy[client.ObjectKeyFromObject(c)]
}

func (u *TalosUpgrader) markBusy(c *clusterv1.Cluster) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.busy == nil {
		u.busy = map[types.NamespacedName]bool{}
	}
	u.busy[client.ObjectKeyFromObject(c)] = true
}

func (u *TalosUpgrader) markDone(c *clusterv1.Cluster) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.busy, client.ObjectKeyFromObject(c))
}

// talosProgress is a node upgrade under way, as TalosUpgradingAnnotation records it.
type talosProgress struct {
	node, release string
	// since is when the upgrade, or its last try, started.
	since time.Time
	// tries counts the installs that failed as a network or a busy node may, to be tried again.
	tries int
	// installed is whether the release is written to the node's disk.
	installed bool
	// rebooted is when the node was told to reboot into the release. It is zero before.
	rebooted time.Time
}

var talosProgressFormat = regexp.MustCompile(`^(\S+) to (v\d+\.\d+\.\d+) since (\S+?)(?:, try (\d+))?(?:, (installed))?(?:, rebooted at (\S+))?$`)

func parseTalosProgress(s string) (talosProgress, bool) {
	m := talosProgressFormat.FindStringSubmatch(s)
	if m == nil {
		return talosProgress{}, false
	}
	p := talosProgress{node: m[1], release: m[2]}
	var err error
	if p.since, err = time.Parse(time.RFC3339, m[3]); err != nil {
		return talosProgress{}, false
	}
	if m[4] != "" {
		try, convErr := strconv.Atoi(m[4])
		if convErr != nil || try < 2 {
			return talosProgress{}, false
		}
		p.tries = try - 1
	}
	p.installed = m[5] != ""
	if m[6] != "" {
		if p.rebooted, err = time.Parse(time.RFC3339, m[6]); err != nil {
			return talosProgress{}, false
		}
	}
	return p, true
}

func (p *talosProgress) String() string {
	s := fmt.Sprintf("%s to %s since %s", p.node, p.release, p.since.UTC().Format(time.RFC3339))
	if p.tries > 0 {
		s += fmt.Sprintf(", try %d", p.tries+1)
	}
	if p.installed {
		s += ", installed"
	}
	if !p.rebooted.IsZero() {
		s += ", rebooted at " + p.rebooted.UTC().Format(time.RFC3339)
	}
	return s
}

// retryAt is when an install that failed is tried again: at once the first time, as after a
// restart of the controller, then a minute after, two, four.
func (p *talosProgress) retryAt() time.Time {
	if p.tries == 0 {
		return p.since
	}
	return p.since.Add(talosRetryAfter << (p.tries - 1))
}

// talosStep is a node's upgrade to start or carry on with.
type talosStep struct {
	talosProgress

	address string
	// machine is the name of the node's Machine.
	machine string
	// pool is the worker pool of the node's Machine, empty for a control plane's.
	pool string
}

// talosStepOf is the upgrade of the node of machine m, at the progress p.
func talosStepOf(p *talosProgress, m *clusterv1.Machine) *talosStep {
	return &talosStep{talosProgress: *p, address: machineAddress(m), machine: m.Name, pool: m.Labels[clusterv1.ClusterTopologyMachineDeploymentNameLabel]}
}

var talosOSImage = regexp.MustCompile(`^Talos \((v\d+\.\d+\.\d+)\)$`)

// MachineTalos is the Talos release a machine's node runs, as its kubelet reports it.
func MachineTalos(m *clusterv1.Machine) (string, bool) {
	if m.Status.NodeInfo == nil {
		return "", false
	}
	v := talosOSImage.FindStringSubmatch(m.Status.NodeInfo.OSImage)
	if v == nil {
		return "", false
	}
	return v[1], true
}

func machineAddress(m *clusterv1.Machine) string {
	for _, a := range m.Status.Addresses {
		if a.Type == clusterv1.MachineInternalIP {
			return a.Address
		}
	}
	return ""
}

// look follows the node upgrade under way, and returns the one to start or carry on with.
func (u *TalosUpgrader) look(ctx context.Context, c *clusterv1.Cluster) (*talosStep, error) {
	machines, err := u.machines(ctx, c)
	if err != nil {
		return nil, err
	}
	if p, ok := parseTalosProgress(c.Annotations[TalosUpgradingAnnotation]); ok {
		return u.follow(ctx, c, machines, &p)
	}
	if _, failed := c.Annotations[TalosUpgradeFailedAnnotation]; failed || !settled(c) {
		return nil, nil //nolint:nilnil // no node to upgrade now is no error
	}
	target, err := TalosVersion(c)
	if err != nil {
		return nil, err
	}
	for i := range machines {
		m := &machines[i]
		running, ok := MachineTalos(m)
		if what := machineWait(m, ok); what != "" {
			return nil, u.holdForMachine(ctx, c, m, target, what)
		}
		if running == target {
			continue
		}
		if err := u.endMachineWait(ctx, c); err != nil {
			return nil, err
		}
		release, err := u.stepTo(ctx, running, target)
		if err == nil {
			err = templates.TalosUpgrade(running, release)
		}
		p := talosProgress{node: m.Status.NodeRef.Name, release: target, since: u.Now()}
		if err != nil {
			return nil, u.fail(ctx, c, &p, err)
		}
		p.release = release
		if wait, err := u.holdForQuorum(ctx, c, machines, m, &p); wait || err != nil {
			return nil, err
		}
		return talosStepOf(&p, m), nil
	}
	return nil, u.waitNote(ctx, c) // every node runs the release
}

// machineWait is what a settled cluster's machine m is waited for, or "" when it is up. A machine going
// as the cluster scales down or replaces it is gone soon, so such a wait is short.
func machineWait(m *clusterv1.Machine, running bool) string {
	switch {
	case !m.DeletionTimestamp.IsZero():
		return "to be removed"
	case !running || m.Status.NodeRef.Name == "":
		return "to join"
	}
	return ""
}

// endMachineWait takes the start of a machine wait off the Cluster once the machine is up.
func (u *TalosUpgrader) endMachineWait(ctx context.Context, c *clusterv1.Cluster) error {
	if _, waited := c.Annotations[TalosMachineSinceAnnotation]; !waited {
		return nil
	}
	return u.annotate(ctx, c, map[string]any{TalosMachineSinceAnnotation: nil})
}

// holdForMachine says the upgrade waits for machine m to join or go, and fails it once the wait has
// lasted talosQuorumWait, counted from TalosMachineSinceAnnotation.
func (u *TalosUpgrader) holdForMachine(ctx context.Context, c *clusterv1.Cluster, m *clusterv1.Machine, target, what string) error {
	since, fresh := u.waitStart(c, TalosMachineSinceAnnotation, m.Name)
	if !u.Now().Before(since.Add(talosQuorumWait)) {
		why := fmt.Errorf("machine %s did not %s within %s. Check it in Proxmox VE, then use Try again", m.Name, strings.TrimPrefix(what, "to "), talosQuorumWait)
		u.eventf(c, corev1.EventTypeWarning, "TalosUpgradeFailed", "machine %s to Talos %s: %v", m.Name, target, why)
		return u.annotate(ctx, c, map[string]any{
			TalosUpgradeWaitingAnnotation: nil,
			TalosMachineSinceAnnotation:   nil,
			TalosUpgradeFailedAnnotation:  fmt.Sprintf("%s to %s at %s: %v", m.Name, target, u.Now().UTC().Format(time.RFC3339), why),
		})
	}
	patch := map[string]any{}
	if note := "waiting for machine " + m.Name + " " + what; c.Annotations[TalosUpgradeWaitingAnnotation] != note {
		patch[TalosUpgradeWaitingAnnotation] = note
	}
	if fresh {
		patch[TalosMachineSinceAnnotation] = sinceValue(m.Name, since)
	}
	if len(patch) == 0 {
		return nil
	}
	return u.annotate(ctx, c, patch)
}

// waitNote takes the machine wait's note and start off the Cluster once nothing is waited for.
func (u *TalosUpgrader) waitNote(ctx context.Context, c *clusterv1.Cluster) error {
	_, noted := c.Annotations[TalosUpgradeWaitingAnnotation]
	_, started := c.Annotations[TalosMachineSinceAnnotation]
	if !noted && !started {
		return nil
	}
	return u.annotate(ctx, c, map[string]any{TalosUpgradeWaitingAnnotation: nil, TalosMachineSinceAnnotation: nil})
}

// stepTo is the release a node on running moves to next on its way to target.
func (u *TalosUpgrader) stepTo(ctx context.Context, running, target string) (string, error) {
	if step, err := templates.TalosStep(running, target, nil); err == nil {
		return step, nil
	}
	releases, err := u.Images.TalosReleases(ctx)
	if err != nil {
		return "", fmt.Errorf("stepping from %s to %s: %w", running, target, err)
	}
	return templates.TalosStep(running, target, releases) //nolint:wrapcheck // its errors name both releases
}

// machines are a cluster's machines, those of the control plane first, each group by name.
func (u *TalosUpgrader) machines(ctx context.Context, c *clusterv1.Cluster) ([]clusterv1.Machine, error) {
	var list clusterv1.MachineList
	if err := u.Client.List(ctx, &list, client.InNamespace(c.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name}); err != nil {
		return nil, fmt.Errorf("listing the machines of cluster %s/%s: %w", c.Namespace, c.Name, err)
	}
	slices.SortFunc(list.Items, func(a, b clusterv1.Machine) int {
		_, aCP := a.Labels[clusterv1.MachineControlPlaneLabel]
		_, bCP := b.Labels[clusterv1.MachineControlPlaneLabel]
		switch {
		case aCP && !bCP:
			return -1
		case bCP && !aCP:
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return list.Items, nil
}

// follow carries a node upgrade under way on: one not rebooted yet is started again, after a
// restart of the controller or a failed try, as each of its steps can be taken twice. One rebooted
// is done once the node is Ready on the release, and failed when it is not by talosBootTimeout.
func (u *TalosUpgrader) follow(ctx context.Context, c *clusterv1.Cluster, machines []clusterv1.Machine, p *talosProgress) (*talosStep, error) {
	// A restore wipes etcd and a pause stops the cluster, so the upgrade waits, and goes on after.
	if RestoreInProgress(c) || paused(c) {
		return nil, nil //nolint:nilnil // waiting is no error
	}
	m := nodeMachine(machines, p.node)
	if m == nil {
		return nil, u.abandon(ctx, c, p)
	}
	if p.rebooted.IsZero() {
		if u.Now().Before(p.retryAt()) {
			return nil, nil //nolint:nilnil // the next try waits
		}
		step := talosStepOf(p, m)
		if wait, err := u.holdForQuorum(ctx, c, machines, m, p); err != nil {
			return nil, u.retryRead(ctx, c, step, err)
		} else if wait {
			return nil, nil //nolint:nilnil // waiting is no error
		}
		return step, nil
	}
	running, _ := MachineTalos(m)
	ready := meta.IsStatusConditionTrue(m.Status.Conditions, clusterv1.MachineNodeReadyCondition)
	now := u.Now()
	switch {
	case running == p.release && ready:
		if err := u.releaseRemediation(ctx, m); err != nil {
			return nil, err
		}
		if err := u.Nodes.Uncordon(ctx, c, p.node); err != nil {
			return nil, fmt.Errorf("after the upgrade of %s: %w", p.node, err)
		}
		u.eventf(c, corev1.EventTypeNormal, "TalosUpgraded", "node %s runs Talos %s", p.node, p.release)
		return nil, u.annotate(ctx, c, map[string]any{
			TalosUpgradingAnnotation: nil,
			TalosUpgradedAnnotation:  fmt.Sprintf("%s to %s at %s", p.node, p.release, now.UTC().Format(time.RFC3339)),
		})
	case now.Sub(p.rebooted) < talosBootTimeout:
		return nil, nil //nolint:nilnil // the node is still booting
	case ready:
		_ = u.Nodes.Uncordon(ctx, c, p.node)
		return nil, u.fail(ctx, c, p, fmt.Errorf("the node came back on Talos %s: Talos booted the release before, as the new one did not come up", running))
	}
	_ = u.Nodes.Uncordon(ctx, c, p.node)
	return nil, u.fail(ctx, c, p, fmt.Errorf("the node is not Ready %s after it rebooted", talosBootTimeout))
}

// upgrade writes the release's installer to the node's disk, drains it and reboots it. An install
// that is done, as the annotation says, is not made again.
func (u *TalosUpgrader) upgrade(ctx context.Context, c *clusterv1.Cluster, s *talosStep) error {
	if err := u.annotate(ctx, c, map[string]any{TalosUpgradingAnnotation: s.String(), TalosWaitingAnnotation: nil}); err != nil {
		return err
	}
	if s.address == "" {
		return u.fail(ctx, c, &s.talosProgress, errors.New("the machine has no internal address to reach Talos at"))
	}
	raw, err := readTalosconfig(ctx, u.Reader, c.Namespace, c.Name)
	if err != nil {
		return u.retryOrFail(ctx, c, s, fmt.Errorf("%w: %w", errTalosPrepare, err))
	}
	node, err := u.Dial(ctx, raw, s.address)
	if err != nil {
		return u.retryOrFail(ctx, c, s, fmt.Errorf("%w: %w", errTalosPrepare, err))
	}
	defer func() { _ = node.Close() }()
	if !s.installed {
		if err := u.install(ctx, c, s, node); err != nil || !s.installed {
			return err
		}
	}
	// The install can take a quarter of an hour, in which another member may have fallen ill.
	if wait, err := u.stillHoldsQuorum(ctx, c, s); err != nil {
		return u.retryRead(ctx, c, s, err)
	} else if wait {
		return nil
	}
	u.eventf(c, corev1.EventTypeNormal, "TalosUpgrading", "node %s installed Talos %s and reboots into it", s.node, s.release)
	if err := u.drainNode(ctx, c, s); err != nil {
		return u.retryRead(ctx, c, s, err)
	}
	if err := u.holdRemediation(ctx, c.Namespace, s.machine); err != nil {
		return u.retryRead(ctx, c, s, err)
	}
	if err := node.Reboot(ctx); err != nil {
		_ = u.Nodes.Uncordon(ctx, c, s.node)
		return u.fail(ctx, c, &s.talosProgress, err)
	}
	// Recorded only once the reboot was sent: a restart before it runs the step again.
	s.rebooted = u.Now()
	return u.annotate(ctx, c, map[string]any{TalosUpgradingAnnotation: s.String()})
}

// install writes the release's installer to the node's disk, and records that in the upgrade. When
// it leaves s.installed false the upgrade is abandoned, tried again later, or failed.
func (u *TalosUpgrader) install(ctx context.Context, c *clusterv1.Cluster, s *talosStep, node TalosNode) error {
	image, err := u.Images.TalosInstaller(ctx, s.release)
	if err != nil {
		return u.retryOrFail(ctx, c, s, fmt.Errorf("%w: the installer of Talos %s: %w", errTalosPrepare, s.release, err))
	}
	ctrl.LoggerFrom(ctx).WithName("talos-upgrader").Info("installing Talos", "cluster", client.ObjectKeyFromObject(c),
		"node", s.node, "release", s.release, "image", image, "try", s.tries+1)
	wctx, stop := u.whileMachine(ctx, c.Namespace, s.machine)
	ictx, cancel := context.WithTimeout(wctx, talosInstallTimeout)
	err = node.Install(ictx, image)
	cancel()
	stop()
	switch {
	case errors.Is(context.Cause(wctx), errMachineGone):
		return u.abandon(ctx, c, &s.talosProgress)
	case err != nil:
		return u.retryOrFail(ctx, c, s, err)
	}
	s.installed = true
	return u.annotate(ctx, c, map[string]any{TalosUpgradingAnnotation: s.String()})
}

// retriable is the error of a read a later try may get through.
type retriable struct{ error }

func (r retriable) Unwrap() error { return r.error }

// retryRead counts a failed read of the cluster or its node as a failed try, as an install's.
func (u *TalosUpgrader) retryRead(ctx context.Context, c *clusterv1.Cluster, s *talosStep, err error) error {
	if ctx.Err() != nil {
		return err
	}
	return u.retryOrFail(ctx, c, s, retriable{err})
}

// holdRemediation keeps Cluster API's health check from replacing a node while it reboots, unless
// the Machine already has a skip of someone else's.
func (u *TalosUpgrader) holdRemediation(ctx context.Context, namespace, name string) error {
	m := &clusterv1.Machine{}
	if err := u.Client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, m); err != nil {
		return fmt.Errorf("reading machine %s: %w", name, err)
	}
	if _, held := m.Annotations[clusterv1.MachineSkipRemediationAnnotation]; held {
		return nil
	}
	return u.patchSkip(ctx, m, talosSkipRemediation)
}

// releaseRemediation ends holdRemediation's skip, and no other.
func (u *TalosUpgrader) releaseRemediation(ctx context.Context, m *clusterv1.Machine) error {
	if m.Annotations[clusterv1.MachineSkipRemediationAnnotation] != talosSkipRemediation {
		return nil
	}
	return u.patchSkip(ctx, m, nil)
}

func (u *TalosUpgrader) patchSkip(ctx context.Context, m *clusterv1.Machine, value any) error {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{annotationsKey: map[string]any{clusterv1.MachineSkipRemediationAnnotation: value}}})
	if err != nil {
		return fmt.Errorf("marking machine %s: %w", m.Name, err)
	}
	target := &clusterv1.Machine{}
	target.Namespace, target.Name = m.Namespace, m.Name
	if err := u.Client.Patch(ctx, target, client.RawPatch(types.MergePatchType, patch)); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("marking machine %s: %w", m.Name, err)
	}
	return nil
}

// errTalosPrepare marks a failure before the install starts, as the Image Factory or the
// talosconfig being away: it may clear, and nothing on the node has changed.
var errTalosPrepare = errors.New("preparing the install")

// errMachineGone ends a node's install whose machine Cluster API deletes.
var errMachineGone = errors.New("the node's machine is being deleted")

// whileMachine is ctx ended with errMachineGone once the named Machine is deleted or being deleted,
// as when the cluster scales down onto the node being upgraded: its VM goes, and nothing it was
// told answers again. stop ends the watch.
func (u *TalosUpgrader) whileMachine(ctx context.Context, namespace, name string) (context.Context, func()) {
	wctx, cancel := context.WithCancelCause(ctx)
	if name == "" {
		return wctx, func() { cancel(nil) }
	}
	t := time.NewTicker(cmp.Or(u.MachineCheck, talosMachineCheck))
	done := make(chan struct{})
	go func() {
		defer t.Stop()
		for {
			select {
			case <-wctx.Done():
				return
			case <-done:
				return
			case <-t.C:
				m := &clusterv1.Machine{}
				err := u.Client.Get(wctx, client.ObjectKey{Namespace: namespace, Name: name}, m)
				if apierrors.IsNotFound(err) || (err == nil && !m.DeletionTimestamp.IsZero()) {
					cancel(errMachineGone)
					return
				}
			}
		}
	}()
	return wctx, func() {
		close(done)
		cancel(nil)
	}
}

// nodeMachine is the machine of a node, unless Cluster API is deleting it or has.
func nodeMachine(machines []clusterv1.Machine, node string) *clusterv1.Machine {
	i := slices.IndexFunc(machines, func(m clusterv1.Machine) bool {
		return m.Status.NodeRef.Name == node && m.DeletionTimestamp.IsZero()
	})
	if i < 0 {
		return nil
	}
	return &machines[i]
}

// abandon drops the upgrade of a node whose machine Cluster API deletes, or has replaced: the node
// goes with it, and the rest of the cluster's nodes are looked at as before.
func (u *TalosUpgrader) abandon(ctx context.Context, c *clusterv1.Cluster, p *talosProgress) error {
	ctrl.LoggerFrom(ctx).WithName("talos-upgrader").Info("Talos upgrade abandoned, its machine is going",
		"cluster", client.ObjectKeyFromObject(c), "node", p.node, "release", p.release)
	u.eventf(c, corev1.EventTypeNormal, "TalosUpgradeAbandoned", "node %s to Talos %s: its machine is being deleted", p.node, p.release)
	return u.annotate(ctx, c, map[string]any{TalosUpgradingAnnotation: nil, TalosWaitingAnnotation: nil})
}

// retryOrFail tries a failed install again later when it failed as a network or a busy node may,
// up to talosInstallTries times, and fails the upgrade otherwise.
func (u *TalosUpgrader) retryOrFail(ctx context.Context, c *clusterv1.Cluster, s *talosStep, err error) error {
	if !transientInstall(err) || s.tries+1 >= talosInstallTries {
		return u.fail(ctx, c, &s.talosProgress, err)
	}
	s.tries++
	s.since = u.Now()
	u.eventf(c, corev1.EventTypeWarning, "TalosInstallRetry", "node %s to Talos %s, try %d of %d at %s: %v",
		s.node, s.release, s.tries+1, talosInstallTries, s.retryAt().UTC().Format(time.RFC3339), err)
	return u.annotate(ctx, c, map[string]any{TalosUpgradingAnnotation: s.String()})
}

// transientInstall tells an install that a later try may get through, the node or the network
// having been slow or away, from one that would fail again the same way.
func transientInstall(err error) bool {
	if _, ok := errors.AsType[retriable](err); ok {
		return true
	}
	if errors.Is(err, errTalosStalled) || errors.Is(err, errTalosNotReady) || errors.Is(err, errTalosPrepare) {
		return true
	}
	switch status.Code(err) { //nolint:exhaustive // every other code is the node's or the image's verdict
	case codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted, codes.Aborted:
		return true
	case codes.NotFound, codes.PermissionDenied, codes.Unauthenticated, codes.InvalidArgument:
		return false
	}
	// Talos reports every other failed pull as Unknown, a registry's connection reset included.
	if _, pulling := errors.AsType[*talosPullError](err); pulling {
		return true
	}
	return errors.Is(err, context.DeadlineExceeded)
}

// fail records why a node's upgrade failed, which stops the cluster's upgrades. The upgrade of a
// node whose machine is going is abandoned instead.
func (u *TalosUpgrader) fail(ctx context.Context, c *clusterv1.Cluster, p *talosProgress, why error) error {
	if machines, err := u.machines(ctx, c); err == nil {
		m := nodeMachine(machines, p.node)
		if m == nil {
			return u.abandon(ctx, c, p)
		}
		if err := u.releaseRemediation(ctx, m); err != nil {
			return err
		}
	}
	u.eventf(c, corev1.EventTypeWarning, "TalosUpgradeFailed", "node %s to Talos %s: %v", p.node, p.release, why)
	return u.annotate(ctx, c, map[string]any{
		TalosUpgradingAnnotation:      nil,
		TalosWaitingAnnotation:        nil,
		TalosUpgradeWaitingAnnotation: nil,
		TalosQuorumSinceAnnotation:    nil,
		TalosUpgradeFailedAnnotation:  fmt.Sprintf("%s to %s at %s: %v", p.node, p.release, u.Now().UTC().Format(time.RFC3339), why),
	})
}

// annotate sets annotations on the cluster, and removes those whose value is nil.
func (u *TalosUpgrader) annotate(ctx context.Context, c *clusterv1.Cluster, annotations map[string]any) error {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{annotationsKey: annotations}})
	if err != nil {
		return fmt.Errorf("recording the Talos upgrade: %w", err)
	}
	target := &clusterv1.Cluster{}
	target.Namespace, target.Name = c.Namespace, c.Name
	if err := u.Client.Patch(ctx, target, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return fmt.Errorf("recording the Talos upgrade: %w", err)
	}
	return nil
}

func (u *TalosUpgrader) eventf(c *clusterv1.Cluster, kind, reason, format string, args ...any) {
	if u.Events != nil {
		u.Events.Eventf(c, nil, kind, reason, "TalosUpgrade", format, args...)
	}
}

// RemoteDrainer drains a workload cluster's nodes as kubectl drain does, through the kubeconfig
// Cluster API keeps for it: DaemonSets' pods stay, emptyDir data goes with its pod, and pods no
// controller owns are deleted, as the node's reboot would stop them anyway.
type RemoteDrainer struct {
	Remotes *Remotes
	// RetryDelay is the wait before the pods a disruption budget held are evicted again. Zero is
	// drainRetryDelay.
	RetryDelay time.Duration
}

// Drain implements NodeDrainer.
func (d *RemoteDrainer) Drain(ctx context.Context, c *clusterv1.Cluster, node string, o DrainOptions) error {
	h, err := d.helper(ctx, c)
	if err != nil {
		return err
	}
	n, err := h.Client.CoreV1().Nodes().Get(ctx, node, metav1.GetOptions{})
	if err != nil {
		d.Remotes.forget(c)
		return fmt.Errorf("reading node %s: %w", node, err)
	}
	if err := drain.RunCordonOrUncordon(h, n, true); err != nil {
		return fmt.Errorf("cordoning node %s: %w", node, err)
	}
	return d.evict(h, node, o)
}

// Uncordon implements NodeDrainer.
func (d *RemoteDrainer) Uncordon(ctx context.Context, c *clusterv1.Cluster, node string) error {
	h, err := d.helper(ctx, c)
	if err != nil {
		return err
	}
	n, err := h.Client.CoreV1().Nodes().Get(ctx, node, metav1.GetOptions{})
	if err != nil {
		d.Remotes.forget(c)
		return fmt.Errorf("reading node %s: %w", node, err)
	}
	if err := drain.RunCordonOrUncordon(h, n, false); err != nil {
		return fmt.Errorf("uncordoning node %s: %w", node, err)
	}
	return clearRejectedDaemonPods(ctx, h.Client, node)
}

// clearRejectedDaemonPods deletes the DaemonSets' failed pods on a node. While a node shuts down,
// its kubelet rejects every pod, and the DaemonSet controller makes a new one for it each time
// (kubernetes/kubernetes#122912); the rejected pods stay behind Failed. The controller counts the
// oldest pod on each node as the one that is ready or not, and deletes failed ones only one at a
// time with a back-off growing to 15 minutes, so its DaemonSet would read not ready for that long
// while its pod runs.
func clearRejectedDaemonPods(ctx context.Context, cs kubernetes.Interface, node string) error {
	pods, err := cs.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{
		FieldSelector: "spec.nodeName=" + node + ",status.phase=" + string(corev1.PodFailed),
	})
	if err != nil {
		return fmt.Errorf("listing the failed pods on node %s: %w", node, err)
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		owner := metav1.GetControllerOf(p)
		if p.Spec.NodeName != node || p.Status.Phase != corev1.PodFailed || owner == nil || owner.Kind != kindDaemonSet {
			continue
		}
		err := cs.CoreV1().Pods(p.Namespace).Delete(ctx, p.Name, metav1.DeleteOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting the failed pod %s/%s on node %s: %w", p.Namespace, p.Name, node, err)
		}
	}
	return nil
}

func (d *RemoteDrainer) helper(ctx context.Context, c *clusterv1.Cluster) (*drain.Helper, error) {
	r, found, err := d.Remotes.get(ctx, c)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.New("the cluster has no kubeconfig yet")
	}
	cs, err := kubernetes.NewForConfig(r.config)
	if err != nil {
		return nil, fmt.Errorf("reaching cluster %s/%s: %w", c.Namespace, c.Name, err)
	}
	return &drain.Helper{
		Ctx: ctx, Client: cs, Force: true, IgnoreAllDaemonSets: true, DeleteEmptyDirData: true,
		GracePeriodSeconds: -1,
		Out:                io.Discard, ErrOut: io.Discard,
	}, nil
}
