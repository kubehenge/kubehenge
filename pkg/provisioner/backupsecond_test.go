package provisioner

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const twoTargets = `{"enabled":true,"target":"store","secondTarget":"aws"}`

func TestASecondTargetGetsItsOwnScheduleAndLocation(t *testing.T) {
	t.Parallel()
	c := backupsCluster(twoTargets)
	b, _, _ := optionalVariable[Backups](c, backupsVariable)
	b.withDefaults()
	first := BackupTarget{Name: "store", Endpoint: "https://s3.example.org", Bucket: "backups"}
	second := BackupTarget{Name: "aws", Bucket: "aws-backups", NoSSEC: true}
	v := veleroValues(&testCharts, &b, &first, c, nil, nil, &second)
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
	names, err := BackupTargetsInUse(backupsCluster(twoTargets))
	if err != nil || len(names) != 2 {
		t.Errorf("targets in use %v: %v", names, err)
	}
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
