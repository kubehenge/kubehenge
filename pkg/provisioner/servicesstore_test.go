package provisioner

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	admissionv1 "k8s.io/api/admission/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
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

func TestClustersAreToldTheStoreIsGone(t *testing.T) {
	t.Parallel()
	holder := servicesCluster("services", "10.0.0.5", markedHost, 1)
	one := storeClient("team-a", `{"enabled":true,"target":"aws","secondTarget":"services"}`)
	class := &clusterv1.ClusterClass{}
	class.Namespace, class.Name = "kubehenge-system", one.Spec.Topology.ClassRef.Name
	rig := newServicesRig(t, holder, one, class)
	missing, err := StoreMissing(context.Background(), rig.kube, "kubehenge-system", one)
	if err != nil || missing != `second backup target "services" does not exist` {
		t.Errorf("%q, %v", missing, err)
	}
	if got := rig.r.storeHolderOf(context.Background(), holder); len(got) != 1 || got[0].NamespacedName != client.ObjectKeyFromObject(one) {
		t.Errorf("the services cluster changing wakes %v", got)
	}
}

func TestASecondTargetThatBecomesTheFirstIsDropped(t *testing.T) {
	t.Parallel()
	old, err := json.Marshal(storeClient("team-a", `{"enabled":true,"target":"services","secondTarget":"aws"}`))
	if err != nil {
		t.Fatal(err)
	}
	asked := admission.Request{Operation: admissionv1.Update, OldObject: runtime.RawExtension{Raw: old}}
	c := storeClient("team-a", `{"enabled":true,"target":"aws","secondTarget":"aws"}`)
	if err := (&ClusterDefaulter{}).defaultSecondCopy(admission.NewContextWithRequest(context.Background(), asked), c); err != nil {
		t.Fatal(err)
	}
	if got := string(c.Spec.Topology.Variables[len(c.Spec.Topology.Variables)-1].Value.Raw); strings.Contains(got, "secondTarget") {
		t.Errorf("became %s", got)
	}
}

func TestDeletingTheServicesClusterNamesWhoBacksUpOnlyThere(t *testing.T) {
	t.Parallel()
	holder := servicesCluster("services", "10.0.0.5", storeHost, 1)
	one := storeClient("team-a", `{"enabled":true,"target":"services"}`)
	two := storeClient("team-b", `{"enabled":true,"target":"services","secondTarget":"aws"}`)
	rig := newServicesRig(t, holder, one, two)
	v := &ClusterValidator{Hooks: &Hooks{Reader: rig.kube, ClassNamespace: "kubehenge-system"}}
	warnings, err := v.ValidateDelete(context.Background(), holder)
	if err != nil || len(warnings) != 1 || !strings.HasSuffix(warnings[0], "only there: team-a/web") {
		t.Errorf("%q, %v", warnings, err)
	}
}

func TestAnOutsideTargetNamedLikeTheStoreWins(t *testing.T) {
	t.Parallel()
	c := storeClient("team-a", `{"enabled":true,"target":"services"}`)
	class := &clusterv1.ClusterClass{}
	class.Annotations = map[string]string{BackupTargetsAnnotation: `[{"name":"services","bucket":"mine"}]`}
	class.Namespace, class.Name = "kubehenge-system", c.Spec.Topology.ClassRef.Name
	rig := newServicesRig(t, class)
	got, found, err := classTarget(context.Background(), rig.kube, "kubehenge-system", c, ServicesTargetName)
	if err != nil || !found || got.Bucket != "mine" {
		t.Errorf("%+v, %t, %v", got, found, err)
	}
}

func TestTheStoreGrantsOnlyTheSourcesThatAreAccepted(t *testing.T) {
	t.Parallel()
	one := storeClient("team-a", `{"enabled":true,"target":"services","readFrom":["gone","never"]}`)
	keys := &corev1.Secret{
		Namespace: "team-a", Name: BackupKeysSecretName("gone"),
		Data: map[string][]byte{BackupKeysKeyRepository: []byte("r"), BackupKeysKeySSEC: []byte(strings.Repeat("k", sseCKeyBytes))},
	}
	rig := newServicesRig(t, keys)
	config, err := rig.r.storeConfig(context.Background(), []*clusterv1.Cluster{one})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(config), "team-a.gone/") || strings.Contains(string(config), "team-a.never/") {
		t.Errorf("%s", config)
	}
}
