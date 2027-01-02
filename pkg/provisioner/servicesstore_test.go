package provisioner

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const storeHost = `{"registry":{"enabled":false},"backups":{"enabled":true,"sizeGiB":10}}`

func storeClient(namespace, backups string) *clusterv1.Cluster {
	c := servicesCluster("web", "10.0.0.7", "", 2)
	c.Namespace = namespace
	c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, variableOf(backupsVariable, backups))
	return c
}

func storeSettings(t *testing.T, workload client.Client) []storeIdentity {
	t.Helper()
	secret := &corev1.Secret{}
	if err := workload.Get(context.Background(), client.ObjectKey{Namespace: registryNamespace, Name: storeApp}, secret); err != nil {
		t.Fatal(err)
	}
	var config struct {
		Identities []storeIdentity `json:"identities"`
	}
	if err := json.Unmarshal(secret.Data[storeIdentities], &config); err != nil {
		t.Fatal(err)
	}
	return config.Identities
}

func TestEachClusterOfTheStoreReachesOnlyItsOwnFolderAndKeepsItsKey(t *testing.T) {
	t.Parallel()
	holder := servicesCluster("services", "10.0.0.5", storeHost, 1)
	one := storeClient("team-a", `{"enabled":true,"target":"services"}`)
	two := storeClient("team-b", `{"enabled":true,"target":"aws","secondTarget":"services"}`)
	rig := newServicesRig(t, holder, one, two)
	rig.run(t, holder)
	first := storeSettings(t, rig.workload)
	if len(first) != 3 || first[0].Name != "admin" {
		t.Fatalf("identities %+v", first)
	}
	for _, id := range first[1:] {
		for _, action := range id.Actions {
			if !strings.HasSuffix(action, ":backups/"+id.Name+"/*") {
				t.Errorf("%s may %s", id.Name, action)
			}
		}
	}

	rig.workload = fake.NewClientBuilder().WithScheme(remoteScheme).Build()
	rig.r.Remotes.byCluster[remoteKey(holder)] = remote{client: rig.workload, until: rig.r.Remotes.byCluster[remoteKey(holder)].until}
	_, record := rig.run(t, holder)
	again := storeSettings(t, rig.workload)
	for i := range first {
		if again[i].Credentials[0] != first[i].Credentials[0] {
			t.Errorf("the store made again has another key for %s", first[i].Name)
		}
	}
	if record.StoreState != ServicesSettingUp || record.Target().Endpoint != "https://10.0.0.5:32381" {
		t.Errorf("record %+v", record)
	}
}

func TestAStoreSwitchedOffIsRemoved(t *testing.T) {
	t.Parallel()
	holder := servicesCluster("services", "10.0.0.5", storeHost, 1)
	rig := newServicesRig(t, holder)
	rig.run(t, holder)
	got := &clusterv1.Cluster{}
	if err := rig.kube.Get(context.Background(), client.ObjectKeyFromObject(holder), got); err != nil {
		t.Fatal(err)
	}
	got.Spec.Topology.Variables[len(got.Spec.Topology.Variables)-1] = variableOf(ServicesHostVariable, markedHost)
	if err := rig.kube.Update(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	_, record := rig.run(t, holder)
	key := client.ObjectKey{Namespace: registryNamespace, Name: storeApp}
	if err := rig.workload.Get(context.Background(), key, &appsv1.Deployment{}); err == nil || record.StoreState != ServicesOff {
		t.Errorf("the store stays: %v, %+v", err, record)
	}
}

func TestTheStoresSecondCopyDefaultsToTheOneOutsideTargetUntilSwitchedOff(t *testing.T) {
	t.Parallel()
	class := &clusterv1.ClusterClass{}
	class.Annotations = map[string]string{BackupTargetsAnnotation: `[{"name":"aws","bucket":"b"}]`}
	class.Namespace, class.Name = "kubehenge-system", "kubehenge-talos"
	_, kube := newReconciler(t, &fakeCloud{}, class)
	d := &ClusterDefaulter{Hooks: &Hooks{Reader: kube, Client: kube, ClassNamespace: "kubehenge-system"}}
	for backups, want := range map[string]string{
		`{"enabled":true,"target":"services"}`:                   `"secondTarget":"aws"`,
		`{"enabled":true,"target":"services","secondTarget":""}`: `"secondTarget":""`,
	} {
		c := storeClient("team-a", backups)
		if err := d.defaultSecondCopy(context.Background(), c); err != nil {
			t.Fatal(err)
		}
		got := string(c.Spec.Topology.Variables[len(c.Spec.Topology.Variables)-1].Value.Raw)
		if !strings.Contains(got, want) {
			t.Errorf("%s became %s", backups, got)
		}
		if storeOnly(nil, c) != strings.Contains(want, `""`) {
			t.Errorf("%s: wrong warning", got)
		}
	}
}

func TestEtcdSnapshotsGoElsewhereThanTheStore(t *testing.T) {
	t.Parallel()
	c := storeClient("team-a", `{"enabled":true,"target":"services"}`)
	if err := checkSharedTarget(nil, c, &EtcdSnapshots{Enabled: true, Target: "aws"}); err != nil {
		t.Error(err)
	}
}
