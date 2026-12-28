package ui

import (
	"testing"
	"time"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func TestARunFinishesThoughTheDemosClockIsStopped(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		passed, real time.Duration
		ran          bool
	}{
		"just asked":    {0, 0, false},
		"clock moved":   {demoRunTakes, 0, true},
		"clock stopped": {0, demoRunTakes, true},
	} {
		asked := demoAsked{demoAt, time.Now().Add(-c.real)}
		if asked.ran(demoAt.Add(c.passed)) != c.ran {
			t.Errorf("%s: ran is not %v", name, c.ran)
		}
	}
}

func TestTheDemoListsASnapshotItTook(t *testing.T) {
	t.Parallel()
	s, b := newDemo(t)
	b.signIn()
	const path = "/api/clusters/" + demoNamespace + "/web/etcd-snapshots"
	c := &clusterv1.Cluster{}
	if err := s.Kube.Get(t.Context(), client.ObjectKey{Namespace: demoNamespace, Name: "web"}, c); err != nil {
		t.Fatal(err)
	}
	c.Annotations[provisioner.EtcdSnapshotRequestAnnotation] = `{"at":"2026-01-02T03:04:05Z"}`
	if err := s.Kube.Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	seen := map[string]demoAsked{}
	if err := finishDemoSnapshots(t.Context(), s.Kube, s.Volume, time.Now().Add(time.Hour), seen); err != nil {
		t.Fatal(err)
	}
	var view etcdSnapshotsView
	decodeDemo(t, b.do("GET", path, ""), &view)
	if len(view.Snapshots) != 1 || provisioner.Restorable(c, &view.Snapshots[0]) != nil {
		t.Fatalf("%+v", view)
	}
}
