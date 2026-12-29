package provisioner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

type overcommitGroup struct{ Rules []map[string]any }

type overcommitSpec struct{ Groups []overcommitGroup }

// overcommitAlerts renders the pinned kube-prometheus-stack with values and returns its overcommit
// alerts by name.
func overcommitAlerts(t *testing.T, chart string, values map[string]any) map[string]map[string]any {
	t.Helper()
	raw, err := yaml.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "values.yaml")
	if err = os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	for range 3 {
		out.Reset()
		stderr.Reset()
		cmd := exec.CommandContext(context.Background(), "helm", "template", monitoringRelease, chart, //nolint:gosec // helm with the test's own arguments
			"--namespace", MonitoringNamespace, "--kube-version", "1.36.0", "--values", file)
		cmd.Stdout, cmd.Stderr = &out, &stderr
		if err = cmd.Run(); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatalf("helm template %s: %v: %s", chart, err, stderr.String())
	}
	found := map[string]map[string]any{}
	decoder := utilyaml.NewYAMLOrJSONDecoder(&out, 4096)
	for {
		var doc struct {
			Kind string
			Spec overcommitSpec
		}
		if err = decoder.Decode(&doc); errors.Is(err, io.EOF) {
			return found
		} else if err != nil {
			// Other kinds have specs of other shapes.
			continue
		}
		if doc.Kind != "PrometheusRule" {
			continue
		}
		for _, group := range doc.Spec.Groups {
			for _, rule := range group.Rules {
				name, ok := rule["alert"].(string)
				if !ok || (name != overcommitCPU && name != overcommitMemory) {
					continue
				}
				if _, twice := found[name]; twice {
					t.Errorf("%s is there twice", name)
				}
				found[name] = rule
			}
		}
	}
}

func TestMonitoringOvercommitAlertsReplaceTheCharts(t *testing.T) {
	t.Parallel()
	read := func(path string, into any) {
		t.Helper()
		raw, err := os.ReadFile(path) //nolint:gosec // the test's own paths
		if err != nil {
			t.Fatal(err)
		}
		if err = yaml.Unmarshal(raw, into); err != nil {
			t.Fatal(err)
		}
	}
	var own map[string]any
	read("../../charts/kubehenge/values.yaml", &own)
	pinned := lookup[map[string]any](t, own, "addons", "monitoring")
	// helm takes a digest only in place of the version.
	_, digest, _ := strings.Cut(lookup[string](t, pinned, "version"), "@")
	chart := lookup[string](t, pinned, "repository") + "/" + lookup[string](t, pinned, "chart") + "@" + digest

	var upstream map[string]map[string]any
	read("testdata/overcommit-upstream.yaml", &upstream)
	theirs := overcommitAlerts(t, chart, map[string]any{})
	if !reflect.DeepEqual(theirs, upstream) {
		got, _ := yaml.Marshal(theirs)
		t.Fatalf("the chart's overcommit alerts changed: compare them with overcommitValues, then update testdata/overcommit-upstream.yaml\n%s", got)
	}

	ours := overcommitAlerts(t, chart, overlay(lookup[map[string]any](t, pinned, "values"),
		monitoringValues(templates.Kubeadm, testCharts.KubeRBACProxy, &Addons{Monitoring: Monitoring{Enabled: true}})))
	for name, resource := range map[string]string{overcommitCPU: "cpu", overcommitMemory: "memory"} {
		want := theirs[name]
		want["expr"] = overcommitExpr(resource)
		if !reflect.DeepEqual(ours[name], want) {
			t.Errorf("%s renders as %v, want %v", name, ours[name], want)
		}
	}
}
