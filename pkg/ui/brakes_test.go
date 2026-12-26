package ui

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/notify"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const madeBackup = "kubehenge-made"

func newBraked(t *testing.T) *asking {
	t.Helper()
	a := newAsking(t, assist.Allowed, deleteClusterAction)
	a.server.notifier.targets = []notify.Target{heardTarget{}}
	return a
}

func (a *asking) deletion(t *testing.T) assist.Request {
	t.Helper()
	q, err := a.server.AskChange(t.Context(), a.grant.ID, deleteClusterAction, a.args(), "")
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func (a *asking) veleroBackups(t *testing.T) dynamic.ResourceInterface { //nolint:ireturn // client-go hands it out only as this interface
	t.Helper()
	w, err := a.server.ConnectWorkload("https://one.example:6443", []byte("CA"), "t")
	if err != nil {
		t.Fatal(err)
	}
	return w.Dynamic.Resource(veleroBackups).Namespace(provisioner.VeleroNamespace)
}

func (a *asking) completeBackup(t *testing.T) {
	t.Helper()
	backups := a.veleroBackups(t)
	o, err := backups.Get(t.Context(), madeBackup, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedField(o.Object, veleroCompleted, "status", "phase"); err != nil {
		t.Fatal(err)
	}
	o.SetResourceVersion("4")
	if _, err := backups.Update(t.Context(), o, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// later lets d pass and runs one round of the brakes.
func (a *asking) later(t *testing.T, d time.Duration) {
	t.Helper()
	a.clock = a.clock.Add(d)
	a.server.brake(t.Context())
}

func (a *asking) backupSettings(t *testing.T, settings string) {
	t.Helper()
	c := a.cluster(t)
	i := slices.IndexFunc(c.Spec.Topology.Variables, func(v clusterv1.ClusterVariable) bool { return v.Name == "backups" })
	c.Spec.Topology.Variables[i].Value = apiextensionsv1.JSON{Raw: []byte(settings)}
	if err := a.kube.Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
}

func (a *asking) deleted(t *testing.T) bool {
	t.Helper()
	c := &clusterv1.Cluster{}
	err := a.kube.Get(t.Context(), a.key, c)
	if apierrors.IsNotFound(err) {
		return true
	}
	if err != nil {
		t.Fatal(err)
	}
	return !c.DeletionTimestamp.IsZero()
}

func (a *asking) waits(t *testing.T, id, why string) {
	t.Helper()
	q, err := a.server.grants.Request(t.Context(), id)
	if err != nil || q.State != assist.Waiting || !strings.Contains(q.Note, why) || a.deleted(t) {
		t.Fatalf("%+v %v", q, err)
	}
}

func TestADeletionWaitsAndRunsAfterItsBackup(t *testing.T) {
	t.Parallel()
	a := newBraked(t)
	q := a.deletion(t)
	if q.State != assist.Delayed || q.Backup != madeBackup {
		t.Fatalf("%+v", q)
	}
	a.completeBackup(t)
	a.later(t, assist.LossDelay-time.Second)
	if a.state(t, q.ID) != assist.Delayed || a.deleted(t) {
		t.Fatal("it ran early", a.state(t, q.ID))
	}
	a.later(t, time.Second)
	if a.state(t, q.ID) != assist.Done || !a.deleted(t) {
		got, err := a.server.grants.Request(t.Context(), q.ID)
		t.Fatalf("%+v %v", got, err)
	}
}

func TestADeletionWithAnIncompleteBackupNeedsApproval(t *testing.T) {
	t.Parallel()
	a := newBraked(t)
	q := a.deletion(t)
	a.later(t, assist.LossDelay)
	a.waits(t, q.ID, backupNotComplete)
}

func TestADeletionWithoutABackupTargetNeedsApproval(t *testing.T) {
	t.Parallel()
	a := newBraked(t)
	a.backupSettings(t, `{"enabled":false}`)
	q := a.deletion(t)
	a.waits(t, q.ID, "no backup target")
}

// knowBackups gives the class the schema of the backup settings, which the policy reads a cut from.
func (a *asking) knowBackups(t *testing.T) {
	t.Helper()
	class := &clusterv1.ClusterClass{}
	key := client.ObjectKey{Namespace: a.server.ClassNamespace, Name: a.cluster(t).Spec.Topology.ClassRef.Name}
	if err := a.kube.Get(t.Context(), key, class); err != nil {
		t.Fatal(err)
	}
	class.Spec.Variables = append(class.Spec.Variables, clusterv1.ClusterClassVariable{
		Name: "backups", Schema: clusterv1.VariableSchema{OpenAPIV3Schema: clusterv1.JSONSchemaProps{
			Type: "object", Properties: map[string]clusterv1.JSONSchemaProps{
				"enabled": {Type: "boolean"}, "target": {Type: "string"}, "retentionDays": {Type: "integer"},
			},
		}},
	})
	if err := a.kube.Update(t.Context(), class); err != nil {
		t.Fatal(err)
	}
}

func TestWeakeningABackupSettingFirstKeepsADeletionWaiting(t *testing.T) {
	t.Parallel()
	a := newBraked(t)
	a.knowBackups(t)
	a.backupSettings(t, `{"enabled":true,"target":"store","retentionDays":30}`)
	a.server.brake(t.Context())
	a.backupSettings(t, `{"enabled":true,"target":"store","retentionDays":1}`)
	a.server.brake(t.Context())
	a.backupSettings(t, `{"enabled":true,"target":"store","retentionDays":30}`)
	q := a.deletion(t)
	a.waits(t, q.ID, "weakened")
}

func TestADelayedChangeNobodyCanBeToldOfNeedsApproval(t *testing.T) {
	t.Parallel()
	a := newBraked(t)
	a.server.notifier.targets = nil
	q := a.deletion(t)
	a.waits(t, q.ID, "no notification target")
}

func TestARestartMakesADelayedDeletionWait(t *testing.T) {
	t.Parallel()
	a := newBraked(t)
	q := a.deletion(t)
	a.completeBackup(t)
	a.restart(t)
	a.later(t, assist.LossDelay)
	a.waits(t, q.ID, "restarted")
}

func TestALateDelayedChangeNeedsApproval(t *testing.T) {
	t.Parallel()
	a := newBraked(t)
	q := a.deletion(t)
	a.completeBackup(t)
	a.later(t, assist.LossDelay+brakeLate+time.Second)
	a.waits(t, q.ID, "did not answer")
}

func TestApprovingADelayedDeletionRunsItAtOnce(t *testing.T) {
	t.Parallel()
	a := newBraked(t)
	q := a.deletion(t)
	a.completeBackup(t)
	expect(t, a.admin.do("POST", approvePath(q.ID), `{"confirm":"one"}`), http.StatusOK)
	if a.state(t, q.ID) != assist.Done || !a.deleted(t) {
		got, err := a.server.grants.Request(t.Context(), q.ID)
		t.Fatalf("%+v %v", got, err)
	}
}

func TestACancelledDelayedDeletionNeverRuns(t *testing.T) {
	t.Parallel()
	a := newBraked(t)
	q := a.deletion(t)
	a.completeBackup(t)
	expect(t, a.admin.do("POST", "/api/assistants/requests/"+q.ID+"/refuse", `{}`), http.StatusOK)
	a.later(t, assist.LossDelay)
	if a.state(t, q.ID) != assist.Refused || a.deleted(t) {
		t.Fatal(a.state(t, q.ID))
	}
}

func TestStopCancelsADelayedDeletion(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/api/assistants/stop", "/api/assistants/stop-all"} {
		a := newBraked(t)
		q := a.deletion(t)
		a.completeBackup(t)
		cli := &browser{h: a.harness, cli: true}
		cli.signIn("admin@pve")
		expect(t, cli.do("POST", path, `{}`), http.StatusOK)
		a.later(t, assist.LossDelay)
		if a.state(t, q.ID) != assist.Cancelled || a.deleted(t) {
			t.Fatal(path, a.state(t, q.ID))
		}
	}
}

func TestReplacingAControlPlaneMachineIsDelayed(t *testing.T) {
	t.Parallel()
	a := newAsking(t, assist.Allowed, "replace_machine")
	a.server.notifier.targets = []notify.Target{heardTarget{}}
	c := a.cluster(t)
	c.Spec.Topology.ControlPlane.Replicas = new(int32(provisioner.QuorumSafeReplicas))
	if err := a.kube.Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	args := a.args()
	args.Machine = "one-cp-1"
	q, err := a.server.AskChange(t.Context(), a.grant.ID, "replace_machine", args, "")
	if err != nil || q.State != assist.Delayed {
		t.Fatalf("%+v %v", q, err)
	}
}

func TestAClockStepDoesNotCutADelayShort(t *testing.T) {
	t.Parallel()
	a := newBraked(t)
	q := a.deletion(t)
	a.completeBackup(t)
	running := a.clock
	a.server.grants.SetClock(func() time.Time { return running })
	a.later(t, assist.LossDelay+time.Second)
	if a.state(t, q.ID) != assist.Delayed || a.deleted(t) {
		t.Fatal(a.state(t, q.ID))
	}
}

type stuckClass struct {
	client.Client

	reading, release chan struct{}
}

func (s stuckClass) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*clusterv1.ClusterClass); ok {
		s.reading <- struct{}{}
		<-s.release
	}
	return s.Client.Get(ctx, key, obj, opts...)
}

func TestStopReturnsWhileAClusterReadHangs(t *testing.T) {
	t.Parallel()
	a := newBraked(t)
	a.knowBackups(t)
	a.server.brake(t.Context())
	a.backupSettings(t, `{"enabled":true,"target":"store","retentionDays":1}`)
	stuck := stuckClass{Client: a.kube, reading: make(chan struct{}, 1), release: make(chan struct{})}
	seen, stopped := make(chan struct{}), make(chan error, 1)
	go func() {
		defer close(seen)
		a.server.seeClusters(t.Context(), stuck)
	}()
	<-stuck.reading
	go func() {
		_, err := a.server.grants.StopEveryone(t.Context())
		stopped <- err
	}()
	select {
	case err := <-stopped:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("Stop waits for the cluster")
	}
	close(stuck.release)
	<-seen
}
