package provisioner

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// restart is a fresh upgrader over the same cluster, as after a restart of the controller.
func (r *talosRig) restart() {
	old := r.u
	r.u = &TalosUpgrader{
		Client: old.Client, Reader: old.Reader, ClassNamespace: old.ClassNamespace, Images: old.Images, Dial: old.Dial,
		Nodes: old.Nodes, Now: old.Now, MachineCheck: old.MachineCheck, WaitInterval: old.WaitInterval, Events: old.Events,
	}
}

func (r *talosRig) worker(t *testing.T) *clusterv1.Machine {
	t.Helper()
	m := &clusterv1.Machine{}
	if err := r.kube.Get(context.Background(), client.ObjectKey{Namespace: "clusters", Name: "web-md-0"}, m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestTalosUpgraderUncordonsANodeThatNeverCameBackReady(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-md-0", "192.0.2.20", "v1.14.3"))
	r.run(t)
	r.setMachine(t, "web-md-0", "v1.14.3", metav1.ConditionFalse)
	r.now = r.now.Add(talosBootTimeout + time.Minute)
	c := r.run(t)
	if !strings.Contains(c.Annotations[TalosUpgradeFailedAnnotation], "not Ready") || len(r.drainer.uncordoned) != 1 {
		t.Fatalf("annotations %v, uncordoned %v", c.Annotations, r.drainer.uncordoned)
	}
}

func quorumRig(t *testing.T) *talosRig {
	t.Helper()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"),
		talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"), talosMachine("web-cp-1", "192.0.2.11", "v1.14.3"))
	r.talos.etcd = map[string]EtcdMember{"192.0.2.11": {ID: 11, Learner: true}}
	return r
}

func TestTalosUpgraderEndsAQuorumWaitAfterAnHour(t *testing.T) {
	t.Parallel()
	r := quorumRig(t)
	c := r.run(t)
	if !strings.Contains(c.Annotations[TalosUpgradeWaitingAnnotation], "web-cp-1 is still joining") || len(r.talos.installed) != 0 {
		t.Fatalf("annotations %v", c.Annotations)
	}
	r.restart()
	r.now = r.now.Add(talosQuorumWait - time.Minute)
	if c = r.run(t); c.Annotations[TalosUpgradeWaitingAnnotation] == "" || c.Annotations[TalosUpgradeFailedAnnotation] != "" {
		t.Fatalf("ended early: %v", c.Annotations)
	}
	r.restart()
	r.now = r.now.Add(2 * time.Minute)
	c = r.run(t)
	if !strings.Contains(c.Annotations[TalosUpgradeFailedAnnotation], "web-cp-1 is still joining") || c.Annotations[TalosUpgradeWaitingAnnotation] != "" {
		t.Fatalf("annotations %v", c.Annotations)
	}
}

func TestTalosUpgraderSaysItWaitsForAMachineToJoin(t *testing.T) {
	t.Parallel()
	joining := talosMachine("web-md-0", "192.0.2.20", "v1.14.3")
	joining.Status.NodeRef.Name = ""
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"), joining)
	// The control plane goes first, so the wait is reached once it runs the release.
	r.setMachine(t, "web-cp-0", "v1.14.4", metav1.ConditionTrue)
	c := r.run(t)
	if c.Annotations[TalosUpgradeWaitingAnnotation] != "waiting for machine web-md-0 to join" || len(r.talos.installed) != 0 {
		t.Fatalf("annotations %v", c.Annotations)
	}
	r.restart()
	m := r.worker(t)
	m.Status.NodeRef.Name = "web-md-0"
	if err := r.kube.Update(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	c = r.run(t)
	if _, waiting := c.Annotations[TalosUpgradeWaitingAnnotation]; waiting || c.Annotations[TalosUpgradingAnnotation] == "" {
		t.Fatalf("annotations %v", c.Annotations)
	}
}

func TestTalosUpgraderSaysItWaitsForAMachineToBeRemoved(t *testing.T) {
	t.Parallel()
	going := talosMachine("web-md-0", "192.0.2.20", "v1.14.3")
	going.Finalizers = []string{"machine.cluster.x-k8s.io"}
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), going)
	if err := r.kube.Delete(context.Background(), going.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	if c := r.run(t); c.Annotations[TalosUpgradeWaitingAnnotation] != "waiting for machine web-md-0 to be removed" {
		t.Fatalf("annotations %v", c.Annotations)
	}
}

func TestTalosUpgraderKeepsTheHealthCheckOffARebootingNode(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-md-0", "192.0.2.20", "v1.14.3"))
	r.run(t)
	if got := r.worker(t).Annotations[clusterv1.MachineSkipRemediationAnnotation]; got != talosSkipRemediation {
		t.Fatalf("skip-remediation %q after the reboot", got)
	}
	r.restart()
	r.setMachine(t, "web-md-0", "v1.14.4", metav1.ConditionTrue)
	r.run(t)
	if a := r.worker(t).Annotations; len(a) != 0 {
		t.Fatalf("annotations %v after the node came back", a)
	}
}

func TestTalosUpgraderReleasesTheHealthCheckWhenTheUpgradeFails(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-md-0", "192.0.2.20", "v1.14.3"))
	r.run(t)
	r.restart()
	r.now = r.now.Add(talosBootTimeout + time.Minute)
	r.run(t)
	if a := r.worker(t).Annotations; len(a) != 0 {
		t.Fatalf("annotations %v after the failure", a)
	}
}

func TestTalosUpgraderLeavesAnotherSkipRemediationAlone(t *testing.T) {
	t.Parallel()
	held := talosMachine("web-md-0", "192.0.2.20", "v1.14.3")
	held.Annotations = map[string]string{clusterv1.MachineSkipRemediationAnnotation: ""}
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), held)
	r.run(t)
	r.setMachine(t, "web-md-0", "v1.14.4", metav1.ConditionTrue)
	r.run(t)
	if v, ok := r.worker(t).Annotations[clusterv1.MachineSkipRemediationAnnotation]; !ok || v != "" {
		t.Fatalf("the host hold's skip is %q, %v", v, ok)
	}
}

func TestTalosUpgraderDoesNotInstallAgainAfterAQuorumWait(t *testing.T) {
	t.Parallel()
	r := quorumRig(t)
	r.talos.etcd = nil
	var installs atomic.Int32
	r.talos.installing = func(context.Context) error { installs.Add(1); return nil }
	// Once the node is installed, a member cannot be read.
	r.talos.fail = func(address, call string) error {
		if installs.Load() > 0 && address == "192.0.2.11" && call == "member" {
			return errors.New("timeout")
		}
		return nil
	}
	c := r.run(t)
	if !strings.Contains(c.Annotations[TalosUpgradingAnnotation], ", installed") || len(r.talos.rebooted) != 0 {
		t.Fatalf("annotations %v", c.Annotations)
	}
	r.restart()
	r.talos.fail = nil
	r.run(t)
	if installs.Load() != 1 || len(r.talos.rebooted) != 1 {
		t.Fatalf("installs %d, rebooted %v", installs.Load(), r.talos.rebooted)
	}
}

// failClassGet fails the read of a ClusterClass, as a drain's timeout is read.
type failClassGet struct{ client.Client }

func (f failClassGet) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*clusterv1.ClusterClass); ok {
		return errors.New("the API server is away")
	}
	return f.Client.Get(ctx, key, obj, opts...)
}

func TestTalosUpgraderCountsADrainReadError(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-md-0", "192.0.2.20", "v1.14.3"))
	r.u.Client = failClassGet{r.kube}
	c := r.run(t)
	p, _ := parseTalosProgress(c.Annotations[TalosUpgradingAnnotation])
	if p.tries != 1 || !p.installed || len(r.talos.rebooted) != 0 || c.Annotations[TalosUpgradeFailedAnnotation] != "" {
		t.Fatalf("after one failed read: %v", c.Annotations)
	}
	for range talosInstallTries {
		r.now = r.now.Add(talosRetryAfter << talosInstallTries)
		c = r.run(t)
	}
	if !strings.Contains(c.Annotations[TalosUpgradeFailedAnnotation], "the API server is away") {
		t.Fatalf("after the last try: %v", c.Annotations)
	}
}

func TestTalosUpgraderKeepsTheQuorumWaitStartThroughAMachineWait(t *testing.T) {
	t.Parallel()
	r := quorumRig(t)
	r.run(t)
	// A control plane that sorts first is not up, so the note is rewritten for it.
	joining := talosMachine("web-cp-", "192.0.2.12", "v1.14.3")
	joining.Status.NodeRef.Name = ""
	if err := r.kube.Create(context.Background(), joining); err != nil {
		t.Fatal(err)
	}
	r.restart()
	r.now = r.now.Add(30 * time.Minute)
	if c := r.run(t); c.Annotations[TalosUpgradeWaitingAnnotation] != "waiting for machine web-cp- to join" {
		t.Fatalf("annotations %v", c.Annotations)
	}
	if err := r.kube.Delete(context.Background(), joining); err != nil {
		t.Fatal(err)
	}
	r.restart()
	r.now = r.now.Add(31 * time.Minute)
	c := r.run(t)
	if !strings.Contains(c.Annotations[TalosUpgradeFailedAnnotation], "web-cp-1 is still joining") {
		t.Fatalf("the wait began again: %v", c.Annotations)
	}
}

func TestTalosUpgraderFailsWhenAMachineNeverJoins(t *testing.T) {
	t.Parallel()
	joining := talosMachine("web-md-0", "192.0.2.20", "v1.14.3")
	joining.Status.NodeRef.Name = ""
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), joining)
	r.run(t)
	r.restart()
	r.now = r.now.Add(talosQuorumWait - time.Minute)
	if c := r.run(t); c.Annotations[TalosUpgradeFailedAnnotation] != "" {
		t.Fatalf("ended early: %v", c.Annotations)
	}
	r.restart()
	r.now = r.now.Add(2 * time.Minute)
	c := r.run(t)
	if !strings.Contains(c.Annotations[TalosUpgradeFailedAnnotation], "machine web-md-0 did not join") || c.Annotations[TalosUpgradeWaitingAnnotation] != "" {
		t.Fatalf("annotations %v", c.Annotations)
	}
}
