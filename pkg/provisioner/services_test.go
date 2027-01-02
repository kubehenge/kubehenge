package provisioner

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const markedHost = `{"registry":{"enabled":true,"sizeGiB":10}}`

func servicesCluster(name, endpoint, mark string, born int64) *clusterv1.Cluster {
	c := familyCluster(`{"bridge":"vmbr0","addresses":["10.0.0.10-10.0.0.20"],"prefix":24,"gateway":"10.0.0.1","dnsServers":["10.0.0.1"]}`, endpoint)
	c.Name, c.UID, c.CreationTimestamp = name, types.UID("uid-"+name), metav1.Unix(born, 0)
	c.Spec.Topology.ClassRef.Name = "kubehenge-talos"
	c.Spec.ControlPlaneEndpoint.Host = endpoint
	if mark != "" {
		c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, variableOf(ServicesHostVariable, mark))
	}
	return c
}

type servicesRig struct {
	r        *Reconciler
	kube     client.Client
	workload client.Client
	events   *events.FakeRecorder
}

func newServicesRig(t *testing.T, clusters ...client.Object) *servicesRig {
	t.Helper()
	r, kube := newReconciler(t, &fakeCloud{}, clusters...)
	rig := &servicesRig{r: r, kube: kube, workload: fake.NewClientBuilder().WithScheme(remoteScheme).Build(), events: events.NewFakeRecorder(20)}
	r.Events, r.Remotes = rig.events, &Remotes{Reader: kube, byCluster: map[string]remote{}}
	for _, o := range clusters {
		if c, ok := o.(*clusterv1.Cluster); ok {
			r.Remotes.byCluster[remoteKey(c)] = remote{client: rig.workload, until: time.Now().Add(time.Hour)}
		}
	}
	return rig
}

func (s *servicesRig) run(t *testing.T, c *clusterv1.Cluster) (*metav1.Condition, ServicesRecord) {
	t.Helper()
	got := &clusterv1.Cluster{}
	if err := s.kube.Get(context.Background(), client.ObjectKeyFromObject(c), got); err != nil {
		t.Fatal(err)
	}
	if _, err := s.r.reconcileServices(context.Background(), got, &Addons{}); err != nil {
		t.Fatal(err)
	}
	if err := s.kube.Get(context.Background(), client.ObjectKeyFromObject(c), got); err != nil {
		t.Fatal(err)
	}
	record, _, err := ReadServices(context.Background(), s.kube, "kubehenge-system")
	if err != nil {
		t.Fatal(err)
	}
	return meta.FindStatusCondition(got.Status.Conditions, ServicesCondition), record
}

func (s *servicesRig) secret(t *testing.T) *corev1.Secret {
	t.Helper()
	secret := &corev1.Secret{}
	if err := s.kube.Get(context.Background(), client.ObjectKey{Namespace: "kubehenge-system", Name: ServicesName}, secret); err != nil {
		t.Fatal(err)
	}
	return secret
}

func TestTheServicesClusterIsSetUpAndCarriesOnAfterARestart(t *testing.T) {
	t.Parallel()
	c := servicesCluster("services", "10.0.0.5", markedHost, 1)
	rig := newServicesRig(t, c)
	cond, record := rig.run(t, c)
	if cond.Reason != "SettingUp" || record.State != ServicesSettingUp || record.Registry() != "10.0.0.5:32380" {
		t.Fatalf("condition %+v, record %+v", cond, record)
	}
	password := string(rig.secret(t).Data[ServicesPasswordKey])

	deployment := &appsv1.Deployment{}
	key := client.ObjectKey{Namespace: registryNamespace, Name: registryApp}
	if err := rig.workload.Get(context.Background(), key, deployment); err != nil {
		t.Fatal(err)
	}
	deployment.Status.AvailableReplicas = 1
	if err := rig.workload.Status().Update(context.Background(), deployment); err != nil {
		t.Fatal(err)
	}
	served := &corev1.Secret{}
	if err := rig.workload.Get(context.Background(), key, served); err != nil {
		t.Fatal(err)
	}

	rig.r = &Reconciler{
		Client: rig.kube, Reader: rig.kube, ClassNamespace: "kubehenge-system", Charts: testCharts,
		Events: rig.events, Remotes: rig.r.Remotes,
	}
	cond, record = rig.run(t, c)
	if cond.Status != metav1.ConditionTrue || record.State != ServicesReady {
		t.Errorf("condition %+v, record %+v", cond, record)
	}
	again := &corev1.Secret{}
	if err := rig.workload.Get(context.Background(), key, again); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again.Data[corev1.TLSCertKey], served.Data[corev1.TLSCertKey]) || string(rig.secret(t).Data[ServicesPasswordKey]) != password {
		t.Error("the restart made a new certificate or password")
	}
	close(rig.events.Events)
	for e := range rig.events.Events {
		if strings.Contains(e, password) {
			t.Errorf("an event holds the push password: %s", e)
		}
	}
	if strings.Contains(cond.Message+record.Message, password) {
		t.Error("the status holds the push password")
	}
}

func TestARegistryThatWasReadyStaysReadyWhileItsClusterCannotBeReached(t *testing.T) {
	t.Parallel()
	c := servicesCluster("services", "10.0.0.5", markedHost, 1)
	rig := newServicesRig(t, c)
	rig.run(t, c)
	deployment := &appsv1.Deployment{}
	if err := rig.workload.Get(context.Background(), client.ObjectKey{Namespace: registryNamespace, Name: registryApp}, deployment); err != nil {
		t.Fatal(err)
	}
	deployment.Status.AvailableReplicas = 1
	if err := rig.workload.Status().Update(context.Background(), deployment); err != nil {
		t.Fatal(err)
	}
	rig.run(t, c)

	down := interceptor.NewClient(fake.NewClientBuilder().WithScheme(remoteScheme).Build(), interceptor.Funcs{
		Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return errors.New("connection refused")
		},
	})
	rig.r.Remotes.byCluster[remoteKey(c)] = remote{client: down, until: time.Now().Add(time.Hour)}
	got := &clusterv1.Cluster{}
	if err := rig.kube.Get(context.Background(), client.ObjectKeyFromObject(c), got); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.r.reconcileServices(context.Background(), got, &Addons{}); err == nil {
		t.Fatal("the unreachable cluster was not reported")
	}
	cond, record := rig.run(t, c)
	if cond.Status != metav1.ConditionTrue || record.State != ServicesReady {
		t.Errorf("condition %+v, record %+v", cond, record)
	}
}

func TestADeletedServicesClusterComesBackWithItsAddressAndCA(t *testing.T) {
	t.Parallel()
	first := servicesCluster("services", "10.0.0.5", markedHost, 1)
	rig := newServicesRig(t, first)
	_, before := rig.run(t, first)
	if err := rig.kube.Delete(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	second := servicesCluster("services", "10.0.0.5", markedHost, 2)
	if err := rig.kube.Create(context.Background(), second); err != nil {
		t.Fatal(err)
	}
	rig.r.Remotes.byCluster[remoteKey(second)] = remote{client: rig.workload, until: time.Now().Add(time.Hour)}
	_, after := rig.run(t, second)
	if after.CA != before.CA || after.Address != before.Address || after.CA == "" {
		t.Errorf("before %+v, after %+v", before, after)
	}
}

func TestOfTwoServicesClustersTheOlderWinsAndTheOtherSaysWhy(t *testing.T) {
	t.Parallel()
	older, newer := servicesCluster("b", "10.0.0.5", markedHost, 1), servicesCluster("a", "10.0.0.6", markedHost, 2)
	rig := newServicesRig(t, older, newer)
	rig.run(t, older)
	cond, record := rig.run(t, newer)
	if cond.Reason != "AnotherServicesCluster" || !strings.Contains(cond.Message, "team-a/b") || record.Cluster.Name != "b" {
		t.Errorf("condition %+v, record %+v", cond, record)
	}
}

func TestTheServicesMarkAndAddressAreChecked(t *testing.T) {
	t.Parallel()
	holder := servicesCluster("services", "10.0.0.5", markedHost, 1)
	rig := newServicesRig(t, holder)
	hooks := &Hooks{Reader: rig.kube, Client: rig.kube, ClassNamespace: "kubehenge-system"}
	ctx := context.Background()
	other := servicesCluster("other", "10.0.0.6", markedHost, 2)
	if _, err := hooks.checkServices(ctx, nil, other); err == nil || !strings.Contains(err.Error(), "there is only one") {
		t.Errorf("a second services cluster: %v", err)
	}
	smaller := servicesCluster("services", "10.0.0.5", strings.Replace(markedHost, "10", "5", 1), 1)
	if _, err := hooks.checkServices(ctx, holder, smaller); err == nil || !strings.Contains(err.Error(), "only grows") {
		t.Errorf("a smaller registry: %v", err)
	}
	if _, err := hooks.checkServices(ctx, holder, servicesCluster("services", "10.0.0.5", "", 1)); err == nil {
		t.Error("the mark was taken off a cluster")
	}
	if err := ForgetServices(ctx, rig.kube, rig.kube, "kubehenge-system", "kubehenge-system"); !errors.As(err, &ServicesInUseError{}) {
		t.Errorf("forgetting a living cluster's address: %v", err)
	}

	rig.run(t, holder)
	if err := rig.kube.Delete(ctx, holder); err != nil {
		t.Fatal(err)
	}
	taker := servicesCluster("web", "10.0.0.5", "", 3)
	if _, err := hooks.checkServices(ctx, nil, taker); err == nil || !strings.Contains(err.Error(), "services forget") {
		t.Errorf("the reserved address: %v", err)
	}
	if warning, err := hooks.checkServices(ctx, nil, other); err != nil || !strings.Contains(warning, "10.0.0.5") {
		t.Errorf("another address for the next services cluster: %q, %v", warning, err)
	}
	if err := ForgetServices(ctx, rig.kube, rig.kube, "kubehenge-system", "kubehenge-system"); err != nil {
		t.Fatal(err)
	}
	if _, err := hooks.checkServices(ctx, nil, taker); err != nil {
		t.Errorf("a forgotten address is still reserved: %v", err)
	}
}

func TestDeletingAServicesClusterSaysWhatIsLost(t *testing.T) {
	t.Parallel()
	if got := ServicesDeletionLoss(servicesCluster("services", "10.0.0.5", markedHost, 1)); !strings.Contains(got, "images are deleted") {
		t.Errorf("warning %q", got)
	}
	if got := ServicesDeletionLoss(servicesCluster("web", "10.0.0.5", "", 1)); got != "" {
		t.Errorf("an unmarked cluster warns %q", got)
	}
}

func TestTheRegistryCertificateNamesItsAuthority(t *testing.T) {
	t.Parallel()
	secret, err := newServicesSecret(client.ObjectKey{Namespace: "kubehenge-system", Name: ServicesName}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ca, err := parseNamedCA("shared services' CA", secret.Data[meshCAKey], secret.Data[servicesCAKeyKey])
	if err != nil {
		t.Fatal(err)
	}
	cert := serviceCert(&ServicesRecord{Address: "10.0.0.5", Hostname: "registry.example.org"}, registryApp)
	certPEM, _, err := ca.issue(&cert, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(certPEM)
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if len(leaf.AuthorityKeyId) == 0 || leaf.VerifyHostname("10.0.0.5") != nil || leaf.VerifyHostname("registry.example.org") != nil {
		t.Errorf("authority %x, names %v %v", leaf.AuthorityKeyId, leaf.IPAddresses, leaf.DNSNames)
	}
}

func TestTheRegistryAsksAClustersMirrorBeforeTheUpstream(t *testing.T) {
	t.Parallel()
	config, err := registryConfig([]RegistryMirror{{Registry: "docker.io", Endpoints: []string{"https://mirror.example.org/v2/hub"}}})
	if err != nil {
		t.Fatal(err)
	}
	mirror, upstream := bytes.Index(config, []byte("mirror.example.org")), bytes.Index(config, []byte("index.docker.io"))
	if mirror < 0 || upstream < mirror || !strings.Contains(string(config), `"stripPrefix":true`) {
		t.Errorf("config %s", config)
	}
}

func TestTheRegistryKeepsOwnImagesAndExpiresUnpulledOnes(t *testing.T) {
	t.Parallel()
	config, err := registryConfig([]RegistryMirror{{Registry: "docker.io", Endpoints: []string{"http://mirror.example.org"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`{"deleteUntagged":false,"repositories":["local/**"]}`,
		`"keepTags":[{"patterns":[".*"],"pulledWithin":"720h"}],"keepUntagged":{"pulledWithin":"720h"}`,
		`"stream":false,"tlsVerify":false,"urls":["http://mirror.example.org"]`,
	} {
		if !strings.Contains(string(config), want) {
			t.Errorf("no %s in %s", want, config)
		}
	}
}

func TestAFullRegistryVolumeIsRead(t *testing.T) {
	t.Parallel()
	summary := func(available string) []byte {
		return []byte(`{"pods":[{"volume":[{"availableBytes":` + available + `,"capacityBytes":100,"pvcRef":{"name":"registry","namespace":"kubehenge-services"}}]}]}`)
	}
	for available, want := range map[string]bool{"4": true, "5": false} {
		if got, err := volumeFull(summary(available), registryNamespace, registryApp); err != nil || got != want {
			t.Errorf("%s bytes free: %v, %v", available, got, err)
		}
	}
}
