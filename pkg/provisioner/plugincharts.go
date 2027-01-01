package provisioner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/plugin"
)

func PinnedChart(raw []byte, addon string) (Chart, error) {
	file, faults := plugin.Check(raw, plugin.Official)
	if len(faults) > 0 {
		return Chart{}, errors.New(faults[0].String())
	}
	pin, ok := file.Pins[addon]
	if !ok {
		return Chart{}, fmt.Errorf("it has no pins.%s", addon)
	}
	chart, err := ParseChart(pin.Repository + "/" + pin.Chart + ":" + pin.Version)
	if err != nil {
		return Chart{}, fmt.Errorf("pins.%s: %w", addon, err)
	}
	chart.Values = pin.Values
	return chart, nil
}

func BundledChart(dir, addon string) (Chart, error) {
	raw, err := os.ReadFile(filepath.Join(dir, addon+".yaml")) //nolint:gosec // the chart's own directory of plugin files
	if err != nil {
		return Chart{}, fmt.Errorf("reading the plugin file: %w", err)
	}
	return PinnedChart(raw, addon)
}

func (r *Reconciler) chartsOf(ctx context.Context, cluster *clusterv1.Cluster, addons *Addons) Charts {
	charts := r.Charts
	if r.HeadlampChart == nil || !addons.Headlamp.Enabled {
		return charts
	}
	chart, err := r.HeadlampChart(ctx, cluster)
	if err != nil {
		addons.pluginWaits = []addonWait{chartWait(headlampAddon, "the plugin "+plugin.ReservedPrefix+headlampAddon+", which cannot be read: "+err.Error())}
	} else {
		addons.headlampPin, addons.headlampVersion = fmt.Sprintf("%#v", chart), chart.PluginVersion
	}
	charts.Headlamp = chart
	return charts
}
