package provisioner

import (
	"strings"
	"testing"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const (
	restoreNote = `{"snapshot":"x.db.age","at":"2026-12-10T10:00:00Z"}`
	upgradeNote = "web-cp-0 to v1.14.4 since 2026-12-10T10:00:00Z"
)

func busyWith(c *clusterv1.Cluster, key, value string) *clusterv1.Cluster {
	out := c.DeepCopy()
	if out.Annotations == nil {
		out.Annotations = map[string]string{}
	}
	out.Annotations[key] = value
	return out
}

func TestBusyCountsARestoreAndATalosUpgrade(t *testing.T) {
	t.Parallel()
	c := storedCluster("team-a", "web", "ceph")
	if why := Busy(c); why != "" {
		t.Errorf("an idle cluster is busy: %q", why)
	}
	if why := Busy(busyWith(c, EtcdRestoreAnnotation, restoreNote)); why != RestoreRunning {
		t.Errorf("a restoring cluster: %q", why)
	}
	if why := Busy(busyWith(c, TalosUpgradingAnnotation, upgradeNote)); why != TalosUpgradeRunning {
		t.Errorf("an upgrading cluster: %q", why)
	}
}

func TestAdmissionRefusesDeletingABusyCluster(t *testing.T) {
	t.Parallel()
	idle := storedCluster("team-a", "web", "ceph")
	h, _ := hooksFor(t, idle)
	v := &ClusterAdmission{Hooks: h}
	if _, err := v.ValidateDelete(t.Context(), busyWith(idle, AllowDeletionAnnotation, "admin")); err != nil {
		t.Errorf("an idle cluster that may be deleted: %v", err)
	}
	for key, want := range map[string]string{EtcdRestoreAnnotation: RestoreRunning, TalosUpgradingAnnotation: TalosUpgradeRunning} {
		busy := busyWith(busyWith(idle, AllowDeletionAnnotation, "admin"), key, "x")
		_, err := v.ValidateDelete(t.Context(), busy)
		if err == nil || !strings.Contains(err.Error(), BusyRefusal(want)) {
			t.Errorf("deleting a cluster with %s: %v, want %q", key, err, BusyRefusal(want))
		}
	}
}

func TestAdmissionRefusesARolloutRequestForABusyCluster(t *testing.T) {
	t.Parallel()
	idle := storedCluster("team-a", "web", "ceph")
	h, _ := hooksFor(t, idle)
	for key, want := range map[string]string{EtcdRestoreAnnotation: RestoreRunning, TalosUpgradingAnnotation: TalosUpgradeRunning} {
		busy := busyWith(idle, key, "x")
		err := updateOf(t, h, busy, busyWith(busy, NodeImageRolloutAnnotation, "build-202610150000"))
		if err == nil || !strings.Contains(err.Error(), BusyRefusal(want)) {
			t.Errorf("a rollout request with %s: %v, want %q", key, err, BusyRefusal(want))
		}
	}
}

func TestAdmissionRefusesARestoreWhileANodeUpgrades(t *testing.T) {
	t.Parallel()
	idle := storedCluster("team-a", "web", "ceph")
	h, _ := hooksFor(t, idle)
	upgrading := busyWith(idle, TalosUpgradingAnnotation, upgradeNote)
	err := updateOf(t, h, upgrading, busyWith(upgrading, EtcdRestoreAnnotation, restoreNote))
	if err == nil || !strings.Contains(err.Error(), BusyRefusal(TalosUpgradeRunning)) {
		t.Errorf("a restore request during a Talos upgrade: %v", err)
	}
	if err = updateOf(t, h, idle, busyWith(idle, EtcdRestoreAnnotation, restoreNote)); err != nil {
		t.Errorf("a restore request of an idle cluster: %v", err)
	}
}

func TestAdmissionHoldsAClusterWhileItsEtcdIsRestored(t *testing.T) {
	t.Parallel()
	idle := storedCluster("team-a", "web", "ceph")
	h, _ := hooksFor(t, idle)
	restoring := busyWith(idle, EtcdRestoreAnnotation, restoreNote)
	restoring.Spec.Paused = new(true)
	for name, change := range map[string]func(*clusterv1.Cluster){
		"the version": func(c *clusterv1.Cluster) { c.Spec.Topology.Version = "v1.37.2+rke2r1" },
		"a variable": func(c *clusterv1.Cluster) {
			c.Spec.Topology.Variables = changedVariable(c, "headlamp", `{"enabled":true}`).Spec.Topology.Variables
		},
		"a resume": func(c *clusterv1.Cluster) { c.Spec.Paused = nil },
	} {
		c := restoring.DeepCopy()
		change(c)
		if err := updateOf(t, h, restoring, c); err == nil || !strings.Contains(err.Error(), BusyRefusal(RestoreRunning)) {
			t.Errorf("%s during a restore: %v", name, err)
		}
	}
	// The controller unpauses the cluster when the restore ends.
	resumed := restoring.DeepCopy()
	resumed.Spec.Paused = nil
	var asked admission.Request
	asked.Operation = admissionv1.Update
	asked.UserInfo = authenticationv1.UserInfo{Username: "system:serviceaccount:" + h.ClassNamespace + ":" + controllerAccount}
	ctx := admission.NewContextWithRequest(t.Context(), asked)
	_, err := (&ClusterValidator{Hooks: h}).ValidateUpdate(ctx, restoring, resumed)
	if err != nil {
		t.Errorf("the controller's own unpause: %v", err)
	}
	// Pausing is allowed, and so is a restore's own record.
	idleRestoring := busyWith(idle, EtcdRestoreAnnotation, restoreNote)
	paused := idleRestoring.DeepCopy()
	paused.Spec.Paused = new(true)
	if err = updateOf(t, h, idleRestoring, paused); err != nil {
		t.Errorf("pausing during a restore: %v", err)
	}
}

// A node upgrade that a restore or a pause comes upon waits, without failing, and carries on after.
func TestTalosUpgraderWaitsWhileARestoreRunsOrTheClusterIsPaused(t *testing.T) {
	t.Parallel()
	for name, hold := range map[string]func(*metav1.ObjectMeta, *clusterv1.ClusterSpec){
		"a restore": func(m *metav1.ObjectMeta, _ *clusterv1.ClusterSpec) {
			m.Annotations[EtcdRestoreAnnotation] = restoreNote
		},
		"a pause": func(_ *metav1.ObjectMeta, s *clusterv1.ClusterSpec) { s.Paused = new(true) },
	} {
		c := talosCluster("web", "v1.14.4")
		c.Annotations[TalosUpgradingAnnotation] = "web-cp-0 to v1.14.4 since " + day(10).Format(time.RFC3339)
		hold(&c.ObjectMeta, &c.Spec)
		r := newTalosRig(t, c, talosMachine("web-cp-0", "192.0.2.10", "v1.14.3"))
		r.now = day(10).Add(time.Hour)
		got := r.run(t)
		if len(r.talos.rebooted) != 0 || got.Annotations[TalosUpgradeFailedAnnotation] != "" || got.Annotations[TalosUpgradingAnnotation] == "" {
			t.Fatalf("during %s: rebooted %v, annotations %v", name, r.talos.rebooted, got.Annotations)
		}
		delete(got.Annotations, EtcdRestoreAnnotation)
		got.Spec.Paused = nil
		if err := r.kube.Update(t.Context(), got); err != nil {
			t.Fatal(err)
		}
		r.run(t)
		if len(r.talos.rebooted) != 1 {
			t.Errorf("after %s: rebooted %v, want the node upgrade to carry on", name, r.talos.rebooted)
		}
	}
}

func TestBusyRefusalNamesWhatClearsIt(t *testing.T) {
	t.Parallel()
	for why, want := range map[string]string{
		RestoreRunning:      EtcdRestoreAnnotation,
		TalosUpgradeRunning: "unpause",
		UpgradeUnderway:     "unpause",
	} {
		if got := BusyRefusal(why); !strings.Contains(got, want) {
			t.Errorf("BusyRefusal(%q) = %q, want it to name %q", why, got, want)
		}
	}
	if got := BusyRefusal(TalosUpgradeRunning); !strings.Contains(got, TalosUpgradingAnnotation) {
		t.Errorf("BusyRefusal = %q, want it to name %s", got, TalosUpgradingAnnotation)
	}
}
