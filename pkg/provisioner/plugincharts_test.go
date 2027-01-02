package provisioner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/kubehenge/kubehenge/pkg/plugin"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

const (
	bundledPlugins = "../../charts/kubehenge/plugins"
	headlampOn     = `{"enabled":true}`
)

func bundledFile(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(bundledPlugins + "/headlamp.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

type pluginPinsFunc = func(context.Context, *clusterv1.Cluster, string) (PluginPins, error)

func pluginsFrom(dir string) pluginPinsFunc {
	return func(_ context.Context, _ *clusterv1.Cluster, name string) (PluginPins, error) {
		return BundledPlugin(dir, name)
	}
}

// headlampPins is a Headlamp plugin that pins this chart.
func headlampPins(c *Chart) PluginPins {
	pin := plugin.Pin{Repository: c.Repository, Chart: c.Name, Version: c.Version + "@sha256:" + c.Digest, Values: c.Values}
	return PluginPins{Name: headlampAddon, Pins: map[string]plugin.Pin{headlampAddon: pin}}
}

func storedProxy(t *testing.T, kube client.Client, name string) (*unstructured.Unstructured, error) {
	t.Helper()
	p := &unstructured.Unstructured{}
	p.SetGroupVersionKind(helmChartProxyGVK)
	err := kube.Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: name}, p)
	return p, err
}

// pinPlaces is where each key of a bundled plugin belongs, told apart from the code under test.
func pinPlaces(c *Charts) map[string]*Chart {
	return map[string]*Chart{
		"headlamp": &c.Headlamp, "certManager": &c.CertManager, "kyverno": &c.Kyverno, "kyvernoPolicies": &c.KyvernoPolicies,
		"monitoring": &c.Monitoring, "loki": &c.Loki, "alloy": &c.Alloy,
		"velero": &c.Velero, "argocd": &c.ArgoCD, "istio": &c.Istio,
		"istioBase": &c.IstioBase, "istioCNI": &c.IstioCNI, "istioZtunnel": &c.IstioZtunnel,
		"rancher": &c.Rancher, "metallb": &c.MetalLB, "fluxOperator": &c.FluxOperator,
	}
}

func imagePlaces(c *Charts) map[string]*Image {
	return map[string]*Image{
		"monitoring.kubeRBACProxy": &c.KubeRBACProxy, "loki.kubeRBACProxy": &c.LogsKubeRBACProxy, "alloy.image": &c.AlloyImage,
		"velero.image": &c.VeleroImage, "velero.plugin": &c.VeleroPlugin,
		"rancher.turtles.image": &c.Turtles, "rancher.turtles.clusterAPI": &c.TurtlesClusterAPI,
	}
}

func asTheValuesDid(t *testing.T, name string, charts *Charts) {
	t.Helper()
	var file struct {
		Pins map[string]struct {
			Repository    string            `json:"repository"`
			Chart         string            `json:"chart"`
			Version       string            `json:"version"`
			Values        map[string]any    `json:"values"`
			KubeRBACProxy string            `json:"kubeRBACProxy"`
			Image         string            `json:"image"`
			Plugin        string            `json:"plugin"`
			Flux          string            `json:"flux"`
			Turtles       map[string]string `json:"turtles"`
		} `json:"pins"`
	}
	read, err := os.ReadFile(filepath.Join(bundledPlugins, name+".yaml")) //nolint:gosec // the chart's own plugin files
	if err != nil {
		t.Fatal(err)
	}
	raw, err := yaml.YAMLToJSON(read)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	for key := range file.Pins {
		pin := file.Pins[key]
		chart, parseErr := ParseChart(pin.Repository + "/" + pin.Chart + ":" + pin.Version)
		if parseErr != nil {
			t.Fatal(parseErr)
		}
		chart.Values = pin.Values
		to, known := pinPlaces(charts)[key]
		if !known {
			t.Fatalf("%s: no place for pins.%s", name, key)
		}
		*to = chart
		if pin.Flux != "" {
			charts.FluxVersion = pin.Flux
		}
		for field, ref := range map[string]string{
			"kubeRBACProxy": pin.KubeRBACProxy, "image": pin.Image, "plugin": pin.Plugin,
			"turtles.image": pin.Turtles["image"], "turtles.clusterAPI": pin.Turtles["clusterAPI"],
		} {
			if ref == "" {
				continue
			}
			image, imageErr := ParseImage(ref)
			at, known := imagePlaces(charts)[key+"."+field]
			if imageErr != nil || !known {
				t.Fatalf("%s: pins.%s.%s: %v, known %v", name, key, field, imageErr, known)
			}
			*at = image
		}
	}
}

func TestBundledPluginsRenderAsTheirPinsInTheValuesDid(t *testing.T) {
	t.Parallel()
	addons := &Addons{}
	for i := range footprints {
		if footprints[i].on != nil {
			footprints[i].on(addons)
		}
	}
	asValues, bundled := testCharts, testCharts
	for _, name := range PluginNames() {
		asTheValuesDid(t, name, &asValues)
		pins, err := BundledPlugin(bundledPlugins, name)
		if err != nil {
			t.Fatal(err)
		}
		if err = pins.Apply(&bundled); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []templates.Distribution{templates.RKE2, templates.K3s, templates.Kubeadm, templates.Talos} {
		render := func(charts Charts) []*unstructured.Unstructured {
			proxies, err := helmChartProxies(cluster(), &charts, d, "local-lvm", CNI{}, addons)
			if err != nil {
				t.Fatal(err)
			}
			return proxies
		}
		if diff := cmp.Diff(render(asValues), render(bundled)); diff != "" {
			t.Errorf("%s (-values +plugin):\n%s", d, diff)
		}
	}
}

func TestOneRancherPluginFileIsOneStamp(t *testing.T) {
	t.Parallel()
	read := func() (string, PluginPins) {
		pins, err := BundledPlugin(bundledPlugins, rancherAddon)
		if err != nil {
			t.Fatal(err)
		}
		stamp, err := pins.stamp()
		if err != nil {
			t.Fatal(err)
		}
		return stamp, pins
	}
	first, pins := read()
	if second, _ := read(); second != first {
		t.Errorf("one file, two stamps:\n%s\n%s", first, second)
	}
	pins.Pins[rancherAddon].Turtles.Image += "0"
	if changed, err := pins.stamp(); err != nil || changed == first {
		t.Errorf("another Turtles image keeps the stamp, %v", err)
	}
}

func TestTwoClustersRunTwoHeadlampVersions(t *testing.T) {
	t.Parallel()
	first := storageCluster()
	first.Spec.Topology.Variables = append(first.Spec.Topology.Variables, variableJSON(headlampAddon, headlampOn))
	second := first.DeepCopy()
	second.Name = "other"
	r, kube := newReconciler(t, &fakeCloud{}, first, second)
	r.PluginPins = func(_ context.Context, c *clusterv1.Cluster, _ string) (PluginPins, error) {
		chart := testCharts.Headlamp
		chart.Version = "1.0.0-" + c.Name
		return headlampPins(&chart), nil
	}
	for _, c := range []*clusterv1.Cluster{first, second} {
		if err := reconcile(t, r, c); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{first.Name, second.Name} {
		p, err := storedProxy(t, kube, name+"-headlamp")
		if err != nil {
			t.Fatal(err)
		}
		if got := chartVersion(specText(p.Object["spec"], "version")); got != "1.0.0-"+name {
			t.Errorf("%s runs %s", name, got)
		}
	}
}

func TestUnreadablePluginFileChangesNothing(t *testing.T) {
	t.Parallel()
	good := bundledFile(t)
	for name, damaged := range map[string][]byte{
		"missing":      nil,
		"empty":        {},
		"cut off":      good[:len(good)/2],
		"another pin":  []byte(strings.Replace(string(good), "  headlamp:\n", "  traefik:\n", 1)),
		"not a plugin": []byte("{"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			file := filepath.Join(dir, "headlamp.yaml")
			if err := os.WriteFile(file, good, 0o600); err != nil {
				t.Fatal(err)
			}
			c := storageCluster()
			c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, variableJSON(headlampAddon, headlampOn))
			r, kube := newReconciler(t, &fakeCloud{}, c)
			r.PluginPins = pluginsFrom(dir)
			if err := reconcile(t, r, c); err != nil {
				t.Fatal(err)
			}
			was, err := storedProxy(t, kube, "web-headlamp")
			if err != nil {
				t.Fatal(err)
			}
			breakFile(t, file, damaged)
			r.Charts.CCM.Version = "9.9.9"
			if err = reconcile(t, r, c); err != nil {
				t.Fatal(err)
			}
			got, err := storedProxy(t, kube, "web-headlamp")
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(was, got); diff != "" {
				t.Errorf("headlamp changed (-was +got):\n%s", diff)
			}
			ccm, err := storedProxy(t, kube, "web-proxmox-ccm")
			if err != nil || chartVersion(specText(ccm.Object["spec"], "version")) != "9.9.9" {
				t.Errorf("the other add-ons stopped: %v, %v", ccm.Object["spec"], err)
			}
			live := &clusterv1.Cluster{}
			if err = kube.Get(context.Background(), client.ObjectKeyFromObject(c), live); err != nil {
				t.Fatal(err)
			}
			cond := meta.FindStatusCondition(live.Status.Conditions, AddonsWaitingCondition)
			if cond == nil || !strings.Contains(cond.Message, "kubehenge.headlamp") {
				t.Errorf("the condition does not name the plugin: %+v", cond)
			}
			live.Spec.Topology.Variables[len(live.Spec.Topology.Variables)-1] = variableJSON(headlampAddon, `{"enabled":false}`)
			if err = kube.Update(context.Background(), live); err != nil {
				t.Fatal(err)
			}
			if err = reconcile(t, r, c); err != nil {
				t.Fatal(err)
			}
			if _, err = storedProxy(t, kube, "web-headlamp"); !apierrors.IsNotFound(err) {
				t.Errorf("switched off, headlamp stayed: %v", err)
			}
		})
	}
}

func breakFile(t *testing.T, file string, content []byte) {
	t.Helper()
	var err error
	if content == nil {
		err = os.Remove(file)
	} else {
		err = os.WriteFile(file, content, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestHeadlampPinChangeWaitsForTheClosedWindow(t *testing.T) {
	t.Parallel()
	w := newRollout(t, outsideWindow, variableJSON("upgrades", closedWindowPolicy))
	chart := testCharts.Headlamp
	w.r.PluginPins = func(context.Context, *clusterv1.Cluster, string) (PluginPins, error) {
		return headlampPins(&chart), nil
	}
	w.apply()
	chart.Version = "9.9.9"
	want := []AddonChange{{Addon: "headlamp", Chart: chart.Name, From: testCharts.Headlamp.Version, To: "9.9.9"}}
	if diff := cmp.Diff(want, w.apply()); diff != "" {
		t.Errorf("held changes (-want +got):\n%s", diff)
	}
}
