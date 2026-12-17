package provisioner

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

func TestClusterValidatorHoldsTopologyToWhatTheInterfaceOffers(t *testing.T) {
	t.Parallel()
	h, _ := hooksFor(t)
	v := &ClusterValidator{Hooks: h}
	base := func() *clusterv1.Cluster {
		c := cluster()
		c.Spec.Topology.ControlPlane.Replicas = new(int32(1))
		c.Spec.Topology.Workers.MachineDeployments = []clusterv1.MachineDeploymentTopology{{Class: "worker", Name: "md-0", Replicas: new(int32(1))}}
		return c
	}
	if _, err := v.ValidateCreate(context.Background(), base()); err != nil {
		t.Fatalf("a cluster the interface would make: %v", err)
	}
	kept := base()
	kept.Spec.Topology.ControlPlane.Deletion.NodeDrainTimeoutSeconds = new(int32(0))
	kept.Spec.Topology.Workers.MachineDeployments[0].Deletion.NodeVolumeDetachTimeoutSeconds = new(int32(MaxNodeTimeoutSeconds))
	if _, err := v.ValidateCreate(context.Background(), kept); err != nil {
		t.Fatalf("timeouts of 0 and of a day: %v", err)
	}
	if _, err := v.ValidateCreate(context.Background(), withAddons(base(), map[string]string{NodeNamePrefixVariable: `"kubehenge-dev"`})); err != nil {
		t.Fatalf("a node name prefix: %v", err)
	}
	for _, tc := range []struct {
		name   string
		change func(c *clusterv1.Cluster)
		want   string
	}{
		{"a name over 40 characters", func(c *clusterv1.Cluster) { c.Name = strings.Repeat("a", MaxClusterName+1) }, "up to 40"},
		{"a name with a capital", func(c *clusterv1.Cluster) { c.Name = "Web" }, "lowercase letters"},
		{"a version without RKE2's build", func(c *clusterv1.Cluster) { c.Spec.Topology.Version = "v1.37.1" }, "use the form v1.36.5+rke2r1"},
		{"two control planes", func(c *clusterv1.Cluster) { c.Spec.Topology.ControlPlane.Replicas = new(int32(2)) }, "1, 3, 5 or 7"},
		{"nine control planes", func(c *clusterv1.Cluster) { c.Spec.Topology.ControlPlane.Replicas = new(int32(9)) }, "1, 3, 5 or 7"},
		{"a pool of 101", func(c *clusterv1.Cluster) { c.Spec.Topology.Workers.MachineDeployments[0].Replicas = new(int32(101)) }, "workers: 0 to 100 in each pool"},
		{"a pool name too long beside the cluster's", func(c *clusterv1.Cluster) {
			c.Spec.Topology.Workers.MachineDeployments[0].Name = strings.Repeat("p", MaxPoolNames-len(c.Name)+1)
		}, PoolLengthRule},
		{"a pool name with a capital", func(c *clusterv1.Cluster) { c.Spec.Topology.Workers.MachineDeployments[0].Name = "GPU" }, PoolNameRule},
		{"a negative control-plane drain timeout", func(c *clusterv1.Cluster) {
			c.Spec.Topology.ControlPlane.Deletion.NodeDrainTimeoutSeconds = new(int32(-1))
		}, "spec.topology.controlPlane.deletion.nodeDrainTimeoutSeconds"},
		{"a pool's volume detach timeout over a day", func(c *clusterv1.Cluster) {
			c.Spec.Topology.Workers.MachineDeployments[0].Deletion.NodeVolumeDetachTimeoutSeconds = new(int32(MaxNodeTimeoutSeconds + 1))
		}, "nodeVolumeDetachTimeoutSeconds"},
		{"a negative pool node deletion timeout", func(c *clusterv1.Cluster) {
			c.Spec.Topology.Workers.MachineDeployments[0].Deletion.NodeDeletionTimeoutSeconds = new(int32(-5))
		}, NodeTimeoutRule},
		{"a node name prefix with a capital", func(c *clusterv1.Cluster) { withAddons(c, map[string]string{NodeNamePrefixVariable: `"Dev"`}) }, NamePrefixRule},
		{"a node name prefix over 40 characters", func(c *clusterv1.Cluster) {
			withAddons(c, map[string]string{NodeNamePrefixVariable: `"` + strings.Repeat("a", MaxClusterName+1) + `"`})
		}, NamePrefixRule},
		{"a node name prefix too long beside a pool's name", func(c *clusterv1.Cluster) {
			withAddons(c, map[string]string{NodeNamePrefixVariable: `"` + strings.Repeat("a", MaxClusterName) + `"`})
			c.Spec.Topology.Workers.MachineDeployments[0].Name = "pool-1"
		}, PrefixPoolRule},
		{"two pools of one name", func(c *clusterv1.Cluster) {
			w := &c.Spec.Topology.Workers
			w.MachineDeployments = append(w.MachineDeployments, w.MachineDeployments[0])
		}, "Duplicate value"},
	} {
		c := base()
		tc.change(c)
		if _, err := v.ValidateCreate(context.Background(), c); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestClusterValidatorHoldsUpgradesToOneMinorUp(t *testing.T) {
	t.Parallel()
	h, _ := hooksFor(t)
	v := &ClusterValidator{Hooks: h}
	old := cluster()
	for version, want := range map[string]string{
		"v1.37.2+rke2r1": "",
		"v1.38.0+rke2r1": "",
		"v1.39.0+rke2r1": "one minor version at most",
		"v1.36.9+rke2r1": "never down",
		"v1.38.0+k3s1":   "use the form v1.36.5+rke2r1",
	} {
		c := old.DeepCopy()
		c.Spec.Topology.Version = version
		_, err := v.ValidateUpdate(context.Background(), old, c)
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", version, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: %v, want %q", version, err, want)
		}
	}
	long := old.DeepCopy()
	long.Name = strings.Repeat("a", MaxClusterName+1)
	labelled := long.DeepCopy()
	labelled.Labels = map[string]string{"team": "a"}
	if _, err := v.ValidateUpdate(context.Background(), long, labelled); err != nil {
		t.Errorf("an edit of a cluster made before the name rule: %v", err)
	}
	pooled := old.DeepCopy()
	pooled.Spec.Topology.Workers.MachineDeployments = []clusterv1.MachineDeploymentTopology{{Class: "worker", Name: "md-0", Replicas: new(int32(1))}}
	added := pooled.DeepCopy()
	added.Spec.Topology.Workers.MachineDeployments = append(added.Spec.Topology.Workers.MachineDeployments,
		clusterv1.MachineDeploymentTopology{Class: "worker", Name: strings.Repeat("p", MaxPoolNames), Replicas: new(int32(1))})
	if _, err := v.ValidateUpdate(context.Background(), pooled, added); err == nil || !strings.Contains(err.Error(), PoolLengthRule) {
		t.Errorf("a pool added with too long a name: %v", err)
	}
}

func TestAGoingBackIsRefusedAndASecondStepWaits(t *testing.T) {
	t.Parallel()
	h, _ := hooksFor(t)
	v := &ClusterValidator{Hooks: h}
	old := cluster()
	running, spec := "v1.36.4+rke2r1", "v1.37.1+rke2r1"
	old.Spec.Topology.Version = spec
	setMachines := func(cp, workers string) {
		old.Status.ControlPlane = &clusterv1.ClusterControlPlaneStatus{Versions: []clusterv1.StatusVersion{{Version: cp}}}
		old.Status.Workers = &clusterv1.WorkersStatus{Versions: []clusterv1.StatusVersion{{Version: workers}}}
	}
	ask := func(version string) error {
		c := old.DeepCopy()
		c.Spec.Topology.Version = version
		_, err := v.ValidateUpdate(context.Background(), old, c)
		return err
	}
	setMachines(running, running)
	if got := RunningVersion(old); got != running {
		t.Errorf("running = %q, want %q", got, running)
	}
	if err := ask(running); err == nil || !strings.Contains(err.Error(), "restore a backup") {
		t.Errorf("going back before any new machine: %v", err)
	}
	if err := ask("v1.38.0+rke2r1"); err == nil || !strings.Contains(err.Error(), "control plane still runs "+running) {
		t.Errorf("a second step while the control plane lags: %v", err)
	}
	if err := ask("v1.37.2+rke2r1"); err != nil {
		t.Errorf("a patch of the version asked for: %v", err)
	}
	setMachines(spec, running)
	if got := RunningVersion(old); got != running {
		t.Errorf("running with the control plane up = %q, want %q", got, running)
	}
	if err := ask(running); err == nil || !strings.Contains(err.Error(), "restore a backup") {
		t.Errorf("going back after a new machine: %v", err)
	}
	if err := ask("v1.38.0+rke2r1"); err != nil {
		t.Errorf("a second step with the control plane up: %v", err)
	}
}

func TestVersionRulesMatchEachDistribution(t *testing.T) {
	t.Parallel()
	for d, good := range map[templates.Distribution]string{
		templates.Kubeadm: "v1.37.1", templates.RKE2: "v1.37.1+rke2r2", templates.K3s: "v1.37.1+k3s1", templates.Talos: "v1.37.1",
	} {
		if msg := VersionRule(d, good); msg != "" {
			t.Errorf("%s %s: %s", d, good, msg)
		}
		if msg := VersionRule(d, "1.37.1"); msg == "" {
			t.Errorf("%s accepts a version without its v", d)
		}
		if msg := VersionRule(d, VersionExample(d)); msg != "" {
			t.Errorf("%s's own example: %s", d, msg)
		}
	}
}

func TestAStuckUpgradeMayBeFixedForwardOrTakenBack(t *testing.T) {
	t.Parallel()
	running := func(stuck string) *clusterv1.Cluster {
		c := cluster()
		c.Spec.Topology.Version = "v1.37.2+rke2r1"
		c.Status.ControlPlane = &clusterv1.ClusterControlPlaneStatus{Versions: []clusterv1.StatusVersion{{Version: "v1.37.1+rke2r1"}}}
		c.Status.Conditions = []metav1.Condition{{
			Type: clusterv1.ClusterTopologyReconciledCondition, Status: metav1.ConditionFalse,
			Reason: clusterv1.ClusterTopologyReconciledClusterUpgradingReason,
		}}
		if stuck != "" {
			c.Status.Conditions = append(c.Status.Conditions, metav1.Condition{Type: stuck, Status: metav1.ConditionTrue})
		}
		return c
	}
	for _, tc := range []struct {
		name, stuck, to string
		refused         bool
	}{
		{"forward fix while stalled", MachinesStalledCondition, "v1.37.3+rke2r1", false},
		{"forward fix while held", UpgradeHeldCondition, "v1.37.3+rke2r1", false},
		{"back to the running version while stalled", MachinesStalledCondition, "v1.37.1+rke2r1", false},
		{"below the running version while stalled", MachinesStalledCondition, "v1.37.0+rke2r1", true},
		{"between the two while stalled", MachinesStalledCondition, "v1.37.1+rke2r2", true},
		{"forward fix while running", "", "v1.37.3+rke2r1", true},
		{"back while running", "", "v1.37.1+rke2r1", true},
	} {
		old, next := running(tc.stuck), running(tc.stuck)
		next.Spec.Topology.Version = tc.to
		got := versionChangeRule(old, next)
		if refused := got != ""; refused != tc.refused {
			t.Errorf("%s: answered %q", tc.name, got)
		}
		if got := VersionMoveRule(old, tc.to); (got != "") != tc.refused {
			t.Errorf("%s: VersionMoveRule answered %q", tc.name, got)
		}
	}
}
