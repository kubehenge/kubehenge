package appliance

import (
	"maps"
	"slices"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const maxChartCABundle = 256 * kibibyte

const moduleCABundle = "ca_bundle"

type ChartRepositories struct {
	Mirrors  map[string]string `json:"mirrors,omitempty"`
	CABundle string            `json:"caBundle,omitempty"`
}

func (c *ChartRepositories) Enabled() bool { return c != nil && len(c.Mirrors) > 0 }

func (c *ChartRepositories) pairs() []string {
	pairs := make([]string, 0, len(c.Mirrors))
	for _, host := range slices.Sorted(maps.Keys(c.Mirrors)) {
		pairs = append(pairs, host+"="+c.Mirrors[host])
	}
	return pairs
}

func (c *ChartRepositories) check(p *problems) {
	if c == nil {
		return
	}
	if _, err := provisioner.ParseChartMirrors(c.pairs()); err != nil {
		p.addf("Chart mirrors: %s", err)
	}
	if c.CABundle == "" {
		return
	}
	if len(c.Mirrors) == 0 {
		p.addf("Chart mirror certificate authority: needs a mirror")
		return
	}
	plain, err := provisioner.PlainAuthorityBundle(c.CABundle, maxChartCABundle)
	if err != nil {
		p.addf("Chart mirror certificate authority: %s", err)
		return
	}
	c.CABundle = plain
}

func moduleChartRepositories(c *ChartRepositories) map[string]any {
	if c == nil {
		return map[string]any{"mirrors": map[string]string{}, moduleCABundle: ""}
	}
	mirrors := c.Mirrors
	if mirrors == nil {
		mirrors = map[string]string{}
	}
	return map[string]any{"mirrors": mirrors, moduleCABundle: c.CABundle}
}
