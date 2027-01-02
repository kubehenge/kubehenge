package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const (
	pinDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	pinValues = `addons:
  cloudControllerManager:
    repository: oci://ghcr.io/sergelogvinov/charts
    chart: proxmox-cloud-controller-manager
    version: 0.2.32@sha256:` + pinDigest + `
  rancher:
    kubernetes: 34-36
`
)

func writeValues(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(file, []byte(pinValues), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestChartsListsEveryPinnedChartToMirror(t *testing.T) {
	t.Parallel()
	out, err := run(t, "charts", writeValues(t))
	if err != nil {
		t.Fatal(err)
	}
	lines := []string{"oci://ghcr.io/sergelogvinov/charts/proxmox-cloud-controller-manager:0.2.32@sha256:" + pinDigest}
	o := &controllerOptions{pluginDir: "../../charts/kubehenge/plugins"}
	for _, name := range provisioner.PluginNames() {
		pins, err := o.bundledPlugin(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, chart := range pins.Charts() {
			lines = append(lines, chart.String())
		}
	}
	slices.Sort(lines)
	if want := strings.Join(lines, "\n") + "\n"; out != want {
		t.Errorf("charts printed\n%s\nwant\n%s", out, want)
	}
}

func TestChartsShowsWhereAMirrorServesThem(t *testing.T) {
	t.Parallel()
	out, err := run(t, "charts", writeValues(t), "--mirror", "ghcr.io=oci://registry.example.org/ghcr")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "\toci://registry.example.org/ghcr/sergelogvinov/charts/proxmox-cloud-controller-manager\n") {
		t.Errorf("the mirrored chart is not shown with its new place:\n%s", out)
	}
	for line := range strings.Lines(out) {
		if strings.Contains(line, "\t") && !strings.HasPrefix(line, "oci://ghcr.io/") {
			t.Errorf("a chart no mirror covers got a place: %s", line)
		}
	}
}

func TestChartsRefusesAMirrorOfAnotherKind(t *testing.T) {
	t.Parallel()
	_, err := run(t, "charts", writeValues(t), "--mirror", "ghcr.io=https://registry.example.org/ghcr")
	if err == nil || !strings.Contains(err.Error(), "oci://") {
		t.Errorf("an HTTP mirror of an OCI host gave %v", err)
	}
	out, err := run(t, "charts", writeValues(t), "--mirror", "unused.example.org=oci://registry.example.org/q")
	if err != nil || !strings.Contains(out, "no pinned chart comes from unused.example.org") {
		t.Errorf("a mirror of a host no chart uses gave %v:\n%s", err, out)
	}
}

func TestChartsRefusesValuesWithoutCharts(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(file, []byte("image: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "charts", file); err == nil || !strings.Contains(err.Error(), "pin no chart") {
		t.Errorf("values without charts gave %v", err)
	}
	if _, err := run(t, "charts", filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("a missing file was read")
	}
}

func TestControllerHoldsMirrorsToItsCharts(t *testing.T) {
	t.Parallel()
	ccm, err := provisioner.ParseChart("oci://ghcr.io/sergelogvinov/charts/proxmox-cloud-controller-manager:0.2.32@sha256:" + pinDigest)
	if err != nil {
		t.Fatal(err)
	}
	o := &controllerOptions{chartMirrors: []string{"unused.example.org=oci://registry.example.org/q"}, egressProxy: "http://proxy.example.org:3128", egressNoProxy: "pve.example.org, .corp.example"}
	o.r.Charts.CCM = ccm
	o.pluginDir = "../../charts/kubehenge/plugins"
	if err = o.parseMirrors(); err != nil || !strings.Contains(o.mirrorWarning, "unused.example.org") {
		t.Fatalf("a mirror of a plugin's host gave %v, warning %q", err, o.mirrorWarning)
	}
	o.chartMirrors = []string{"kubernetes-sigs.github.io=https://charts.example.org/headlamp"}
	if err = o.parseMirrors(); err != nil {
		t.Fatalf("a mirror of the bundled Headlamp chart's host gave %v", err)
	}
	o.chartMirrors = []string{"ghcr.io=oci://registry.example.org/ghcr"}
	if err = o.parseMirrors(); err != nil {
		t.Fatal(err)
	}
	if got := o.r.Charts.Mirrors.Repository(ccm.Repository); got != "oci://registry.example.org/ghcr/sergelogvinov/charts" {
		t.Errorf("the controller fetches from %s", got)
	}
	if o.r.Egress.URL != "http://proxy.example.org:3128" || strings.Join(o.r.Egress.NoProxy, "|") != "pve.example.org|.corp.example" {
		t.Errorf("the default proxy %+v", o.r.Egress)
	}
	o.pluginDir = t.TempDir()
	o.chartMirrors = []string{"kubernetes-sigs.github.io=https://charts.example.org/headlamp"}
	if err = o.parseMirrors(); err != nil || !strings.Contains(o.mirrorWarning, "cannot be read") {
		t.Errorf("an unreadable plugin file gave %v, warning %q", err, o.mirrorWarning)
	}
	o.chartMirrors = []string{"ghcr.io=https://charts.example.org/ghcr"}
	if err = o.parseMirrors(); err == nil {
		t.Error("an unreadable plugin file left the other charts' mirrors unchecked")
	}
}
