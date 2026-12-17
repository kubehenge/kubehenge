package provisioner

import (
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/http/httpproxy"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

var internalSuffixes = []string{".local", ".lan", ".internal", ".home.arpa", ".corp", ".intranet", ".private"}

func internalHost(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.IsPrivate() || ip.IsLinkLocalUnicast()
	}
	return !strings.Contains(host, ".") || slices.ContainsFunc(internalSuffixes, func(s string) bool { return strings.HasSuffix(host, s) })
}

func MirrorsViaProxy(addresses, noProxy []string) []string {
	const proxy = "http://proxy.invalid:3128" //nolint:revive // a proxy is asked over HTTP, and the address is only a placeholder for the lookup
	proxyFor := (&httpproxy.Config{HTTPProxy: proxy, HTTPSProxy: proxy, NoProxy: strings.Join(noProxy, ",")}).ProxyFunc()
	var hosts []string
	for _, address := range addresses {
		u, err := url.Parse(address)
		if err != nil || u.Hostname() == "" || !internalHost(u.Hostname()) {
			continue
		}
		if via, err := proxyFor(u); err == nil && via != nil {
			hosts = append(hosts, u.Hostname())
		}
	}
	slices.Sort(hosts)
	return slices.Compact(hosts)
}

func MirrorProxyWarning(hosts []string) string {
	if len(hosts) == 0 {
		return ""
	}
	return fmt.Sprintf("Pulls from %s go through the proxy. Add the hosts to the proxy exceptions.", strings.Join(hosts, ", "))
}

func (h *Hooks) mirrorProxyWarnings(old, c *clusterv1.Cluster) admission.Warnings {
	changed := func(name string) bool { return old == nil || variableChanged(old, c, name) }
	if !changed(registryMirrorsVariable) && !changed(releaseMirrorVariable) && !changed(egressVariable) && !changed(networkVariable) {
		return nil
	}
	var addresses []string
	mirrors, _, _ := optionalVariable[[]RegistryMirror](c, registryMirrorsVariable)
	for _, m := range mirrors {
		addresses = append(addresses, m.Endpoints...)
	}
	if release, set, _ := ClusterReleaseMirror(c); set {
		addresses = append(addresses, release.URL)
	}
	egress, _, _ := optionalVariable[EgressProxy](c, egressVariable)
	var noProxy []string
	switch {
	case len(addresses) == 0 || egress.Disabled:
		return nil
	case egress.URL != "":
	case h.Egress.URL != "" && !hasCredentials(h.Egress.URL):
		noProxy = slices.Clone(h.Egress.NoProxy)
	default:
		return nil
	}
	noProxy = append(noProxy, egress.NoProxy...)
	subnets, _ := nodeSubnets(c)
	for _, s := range subnets {
		noProxy = append(noProxy, s.prefix.String())
	}
	if warning := MirrorProxyWarning(MirrorsViaProxy(addresses, noProxy)); warning != "" {
		return admission.Warnings{warning}
	}
	return nil
}
