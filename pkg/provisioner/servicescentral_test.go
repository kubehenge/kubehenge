package provisioner

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/s2"
	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

const (
	centreLine      = "local-line-"
	centreLines     = 900
	centreLineBytes = 20_000
)

func localSink(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	got := &atomic.Int64{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err == nil {
			body, err = s2.Decode(nil, body)
		}
		if err != nil {
			t.Error(err)
		}
		got.Add(int64(strings.Count(string(body), centreLine)))
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	return server.URL, got
}

// closedPort is a loopback address nothing listens on.
func closedPort(t *testing.T) string {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

func unreachableCentre(t *testing.T) (string, []byte) {
	t.Helper()
	ca, _, err := newCA("unused", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return "https://" + closedPort(t), ca
}

func answeringCentre(t *testing.T, answer func(http.ResponseWriter, <-chan struct{})) (string, []byte) {
	t.Helper()
	stop := make(chan struct{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { answer(w, stop) }))
	server.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS13}
	server.StartTLS()
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(stop) })
	return server.URL, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
}

func offeredServices(t *testing.T) (*corev1.ConfigMap, *corev1.Secret) {
	t.Helper()
	record := ServicesRecord{
		Cluster: client.ObjectKey{Namespace: "default", Name: "services"}, State: ServicesReady,
		Address: "10.0.0.5", Metrics: ServicesReady, Logs: ServicesReady,
	}
	secret, err := newServicesSecret(client.ObjectKey{Namespace: "kubehenge-system", Name: ServicesName}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return &corev1.ConfigMap{Namespace: "kubehenge-system", Name: ServicesName, Data: record.data()}, secret
}

func offeringCluster() *clusterv1.Cluster {
	c := servicesCluster("services", "10.0.0.5", markedHost, 1)
	c.Namespace = "default"
	return c
}

func sendingCluster(namespace, shared string) *clusterv1.Cluster {
	c := servicesCluster("web", "10.0.0.6", "", 2)
	c.Namespace, c.UID = namespace, types.UID(namespace)
	c.Spec.Topology.Variables = append(c.Spec.Topology.Variables,
		variableOf("monitoring", `{"enabled":true,"remoteWrite":{"url":"https://own.example.com/write"}}`), variableOf("logs", `{"enabled":true}`))
	if shared != "" {
		c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, variableOf(SharedServicesVariable, shared))
	}
	return c
}

func connected(t *testing.T, r *Reconciler, c *clusterv1.Cluster) (*Addons, *metav1.Condition) {
	t.Helper()
	addons, err := addonsOf(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.connectServices(t.Context(), c, &addons); err != nil {
		t.Fatal(err)
	}
	got := &clusterv1.Cluster{}
	if err := r.Client.Get(t.Context(), client.ObjectKeyFromObject(c), got); err != nil {
		t.Fatal(err)
	}
	return &addons, meta.FindStatusCondition(got.Status.Conditions, ServicesSending)
}

func TestAClusterSendsUnderItsOwnNameBesideItsOwnOutputs(t *testing.T) {
	t.Parallel()
	record, secret := offeredServices(t)
	first, second := sendingCluster("team-a", `{"metrics":true,"logs":true}`), sendingCluster("team-b", `{"metrics":true,"logs":true}`)
	r, _ := newReconciler(t, &fakeCloud{}, record, secret, first, second, offeringCluster())
	for _, c := range []*clusterv1.Cluster{first, second} {
		addons, condition := connected(t, r, c)
		if condition == nil || condition.Status != metav1.ConditionTrue {
			t.Fatalf("condition %+v", condition)
		}
		label := c.Namespace + ".web"
		sender := addons.Monitoring.sender
		pair, err := tls.X509KeyPair(sender.cert, sender.key)
		if err != nil || pair.Leaf.Subject.CommonName != label || !slices.Equal(pair.Leaf.Subject.Organization, []string{sendersGroup}) {
			t.Fatalf("certificate %v %+v", err, pair.Leaf)
		}
		spec := fmt.Sprint(prometheusSpec(&addons.Monitoring, &monitoringState{}))
		for _, want := range []string{"https://10.0.0.5:32382/api/v1/write", "replacement:" + label, "targetLabel:exported_cluster"} {
			if !strings.Contains(spec, want) {
				t.Errorf("Prometheus is without %s: %s", want, spec)
			}
		}
		output := addons.Logs.Outputs[len(addons.Logs.Outputs)-1]
		for _, want := range []string{`cluster = "` + label + `"`, "https://10.0.0.5:32383/loki/api/v1/push", "max_backoff_retries = 1", `max_backoff_period  = "5s"`, `remote_timeout      = "5s"`} {
			if !strings.Contains(output.alloy(), want) {
				t.Errorf("the log output is without %s: %s", want, output.alloy())
			}
		}
	}
}

func TestAClusterThatUsesNothingOrFindsNothingSendsNothing(t *testing.T) {
	t.Parallel()
	record, secret := offeredServices(t)
	unused := sendingCluster("team-a", "")
	r, _ := newReconciler(t, &fakeCloud{}, record, secret, unused)
	if addons, condition := connected(t, r, unused); addons.Monitoring.sender != nil || len(addons.Logs.Outputs) != 0 || condition != nil {
		t.Errorf("unused: %+v, condition %+v", addons, condition)
	}
	left := sendingCluster("team-b", `{"metrics":true,"logs":true}`)
	r, _ = newReconciler(t, &fakeCloud{}, left)
	if addons, condition := connected(t, r, left); addons.Monitoring.sender != nil || condition == nil || condition.Status != metav1.ConditionFalse {
		t.Errorf("no services cluster: condition %+v", condition)
	}
}

// failingReader fails every read of a ConfigMap, as the services record is one.
type failingReader struct{ client.Reader }

func (f failingReader) Get(ctx context.Context, key client.ObjectKey, o client.Object, opts ...client.GetOption) error {
	if _, ok := o.(*corev1.ConfigMap); ok {
		return errors.New("the API server is busy")
	}
	return f.Reader.Get(ctx, key, o, opts...)
}

func TestAFailedServicesLookupKeepsTheLastConnectionAndRefusesNothing(t *testing.T) {
	t.Parallel()
	record, secret := offeredServices(t)
	c := sendingCluster("team-a", `{"metrics":true,"logs":true}`)
	r, kube := newReconciler(t, &fakeCloud{}, record, secret, c, offeringCluster())
	connected(t, r, c)
	r.Reader = failingReader{kube}
	addons, condition := connected(t, r, c)
	if addons.Monitoring.sender == nil || len(addons.Logs.Outputs) != 1 || !addons.servicesUnread || condition.Status != metav1.ConditionUnknown {
		t.Errorf("after a failed read: %+v, condition %+v", addons, condition)
	}
	hooks, _ := hooksFor(t)
	hooks.Reader = failingReader{kube}
	if err := (&ClusterDefaulter{Hooks: hooks}).holdServiceMirrors(t.Context(), sendingCluster("team-b", "")); err != nil {
		t.Errorf("a creation was refused: %v", err)
	}
}

func TestClientsOfADeletedServicesClusterSayItIsGone(t *testing.T) {
	t.Parallel()
	record, secret := offeredServices(t)
	c := sendingCluster("team-a", `{"metrics":true,"logs":true}`)
	r, _ := newReconciler(t, &fakeCloud{}, record, secret, c)
	addons, condition := connected(t, r, c)
	if addons.Monitoring.sender == nil || condition.Status != metav1.ConditionFalse || !strings.Contains(condition.Message, "is gone") {
		t.Errorf("condition %+v", condition)
	}
}

func TestMetricsSwitchOffWhileTheRegistryFails(t *testing.T) {
	t.Parallel()
	c := servicesCluster("services", "10.0.0.5", markedHost, 1)
	c.Status.Conditions = []metav1.Condition{{Type: ServicesCondition, Status: metav1.ConditionTrue, Reason: "Ready", LastTransitionTime: metav1.Now()}}
	record := ServicesRecord{Cluster: client.ObjectKeyFromObject(c), State: ServicesReady, Address: "10.0.0.5", Metrics: ServicesReady}
	rig := newServicesRig(t, c, &corev1.ConfigMap{Namespace: "kubehenge-system", Name: ServicesName, Data: record.data()})
	broken := interceptor.NewClient(fake.NewClientBuilder().WithScheme(remoteScheme).Build(), interceptor.Funcs{
		Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
			return errors.New("refused")
		},
	})
	rig.r.Remotes.byCluster[remoteKey(c)] = remote{client: broken, until: time.Now().Add(time.Hour)}
	if _, err := rig.r.reconcileServices(t.Context(), c, &Addons{}); err == nil {
		t.Fatal("the registry did not fail")
	}
	got, _, err := ReadServices(t.Context(), rig.kube, "kubehenge-system")
	if err != nil || got.Metrics != "" || got.State != ServicesReady {
		t.Errorf("record %+v, %v", got, err)
	}
}

func TestANewClusterIsConnectedAndKeepsItThroughALaterWrite(t *testing.T) {
	t.Parallel()
	record, secret := offeredServices(t)
	hooks, kube := hooksFor(t)
	for _, o := range []client.Object{record, secret} {
		if err := kube.Create(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
	d := &ClusterDefaulter{Hooks: hooks}
	c := sendingCluster("team-a", "")
	if err := d.holdServiceMirrors(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if got, _, err := SharedServicesOf(c); err != nil || !got.Metrics || !got.Logs {
		t.Fatalf("a new cluster got %+v, %v", got, err)
	}
	stored, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	later := sendingCluster("team-a", "")
	update := admission.NewContextWithRequest(t.Context(), admission.Request{
		Operation: admissionv1.Update, OldObject: runtime.RawExtension{Raw: stored},
	})
	if err := d.holdServiceMirrors(update, later); err != nil {
		t.Fatal(err)
	}
	if got, _, err := SharedServicesOf(later); err != nil || !got.Metrics || !got.Logs {
		t.Errorf("a later write without the variable left %+v, %v", got, err)
	}
}

func TestTheServicesClusterTakesWhatItOffersOnceItsCertificateIsWritten(t *testing.T) {
	t.Parallel()
	record, secret := offeredServices(t)
	host := servicesCluster("services", "10.0.0.5", `{"registry":{"enabled":true},"metrics":true,"logs":true}`, 1)
	host.Namespace = "default"
	host.Spec.Topology.Variables = append(host.Spec.Topology.Variables, variableOf("monitoring", `{"enabled":true}`), variableOf("logs", `{"enabled":true}`))
	r, _ := newReconciler(t, &fakeCloud{}, record, secret, host)
	addons, _ := connected(t, r, host)
	if !addons.Monitoring.receives || !addons.Logs.receives || addons.Logs.SizeGiB != centralDiskGiB {
		t.Fatalf("add-ons %+v", addons)
	}
	values, _ := proxiesOf(t, templates.Kubeadm, addons)
	all := fmt.Sprint(values)
	for _, want := range []string{"enableRemoteWriteReceiver:true", sendersProxy, sendersRole} {
		if !strings.Contains(all, want) {
			t.Errorf("the values are without %s", want)
		}
	}
}

// The hard rule of central logs: a services cluster that is gone, slow or full holds up no local line. The
// lines are more than loki.write holds back, so that a sender which keeps retrying stops the local one too.
func TestADeadSlowOrFullCentreHoldsUpNoLocalLine(t *testing.T) {
	t.Parallel()
	binary := alloyBinary(t)
	centres := map[string]func(*testing.T) (string, []byte){
		"dead": unreachableCentre,
		"slow": func(t *testing.T) (string, []byte) {
			t.Helper()
			return answeringCentre(t, func(_ http.ResponseWriter, stop <-chan struct{}) { <-stop })
		},
		"full": func(t *testing.T) (string, []byte) {
			t.Helper()
			return answeringCentre(t, func(w http.ResponseWriter, _ <-chan struct{}) {
				http.Error(w, "no space left on device", http.StatusInternalServerError)
			})
		},
	}
	for name, centre := range centres {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			localURL, got := localSink(t)
			centreURL, ca := centre(t)
			runAlloy(t, binary, localURL, centreURL, ca)
			deadline := time.Now().Add(2 * time.Minute)
			for got.Load() < centreLines {
				if time.Now().After(deadline) {
					t.Fatalf("%d of %d lines reached the local Loki", got.Load(), centreLines)
				}
				time.Sleep(time.Second)
			}
		})
	}
}

// runAlloy ships a file of lines to the local Loki and, as the controller writes it, to the centre.
func runAlloy(t *testing.T, binary, localURL, centreURL string, ca []byte) {
	t.Helper()
	dir := t.TempDir()
	clientCA, clientKey, err := newCA("sender", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var lines strings.Builder
	for i := range centreLines {
		for _, part := range []string{centreLine, strconv.Itoa(i), strings.Repeat("x", centreLineBytes), "\n"} {
			lines.WriteString(part)
		}
	}
	sender := &sharedSender{label: "team.web", logsURL: centreURL + logsReceive}
	config := `loki.source.file "lines" {
  targets    = [{"__path__" = ` + strconv.Quote(filepath.ToSlash(filepath.Join(dir, "lines.log"))) + `}]
  forward_to = [loki.write.loki.receiver, loki.write.services.receiver]
}
loki.write "loki" {
  endpoint {
    url = ` + strconv.Quote(localURL) + `
  }
}
` + strings.ReplaceAll(sender.lokiWrite(), logOutputsPath, filepath.ToSlash(dir))
	for file, content := range map[string][]byte{
		senderCAKey: ca, senderCertKey: clientCA, senderKeyKey: clientKey,
		"lines.log": []byte(lines.String()), "config.alloy": []byte(config),
	} {
		if err := os.WriteFile(filepath.Join(dir, file), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	//nolint:gosec // the binary is the pinned alloy found on PATH, and the files are this test's own
	cmd := exec.CommandContext(t.Context(), binary, "run", "--disable-reporting", "--server.http.listen-addr="+closedPort(t),
		"--storage.path="+filepath.Join(dir, "data"), filepath.Join(dir, "config.alloy"))
	cmd.WaitDelay = time.Second
	said := &strings.Builder{}
	cmd.Stderr, cmd.Stdout = said, said
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			t.Log(said.String()[:min(said.Len(), 4000)])
		}
	})
}

func TestAFullReceiverStaysFullWhileItsDiskCannotBeRead(t *testing.T) {
	t.Parallel()
	c := offeringCluster()
	rig := newServicesRig(t, c)
	receiver := &corev1.Pod{
		Namespace: MonitoringNamespace, Name: "prometheus-0", Labels: map[string]string{appName: prometheus},
		Spec:   corev1.PodSpec{NodeName: "node", Containers: []corev1.Container{{Name: sendersProxy}}},
		Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
	}
	workload := fake.NewClientBuilder().WithScheme(remoteScheme).WithObjects(receiver).Build()
	rig.r.Remotes.byCluster[remoteKey(c)] = remote{client: workload, config: &rest.Config{Host: "http://127.0.0.1:1"}, until: time.Now().Add(time.Hour)}
	ca, _, err := rig.r.servicesSecret(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	record := &ServicesRecord{Address: "10.0.0.5", Metrics: ServicesFull}
	addons := &Addons{}
	addons.Monitoring.Enabled = true
	err = rig.r.offerCentral(t.Context(), c, record, &ServicesHost{Metrics: true}, ca, addons)
	if err == nil || record.Metrics != ServicesFull {
		t.Errorf("state %q, %v", record.Metrics, err)
	}
}
