package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const twoTargets = `{"enabled":true,"target":"store","secondTarget":"aws"}`

func TestASecondTargetGetsItsOwnScheduleAndLocation(t *testing.T) {
	t.Parallel()
	c := backupsCluster(twoTargets)
	b, _, _ := optionalVariable[Backups](c, backupsVariable)
	b.withDefaults()
	first := BackupTarget{Name: "store", Endpoint: "https://s3.example.org", Bucket: "backups"}
	second := BackupTarget{Name: "aws", Bucket: "aws-backups", NoSSEC: true}
	v := veleroValues(&testCharts, &b, &first, c, nil, nil, &second, nil)
	for name, location := range map[string]string{"scheduled": "default", "scheduled-second": "second-plain"} {
		if got := lookup[string](t, v, "schedules", name, "template", "storageLocation"); got != location {
			t.Errorf("schedule %s goes to %s, want %s", name, got, location)
		}
		if got := lookup[string](t, v, "schedules", name, "schedule"); got != b.cron() {
			t.Errorf("schedule %s runs %s", name, got)
		}
	}
	locations := lookup[[]any](t, v, "configuration", "backupStorageLocation")
	if len(locations) != 2 || lookup[string](t, locations, 1, "bucket") != "aws-backups" ||
		lookup[string](t, locations, 1, "credential", "name") != veleroSecondCredentialsSecret || lookup[bool](t, locations, 1, "default") {
		t.Errorf("locations %v", locations)
	}
}

func TestTheSecondTargetsKeyIsItsOwn(t *testing.T) {
	t.Parallel()
	c := backupsCluster(twoTargets)
	class := targetClass()
	r, kube := newReconciler(t, &fakeCloud{}, c, storeKeys("web.backup", "web", backupKeysData))
	class.Namespace, class.Name = r.ClassNamespace, c.Spec.Topology.ClassRef.Name
	ctx := context.Background()
	err := kube.Create(ctx, class)
	if client.IgnoreAlreadyExists(err) != nil {
		t.Fatal(err)
	}
	workload := fake.NewClientBuilder().WithScheme(newRemoteScheme()).Build()
	r.Remotes = &Remotes{byCluster: map[string]remote{remoteKey(c): {client: workload, until: time.Now().Add(time.Hour)}}}
	b, _, _ := optionalVariable[Backups](c, backupsVariable)
	handed := func(name string) error {
		return workload.Get(ctx, client.ObjectKey{Namespace: VeleroNamespace, Name: name}, &corev1.Secret{})
	}
	if wait, err := r.backupsWait(ctx, c, &b, &BackupTarget{}, nil); err != nil || wait != "" {
		t.Fatalf("without the second key, waits %v: %v", wait, err)
	}
	if first, second := handed(veleroCredentialsSecret), handed(veleroSecondCredentialsSecret); first != nil || !apierrors.IsNotFound(second) {
		t.Errorf("without the second key: first %v, second %v", first, second)
	}
	if err := kube.Create(ctx, storeKeys("web.backup-second", "web", backupKeysData)); err != nil {
		t.Fatal(err)
	}
	if wait, err := r.backupsWait(ctx, c, &b, &BackupTarget{}, nil); err != nil || wait != "" {
		t.Fatalf("waits %v: %v", wait, err)
	}
	if err := handed(veleroSecondCredentialsSecret); err != nil {
		t.Errorf("the second key: %v", err)
	}
	backup := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"storageLocation": "second"}}}
	backup.SetGroupVersionKind(veleroBackupGVK)
	backup.SetNamespace(VeleroNamespace)
	backup.SetName("of-second")
	if err := workload.Create(ctx, backup); err != nil {
		t.Fatal(err)
	}
	b.SecondTarget = ""
	if wait, err := r.backupsWait(ctx, c, &b, &BackupTarget{}, nil); err != nil || wait != "" {
		t.Fatalf("waits %v: %v", wait, err)
	}
	if err := handed(veleroSecondCredentialsSecret); !apierrors.IsNotFound(err) {
		t.Errorf("the second key stays: %v", err)
	}
	if err := workload.Get(ctx, client.ObjectKeyFromObject(backup), backup); !apierrors.IsNotFound(err) {
		t.Errorf("the second target's backup stays listed: %v", err)
	}
}

func TestCheckTheSecondTarget(t *testing.T) {
	t.Parallel()
	for raw, fine := range map[string]bool{
		twoTargets: true,
		`{"enabled":true,"target":"store","secondTarget":"store"}`: false,
		`{"enabled":true,"target":"store","secondTarget":"gone"}`:  false,
	} {
		if err := checkBackups(nil, backupsCluster(raw), targetClass()); (err == nil) != fine {
			t.Errorf("%s: %v", raw, err)
		}
	}
	same := targetClass()
	for prefix, fine := range map[string]bool{"": false, "/": false, "other": true} {
		same.Annotations[BackupTargetsAnnotation] = `[{"name":"store","endpoint":"https://s3.example.org","bucket":"b"},` +
			`{"name":"aws","endpoint":"https://S3.example.org/","bucket":"b","prefix":"` + prefix + `"}]`
		err := checkBackups(nil, backupsCluster(twoTargets), same)
		if (err == nil) != fine || !fine && !strings.Contains(err.Error(), "is the same bucket as the first target") {
			t.Errorf("the same bucket with prefix %q: %v", prefix, err)
		}
	}
	names, err := BackupTargetsInUse(backupsCluster(twoTargets))
	if err != nil || len(names) != 2 {
		t.Errorf("targets in use %v: %v", names, err)
	}
}

func TestTheSecondTargetLeavesTheFirstAsItIs(t *testing.T) {
	t.Parallel()
	c := backupsCluster(twoTargets)
	class := targetClass()
	class.Annotations[BackupTargetsAnnotation] = `[{"name":"store","endpoint":"https://s3.example.org","bucket":"backups"},{"name":"aws","bucket":"aws-backups","noSSEC":true}]`
	down := false
	r, kube := newReconciler(t, &fakeCloud{}, c, storeKeys("web.backup", "web", backupKeysData), storeKeys("web.backup-second", "web", backupKeysData))
	watching, ok := kube.(client.WithWatch)
	if !ok {
		t.Fatal("the client cannot watch")
	}
	r.Client = interceptor.NewClient(watching, interceptor.Funcs{Get: func(ctx context.Context, cl client.WithWatch, key client.ObjectKey, o client.Object, opts ...client.GetOption) error {
		if down && key.Name == "web.backup-second" {
			return errors.New("no answer")
		}
		return cl.Get(ctx, key, o, opts...)
	}})
	class.Namespace, class.Name = r.ClassNamespace, c.Spec.Topology.ClassRef.Name
	ctx := context.Background()
	stored := class.DeepCopy()
	if err := client.IgnoreAlreadyExists(kube.Create(ctx, class.DeepCopy())); err != nil {
		t.Fatal(err)
	}
	if err := kube.Get(ctx, client.ObjectKeyFromObject(class), stored); err != nil {
		t.Fatal(err)
	}
	stored.Annotations = class.Annotations
	if err := kube.Update(ctx, stored); err != nil {
		t.Fatal(err)
	}
	workload := fake.NewClientBuilder().WithScheme(newRemoteScheme()).Build()
	r.Remotes = &Remotes{byCluster: map[string]remote{remoteKey(c): {client: workload, until: time.Now().Add(time.Hour)}}}
	b, _, _ := optionalVariable[Backups](c, backupsVariable)
	b.withDefaults()
	first := BackupTarget{Name: "store", Endpoint: "https://s3.example.org", Bucket: "backups"}
	second := BackupTarget{Name: "aws", Bucket: "aws-backups", NoSSEC: true}
	run := func() {
		t.Helper()
		if wait, err := r.backupsWait(ctx, c, &b, &first, nil); err != nil || wait != "" {
			t.Fatalf("waits %v: %v", wait, err)
		}
		for _, name := range []string{veleroCredentialsSecret, veleroSecondCredentialsSecret} {
			if err := workload.Get(ctx, client.ObjectKey{Namespace: VeleroNamespace, Name: name}, &corev1.Secret{}); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	run()
	keys, err := r.backupKeys(ctx, c, false)
	if err != nil {
		t.Fatal(err)
	}
	rendered := func(second *BackupTarget) string {
		v := veleroValues(&testCharts, &b, &first, c, nil, usedModes(keys), second, secondModes(keys))
		location := lookup[[]any](t, v, "configuration", "backupStorageLocation")[0]
		out, merr := json.Marshal([]any{location, lookup[map[string]any](t, v, "schedules", "scheduled")})
		if merr != nil {
			t.Fatal(merr)
		}
		return string(out)
	}
	if with, without := rendered(&second), rendered(nil); with != without || len(secondModes(keys)) != 1 {
		t.Errorf("the first target changed: %s and %s", with, without)
	}
	down = true
	run()
}

func TestADownloadLinkBelongsToItsTarget(t *testing.T) {
	t.Parallel()
	first := BackupTarget{Endpoint: "https://s3.example.org", Bucket: "first"}
	second := BackupTarget{Endpoint: "https://s3.example.org", Bucket: "second", Prefix: "site"}
	link := "https://s3.example.org/second/site/team-a.web/velero/backups/b/b-logs.gz"
	if first.holds(link, "team-a", "web") || !second.holds(link, "team-a", "web") {
		t.Errorf("the link of the second bucket: first %v, second %v", first.holds(link, "team-a", "web"), second.holds(link, "team-a", "web"))
	}
}
