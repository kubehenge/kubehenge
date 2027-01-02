package provisioner

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kubehenge/kubehenge/pkg/plugin"
)

const (
	testHeadlamp = "kubehenge.headlamp"
	pastReady    = 16 * time.Minute
	nextDay      = 25 * time.Hour
)

type indexServer struct {
	mu    sync.Mutex
	files map[string][]byte
	asked int
}

func (s *indexServer) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked++
	body, ok := s.files[req.URL.Path]
	if !ok {
		http.NotFound(w, req)
		return
	}
	_, _ = io.Copy(w, bytes.NewReader(body))
}

func (s *indexServer) set(path string, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[path] = body
}

type pluginWorld struct {
	t       *testing.T
	p       *Plugins
	kube    client.Client
	now     time.Time
	server  *indexServer
	address string
	key     ed25519.PrivateKey
	serial  int
	expires time.Time
	listed  []string
}

func pluginClusters(names ...string) []client.Object {
	var objects []client.Object
	for i, name := range names {
		c := cluster(variableJSON(headlampAddon, headlampOn))
		c.Name = name
		c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, variableJSON("storage", `"local-lvm"`))
		c.Status.Conditions = []metav1.Condition{{Type: clusterv1.ClusterControlPlaneAvailableCondition, Status: metav1.ConditionTrue}}
		objects = append(objects, c)
		for n := range i + 1 {
			objects = append(objects, &clusterv1.Machine{
				Name: fmt.Sprintf("%s-%d", name, n), Namespace: c.Namespace, Labels: map[string]string{clusterv1.ClusterNameLabel: name},
			})
		}
	}
	return objects
}

func pluginKube(t *testing.T, objects []client.Object) client.Client {
	t.Helper()
	scheme := testScheme(t)
	releases := helmChartProxyGVK.GroupVersion().WithKind("HelmReleaseProxy")
	for _, gvk := range []schema.GroupVersionKind{helmChartProxyGVK, releases, PluginGVK, PluginIndexGVK} {
		scheme.AddKnownTypeWithName(gvk, &unstructured.Unstructured{})
		gvk.Kind += "List"
		scheme.AddKnownTypeWithName(gvk, &unstructured.UnstructuredList{})
	}
	index := &unstructured.Unstructured{}
	index.SetGroupVersionKind(PluginIndexGVK)
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).
		WithStatusSubresource(&clusterv1.Cluster{}, PluginObject(), index).Build()
}

// newPluginWorld is a controller bundling headlamp 1.0.0, with an index of its own and these clusters.
func newPluginWorld(t *testing.T, clusters ...string) *pluginWorld {
	t.Helper()
	public, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err = os.WriteFile(filepath.Join(dir, "headlamp.yaml"), bundledFile(t), 0o600); err != nil {
		t.Fatal(err)
	}
	server := &indexServer{files: map[string][]byte{}}
	tls := httptest.NewTLSServer(server)
	t.Cleanup(tls.Close)
	w := &pluginWorld{
		t: t, kube: pluginKube(t, pluginClusters(clusters...)), now: insideWindow, server: server,
		address: tls.URL, key: key, expires: insideWindow.AddDate(1, 0, 0),
	}
	r := &Reconciler{Client: w.kube, Reader: w.kube, ClassNamespace: "kubehenge-system", Charts: testCharts, Now: func() time.Time { return w.now }}
	w.p = &Plugins{
		R: r, Dir: dir, HTTP: tls.Client(), Kubehenge: "0.9.0",
		Source: PluginIndexSource{URL: tls.URL + "/index.yaml", Key: base64.StdEncoding.EncodeToString(public)},
	}
	w.pass()
	for _, name := range clusters {
		w.deploy(name, metav1.ConditionTrue)
	}
	return w
}

func pluginFileOf(t *testing.T, version string) []byte {
	t.Helper()
	return []byte(strings.Replace(string(bundledFile(t)), "\nversion: 1.0.0\n", "\nversion: "+version+"\n", 1))
}

func (w *pluginWorld) publish(versions ...string) {
	w.t.Helper()
	for _, v := range versions {
		w.server.set("/"+v, pluginFileOf(w.t, v))
	}
	w.listed = versions
	w.sign()
}

// sign serves an index of the listed versions with the next serial.
func (w *pluginWorld) sign() {
	w.t.Helper()
	w.serial++
	public, ok := w.key.Public().(ed25519.PublicKey)
	if !ok {
		w.t.Fatal("not an Ed25519 key")
	}
	var ix strings.Builder
	fmt.Fprintf(&ix, "apiVersion: kubehenge.dev/v1beta1\nkind: PluginIndexFile\nserial: %d\nexpires: %s\nplugins:\n",
		w.serial, w.expires.Format(time.RFC3339))
	fmt.Fprintf(&ix, "  - name: %s\n    publisher: kubehenge\n    publicKey: %s\n    versions:\n",
		testHeadlamp, base64.StdEncoding.EncodeToString(public))
	for _, v := range w.listed {
		fmt.Fprintf(&ix, "      - {version: %s, url: %q, sha256: %s}\n", v, w.address+"/"+v, sha256Of(pluginFileOf(w.t, v)))
	}
	w.server.set("/index.yaml", []byte(ix.String()))
	w.server.set("/index.yaml.sig", []byte(plugin.Sign([]byte(ix.String()), w.key)))
}

func (w *pluginWorld) pass() {
	w.t.Helper()
	if err := w.p.Pass(context.Background()); err != nil {
		w.t.Fatal(err)
	}
}

func (w *pluginWorld) tomorrow() {
	w.t.Helper()
	w.now = w.now.Add(nextDay)
	w.pass()
}

func (w *pluginWorld) cluster(name string) *clusterv1.Cluster {
	w.t.Helper()
	c := &clusterv1.Cluster{}
	if err := w.kube.Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: name}, c); err != nil {
		w.t.Fatal(err)
	}
	return c
}

func (w *pluginWorld) chart(name string) string {
	w.t.Helper()
	return w.pins(name).Version
}

func (w *pluginWorld) pins(name string) PluginPins {
	w.t.Helper()
	pins, err := w.p.Pins(context.Background(), w.cluster(name), headlampAddon)
	if err != nil {
		w.t.Fatal(err)
	}
	return pins
}

// deploy writes the cluster's release as the controller and the add-on provider would.
func (w *pluginWorld) deploy(name string, ready metav1.ConditionStatus) {
	w.t.Helper()
	version := w.chart(name)
	proxy := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"version": version}}}
	proxy.SetGroupVersionKind(helmChartProxyGVK)
	proxy.SetName(name + "-headlamp")
	proxy.SetNamespace("team-a")
	proxy.SetAnnotations(map[string]string{pluginVersionAnnotation: version})
	release := proxy.DeepCopy()
	release.SetGroupVersionKind(helmChartProxyGVK.GroupVersion().WithKind("HelmReleaseProxy"))
	release.SetName(name + "-headlamp-release")
	release.SetLabels(map[string]string{clusterv1.ClusterNameLabel: name})
	release.SetOwnerReferences([]metav1.OwnerReference{{Kind: helmChartProxyGVK.Kind, Name: proxy.GetName()}})
	release.Object["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": string(ready), "message": "the pod does not start"}}}
	for _, o := range []*unstructured.Unstructured{proxy, release} {
		have := o.DeepCopy()
		err := w.kube.Get(context.Background(), client.ObjectKeyFromObject(o), have)
		switch {
		case apierrors.IsNotFound(err):
			err = w.kube.Create(context.Background(), o)
		case err == nil:
			o.SetResourceVersion(have.GetResourceVersion())
			err = w.kube.Update(context.Background(), o)
		}
		if err != nil {
			w.t.Fatal(err)
		}
	}
}

// try deploys the version on trial to the cluster and has the controller look at it.
func (w *pluginWorld) try(name string, ready metav1.ConditionStatus) {
	w.t.Helper()
	w.deploy(name, ready)
	w.pass()
}

func (w *pluginWorld) object() *Plugin {
	w.t.Helper()
	p, err := ReadPlugin(context.Background(), w.kube, "kubehenge-system", testHeadlamp)
	if err != nil {
		w.t.Fatal(err)
	}
	return p
}

func (w *pluginWorld) status() PluginStatus { return w.object().Status }

func (w *pluginWorld) edit(edit func(*Plugin)) {
	w.t.Helper()
	p := w.object()
	edit(p)
	p.Metadata.Generation++
	if err := SavePlugin(context.Background(), w.kube, p); err != nil {
		w.t.Fatal(err)
	}
	w.pass()
}

func (w *pluginWorld) expect(charts map[string]string) {
	w.t.Helper()
	for name, want := range charts {
		if got := w.chart(name); got != want {
			w.t.Errorf("%s runs %s, want %s: %+v", name, got, want, w.status())
		}
	}
}

func TestNewerPluginVersionStartsOnOneClusterAndThenTheOthers(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "small", "large")
	w.publish("1.0.1")
	w.tomorrow()
	if s := w.status(); s.Candidate != "1.0.1" || s.FirstCluster != "team-a/small" {
		t.Fatalf("the fewest nodes go first: %+v", s)
	}
	w.expect(map[string]string{"small": "1.0.1", "large": "1.0.0"})
	w.try("small", metav1.ConditionTrue)
	w.expect(map[string]string{"small": "1.0.1", "large": "1.0.1"})
	w.try("large", metav1.ConditionTrue)
	if s := w.status(); s.Version != "1.0.1" || s.Previous != "1.0.0" || s.Step != "" {
		t.Errorf("after the roll-out: %+v", s)
	}
}

func TestSpecOrderChoosesTheFirstCluster(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "small", "large")
	w.edit(func(p *Plugin) { p.Spec.Order = []string{"large"} })
	w.publish("1.0.1")
	w.tomorrow()
	w.expect(map[string]string{"small": "1.0.0", "large": "1.0.1"})
}

func TestBrokenPluginVersionStopsAtTheFirstClusterAndRollsBack(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "small", "large")
	w.publish("1.0.1")
	w.tomorrow()
	w.try("small", metav1.ConditionFalse)
	w.now = w.now.Add(pastReady)
	restarted := *w.p
	w.p = &restarted
	w.pass()
	s := w.status()
	if s.Step != PluginStepHeld || len(s.Held) != 1 || s.Held[0].Cluster != "team-a/small" || s.Held[0].Reason != "the pod does not start" {
		t.Fatalf("not stopped after a restart: %+v", s)
	}
	w.expect(map[string]string{"large": "1.0.0"})
	w.edit(func(p *Plugin) { p.Spec.Version = "1.0.0" })
	w.expect(map[string]string{"small": "1.0.0", "large": "1.0.0"})
	w.edit(func(p *Plugin) { p.Spec.Version = "" })
	w.expect(map[string]string{"small": "1.0.0", "large": "1.0.0"})
	w.publish("1.0.1", "1.0.2")
	w.tomorrow()
	if s := w.status(); s.Candidate != "1.0.2" || s.Step != PluginStepFirst {
		t.Errorf("a higher version starts afresh: %+v", s)
	}
}

func TestRetryTriesAStoppedVersionAgain(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "web")
	w.publish("1.0.1")
	w.tomorrow()
	w.try("web", metav1.ConditionFalse)
	w.now = w.now.Add(pastReady)
	w.pass()
	w.edit(func(p *Plugin) { p.Metadata.Annotations = map[string]string{PluginTryAnnotation: "1.0.1"} })
	if p := w.object(); len(p.Status.Held) != 0 || p.Metadata.Annotations[PluginTryAnnotation] != "" {
		t.Fatalf("the request stays: %+v", p)
	}
	w.try("web", metav1.ConditionTrue)
	if s := w.status(); s.Version != "1.0.1" {
		t.Errorf("not taken: %+v", s)
	}
}

func TestAFirstClusterThatCannotTakeItHandsOver(t *testing.T) {
	t.Parallel()
	for name, stuck := range map[string]func(*pluginWorld, *clusterv1.Cluster){
		"paused": func(w *pluginWorld, c *clusterv1.Cluster) {
			c.Spec.Paused = new(true)
			w.update(c)
		},
		"outside its window": func(w *pluginWorld, c *clusterv1.Cluster) {
			w.now = outsideWindow.AddDate(0, 0, 2)
			c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, variableJSON("upgrades", closedWindowPolicy))
			w.update(c)
		},
		"upgrading": func(w *pluginWorld, c *clusterv1.Cluster) {
			c.Status.Conditions = append(c.Status.Conditions, metav1.Condition{Type: clusterv1.ClusterRollingOutCondition, Status: metav1.ConditionTrue})
			if err := w.kube.Status().Update(context.Background(), c); err != nil {
				w.t.Fatal(err)
			}
		},
		"unreachable": func(w *pluginWorld, c *clusterv1.Cluster) {
			c.Status.Conditions = append(c.Status.Conditions, metav1.Condition{Type: clusterv1.ClusterRemoteConnectionProbeCondition, Status: metav1.ConditionFalse})
			if err := w.kube.Status().Update(context.Background(), c); err != nil {
				w.t.Fatal(err)
			}
		},
		"deleted": func(w *pluginWorld, c *clusterv1.Cluster) {
			if err := w.kube.Delete(context.Background(), c); err != nil {
				w.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newPluginWorld(t, "small", "large")
			w.publish("1.0.1")
			w.tomorrow()
			stuck(w, w.cluster("small"))
			w.pass()
			if s := w.status(); s.FirstCluster != "team-a/large" {
				t.Errorf("no other took over: %+v", s)
			}
		})
	}
}

func (w *pluginWorld) update(c *clusterv1.Cluster) {
	w.t.Helper()
	if err := w.kube.Update(context.Background(), c); err != nil {
		w.t.Fatal(err)
	}
}

func TestANewClusterDuringATrialGetsTheProvenVersion(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "small", "large")
	w.publish("1.0.1")
	w.tomorrow()
	added := pluginClusters("added")[0]
	if err := w.kube.Create(context.Background(), added); err != nil {
		t.Fatal(err)
	}
	w.pass()
	w.expect(map[string]string{"added": "1.0.0"})
}

func TestMajorVersionsAndAutomaticOffWaitForAClick(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		version   string
		automatic bool
	}{"a major version": {"2.0.0", true}, "automatic off": {"1.1.0", false}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newPluginWorld(t, "web")
			w.edit(func(p *Plugin) { p.Spec.Automatic = &tt.automatic })
			w.publish(tt.version)
			w.tomorrow()
			if s := w.status(); s.Available != tt.version || s.Candidate != "" {
				t.Fatalf("taken without a click: %+v", s)
			}
			w.edit(func(p *Plugin) { p.Metadata.Annotations = map[string]string{PluginTryAnnotation: tt.version} })
			w.expect(map[string]string{"web": tt.version})
		})
	}
}

func TestABundledHigherVersionGoesOneClusterFirst(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "small", "large")
	if err := os.WriteFile(filepath.Join(w.p.Dir, "headlamp.yaml"), pluginFileOf(t, "2.0.0"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.pass()
	w.expect(map[string]string{"small": "2.0.0", "large": "1.0.0"})
}

func TestAFreshInstallTakesTheBundledVersion(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t)
	if s := w.status(); s.Version != "1.0.0" || s.Message != "" {
		t.Errorf("fresh: %+v", s)
	}
}

func TestANamedVersionThatIsNotThereKeepsWhatRuns(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "web")
	w.edit(func(p *Plugin) { p.Spec.Version = "7.0.0" })
	w.expect(map[string]string{"web": "1.0.0"})
	if s := w.status(); !strings.Contains(s.Message, "Version 7.0.0 is not there.") {
		t.Errorf("not said: %q", s.Message)
	}
}

func TestAPluginDeletedByHandComesBackAndKeepsWhatRuns(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "web")
	w.publish("1.0.1")
	w.tomorrow()
	w.try("web", metav1.ConditionTrue)
	obj, err := w.object().unstructured()
	if err != nil {
		t.Fatal(err)
	}
	if err = w.kube.Delete(context.Background(), obj); err != nil {
		t.Fatal(err)
	}
	w.pass()
	w.pass()
	if p := w.object(); p.Spec.Version != "" || p.Status.Version != "1.0.1" {
		t.Errorf("after coming back: %+v", p)
	}
	w.expect(map[string]string{"web": "1.0.1"})
}

func TestNoPluginFaultRemovesARelease(t *testing.T) {
	t.Parallel()
	for name, fault := range map[string]func(*pluginWorld){
		"the index vanishes": func(w *pluginWorld) {
			delete(w.server.files, "/index.yaml")
			w.tomorrow()
		},
		"the version is withdrawn": func(w *pluginWorld) {
			w.publish()
			w.tomorrow()
		},
		"the stored files are gone": func(w *pluginWorld) {
			w.deleteStored()
			w.pass()
		},
		"the stored files are damaged": func(w *pluginWorld) {
			w.damageStored()
			w.pass()
		},
		"the object is deleted": func(w *pluginWorld) {
			if err := w.kube.Delete(context.Background(), pluginNamed(testHeadlamp)); err != nil {
				w.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newPluginWorld(t, "web")
			w.publish("1.0.1")
			w.tomorrow()
			w.try("web", metav1.ConditionTrue)
			r, kube := newReconciler(t, &fakeCloud{}, w.cluster("web"))
			r.PluginPins = w.p.Pins
			reconcileCluster := func() {
				if err := reconcile(t, r, w.cluster("web")); err != nil {
					t.Fatal(err)
				}
			}
			reconcileCluster()
			fault(w)
			reconcileCluster()
			got, err := storedProxy(t, kube, "web-headlamp")
			if err != nil || got.GetAnnotations()[pluginVersionAnnotation] != "1.0.1" {
				t.Fatalf("the release: %v, %v", got.GetAnnotations(), err)
			}
			off := w.cluster("web")
			live := off.DeepCopy()
			if err = kube.Get(context.Background(), client.ObjectKeyFromObject(off), live); err != nil {
				t.Fatal(err)
			}
			live.Spec.Topology.Variables[0] = variableJSON(headlampAddon, `{"enabled":false}`)
			if err = kube.Update(context.Background(), live); err != nil {
				t.Fatal(err)
			}
			if err = reconcile(t, r, live); err != nil {
				t.Fatal(err)
			}
			if _, err = storedProxy(t, kube, "web-headlamp"); !apierrors.IsNotFound(err) {
				t.Errorf("switched off, headlamp stayed: %v", err)
			}
		})
	}
}

func pluginNamed(name string) *unstructured.Unstructured {
	u := PluginObject()
	u.SetNamespace("kubehenge-system")
	u.SetName(name)
	return u
}

func (w *pluginWorld) stored() []corev1.ConfigMap {
	w.t.Helper()
	list := &corev1.ConfigMapList{}
	if err := w.kube.List(context.Background(), list, client.HasLabels{pluginFileLabel}); err != nil || len(list.Items) == 0 {
		w.t.Fatalf("stored files: %v", err)
	}
	return list.Items
}

func (w *pluginWorld) deleteStored() {
	w.t.Helper()
	stored := w.stored()
	for i := range stored {
		if err := w.kube.Delete(context.Background(), &stored[i]); err != nil {
			w.t.Fatal(err)
		}
	}
}

func (w *pluginWorld) damageStored() {
	w.t.Helper()
	stored := w.stored()
	for i := range stored {
		cm := &stored[i]
		cm.Data[pluginFileKey] = cm.Data[pluginFileKey][:40]
		if err := w.kube.Update(context.Background(), cm); err != nil {
			w.t.Fatal(err)
		}
	}
}

// proxyOptions is the Helm options the add-on reconcile writes for the cluster's Headlamp.
func (w *pluginWorld) proxyOptions(name string) map[string]any {
	w.t.Helper()
	chart := w.pins(name).Charts()[headlampAddon]
	chart.Trial = w.pins(name).Trial
	proxies, err := chartProxyObjects(w.cluster(name), []chartProxy{{suffix: headlampAddon, chart: chart}}, ChartMirrors{})
	if err != nil {
		w.t.Fatal(err)
	}
	options, _, err := unstructured.NestedMap(proxies[0].Object, "spec", "options")
	if err != nil {
		w.t.Fatal(err)
	}
	return options
}

func TestACrashLoopingVersionIsHeldAndTheOtherClustersKeepTheirs(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "small", "large")
	w.publish("1.0.1")
	w.tomorrow()
	if o := w.proxyOptions("small"); o["wait"] == nil || o["timeout"] != "5m0s" {
		t.Errorf("Helm does not wait for the pods of the version on trial: %v", o)
	}
	if o := w.proxyOptions("large"); o["wait"] != nil {
		t.Errorf("the other clusters change: %v", o)
	}
	w.try("small", metav1.ConditionFalse)
	w.now = w.now.Add(pastReady)
	w.pass()
	if s := w.status(); s.Step != PluginStepHeld || s.Version != "1.0.0" {
		t.Errorf("not held: %+v", s)
	}
	w.expect(map[string]string{"large": "1.0.0"})
}

func TestACandidateWithdrawnInItsTrialGoesBack(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "small", "large")
	w.publish("1.0.1")
	w.tomorrow()
	w.try("small", metav1.ConditionFalse)
	w.publish()
	w.tomorrow()
	if s := w.status(); s.Candidate != "" || s.Step != "" {
		t.Errorf("the trial goes on: %+v", s)
	}
	w.expect(map[string]string{"small": "1.0.0", "large": "1.0.0"})
}

func TestAWithdrawnVersionThatRunsStays(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "web")
	w.publish("1.0.1")
	w.tomorrow()
	w.try("web", metav1.ConditionTrue)
	w.publish()
	w.tomorrow()
	w.expect(map[string]string{"web": "1.0.1"})
}

func TestASkippedIndexEntryIsNotAWithdrawal(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "web")
	w.publish("1.0.1")
	w.tomorrow()
	w.try("web", metav1.ConditionTrue)
	w.sign()
	ix := bytes.Replace(w.server.files["/index.yaml"], []byte("publicKey: "), []byte("publicKey: x"), 1)
	w.server.set("/index.yaml", ix)
	w.server.set("/index.yaml.sig", []byte(plugin.Sign(ix, w.key)))
	w.tomorrow()
	if s := w.status(); s.Unusable != "The index entry of version 1.0.1 cannot be read." || strings.Contains(s.Message, "withdrawn") {
		t.Errorf("unusable %q, message %q", s.Unusable, s.Message)
	}
	w.expect(map[string]string{"web": "1.0.1"})
}

func TestTheFileOfAVersionAClusterRunsStays(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "small", "large")
	for i, version := range []string{"1.0.1", "1.0.2", "1.0.3"} {
		w.publish(version)
		w.tomorrow()
		w.try("small", metav1.ConditionTrue)
		if i == 0 {
			w.deploy("large", metav1.ConditionTrue)
		}
	}
	pins, err := w.p.Running(context.Background(), w.cluster("large"), headlampAddon)
	if err != nil || pins.Version != "1.0.1" || w.status().Version != "1.0.3" {
		t.Errorf("large runs %q, proven %q: %v", pins.Version, w.status().Version, err)
	}
}

func TestRancherHoldsUpgradesByTheVersionThatRuns(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "web")
	ctx := context.Background()
	raw, err := os.ReadFile(filepath.Join(bundledPlugins, "rancher.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	const name = "kubehenge.rancher"
	running := strings.Replace(string(raw), "kubernetes: 34-36", "kubernetes: 34-35", 1)
	next := strings.NewReplacer("\nversion: 1.0.0\n", "\nversion: 1.1.0\n", "kubernetes: 34-36", "kubernetes: 35-36").Replace(string(raw))
	if err = os.WriteFile(filepath.Join(w.p.Dir, "rancher.yaml"), []byte(next), 0o600); err != nil { //nolint:gosec // a test's own directory
		t.Fatal(err)
	}
	stored := pluginConfigMapName(name, "1.0.0", sha256Of([]byte(running)))
	if err = w.p.keep(ctx, stored, map[string]string{pluginFileLabel: name}, map[string]string{pluginFileKey: running}); err != nil {
		t.Fatal(err)
	}
	obj, err := w.p.create(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	obj.Status.Version = "1.1.0"
	u, err := obj.unstructured()
	if err != nil {
		t.Fatal(err)
	}
	if err = w.kube.Status().Update(ctx, u); err != nil {
		t.Fatal(err)
	}
	web := w.cluster("web")
	web.Spec.Topology.Variables = append(web.Spec.Topology.Variables, variableJSON(rancherAddon, `{"install":true}`))
	proxy := &unstructured.Unstructured{}
	proxy.SetGroupVersionKind(helmChartProxyGVK)
	proxy.SetName("web-rancher")
	proxy.SetNamespace("team-a")
	proxy.SetAnnotations(map[string]string{pluginVersionAnnotation: "1.0.0"})
	if err = w.kube.Create(ctx, proxy); err != nil {
		t.Fatal(err)
	}
	hold := RancherRange(func(ctx context.Context, c *clusterv1.Cluster) KubernetesMinors {
		pins, failed := w.p.Running(ctx, c, rancherAddon)
		if failed != nil {
			t.Fatal(failed)
		}
		return pins.RancherKubernetes()
	})
	for version, want := range map[string]string{"1.0.0": UpgradeHeldRancherKubernetes, "1.1.0": ""} {
		proxy.SetAnnotations(map[string]string{pluginVersionAnnotation: version})
		if err = w.kube.Update(ctx, proxy); err != nil {
			t.Fatal(err)
		}
		if reason, _, err := hold.hold(ctx, w.kube, w.p.R.ClassNamespace, web, "v1.36.0"); err != nil || reason != want {
			t.Errorf("Rancher plugin %s runs: held %q, want %q, %v", version, reason, want, err)
		}
	}
}

func TestAStoredFileWithoutAnIndexIsNeverTakenUp(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "web")
	raw := pluginFileOf(t, "1.0.9")
	name := pluginConfigMapName(testHeadlamp, "1.0.9", sha256Of(raw))
	if err := w.p.keep(context.Background(), name, map[string]string{pluginFileLabel: testHeadlamp}, map[string]string{pluginFileKey: string(raw)}); err != nil {
		t.Fatal(err)
	}
	w.pass()
	if s := w.status(); s.Candidate != "" || s.Available != "" {
		t.Errorf("an unsigned file is taken up: %+v", s)
	}
}

func TestAPluginIndexTooLargeToStoreIsSaid(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "web")
	w.publish("1.0.1")
	ix := w.server.files["/index.yaml"]
	ix = append(ix, "#"+strings.Repeat("x", pluginMaxBytes-len(ix)-100)+"\n"...)
	w.server.set("/index.yaml", ix)
	w.server.set("/index.yaml.sig", []byte(plugin.Sign(ix, w.key)))
	w.tomorrow()
	if s := w.status(); s.Candidate != "" || !strings.Contains(s.Look, "more than a ConfigMap holds") {
		t.Errorf("status %+v", s)
	}
}

func TestAClockSetBackDoesNotStopTheLook(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "web")
	w.publish()
	w.tomorrow()
	w.publish("1.0.1")
	w.now = w.now.Add(-2 * nextDay)
	w.pass()
	if s := w.status(); s.Candidate != "1.0.1" {
		t.Errorf("not read: %+v", s)
	}
}

func TestPluginIndexFaultsKeepWhatRuns(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		fault func(*pluginWorld)
		says  string
	}{
		"a wrong signature": {func(w *pluginWorld) {
			w.publish("1.0.1")
			_, other, _ := ed25519.GenerateKey(nil)
			w.server.set("/index.yaml.sig", []byte(plugin.Sign(w.server.files["/index.yaml"], other)))
		}, "could not be read"},
		"an older serial": {func(w *pluginWorld) {
			w.serial = -1
			w.publish("1.0.1")
		}, ""},
		"too large": {func(w *pluginWorld) {
			w.server.set("/index.yaml", make([]byte, pluginMaxBytes+1))
		}, "larger than 1 MiB"},
		"changed bytes": {func(w *pluginWorld) {
			w.publish("1.0.1")
			w.server.set("/1.0.1", append(pluginFileOf(w.t, "1.0.1"), '\n'))
		}, "not those the index names"},
		"a version that needs a newer Kubehenge": {func(w *pluginWorld) {
			w.p.Kubehenge = "0.8.0"
			w.publish("1.0.1")
		}, "needs Kubehenge"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newPluginWorld(t, "web")
			w.publish()
			w.tomorrow()
			tt.fault(w)
			w.tomorrow()
			s := w.status()
			if s.Version != "1.0.0" || s.Candidate != "" || !strings.Contains(s.Look+s.Message, tt.says) {
				t.Errorf("status %+v, want %q", s, tt.says)
			}
		})
	}
}

func TestAnExpiredPluginIndexOnlyWarns(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "web")
	w.expires = insideWindow.AddDate(0, 0, -1)
	w.publish("1.0.1")
	w.tomorrow()
	if s := w.status(); s.Candidate != "1.0.1" || !strings.Contains(s.Message, "expired") {
		t.Errorf("status %+v", s)
	}
}

func TestThePluginIndexIsReadOnceADayAndNeverWithoutAKey(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "web")
	asked := w.server.asked
	w.pass()
	if w.server.asked != asked {
		t.Error("read again within a day")
	}
	w.p.Source.Key = ""
	w.tomorrow()
	if s := w.status(); w.server.asked != asked || s.Version != "1.0.0" {
		t.Errorf("without a key: asked %d times more, %+v", w.server.asked-asked, s)
	}
}

func TestPluginDownloadsAreBounded(t *testing.T) {
	t.Parallel()
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/plain" {
			http.Redirect(w, req, "http://127.0.0.1/", http.StatusFound)
			return
		}
		http.Redirect(w, req, "/again", http.StatusFound)
	}))
	t.Cleanup(tls.Close)
	p := &Plugins{HTTP: tls.Client()}
	for path, want := range map[string]string{"/again": "redirects", "/plain": "leaves https"} {
		if _, err := p.download(context.Background(), tls.URL+path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", path, err, want)
		}
	}
}
