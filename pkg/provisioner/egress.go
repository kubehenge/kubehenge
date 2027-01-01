package provisioner

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/yaml"
)

const (
	egressVariable   = "egressProxy"
	envKey           = "env"
	extraEnvKey      = "extraEnv"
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
	auth     *proxyAuth
}

type proxyAuth struct {
	userinfo string
	name     string
}

const (
	httpProxyVar  = "HTTP_PROXY"
	httpsProxyVar = "HTTPS_PROXY"
	noProxyVar    = "NO_PROXY"
)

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

func splitProxy(address string) (string, string) {
	u, err := url.Parse(address)
	if err != nil && strings.Contains(address, "@") {
		return "", ""
	}
	if err != nil || u.User == nil {
		return address, ""
	}
	escape := func(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }
	userinfo := escape(u.User.Username())
	if password, ok := u.User.Password(); ok {
		userinfo += ":" + escape(password)
	}
	u.User = nil
	return u.String(), userinfo
}

func withUserinfo(address, userinfo string) string {
	if userinfo == "" {
		return address
	}
	return strings.Replace(address, "://", "://"+userinfo+"@", 1)
}

const egressNamePrefix = "kubehenge-proxy-"

func nameSuffix(cluster *clusterv1.Cluster, secret string) string {
	h := hmac.New(sha256.New, []byte(cluster.UID))
	h.Write([]byte(secret))
	return hex.EncodeToString(h.Sum(nil))[:8]
}

var egressAlways = []string{"localhost", loopback, loopbackIPv6, ".svc", ".cluster.local"}

const (
	loopback     = "127.0.0.1"
	loopbackIPv6 = "::1"
)

func (e Egress) resolve(cluster *clusterv1.Cluster, v *EgressProxy) egressEnv {
	address, extra, secure, userinfo := v.URL, v.NoProxy, v.HTTPSURL, ""
	switch {
	case v.Disabled:
		return egressEnv{}
	case address == "" && e.URL == "":
		return egressEnv{}
	case address == "":
		address, userinfo = splitProxy(e.URL)
		extra = append(slices.Clone(e.NoProxy), v.NoProxy...)
	}
	exceptions := slices.Clone(cluster.Spec.ClusterNetwork.Pods.CIDRBlocks)
	exceptions = append(exceptions, cluster.Spec.ClusterNetwork.Services.CIDRBlocks...)
	exceptions = append(exceptions, egressAlways...)
	exceptions = append(exceptions, extra...)
	env := egressEnv{url: address, httpsURL: secure, noProxy: unique(exceptions)}
	if userinfo != "" {
		env.auth = &proxyAuth{userinfo: userinfo, name: egressNamePrefix + nameSuffix(cluster, withUserinfo(address, userinfo))}
	}
	return env
}

func ProxyInheritors(clusters []clusterv1.Cluster, classNamespace string) int {
	n := 0
	for i := range clusters {
		set, _, err := optionalVariable[EgressProxy](&clusters[i], egressVariable)
		if err == nil && Owns(&clusters[i], classNamespace) && clusters[i].DeletionTimestamp.IsZero() && set.URL == "" && !set.Disabled {
			n++
		}
	}
	return n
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

func (e egressEnv) vars() []any {
	out := make([]any, 0, 6) //nolint:mnd // three variables in two spellings
	for _, name := range []string{httpProxyVar, httpsProxyVar, noProxyVar} {
		value := e.url
		switch name {
		case httpsProxyVar:
			value = e.https()
		case noProxyVar:
			value = e.exceptions()
		}
		for _, spelling := range []string{name, strings.ToLower(name)} {
			env := map[string]any{"name": spelling, valueKey: value}
			if e.auth != nil && name != noProxyVar {
				env = map[string]any{"name": spelling, "valueFrom": map[string]any{"secretKeyRef": map[string]any{
					"name": e.auth.name, "key": name,
				}}}
			}
			out = append(out, env)
		}
	}
	return out
}

func (e egressEnv) values() map[string]map[string]any {
	certManager := map[string]any{"http_proxy": e.url, "https_proxy": e.https(), "no_proxy": e.exceptions()}
	rancher := map[string]any{"proxy": e.url, "noProxy": e.exceptions()}
	if e.auth != nil {
		certManager = map[string]any{extraEnvKey: e.vars()}
		rancher = map[string]any{extraEnvKey: e.vars()}
	}
	return map[string]map[string]any{
		certManagerAddon: certManager,
		veleroRelease: {
			"configuration": map[string]any{"extraEnvVars": e.vars()},
			"nodeAgent":     map[string]any{"extraEnvVars": e.vars()},
		},
		argoCD:        {globalKey: map[string]any{envKey: e.vars()}},
		headlampAddon: {envKey: e.vars()},
		rancherAddon:  rancher,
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
			own, hasOwn := out[i].values[extraEnvKey].([]any)
			values := overlay(v, out[i].values)
			if added, ok := v[extraEnvKey].([]any); ok && hasOwn {
				values[extraEnvKey] = append(slices.Clone(own), added...)
			}
			out[i].values = values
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
			return fmt.Errorf("%s holds credentials, which the Cluster would show in plain text. Give the address alone. A proxy with a password is set under Administration, Management cluster", name)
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
