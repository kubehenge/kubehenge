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
	talosRestorePoll    = 5 * time.Second
	talosServiceEtcd    = "etcd"
	talosServiceKubelet = "kubelet"
	talosEtcdRunning    = "Running"
	talosEtcdPreparing  = "Preparing"
	talosEtcdFailed     = "Failed"
)

// Talos leaves etcd Failed when its start fails and never starts it again by itself.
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

func talosEtcdTakesSnapshot(state string) bool {
	return state == talosEtcdPreparing || state == talosEtcdFailed
}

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

type stayedFailedError string

func (e stayedFailedError) Error() string { return string(e) }

func (stayedFailedError) Is(target error) bool { return target == errTalosNotReady }

func stayedFailed(etcd TalosService, after string) error {
	if etcd.Event == "" {
		return stayedFailedError("etcd stayed Failed after " + after)
	}
	return stayedFailedError(fmt.Sprintf("etcd stayed Failed after %s, Talos says %q", after, etcd.Event))
}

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
			run.status.Replaced = append(run.status.Replaced, n.Machine)
			continue
		}
		if n.Address == "" {
			return fmt.Errorf("control-plane machine %s has no address yet. Restore once all are running", n.Machine)
		}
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

const ownCopyPattern = "kubehenge-etcd-*.db"

type ownSnapshot struct {
	path   string
	sha256 string
}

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

func (run *restoreRun) dropOwn() {
	if run.own != nil {
		_ = os.Remove(run.own.path)
		run.own = nil
	}
	if run.status.OwnCopy != "" {
		_ = os.Remove(run.status.OwnCopy)
	}
}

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

func (run *restoreRun) dropTalosSnapshot() {
	if run.talosSnapshot != "" {
		_ = os.Remove(run.talosSnapshot)
		run.talosSnapshot = ""
	}
}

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

func (run *restoreRun) check(ctx context.Context) error {
	if run.target == nil && !run.reset() {
		if err := run.readSnapshot(ctx); err != nil {
			return err
		}
	}
	return run.fetchTalosSnapshot(ctx)
}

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

func (run *restoreRun) onTalos(ctx context.Context, n RestoreNode, do func(context.Context, TalosNode) error) error {
	if err := run.withTalos(ctx, n, do); err != nil {
		return fmt.Errorf("control-plane machine %s: %w", n.Machine, err)
	}
	return nil
}

func (run *restoreRun) withTalos(ctx context.Context, n RestoreNode, do func(context.Context, TalosNode) error) error {
	t, err := run.r.Talos(ctx, run.talosconfig, n.Address)
	if err != nil {
		return err
	}
	defer func() { _ = t.Close() }()
	return do(ctx, t)
}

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
