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

func headlampFrom(dir string) func(context.Context, *clusterv1.Cluster) (Chart, error) {
	return func(context.Context, *clusterv1.Cluster) (Chart, error) { return BundledChart(dir, headlampAddon) }
}

func storedProxy(t *testing.T, kube client.Client, name string) (*unstructured.Unstructured, error) {
	t.Helper()
	p := &unstructured.Unstructured{}
	p.SetGroupVersionKind(helmChartProxyGVK)
	err := kube.Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: name}, p)
	return p, err
}

func TestBundledHeadlampRendersAsItsPinInTheValuesDid(t *testing.T) {
	t.Parallel()
	var file struct {
		Pins map[string]struct {
			Repository string         `json:"repository"`
			Chart      string         `json:"chart"`
			Version    string         `json:"version"`
			Values     map[string]any `json:"values"`
		} `json:"pins"`
	}
	raw, err := yaml.YAMLToJSON(bundledFile(t))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	pin := file.Pins[headlampAddon]
	asValues, err := ParseChart(pin.Repository + "/" + pin.Chart + ":" + pin.Version)
	if err != nil {
		t.Fatal(err)
	}
	asValues.Values = pin.Values
	bundled, err := BundledChart(bundledPlugins, headlampAddon)
	if err != nil {
		t.Fatal(err)
	}
	addons := &Addons{Headlamp: Headlamp{Enabled: true}}
	for _, d := range []templates.Distribution{templates.RKE2, templates.K3s, templates.Kubeadm, templates.Talos} {
		render := func(chart Chart) []*unstructured.Unstructured {
			charts := testCharts
			charts.Headlamp = chart
			proxies, renderErr := helmChartProxies(cluster(), &charts, d, "local-lvm", CNI{}, addons)
			if renderErr != nil {
				t.Fatal(renderErr)
			}
			return proxies
		}
		if diff := cmp.Diff(render(asValues), render(bundled)); diff != "" {
			t.Errorf("%s (-values +plugin):\n%s", d, diff)
		}
	}
}

func TestTwoClustersRunTwoHeadlampVersions(t *testing.T) {
	t.Parallel()
	first := storageCluster()
	first.Spec.Topology.Variables = append(first.Spec.Topology.Variables, variableJSON(headlampAddon, headlampOn))
	second := first.DeepCopy()
	second.Name = "other"
	r, kube := newReconciler(t, &fakeCloud{}, first, second)
	r.HeadlampChart = func(_ context.Context, c *clusterv1.Cluster) (Chart, error) {
		chart := testCharts.Headlamp
		chart.Version = "1.0.0-" + c.Name
		return chart, nil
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
			r.HeadlampChart = headlampFrom(dir)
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
	w.r.HeadlampChart = func(context.Context, *clusterv1.Cluster) (Chart, error) { return chart, nil }
	w.apply()
	chart.Version = "9.9.9"
	want := []AddonChange{{Addon: "headlamp", Chart: chart.Name, From: testCharts.Headlamp.Version, To: "9.9.9"}}
	if diff := cmp.Diff(want, w.apply()); diff != "" {
		t.Errorf("held changes (-want +got):\n%s", diff)
	}
}
