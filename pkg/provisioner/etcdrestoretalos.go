package provisioner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

const (
	// talosRestorePoll is how often a Talos restore looks at the nodes it waits for.
	talosRestorePoll = 5 * time.Second
	// talosServiceEtcd and talosServiceKubelet are the names Talos gives those services.
	talosServiceEtcd    = "etcd"
	talosServiceKubelet = "kubelet"
	// talosEtcdRunning, talosEtcdPreparing and talosEtcdFailed are states Talos gives its etcd
	// service: running, waiting for a cluster to join or to be bootstrapped, as it does after a
	// wipe, and given up after a start that failed.
	talosEtcdRunning   = "Running"
	talosEtcdPreparing = "Preparing"
	talosEtcdFailed    = "Failed"
)

// talosEtcdStarted says whether etcd runs on the node, restored, and is healthy. Talos leaves etcd
// Failed when its start fails, as when the image pull lands on a registry backend that lacks the
// image's signature, and never starts it again by itself. A pull a little later usually works, so
// a Failed etcd gets the snapshot again from upload and is bootstrapped once more.
func talosEtcdStarted(ctx context.Context, t TalosNode, upload func(context.Context, TalosNode) error) (bool, error) {
	etcd, err := t.Service(ctx, talosServiceEtcd)
	if err != nil || etcd.State != talosEtcdFailed {
		return etcd.State == talosEtcdRunning && etcd.Healthy, err //nolint:wrapcheck // the wait names the node and what it was doing
	}
	if err := upload(ctx, t); err != nil {
		return false, err
	}
	if err := t.BootstrapRecovered(ctx); err != nil {
		return false, err //nolint:wrapcheck // as above
	}
	return false, stayedFailed(etcd, "starting it again")
}

// talosEtcdTakesSnapshot says whether a wiped node's etcd takes the snapshot: waiting in Preparing,
// or Failed, as when its first image pull after the wipe failed. Its data directory is empty in
// both, which is all Talos asks of an upload and a bootstrap.
func talosEtcdTakesSnapshot(state string) bool {
	return state == talosEtcdPreparing || state == talosEtcdFailed
}

// talosEtcdJoined says whether etcd runs healthy on a node that joins the restored one. Talos
// leaves a joining etcd Failed the same way. A bootstrap would make that node a cluster of its own,
// so it is rebooted instead, which starts etcd again to join. from is the boot it was last
// rebooted from, as a node still shutting down reads Failed too.
func talosEtcdJoined(ctx context.Context, t TalosNode, from *string, reboot func(context.Context, TalosNode) error) (bool, error) {
	etcd, err := t.Service(ctx, talosServiceEtcd)
	if err != nil || etcd.State != talosEtcdFailed {
		return etcd.State == talosEtcdRunning && etcd.Healthy, err //nolint:wrapcheck // the wait names the node and what it was doing
	}
	boot, err := t.BootID(ctx)
	if err != nil {
		return false, err //nolint:wrapcheck // as above
	}
	if boot != *from {
		if err := reboot(ctx, t); err != nil {
			return false, err
		}
		*from = boot
	}
	return false, stayedFailed(etcd, "a reboot")
}

// stayedFailedError is a not-ready error, so that the wait reads etcd again. Its text ends on
// Talos's reason, which is what shows once the wait runs out, and so says nothing of readiness.
type stayedFailedError string

func (e stayedFailedError) Error() string { return string(e) }

func (stayedFailedError) Is(target error) bool { return target == errTalosNotReady }

func stayedFailed(etcd TalosService, after string) error {
	if etcd.Event == "" {
		return stayedFailedError("etcd stayed Failed after " + after)
	}
	return stayedFailedError(fmt.Sprintf("etcd stayed Failed after %s, Talos says %q", after, etcd.Event))
}

// planTalosRestore writes out the steps that restore a Talos cluster's etcd by hand with talosctl,
// as the controller does through the Talos API.
func planTalosRestore(ctx context.Context, c client.Reader, cluster *clusterv1.Cluster, snapshot *EtcdSnapshot) (*EtcdRestorePlan, error) {
	nodes, err := controlPlaneMachines(ctx, c, cluster)
	if err != nil {
		return nil, err
	}
	addresses := make([]string, 0, len(nodes))
	for _, n := range nodes {
		if a := machineAddress(n.object); a != "" {
			addresses = append(addresses, a)
		}
	}
	if len(addresses) == 0 {
		return nil, errors.New("no control-plane machine of the cluster has an address yet")
	}
	const (
		here     = "the machine with the snapshot, which reaches the nodes' Talos API"
		talosctl = "talosctl --talosconfig talosconfig --nodes "
	)
	patch := fmt.Sprintf("kubectl --namespace %s patch cluster %s --type merge --patch ", cluster.Namespace, cluster.Name)
	return &EtcdRestorePlan{Snapshot: snapshot, Distribution: string(templates.Talos), Steps: []RestoreStep{
		pauseStep(patch),
		{
			"Write the cluster's talosconfig beside the snapshot", onManagement,
			fmt.Sprintf("kubectl --namespace %s get secret %s --output jsonpath='{.data.%s}' | base64 --decode > talosconfig",
				cluster.Namespace, TalosconfigSecret(cluster.Name), TalosconfigKey),
		},
		{"Save the snapshot as db.snapshot and check it", here, fmt.Sprintf("echo '%s  db.snapshot' | sha256sum -c -", snapshot.SHA256)},
		{
			"Move the snapshot's revision on, so that the cluster's clients list again", here,
			fmt.Sprintf("etcdutl snapshot restore db.snapshot --data-dir restored --bump-revision %d --mark-compacted && mv restored/member/snap/db db.snapshot && rm -r restored", etcdRevisionBump),
		},
		{
			"Wipe etcd on every control-plane node (they reboot)", here,
			talosctl + strings.Join(addresses, ",") + " reset --graceful=false --reboot --system-labels-to-wipe=EPHEMERAL",
		},
		{waitForEtcd, here, talosctl + addresses[0] + " service etcd"},
		{"Restore etcd from the snapshot", here, talosctl + addresses[0] + " bootstrap --recover-from=db.snapshot --recover-skip-hash-check"},
		resumeStep(patch),
	}}, nil
}

// prepareTalos checks the snapshot and reaches every control-plane node's Talos API.
func (run *restoreRun) prepareTalos(ctx context.Context) error {
	if err := run.knowTalos(ctx); err != nil {
		return err
	}
	if !run.reset() {
		if err := run.readSnapshot(ctx); err != nil {
			return err
		}
	}
	nodes, err := controlPlaneMachines(ctx, run.r.Client, run.cluster)
	if err != nil {
		return err
	}
	for _, n := range nodes {
		n.Address = machineAddress(n.object)
		if run.reset() && n.Machine != run.request.Machine {
			// Wiped, it would join the reset etcd again as the member that stalled the roll.
			run.status.Replaced = append(run.status.Replaced, n.Machine)
			continue
		}
		if n.Address == "" {
			return fmt.Errorf("control-plane machine %s has no address yet. Restore once all are running", n.Machine)
		}
		// A node whose API does not answer is left out and made again: its etcd, should it run, is
		// of the cluster before the restore, whose members the restored one does not let in.
		answers := func(ctx context.Context, t TalosNode) error {
			_, err := t.BootID(ctx)
			return err //nolint:wrapcheck // onTalos names the machine, and the node's error the call
		}
		if err := run.onTalos(ctx, n, answers); err != nil {
			ctrl.LoggerFrom(ctx).Info("left out of the restore", "machine", n.Machine, "error", err)
			run.status.Replaced = append(run.status.Replaced, n.Machine)
			continue
		}
		run.nodes = append(run.nodes, n)
	}
	if err := run.keepFirst(); err != nil {
		return err
	}
	if len(run.nodes) == 0 {
		return errors.New("no control-plane node of the cluster answers on its Talos API")
	}
	run.status.Machine, run.status.Node = run.nodes[0].Machine, run.nodes[0].Node
	return nil
}

// ownSnapshot is a copy of a node's own etcd, taken through its Talos API before the node is
// wiped, kept in a file of the controller's for as long as the reset runs.
const ownCopyPattern = "kubehenge-etcd-*.db"

type ownSnapshot struct {
	path   string
	sha256 string
}

// copyOwnTalos copies the etcd of the node a reset keeps into a file, before anything is wiped.
// Its member answers for a snapshot without a quorum.
func (run *restoreRun) copyOwnTalos(ctx context.Context) error {
	f, created := os.CreateTemp(run.r.ScratchDir, ownCopyPattern)
	if created != nil {
		return fmt.Errorf("making room for a copy of %s's etcd: %w", run.nodes[0].Machine, created)
	}
	own := &ownSnapshot{path: f.Name()}
	run.own = own
	sum := sha256.New()
	err := run.waitTalos(ctx, run.nodes[0], "copying its etcd", func(ctx context.Context, t TalosNode) (bool, error) {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return false, err //nolint:wrapcheck // waitTalos says what it was doing
		}
		if err := f.Truncate(0); err != nil {
			return false, err //nolint:wrapcheck // as above
		}
		sum.Reset()
		r, _, err := t.EtcdSnapshot(ctx)
		if err != nil {
			return false, err //nolint:wrapcheck // onTalos names the machine, and the node's error the call
		}
		defer func() { _ = r.Close() }()
		if _, err := io.Copy(io.MultiWriter(f, sum), r); err != nil {
			return false, err //nolint:wrapcheck // as above
		}
		return true, nil
	})
	if cerr := f.Close(); err == nil && cerr != nil {
		err = fmt.Errorf("keeping the copy of %s's etcd: %w", run.nodes[0].Machine, cerr)
	}
	if err != nil {
		return err
	}
	own.sha256 = hex.EncodeToString(sum.Sum(nil))
	run.status.OwnCopy, run.status.OwnSHA256 = own.path, own.sha256
	return run.save(ctx)
}

// ownCopy is the copy of the kept node's etcd: the one this process took, or the one a restarted
// controller finds where the status says, if its checksum still matches. Otherwise nil.
func (run *restoreRun) ownCopy() *ownSnapshot {
	if run.own != nil || run.status.OwnCopy == "" {
		return run.own
	}
	f, err := os.Open(run.status.OwnCopy)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil || hex.EncodeToString(sum.Sum(nil)) != run.status.OwnSHA256 {
		return nil
	}
	run.own = &ownSnapshot{path: run.status.OwnCopy, sha256: run.status.OwnSHA256}
	return run.own
}

// dropOwn deletes the copy a Talos reset took, once the reset has ended.
func (run *restoreRun) dropOwn() {
	if run.own != nil {
		_ = os.Remove(run.own.path)
		run.own = nil
	}
	if run.status.OwnCopy != "" {
		_ = os.Remove(run.status.OwnCopy)
	}
}

// knowTalos reads the cluster's talosconfig.
func (run *restoreRun) knowTalos(ctx context.Context) error {
	if run.r.Talos == nil {
		return errors.New("this controller does not reach Talos nodes")
	}
	raw, err := readTalosconfig(ctx, run.r.Client, run.key.Namespace, run.key.Name)
	if err != nil {
		return err
	}
	run.talosconfig = raw
	return nil
}

// fetchTalosSnapshot reads the whole snapshot before anything is wiped, checks it against its
// checksum, and keeps it with its revision moved on (bumpedEtcdSnapshot) for the upload. A reset's
// copy of the kept node's etcd is no older than anything the cluster's clients saw, so it goes up
// as it is, only checked.
func (run *restoreRun) fetchTalosSnapshot(ctx context.Context) error {
	run.dropTalosSnapshot()
	if run.reset() {
		return run.withSnapshot(ctx, func(r io.Reader) error {
			_, err := io.Copy(io.Discard, r)
			return err //nolint:wrapcheck // withSnapshot names the copy
		})
	}
	var path string
	err := run.withSnapshot(ctx, func(r io.Reader) error {
		var err error
		path, err = bumpedEtcdSnapshot(run.r.ScratchDir, r)
		return err
	})
	if err != nil {
		if path != "" {
			_ = os.Remove(path)
		}
		return err
	}
	run.talosSnapshot = path
	return nil
}

// dropTalosSnapshot removes the snapshot fetchTalosSnapshot kept, if any.
func (run *restoreRun) dropTalosSnapshot() {
	if run.talosSnapshot != "" {
		_ = os.Remove(run.talosSnapshot)
		run.talosSnapshot = ""
	}
}

// withSnapshot hands the snapshot to use, and fails when what it read does not match the
// snapshot's checksum.
func (run *restoreRun) withSnapshot(ctx context.Context, use func(io.Reader) error) error {
	name, want := run.snapshot.Name, run.snapshot.SHA256
	var plain io.ReadCloser
	var err error
	switch {
	case run.reset() && run.ownCopy() == nil:
		return fmt.Errorf("the copy of %s's etcd is gone with a restart of the controller: restore from a snapshot", run.request.Machine)
	case run.reset():
		name, want = "the copy of "+run.request.Machine+"'s etcd", run.own.sha256
		plain, err = os.Open(run.own.path)
	default:
		plain, err = run.target.OpenEtcdSnapshot(ctx, run.snapshot.Name)
	}
	if err != nil {
		return err
	}
	defer func() { _ = plain.Close() }()
	sum := sha256.New()
	if err := use(io.TeeReader(plain, sum)); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != want {
		return fmt.Errorf("%s does not match its checksum", name)
	}
	return nil
}

// wipeTalos resets every control-plane node with etcd's data wiped, and waits until each has booted
// again. No etcd member of the cluster is then left, which the restored one could take back.
func (run *restoreRun) wipeTalos(ctx context.Context) error {
	boots := make([]string, len(run.nodes))
	for i, n := range run.nodes {
		err := run.waitTalos(ctx, n, "wiping etcd", func(ctx context.Context, t TalosNode) (bool, error) {
			boot, err := t.BootID(ctx)
			if err != nil {
				return false, err //nolint:wrapcheck // onTalos names the machine, and the node's error the call
			}
			if err := t.WipeEtcd(ctx); err != nil {
				return false, err //nolint:wrapcheck // as above
			}
			boots[i] = boot
			return true, nil
		})
		if err != nil {
			return err
		}
	}
	for i, n := range run.nodes {
		err := run.waitTalos(ctx, n, "booting with etcd wiped", func(ctx context.Context, t TalosNode) (bool, error) {
			boot, err := t.BootID(ctx)
			return boot != boots[i], err //nolint:wrapcheck // onTalos names the machine, and the node's error the call
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// recoverTalosEtcd uploads the fetched snapshot to the first node once its etcd takes one, and
// bootstraps etcd from it.
func (run *restoreRun) recoverTalosEtcd(ctx context.Context) error {
	first := run.nodes[0]
	err := run.waitTalos(ctx, first, "uploading the snapshot", func(ctx context.Context, t TalosNode) (bool, error) {
		etcd, err := t.Service(ctx, talosServiceEtcd)
		if err != nil || !talosEtcdTakesSnapshot(etcd.State) {
			return false, err //nolint:wrapcheck // onTalos names the machine, and the node's error the call
		}
		return true, run.uploadTalosSnapshot(ctx, t)
	})
	if err != nil {
		return err
	}
	return run.waitTalos(ctx, first, "restoring etcd from the snapshot", func(ctx context.Context, t TalosNode) (bool, error) {
		return true, t.BootstrapRecovered(ctx)
	})
}

// uploadTalosSnapshot hands the node the snapshot its etcd is restored from: a reset's copy of the
// node's own etcd, or the fetched snapshot.
func (run *restoreRun) uploadTalosSnapshot(ctx context.Context, t TalosNode) error {
	path := run.talosSnapshot
	if own := run.ownCopy(); run.reset() && own != nil {
		path = own.path
	}
	if path == "" {
		return errors.New("the snapshot was not fetched")
	}
	f, err := os.Open(path) //nolint:gosec // the controller's own file of the snapshot
	if err != nil {
		return fmt.Errorf("reading the fetched snapshot: %w", err)
	}
	defer func() { _ = f.Close() }()
	return t.UploadEtcdSnapshot(ctx, f) //nolint:wrapcheck // onTalos names the machine, and the node's error the call
}

// waitTalosEtcd waits until etcd runs on the first node, restored, and is healthy, and then until
// every other node's etcd has joined it.
func (run *restoreRun) waitTalosEtcd(ctx context.Context) error {
	first := run.nodes[0]
	err := run.waitTalos(ctx, first, "starting etcd", func(ctx context.Context, t TalosNode) (bool, error) {
		return talosEtcdStarted(ctx, t, func(ctx context.Context, t TalosNode) error {
			ctrl.LoggerFrom(ctx).Info("starting etcd again after Talos left it Failed", "machine", first.Machine)
			return run.uploadTalosSnapshot(ctx, t)
		})
	})
	if err != nil {
		return err
	}
	for _, n := range run.nodes[1:] {
		from := ""
		err := run.waitTalos(ctx, n, "joining etcd", func(ctx context.Context, t TalosNode) (bool, error) {
			return talosEtcdJoined(ctx, t, &from, func(ctx context.Context, t TalosNode) error {
				ctrl.LoggerFrom(ctx).Info("rebooting after Talos left its etcd Failed", "machine", n.Machine)
				return t.Reboot(ctx)
			})
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// recoverTalos finishes what a Talos restore that failed did, by the phase it got to. Before
// anything was wiped, it only unpauses the cluster. Once a node may have been wiped, only the
// snapshot brings etcd back, so the restore is tried once more from the start.
func (run *restoreRun) recoverTalos(ctx context.Context, cause error) error {
	errs := []error{cause}
	if run.status.Phase == RestorePreparing || run.status.Phase == RestoreFetching {
		return run.recovered(recoveredUnchanged, append(errs, run.unpause(ctx)))
	}
	if err := run.knowTalosNodes(ctx); err != nil {
		errs = append(errs, err, errors.New("control-plane nodes left unchanged. Restore by hand as the steps say"))
		return errors.Join(append(errs, run.unpause(ctx))...)
	}
	switch run.status.Phase {
	case RestoreStopping, RestoreRestoring:
		ctrl.LoggerFrom(ctx).Info("restoring etcd once more", "cause", cause)
		again, cancel := context.WithTimeout(ctx, EtcdRestoreTimeout)
		defer cancel()
		var err error
		for _, step := range []func(context.Context) error{run.check, run.stop, run.restore, run.start} {
			if err = step(again); err != nil {
				break
			}
		}
		if err != nil {
			errs = append(errs, err, errors.New("etcd may be wiped. Restore again, or by hand as the steps say"))
			return errors.Join(append(errs, run.unpause(ctx))...)
		}
		run.retried = cause
		return errors.Join(run.replace(ctx), run.unpause(ctx))
	case RestoreStarting:
		errs = append(errs, run.waitTalosEtcd(ctx))
	case RestorePreparing, RestoreFetching, RestoreReplacing, RestoreSucceeded, RestoreFailed:
	}
	return run.recovered(recoveredRestored, append(errs, run.replace(ctx), run.unpause(ctx)))
}

// check reads the snapshot again for a restore tried once more, the target with it.
func (run *restoreRun) check(ctx context.Context) error {
	if run.target == nil && !run.reset() {
		if err := run.readSnapshot(ctx); err != nil {
			return err
		}
	}
	return run.fetchTalosSnapshot(ctx)
}

// knowTalosNodes reads the nodes again for a restore the controller restarted in: the one etcd is
// restored on first, and every other one not left out.
func (run *restoreRun) knowTalosNodes(ctx context.Context) error {
	if run.nodes != nil {
		return nil
	}
	if err := run.knowTalos(ctx); err != nil {
		return err
	}
	nodes, err := controlPlaneMachines(ctx, run.r.Client, run.cluster)
	if err != nil {
		return err
	}
	left := map[string]bool{}
	for _, m := range run.status.Replaced {
		left[m] = true
	}
	for _, n := range nodes {
		n.Address = machineAddress(n.object)
		switch {
		case n.Address == "" || left[n.Machine]:
		case n.Machine == run.status.Machine:
			run.nodes = append([]RestoreNode{n}, run.nodes...)
		default:
			run.nodes = append(run.nodes, n)
		}
	}
	if len(run.nodes) == 0 || run.nodes[0].Machine != run.status.Machine {
		return fmt.Errorf("control-plane machine %s, which etcd was restored on, is gone", run.status.Machine)
	}
	return nil
}

// onTalos does something through a node's Talos API.
func (run *restoreRun) onTalos(ctx context.Context, n RestoreNode, do func(context.Context, TalosNode) error) error {
	if err := run.withTalos(ctx, n, do); err != nil {
		return fmt.Errorf("control-plane machine %s: %w", n.Machine, err)
	}
	return nil
}

// withTalos is onTalos with an error that does not name the machine, for a caller that does.
func (run *restoreRun) withTalos(ctx context.Context, n RestoreNode, do func(context.Context, TalosNode) error) error {
	t, err := run.r.Talos(ctx, run.talosconfig, n.Address)
	if err != nil {
		return err
	}
	defer func() { _ = t.Close() }()
	return do(ctx, t)
}

// waitTalos does something through a node's Talos API until it says it is done, for at most
// guestStepTimeout. A node that does not answer, or is not ready for it yet, is asked again.
// Any other failure ends the wait.
func (run *restoreRun) waitTalos(ctx context.Context, n RestoreNode, what string, do func(context.Context, TalosNode) (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, guestStepTimeout)
	defer cancel()
	poll := run.r.poll
	if poll == 0 {
		poll = talosRestorePoll
	}
	for {
		done := false
		err := run.withTalos(ctx, n, func(ctx context.Context, t TalosNode) error {
			var err error
			done, err = do(ctx, t)
			return err
		})
		switch {
		case err == nil && done:
			ctrl.LoggerFrom(ctx).Info(what, "machine", n.Machine)
			return nil
		case err != nil && !errors.Is(err, errTalosNotReady) && ctx.Err() == nil:
			return fmt.Errorf("%s: control-plane machine %s: %w", what, n.Machine, err)
		}
		select {
		case <-ctx.Done():
			if err == nil {
				err = ctx.Err()
			}
			return fmt.Errorf("%s on %s did not finish: %w", what, n.Machine, err)
		case <-time.After(poll):
		}
	}
}
