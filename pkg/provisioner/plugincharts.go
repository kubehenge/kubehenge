package provisioner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"gopkg.in/yaml.v3"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/plugin"
)

var releaseVersion = regexp.MustCompile(`^\d+[.]\d+[.]\d+$`)

// pluginAddon is an add-on whose pins come from an official plugin: the pins its file must carry and
// the releases they install, in the order the code installs them.
type pluginAddon struct {
	pins     []string
	releases []string
	on       func(*Addons) bool
}

const (
	certManagerKey = "certManager"
	logsPlugin     = "logs"
	lokiKey        = "loki"
	alloyKey       = "alloy"
	// fluxOperatorKey is the pins' key; the plugin and its release are named fluxOperator.
	fluxOperatorKey     = "fluxOperator"
	loadBalancerRelease = "load-balancer"
)

var pluginAddons = map[string]pluginAddon{
	headlampAddon:    {[]string{headlampAddon}, []string{headlampAddon}, func(a *Addons) bool { return a.Headlamp.Enabled }},
	certManagerAddon: {[]string{certManagerKey}, []string{certManagerAddon}, (*Addons).certManager},
	kyvernoAddon:     {[]string{"kyverno", "kyvernoPolicies"}, []string{kyvernoAddon, kyvernoPolicies}, func(a *Addons) bool { return a.PodSecurity.kyvernoOn() }},
	monitoringAddon:  {[]string{monitoringAddon}, []string{monitoringAddon}, func(a *Addons) bool { return a.Monitoring.Enabled }},
	logsPlugin:       {[]string{lokiKey, alloyKey}, []string{lokiRelease, alloyRelease, alloyNodeRelease}, (*Addons).logsOn},
	veleroRelease:    {[]string{veleroRelease}, []string{veleroRelease}, func(a *Addons) bool { return a.Backups.Enabled }},
	argoCD:           {[]string{argoCD}, []string{argoCD}, func(a *Addons) bool { return a.GitOps.Enabled && a.GitOps.engine() == argoCD }},
	istioAddon:       {[]string{istioAddon, "istioBase", "istioCNI", "istioZtunnel"}, []string{istioBase, istiod, istioCNI, istioZtunnel}, func(a *Addons) bool { return a.Istio.Enabled }},
	rancherAddon:     {[]string{rancherAddon}, []string{rancherAddon}, func(a *Addons) bool { return a.Rancher.Install }},
	metalLB:          {[]string{metalLB}, []string{loadBalancerRelease}, func(a *Addons) bool { return a.LoadBalancer.Enabled && a.LoadBalancer.implementation() == metalLB }},
	fluxOperator:     {[]string{fluxOperatorKey}, []string{fluxOperator}, func(a *Addons) bool { return a.GitOps.Enabled && a.GitOps.engine() == flux }},
}

// PluginNames lists the official plugins without their prefix, which are also their file names.
func PluginNames() []string { return slices.Sorted(maps.Keys(pluginAddons)) }

// PluginPins are the pins of one version of an official plugin.
type PluginPins struct {
	Name    string                `yaml:"name"`
	Pins    map[string]plugin.Pin `yaml:"pins"`
	Version string                `yaml:"version"`
	Trial   bool                  `yaml:"trial"`
}

func PinnedPlugin(raw []byte, name string) (PluginPins, error) {
	file, faults := plugin.Check(raw, plugin.Official)
	if len(faults) > 0 {
		return PluginPins{}, errors.New(faults[0].String())
	}
	pins := PluginPins{Name: name, Pins: file.Pins}
	return pins, pins.Apply(&Charts{})
}

func BundledPlugin(dir, name string) (PluginPins, error) {
	raw, err := os.ReadFile(filepath.Join(dir, name+".yaml")) //nolint:gosec // the chart's own directory of plugin files
	if err != nil {
		return PluginPins{}, fmt.Errorf("reading the plugin file: %w", err)
	}
	return PinnedPlugin(raw, name)
}

// Apply puts the plugin's charts and images in their places.
func (p PluginPins) Apply(charts *Charts) error {
	for _, key := range pluginAddons[p.Name].pins {
		pin, ok := p.Pins[key]
		if !ok {
			return fmt.Errorf("it has no pins.%s", key)
		}
		chart, err := ParseChart(pin.Repository + "/" + pin.Chart + ":" + pin.Version)
		if err != nil {
			return fmt.Errorf("pins.%s: %w", key, err)
		}
		chart.Values, chart.PluginVersion, chart.Trial = pin.Values, p.Version, p.Trial
		to, images := charts.slot(key, &pin)
		*to = chart
		for _, i := range images {
			if *i.to, err = ParseImage(i.ref); err != nil {
				return fmt.Errorf("pins.%s: %w", key, err)
			}
		}
		if err := charts.settings(key, &pin); err != nil {
			return fmt.Errorf("pins.%s: %w", key, err)
		}
	}
	return nil
}

// settings checks and puts what a key pins besides charts and images.
func (c *Charts) settings(key string, pin *plugin.Pin) error {
	switch key {
	case rancherAddon:
		_, err := ParseKubernetesMinors(pin.Kubernetes)
		return err
	case fluxOperatorKey:
		if !releaseVersion.MatchString(pin.Flux) {
			return fmt.Errorf("flux %q is not MAJOR.MINOR.PATCH", pin.Flux)
		}
		c.FluxVersion = pin.Flux
	}
	return nil
}

// RancherKubernetes are the Kubernetes minor versions the pinned Rancher runs on.
func (p PluginPins) RancherKubernetes() KubernetesMinors {
	m, err := ParseKubernetesMinors(p.Pins[rancherAddon].Kubernetes)
	if err != nil {
		return KubernetesMinors{}
	}
	return m
}

// Charts are the charts the plugin pins, by their keys.
func (p PluginPins) Charts() map[string]Chart {
	var charts Charts
	out := map[string]Chart{}
	if p.Apply(&charts) != nil {
		return out
	}
	for _, key := range pluginAddons[p.Name].pins {
		pin := p.Pins[key]
		to, _ := charts.slot(key, &pin)
		out[key] = *to
	}
	return out
}

// stamp changes with the pins' content, which a release's rollout is keyed on.
func (p PluginPins) stamp() (string, error) {
	raw, err := yaml.Marshal(p)
	return string(raw), err
}

type pinnedImageTarget struct {
	ref string
	to  *Image
}

// slot says where a key's chart and images go.
func (c *Charts) slot(key string, pin *plugin.Pin) (*Chart, []pinnedImageTarget) {
	switch key {
	case headlampAddon:
		return &c.Headlamp, nil
	case certManagerKey:
		return &c.CertManager, nil
	case "kyverno":
		return &c.Kyverno, nil
	case "kyvernoPolicies":
		return &c.KyvernoPolicies, nil
	case monitoringAddon:
		return &c.Monitoring, []pinnedImageTarget{{pin.KubeRBACProxy, &c.KubeRBACProxy}}
	case lokiKey:
		return &c.Loki, []pinnedImageTarget{{pin.KubeRBACProxy, &c.LogsKubeRBACProxy}}
	case alloyKey:
		return &c.Alloy, []pinnedImageTarget{{pin.Image, &c.AlloyImage}}
	case veleroRelease:
		return &c.Velero, []pinnedImageTarget{{pin.Image, &c.VeleroImage}, {pin.Plugin, &c.VeleroPlugin}}
	case argoCD:
		return &c.ArgoCD, nil
	case istioAddon:
		return &c.Istio, nil
	case "istioBase":
		return &c.IstioBase, nil
	case "istioCNI":
		return &c.IstioCNI, nil
	case "istioZtunnel":
		return &c.IstioZtunnel, nil
	case rancherAddon:
		turtles := cmp.Or(pin.Turtles, &plugin.Turtles{})
		return &c.Rancher, []pinnedImageTarget{{turtles.Image, &c.Turtles}, {turtles.ClusterAPI, &c.TurtlesClusterAPI}}
	case metalLB:
		return &c.MetalLB, nil
	case fluxOperatorKey:
		return &c.FluxOperator, nil
	}
	return &Chart{}, nil
}

// pluginRelease is what a plugin says about one release of one cluster.
type pluginRelease struct {
	stamp   string
	version string
	waits   bool
}

func (r *Reconciler) chartsOf(ctx context.Context, cluster *clusterv1.Cluster, addons *Addons) Charts {
	charts := r.Charts
	addons.plugins, addons.pluginWaits = map[string]pluginRelease{}, nil
	if r.PluginPins == nil {
		addons.charts = charts
		return charts
	}
	for _, name := range PluginNames() {
		addon := pluginAddons[name]
		if !addon.on(addons) {
			continue
		}
		var release pluginRelease
		pins, err := r.PluginPins(ctx, cluster, name)
		if err == nil {
			err = pins.Apply(&charts)
		}
		if err == nil {
			release.stamp, err = pins.stamp()
		}
		if err != nil {
			release.waits = true
			addons.pluginWaits = append(addons.pluginWaits, chartWait(name, "the plugin "+plugin.ReservedPrefix+name+", which cannot be read: "+err.Error()))
		} else {
			release.version = pins.Version
		}
		for _, suffix := range addon.releases {
			addons.plugins[suffix] = release
		}
	}
	addons.charts = charts
	return charts
}
