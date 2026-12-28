package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// demoRunTakes is how long, by the demo's clock, a backup or snapshot asked of the demo runs.
const demoRunTakes = 5 * time.Second

const (
	demoBackupItems    = 1180
	demoBackupKeptDays = 7
)

// finishingBackups names what the demo's cluster API is asked to make, as a real one does, and
// completes each backup after demoRunTakes.
func (f *demoFleet) finishingBackups(dyn *dynamicfake.FakeDynamicClient) {
	var mu sync.Mutex
	made, asked := 0, map[string]demoAsked{}
	dyn.PrependReactor("*", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		if create, ok := a.(k8stesting.CreateAction); ok && a.GetVerb() == "create" {
			if u, ok := create.GetObject().(*unstructured.Unstructured); ok && u.GetName() == "" {
				made++
				u.SetName(fmt.Sprintf("%s%05d", u.GetGenerateName(), made))
				if u.GetKind() == "Backup" {
					asked[u.GetName()] = demoAsked{f.current(), time.Now()}
				}
			}
			return false, nil, nil
		}
		if a.GetResource().Resource == "backups" {
			f.completeDueBackups(dyn, a.GetResource(), asked)
		}
		return false, nil, nil
	})
}

// completeDueBackups completes each backup asked for demoRunTakes ago, and forgets it.
func (f *demoFleet) completeDueBackups(dyn *dynamicfake.FakeDynamicClient, backups schema.GroupVersionResource, asked map[string]demoAsked) {
	for name, a := range asked {
		if !a.ran(f.current()) {
			continue
		}
		obj, err := dyn.Tracker().Get(backups, provisioner.VeleroNamespace, name)
		if u, ok := obj.(*unstructured.Unstructured); err == nil && ok {
			u.Object[statusKey] = demoBackupDone(a.at, demoRunTakes, demoBackupItems)
			_ = dyn.Tracker().Update(backups, u, provisioner.VeleroNamespace)
		}
		delete(asked, name)
	}
}

type demoAsked struct{ at, real time.Time }

// ran goes by the host's clock too, as --demo-time stops the demo's.
func (a demoAsked) ran(now time.Time) bool {
	return now.Sub(a.at) >= demoRunTakes || time.Since(a.real) >= demoRunTakes
}

// demoBackupDone is the status of a completed backup, kept a week.
func demoBackupDone(start time.Time, took time.Duration, items int64) map[string]any {
	return map[string]any{
		phaseKey: "Completed", "startTimestamp": start.Format(time.RFC3339), "completionTimestamp": start.Add(took).Format(time.RFC3339),
		"expiration": start.AddDate(0, 0, demoBackupKeptDays).Format(time.RFC3339),
		"progress":   map[string]any{"itemsBackedUp": items, "totalItems": items},
	}
}

// finishDemoSnapshots records each etcd snapshot asked for demoRunTakes ago as taken, as the
// controller does.
func finishDemoSnapshots(ctx context.Context, kube client.Client, now time.Time, seen map[string]demoAsked) error {
	var clusters clusterv1.ClusterList
	if err := kube.List(ctx, &clusters); err != nil {
		return fmt.Errorf("the demo's clusters: %w", err)
	}
	for i := range clusters.Items {
		c := &clusters.Items[i]
		var req provisioner.EtcdSnapshotRequest
		if json.Unmarshal([]byte(c.Annotations[provisioner.EtcdSnapshotRequestAnnotation]), &req) != nil {
			continue
		}
		asked, ok := seen[c.Name]
		if !ok || !asked.at.Equal(req.At) {
			asked = demoAsked{req.At, time.Now()}
			seen[c.Name] = asked
		}
		if !asked.ran(now) {
			continue
		}
		delete(seen, c.Name)
		taken, err := json.Marshal(provisioner.EtcdSnapshot{
			Name: provisioner.EtcdSnapshotName(req.At, c.Spec.Topology.Version), Time: req.At, KubernetesVersion: c.Spec.Topology.Version,
		})
		if err != nil {
			return fmt.Errorf("the demo's snapshot: %w", err)
		}
		patch := client.MergeFrom(c.DeepCopy())
		delete(c.Annotations, provisioner.EtcdSnapshotRequestAnnotation)
		c.Annotations[provisioner.EtcdSnapshotAnnotation] = string(taken)
		if err := kube.Patch(ctx, c, patch); err != nil {
			return fmt.Errorf("the demo's snapshot: %w", err)
		}
	}
	return nil
}
