package provisioner

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/yaml"
)

const (
	egressVariable   = "egressProxy"
	envKey           = "env"
	schemeHTTP       = "http"
	deploymentKind   = "Deployment"
	podTemplateKey   = "template"
	patchTargetKey   = "target"
	maxEgressNoProxy = 64
)

type EgressProxy struct {
	URL      string   `json:"url,omitempty"`
	HTTPSURL string   `json:"httpsUrl,omitempty"`
	NoProxy  []string `json:"noProxy,omitempty"`
	Disabled bool     `json:"disabled,omitempty"`
}

type Egress struct {
	URL     string
	NoProxy []string
}

type egressEnv struct {
	url      string
	httpsURL string
	noProxy  []string
}

func (e egressEnv) on() bool { return e.url != "" }

func (e egressEnv) https() string {
	if e.httpsURL != "" {
		return e.httpsURL
	}
	return e.url
}

func (e egressEnv) exceptions() string { return strings.Join(e.noProxy, ",") }

func SplitNoProxy(s string) []string {
	var out []string
	for item := range strings.SplitSeq(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func hasCredentials(address string) bool {
	u, err := url.Parse(address)
	return err != nil || u.User != nil
}

var egressAlways = []string{"localhost", loopback, loopbackIPv6, ".svc", ".cluster.local"}

const (
	loopback     = "127.0.0.1"
	loopbackIPv6 = "::1"
)

func (e Egress) resolve(cluster *clusterv1.Cluster, v *EgressProxy) (egressEnv, string) {
	address, extra, secure := v.URL, v.NoProxy, v.HTTPSURL
	switch {
	case v.Disabled:
		return egressEnv{}, ""
	case address == "" && e.URL == "":
		return egressEnv{}, ""
	case address == "" && hasCredentials(e.URL):
		return egressEnv{}, "the management side's proxy holds credentials in its address, which add-on settings and node files would show in plain text, so the add-ons and nodes go direct. Set egressProxy.url without them to use a proxy"
	case address == "":
		address, extra = e.URL, append(slices.Clone(e.NoProxy), v.NoProxy...)
	}
	exceptions := slices.Clone(cluster.Spec.ClusterNetwork.Pods.CIDRBlocks)
	exceptions = append(exceptions, cluster.Spec.ClusterNetwork.Services.CIDRBlocks...)
	exceptions = append(exceptions, egressAlways...)
	exceptions = append(exceptions, extra...)
	return egressEnv{url: address, httpsURL: secure, noProxy: unique(exceptions)}, ""
}

func (r *Reconciler) resolveEgress(ctx context.Context, cluster *clusterv1.Cluster, v *EgressProxy) egressEnv {
	env, skipped := r.Egress.resolve(cluster, v)
	if skipped != "" {
		ctrl.LoggerFrom(ctx).Info("proxy not passed on: " + skipped)
		if r.Events != nil {
			r.Events.Eventf(cluster, nil, corev1.EventTypeWarning, "ProxyNotPassedOn", "ResolveEgress", "%s", skipped)
		}
	}
	return env
}

func unique[T comparable](list []T) []T {
	seen := map[T]bool{}
	out := make([]T, 0, len(list))
	for _, item := range list {
		if !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
	}
	return out
}

// Go reads the upper-case names, and curl, which git uses, the lower-case ones.
func (e egressEnv) vars() []any {
	out := make([]any, 0, 6) //nolint:mnd // three variables in two spellings
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY"} {
		value := e.url
		switch name {
		case "HTTPS_PROXY":
			value = e.https()
		case "NO_PROXY":
			value = e.exceptions()
		}
		out = append(out,
			map[string]any{"name": name, valueKey: value},
			map[string]any{"name": strings.ToLower(name), valueKey: value},
		)
	}
	return out
}

func (e egressEnv) values() map[string]map[string]any {
	return map[string]map[string]any{
		certManagerAddon: {"http_proxy": e.url, "https_proxy": e.https(), "no_proxy": e.exceptions()},
		veleroRelease: {
			"configuration": map[string]any{"extraEnvVars": e.vars()},
			"nodeAgent":     map[string]any{"extraEnvVars": e.vars()},
		},
		argoCD:        {globalKey: map[string]any{envKey: e.vars()}},
		headlampAddon: {envKey: e.vars()},
		rancherAddon:  {"proxy": e.url, "noProxy": e.exceptions()},
	}
}

func (e egressEnv) apply(wanted []chartProxy) []chartProxy {
	if !e.on() {
		return wanted
	}
	proxied := e.values()
	out := slices.Clone(wanted)
	for i := range out {
		if v, ok := proxied[out[i].suffix]; ok {
			out[i].values = overlay(v, out[i].values)
		}
	}
	return out
}

func (e egressEnv) patchFlux(instance *unstructured.Unstructured) error {
	if !e.on() {
		return nil
	}
	patch, err := yaml.Marshal(map[string]any{
		apiVersionKey: "apps/v1",
		"kind":        deploymentKind,
		"metadata":    map[string]any{"name": "all"},
		"spec": map[string]any{podTemplateKey: map[string]any{"spec": map[string]any{
			"containers": []any{map[string]any{"name": "manager", envKey: e.vars()}},
		}}},
	})
	if err != nil {
		return fmt.Errorf("writing the proxy patch of Flux: %w", err)
	}
	patches, _, err := unstructured.NestedSlice(instance.Object, "spec", "kustomize", "patches")
	if err != nil {
		return fmt.Errorf("reading the patches of the FluxInstance: %w", err)
	}
	patches = append(patches, map[string]any{patchTargetKey: map[string]any{"kind": deploymentKind}, "patch": string(patch)})
	if err := unstructured.SetNestedSlice(instance.Object, patches, "spec", "kustomize", "patches"); err != nil {
		return fmt.Errorf("setting the patches of the FluxInstance: %w", err)
	}
	return nil
}

func checkEgress(v *EgressProxy) error {
	for _, a := range []struct{ name, address string }{{urlKey, v.URL}, {"httpsUrl", v.HTTPSURL}} {
		name, address := a.name, a.address
		if address == "" {
			continue
		}
		u, err := url.Parse(address)
		switch {
		case err != nil || (u.Scheme != schemeHTTP && u.Scheme != schemeHTTPS) || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "":
			return fmt.Errorf("%s is no http:// or https:// address with a host and no path", name)
		case u.User != nil:
			return fmt.Errorf("%s holds credentials, which add-on settings and node files would show in plain text. Give the address alone", name)
		case !proxyHost.MatchString(u.Host):
			return fmt.Errorf("%s has a host with characters other than letters, digits, dots, hyphens, a port or an IPv6 address in brackets", name)
		}
	}
	if v.HTTPSURL != "" && v.URL == "" {
		return errors.New("httpsUrl comes with url, for http:// addresses")
	}
	if v.Disabled && (v.URL != "" || v.HTTPSURL != "") {
		return errors.New("disabled and url exclude each other")
	}
	if len(v.NoProxy) > maxEgressNoProxy {
		return fmt.Errorf("noProxy lists %d entries, at most %d", len(v.NoProxy), maxEgressNoProxy)
	}
	for _, entry := range v.NoProxy {
		if !noProxyEntry.MatchString(entry) {
			return fmt.Errorf("noProxy entry %q is empty or has characters other than letters, digits and . _ * : / [ ] -", entry)
		}
	}
	return nil
}

var (
	proxyHost    = regexp.MustCompile(`^([A-Za-z0-9]([-A-Za-z0-9.]*[A-Za-z0-9])?|\[[0-9A-Fa-f:]+\])(:[0-9]{1,5})?$`)
	noProxyEntry = regexp.MustCompile(`^[A-Za-z0-9._*:/\[\]-]+$`)
)
