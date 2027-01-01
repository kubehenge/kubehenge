package provisioner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func drainCluster(controlPlane, pool *int32) *clusterv1.Cluster {
	c := talosCluster("web", "v1.14.4")
	c.Spec.Topology.ControlPlane.Deletion.NodeDrainTimeoutSeconds = controlPlane
	c.Spec.Topology.Workers.MachineDeployments = []clusterv1.MachineDeploymentTopology{{Class: "default-worker", Name: "md-0"}}
	c.Spec.Topology.Workers.MachineDeployments[0].Deletion.NodeDrainTimeoutSeconds = pool
	return c
}

func talosClassOf(controlPlane, workers *int32) *clusterv1.ClusterClass {
	cc := &clusterv1.ClusterClass{Namespace: "kubehenge-system", Name: ClassPrefix + "talos"}
	cc.Spec.ControlPlane.Deletion.NodeDrainTimeoutSeconds = controlPlane
	cc.Spec.Workers.MachineDeployments = []clusterv1.MachineDeploymentClass{{Class: "default-worker"}}
	cc.Spec.Workers.MachineDeployments[0].Deletion.NodeDrainTimeoutSeconds = workers
	return cc
}

func drainPoolMachine(name, address, release string) *clusterv1.Machine {
	m := talosMachine(name, address, release)
	m.Labels[clusterv1.ClusterTopologyMachineDeploymentNameLabel] = "md-0"
	return m
}

func upgradeBoth(t *testing.T, objects ...client.Object) []time.Duration {
	t.Helper()
	r := newTalosRig(t, append(objects, talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"), drainPoolMachine("web-md-0", "192.0.2.20", "v1.14.3"))...)
	r.run(t)
	r.setMachine(t, "web-cp-0", "v1.14.4", metav1.ConditionTrue)
	r.run(t)
	r.run(t)
	r.setMachine(t, "web-md-0", "v1.14.4", metav1.ConditionTrue)
	if c := r.run(t); c.Annotations[TalosUpgradingAnnotation] != "" || c.Annotations[TalosWaitingAnnotation] != "" {
		t.Fatalf("the upgrade did not end: %v", c.Annotations)
	}
	if want := []string{"web-cp-0", "web-md-0"}; !slices.Equal(r.drainer.drained, want) {
		t.Fatalf("drained %v, want %v", r.drainer.drained, want)
	}
	return r.drainer.timeouts
}

func TestTalosDrainUsesTheTimeoutOfTheNodesPlace(t *testing.T) {
	t.Parallel()
	got := upgradeBoth(t, drainCluster(new(int32(120)), new(int32(7200))), talosClassOf(new(int32(5)), new(int32(6))))
	if want := []time.Duration{2 * time.Minute, 2 * time.Hour}; !slices.Equal(got, want) {
		t.Errorf("timeouts %v, want %v", got, want)
	}
}

func TestTalosDrainTimeoutFallsBackToTheClassThenTheDefault(t *testing.T) {
	t.Parallel()
	hour := time.Duration(DefaultNodeDrainTimeoutSeconds) * time.Second
	for name, c := range map[string]struct {
		objects []client.Object
		want    []time.Duration
	}{
		"the class's": {
			[]client.Object{drainCluster(nil, nil), talosClassOf(new(int32(1800)), new(int32(900)))},
			[]time.Duration{30 * time.Minute, 15 * time.Minute},
		},
		"the default, class without one": {
			[]client.Object{drainCluster(nil, nil), talosClassOf(nil, nil)},
			[]time.Duration{hour, hour},
		},
		"the default, no class": {
			[]client.Object{drainCluster(nil, nil)},
			[]time.Duration{hour, hour},
		},
		"zero is for ever": {
			[]client.Object{drainCluster(new(int32(0)), new(int32(0))), talosClassOf(new(int32(5)), new(int32(5)))},
			[]time.Duration{0, 0},
		},
		"the pool's own, the control plane's class's": {
			[]client.Object{drainCluster(nil, new(int32(60))), talosClassOf(new(int32(1800)), new(int32(900)))},
			[]time.Duration{30 * time.Minute, time.Minute},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := upgradeBoth(t, c.objects...); !slices.Equal(got, c.want) {
				t.Errorf("timeouts %v, want %v", got, c.want)
			}
		})
	}
}

func (r *talosRig) waiting(t *testing.T) string {
	t.Helper()
	c := &clusterv1.Cluster{}
	if err := r.kube.Get(context.Background(), client.ObjectKey{Namespace: "clusters", Name: "web"}, c); err != nil {
		t.Fatal(err)
	}
	return c.Annotations[TalosWaitingAnnotation]
}

func (r *talosRig) allEvents() []string {
	var got []string
	for {
		select {
		case e := <-r.events.Events:
			got = append(got, e)
		default:
			return got
		}
	}
}

const heldByBudget = "Pod apps/db-0: cannot evict pod as it would violate the pod's disruption budget. The disruption budget db-pdb needs 2 healthy pods and has 2 currently"

func TestTalosDrainHeldByABudgetIsReportedWithItsName(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	var seen []string
	r.drainer.drainFn = func(o DrainOptions) error {
		for range 3 {
			o.Blocked(heldByBudget, true)
			seen = append(seen, r.waiting(t))
			r.now = r.now.Add(drainHeldWarnAfter)
		}
		return nil
	}
	c := r.run(t)
	for _, s := range seen {
		if want := "Draining web-cp-0: " + heldByBudget; s != want {
			t.Errorf("the cluster page said %q, want %q", s, want)
		}
	}
	if _, left := c.Annotations[TalosWaitingAnnotation]; left {
		t.Errorf("still waiting after the drain: %v", c.Annotations)
	}
	events := r.allEvents()
	blocked := slices.DeleteFunc(slices.Clone(events), func(e string) bool { return !strings.Contains(e, " TalosDrainBlocked ") })
	if want := "Warning TalosDrainBlocked node web-cp-0 is held while it drains: " + heldByBudget; !slices.Equal(blocked, []string{want}) {
		t.Errorf("blocked events %q, want one: %q", blocked, want)
	}
	if !slices.Contains(events, "Normal TalosDrained node web-cp-0 drained before its reboot") {
		t.Errorf("events %q", events)
	}
}

func (r *talosRig) blockedEvents() []string {
	return slices.DeleteFunc(r.allEvents(), func(e string) bool { return !strings.Contains(e, " TalosDrainBlocked ") })
}

func TestTalosDrainHeldBrieflyGivesNoWarning(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	r.drainer.drainFn = func(o DrainOptions) error {
		for range 3 {
			o.Blocked(heldByBudget, true)
			r.now = r.now.Add(5 * time.Second)
		}
		return nil
	}
	c := r.run(t)
	if got := r.blockedEvents(); len(got) != 0 {
		t.Errorf("blocked events %q, want none", got)
	}
	if _, left := c.Annotations[TalosHeldSinceAnnotation]; left {
		t.Errorf("still held since: %v", c.Annotations)
	}
}

func TestTalosDrainHeldPastTheLimitWarnsOnce(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	r.drainer.drainFn = func(o DrainOptions) error {
		o.Blocked(heldByBudget, true)
		r.now = r.now.Add(drainHeldWarnAfter - time.Second)
		o.Blocked(heldByBudget, true)
		if got := r.blockedEvents(); len(got) != 0 {
			t.Errorf("warned early: %q", got)
		}
		r.now = r.now.Add(time.Second)
		o.Blocked(heldByBudget, true)
		o.Blocked(heldByBudget, true)
		if got := r.blockedEvents(); len(got) != 1 {
			t.Errorf("blocked events %q, want one", got)
		}
		o.Blocked("", false)
		o.Blocked(heldByBudget, true)
		r.now = r.now.Add(time.Minute)
		o.Blocked(heldByBudget, true)
		if got := r.blockedEvents(); len(got) != 0 {
			t.Errorf("the next hold warned early: %q", got)
		}
		return nil
	}
	r.run(t)
}

func TestTalosDrainRestartKeepsTheHoldStart(t *testing.T) {
	t.Parallel()
	c := talosCluster("web", "v1.14.4")
	c.Annotations[TalosHeldSinceAnnotation] = "web-cp-0 " + day(10).Format(time.RFC3339)
	r := newTalosRig(t, c, talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	r.now = day(10).Add(drainHeldWarnAfter - time.Minute)
	r.drainer.drainFn = func(o DrainOptions) error {
		o.Blocked(heldByBudget, true)
		if got := r.blockedEvents(); len(got) != 0 {
			t.Errorf("warned early: %q", got)
		}
		r.now = r.now.Add(time.Minute)
		o.Blocked(heldByBudget, true)
		if got := r.blockedEvents(); len(got) != 1 {
			t.Errorf("blocked events %q, want one", got)
		}
		return nil
	}
	r.run(t)
}

func TestTalosDrainTimeoutRebootsWithThePodsLeft(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, drainCluster(new(int32(60)), nil), talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	r.drainer.drainFn = func(o DrainOptions) error {
		o.Blocked(heldByBudget, true)
		return fmt.Errorf("draining node web-cp-0: %w", ErrDrainTimeout)
	}
	c := r.run(t)
	if !slices.Equal(r.talos.rebooted, []string{"192.0.2.10"}) {
		t.Fatalf("rebooted %v", r.talos.rebooted)
	}
	if p, ok := parseTalosProgress(c.Annotations[TalosUpgradingAnnotation]); !ok || p.rebooted.IsZero() {
		t.Errorf("upgrading %q", c.Annotations[TalosUpgradingAnnotation])
	}
	if f, failed := c.Annotations[TalosUpgradeFailedAnnotation]; failed {
		t.Errorf("failed: %s", f)
	}
	if _, left := c.Annotations[TalosWaitingAnnotation]; left {
		t.Errorf("still waiting: %v", c.Annotations)
	}
	events := r.allEvents()
	if want := "Warning TalosDrain node web-cp-0 reboots without all its pods moved: the drain timeout of 1m0s ran out, with " + heldByBudget; !slices.Contains(events, want) {
		t.Errorf("events %q lack %q", events, want)
	}
	if slices.ContainsFunc(events, func(e string) bool { return strings.Contains(e, " TalosDrained ") }) {
		t.Errorf("reported the node drained: %q", events)
	}
}

func TestTalosDrainErrorsAreRetriedUntilTheTimeout(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, drainCluster(new(int32(60)), nil), talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	calls := 0
	r.drainer.drainFn = func(DrainOptions) error {
		calls++
		if calls == 3 {
			r.now = r.now.Add(time.Minute)
		}
		return errors.New("the cluster has no kubeconfig yet")
	}
	r.run(t)
	if calls != 3 || !slices.Equal(r.talos.rebooted, []string{"192.0.2.10"}) {
		t.Fatalf("drained %d times, rebooted %v", calls, r.talos.rebooted)
	}
	events := r.allEvents()
	retry := slices.DeleteFunc(slices.Clone(events), func(e string) bool {
		return !strings.HasPrefix(e, "Warning TalosDrain node web-cp-0 is not drained yet")
	})
	if len(retry) != 1 {
		t.Errorf("one report of the error expected, got %q", retry)
	}
	if want := "Warning TalosDrain node web-cp-0 reboots without all its pods moved: the drain timeout of 1m0s ran out, with the cluster has no kubeconfig yet"; !slices.Contains(events, want) {
		t.Errorf("events %q lack %q", events, want)
	}
}

func TestTalosStatefulSetWaitHoldsThenReleases(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	const short = "StatefulSet apps/db has 2 of 3 replicas ready"
	var mu sync.Mutex
	var seen []string
	r.drainer.shortFn = func(look int) []string {
		if look > 3 {
			return nil
		}
		mu.Lock()
		seen = append(seen, r.waiting(t))
		mu.Unlock()
		return []string{short}
	}
	looksAtDrain := 0
	r.drainer.drainFn = func(DrainOptions) error {
		looksAtDrain = r.drainer.looks
		if got := r.waiting(t); got != "" {
			t.Errorf("the wait for StatefulSets is still on the page: %q", got)
		}
		return nil
	}
	c := r.run(t)
	if looksAtDrain != 4 {
		t.Errorf("drained after %d looks, want 4", looksAtDrain)
	}
	if want := "Waiting to drain web-cp-0: " + short; len(seen) != 3 || seen[0] != "" || seen[1] != want || seen[2] != want {
		t.Errorf("the cluster page said %q", seen)
	}
	if _, left := c.Annotations[TalosWaitingAnnotation]; left {
		t.Errorf("still waiting: %v", c.Annotations)
	}
	events := r.allEvents()
	waits := slices.DeleteFunc(slices.Clone(events), func(e string) bool { return !strings.Contains(e, " TalosStatefulSetsWaiting ") })
	if want := "Normal TalosStatefulSetsWaiting node web-cp-0 waits to drain: " + short; !slices.Equal(waits, []string{want}) {
		t.Errorf("wait events %q, want one: %q", waits, want)
	}
	if !slices.Equal(r.drainer.drained, []string{"web-cp-0"}) || len(r.talos.rebooted) != 1 {
		t.Errorf("drained %v, rebooted %v", r.drainer.drained, r.talos.rebooted)
	}
}

func TestTalosStatefulSetWaitEndsAtTheTimeout(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, drainCluster(new(int32(600)), nil), talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	r.drainer.shortFn = func(look int) []string {
		if look == 3 {
			r.now = r.now.Add(10 * time.Minute)
		}
		return []string{"StatefulSet apps/db has 0 of 3 replicas ready"}
	}
	r.run(t)
	if !slices.Equal(r.drainer.drained, []string{"web-cp-0"}) || len(r.talos.rebooted) != 1 {
		t.Fatalf("drained %v, rebooted %v", r.drainer.drained, r.talos.rebooted)
	}
	if r.drainer.looks != 3 {
		t.Errorf("looked %d times, want 3", r.drainer.looks)
	}
	want := "Warning TalosStatefulSetsNotReady node web-cp-0 drains after waiting 10m0s, with StatefulSet apps/db has 0 of 3 replicas ready"
	if events := r.allEvents(); !slices.Contains(events, want) {
		t.Errorf("events %q lack %q", events, want)
	}
}

func TestTalosStatefulSetWaitWithoutATimeoutWaitsForEver(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, drainCluster(new(int32(0)), nil), talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	r.drainer.shortFn = func(look int) []string {
		r.now = r.now.Add(48 * time.Hour)
		if look >= 30 {
			return nil
		}
		return []string{"StatefulSet apps/db has 1 of 3 replicas ready"}
	}
	r.run(t)
	if r.drainer.looks != 30 || !slices.Equal(r.drainer.drained, []string{"web-cp-0"}) {
		t.Errorf("looked %d times, drained %v", r.drainer.looks, r.drainer.drained)
	}
}

func TestTalosSingleNodeClusterWaitsDrainsAndFinishes(t *testing.T) {
	t.Parallel()
	r := newTalosRig(t, talosCluster("web", "v1.14.4"), talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
	r.drainer.shortFn = func(look int) []string {
		if look == 1 {
			return []string{"StatefulSet apps/db has 0 of 1 replicas ready"}
		}
		return nil
	}
	r.drainer.drainFn = func(o DrainOptions) error {
		o.Blocked(heldByBudget, true)
		return nil
	}
	r.run(t)
	r.setMachine(t, "web-cp-0", "v1.14.4", metav1.ConditionTrue)
	c := r.run(t)
	if _, upgrading := c.Annotations[TalosUpgradingAnnotation]; upgrading ||
		!strings.HasPrefix(c.Annotations[TalosUpgradedAnnotation], "web-cp-0 to v1.14.4 at ") {
		t.Errorf("annotations %v", c.Annotations)
	}
	if _, left := c.Annotations[TalosWaitingAnnotation]; left {
		t.Errorf("still waiting: %v", c.Annotations)
	}
	if !slices.Equal(r.drainer.drained, []string{"web-cp-0"}) || !slices.Equal(r.drainer.uncordoned, []string{"web-cp-0"}) {
		t.Errorf("drained %v, uncordoned %v", r.drainer.drained, r.drainer.uncordoned)
	}
	if again := r.run(t); again.Annotations[TalosUpgradingAnnotation] != "" || len(r.talos.rebooted) != 1 {
		t.Errorf("went on after the last node: %v", again.Annotations)
	}
}
