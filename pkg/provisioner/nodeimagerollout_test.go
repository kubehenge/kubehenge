package provisioner

import (
	"context"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

// A rollout request moves a settled cluster to the build at once, outside its window and before
// the build has soaked, through the move the schedule makes. A busy cluster waits and one that runs
// the build already forgets the request.
func TestUpgraderRollsABuildOutOnRequest(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := clusterv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	closed := `{"mode":"off","window":{"weekdays":["Sun"]}}`
	settle, class := refreshCluster(t, "settled", map[string]string{"upgrades": closed})
	busy, _ := refreshCluster(t, "busy", map[string]string{"upgrades": closed})
	current, _ := refreshCluster(t, "current", map[string]string{"upgrades": closed})
	current.Annotations[NodeImageAnnotation] = day(16).Format(time.RFC3339)
	two := int32(2)
	busy.Status.ControlPlane.DesiredReplicas = &two
	for _, c := range []*clusterv1.Cluster{settle, busy, current} {
		c.Annotations[NodeImageRolloutAnnotation] = "build-202610150000"
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(class, settle, busy, current).WithStatusSubresource(&clusterv1.Cluster{}).Build()
	for _, o := range []*clusterv1.Cluster{settle, busy, current} {
		if err := kube.Status().Update(context.Background(), o.DeepCopy()); err != nil {
			t.Fatal(err)
		}
	}
	// A Monday, half a day after the build was made, and the window opens on Sunday.
	now := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
	u := &Upgrader{Client: kube, ClassNamespace: "kubehenge-system", Releases: fixedReleases{}, Soak: DefaultNodeImageSoak, Now: func() time.Time { return now }}
	u.RunOnce(context.Background())
	for name, want := range map[string]struct {
		moved bool
		asked bool
	}{"settled": {true, false}, "busy": {false, true}, "current": {false, false}} {
		c := &clusterv1.Cluster{}
		if err := kube.Get(context.Background(), client.ObjectKey{Namespace: "clusters", Name: name}, c); err != nil {
			t.Fatal(err)
		}
		// The build is offered from the 16th, which is the time the nodes' image is moved to.
		if moved := c.Annotations[NodeImageAnnotation] == day(16).Format(time.RFC3339); name == "settled" && moved != want.moved {
			t.Errorf("%s: node image time %s", name, c.Annotations[NodeImageAnnotation])
		}
		if _, asked := c.Annotations[NodeImageRolloutAnnotation]; asked != want.asked {
			t.Errorf("%s: request kept = %t, want %t", name, asked, want.asked)
		}
	}
}

func TestPlanRolloutNamesWhatItMovesAndWhatIsBusy(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := clusterv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	a, class := refreshCluster(t, "a", nil)
	b, _ := refreshCluster(t, "b", nil)
	b.Annotations[NodeImageAnnotation] = day(16).Format(time.RFC3339)
	two := int32(2)
	a.Status.ControlPlane.DesiredReplicas = &two
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(class, a, b).WithStatusSubresource(&clusterv1.Cluster{}).Build()
	for _, o := range []*clusterv1.Cluster{a, b} {
		if err := kube.Status().Update(context.Background(), o.DeepCopy()); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := PlanRollout(context.Background(), kube, "kubehenge-system", cloudLine(t), "build-202610150000", DefaultNodeImageSoak, day(16))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Using) != 2 || len(plan.Move) != 1 || plan.Move[0].Name != "a" || len(plan.Busy) != 1 || plan.Busy[0].Name != "a" {
		t.Errorf("plan = %+v", plan)
	}
}

func TestRolloutRequestIsChecked(t *testing.T) {
	t.Parallel()
	c, _ := refreshCluster(t, "a", nil)
	recorded := NodeImageBuilds{}
	lines, err := ClusterLines(c)
	if err != nil {
		t.Fatal(err)
	}
	recorded[templates.LineKey(lines[0])] = []time.Time{day(15)}
	for tag, want := range map[string]string{"build-202610150000": "", "build-202610010000": "not a build", "latest": "such as build-"} {
		c.Annotations[NodeImageRolloutAnnotation] = tag
		errs := validateNodeImageRollout(c, recorded)
		if got := errs.ToAggregate(); (want == "") != (got == nil) || (got != nil && !strings.Contains(got.Error(), want)) {
			t.Errorf("%s: %v, want %q", tag, got, want)
		}
	}
}
