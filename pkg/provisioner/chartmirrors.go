package provisioner

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"
)

type ChartMirrors map[string]string

func ParseChartMirrors(pairs []string) (ChartMirrors, error) {
	mirrors := ChartMirrors{}
	for _, pair := range pairs {
		host, address, ok := strings.Cut(pair, "=")
		if !ok || host == "" {
			return nil, fmt.Errorf("%q is not <host>=<address>", pair)
		}
		if _, dup := mirrors[host]; dup {
			return nil, fmt.Errorf("%s has two mirrors", host)
		}
		u, err := url.Parse(address)
		if err != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(address, "/") || u.User != nil {
			return nil, fmt.Errorf("the mirror of %s is no oci://, https:// or http:// address with a host, without a trailing slash, credentials, query or fragment", host)
		}
		if u.Scheme != "oci" && u.Scheme != schemeHTTPS && u.Scheme != schemeHTTP {
			return nil, fmt.Errorf("the mirror of %s is no oci://, https:// or http:// address", host)
		}
		mirrors[host] = address
	}
	return mirrors, nil
}

func isOCI(address string) bool { return strings.HasPrefix(address, "oci://") }

func (m ChartMirrors) Repository(repository string) string {
	u, err := url.Parse(repository)
	if err != nil {
		return repository
	}
	mirror, ok := m[u.Host]
	if !ok {
		return repository
	}
	return mirror + u.Path
}

func chartHosts(charts []Chart) map[string]bool {
	kinds := map[string]bool{}
	for i := range charts {
		if u, err := url.Parse(charts[i].Repository); err == nil && u.Host != "" {
			kinds[u.Host] = isOCI(charts[i].Repository)
		}
	}
	return kinds
}

// Unused warns about mirrors of hosts no pinned chart comes from, which only a plugin can use.
func (m ChartMirrors) Unused(charts []Chart) string {
	kinds := chartHosts(charts)
	unused := slices.DeleteFunc(slices.Sorted(maps.Keys(m)), func(host string) bool {
		_, used := kinds[host]
		return used
	})
	if len(unused) == 0 {
		return ""
	}
	return fmt.Sprintf("no pinned chart comes from %s: its mirror serves plugins only", strings.Join(unused, ", "))
}

func (m ChartMirrors) Check(charts []Chart) error {
	kinds := chartHosts(charts)
	var problems []string
	for _, host := range slices.Sorted(maps.Keys(m)) {
		oci, used := kinds[host]
		if used && oci != isOCI(m[host]) {
			kind := "an http(s):// address, as it serves a chart repository"
			if oci {
				kind = "an oci:// address, as it serves OCI charts"
			}
			problems = append(problems, fmt.Sprintf("the mirror of %s has to be %s", host, kind))
		}
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

func (c *Charts) Pinned() []Chart {
	return []Chart{
		c.CCM, c.CSI, c.SnapshotController, c.Cilium, c.Calico, c.Headlamp, c.CertManager,
		c.Rancher, c.Monitoring, c.Loki, c.Alloy, c.Velero, c.Kyverno, c.KyvernoPolicies,
		c.Istio, c.IstioBase, c.IstioCNI, c.IstioZtunnel, c.Traefik, c.MetalLB, c.KubeVip,
		c.KubeVipCloudProvider, c.ArgoCD, c.FluxOperator,
	}
}

func (c Chart) String() string {
	return c.Repository + "/" + c.Name + ":" + c.Version + "@sha256:" + c.Digest
}

func ChartsInValues(raw []byte) (map[string]Chart, error) {
	var values struct {
		Addons map[string]struct {
			Repository string `json:"repository"`
			Chart      string `json:"chart"`
			Version    string `json:"version"`
		} `json:"addons"`
	}
	if err := yaml.Unmarshal(raw, &values); err != nil {
		return nil, fmt.Errorf("reading the values: %w", err)
	}
	charts := map[string]Chart{}
	for key, a := range values.Addons {
		if a.Repository == "" || a.Chart == "" || a.Version == "" {
			continue
		}
		chart, err := ParseChart(a.Repository + "/" + a.Chart + ":" + a.Version)
		if err != nil {
			return nil, fmt.Errorf("addons.%s: %w", key, err)
		}
		charts[key] = chart
	}
	if len(charts) == 0 {
		return nil, errors.New("the values pin no chart under addons. Pass the values of Kubehenge's chart")
	}
	return charts, nil
}
