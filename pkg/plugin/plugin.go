// Package plugin is the plugin file and the plugin index: their formats, checks and signatures.
package plugin

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/kubehenge/kubehenge/pkg/release"
	"github.com/kubehenge/kubehenge/pkg/signature"
)

const (
	APIVersion = "kubehenge.dev/v1beta1"
	fileKind   = "PluginFile"
	// ReservedPrefix starts the names of official plugins.
	ReservedPrefix = "kubehenge."
	// SecretKeyword marks a setting that names a stored credential.
	SecretKeyword = "x-kubehenge-secret" //nolint:gosec // a schema keyword, not a credential
	schemeHTTPS   = "https"
)

type Publisher string

const (
	Official Publisher = "official"
	Outside  Publisher = "outside"
)

type File struct {
	APIVersion  string         `yaml:"apiVersion"`
	Kind        string         `yaml:"kind"`
	Name        string         `yaml:"name"`
	Version     string         `yaml:"version"`
	Requires    string         `yaml:"requires"`
	Title       string         `yaml:"title"`
	Description string         `yaml:"description"`
	Homepage    string         `yaml:"homepage"`
	License     string         `yaml:"license"`
	Addon       *Addon         `yaml:"addon"`
	Pins        map[string]Pin `yaml:"pins"`
	Provider    *Provider      `yaml:"provider"`
}

type Addon struct {
	Charts    []Chart        `yaml:"charts"`
	Resources Resources      `yaml:"resources"`
	Settings  map[string]any `yaml:"settings"`
	Slot      string         `yaml:"slot"`
	Open      *Open          `yaml:"open"`
}

type Chart struct {
	Release    string         `yaml:"release"`
	Namespace  string         `yaml:"namespace"`
	Repository string         `yaml:"repository"`
	Chart      string         `yaml:"chart"`
	Version    string         `yaml:"version"`
	Values     map[string]any `yaml:"values"`
}

type Resources struct {
	Memory string `yaml:"memory"`
	CPU    string `yaml:"cpu"`
}

type Open struct {
	Service string `yaml:"service"`
	Port    int    `yaml:"port"`
}

type Pin struct {
	Repository    string         `yaml:"repository"`
	Chart         string         `yaml:"chart"`
	Version       string         `yaml:"version"`
	Values        map[string]any `yaml:"values"`
	Image         string         `yaml:"image"`
	Images        []string       `yaml:"images"`
	Plugin        string         `yaml:"plugin"`
	KubeRBACProxy string         `yaml:"kubeRBACProxy"`
	Kubernetes    string         `yaml:"kubernetes"`
	Turtles       *Turtles       `yaml:"turtles"`
	Flux          string         `yaml:"flux"`
}

type Turtles struct {
	Image      string `yaml:"image"`
	ClusterAPI string `yaml:"clusterAPI"`
}

type Provider struct {
	Versions  map[string]string      `yaml:"versions"`
	Images    map[string]string      `yaml:"images"`
	Manifests map[string]string      `yaml:"manifests"`
	Releases  map[string]ReleasePins `yaml:"releases"`
}

type ReleasePins struct {
	File          string `yaml:"file"`
	Script        string `yaml:"script"`
	Imager        string `yaml:"imager"`
	InstallerBase string `yaml:"installerBase"`
	Extensions    string `yaml:"extensions"`
	GuestAgent    string `yaml:"guestAgent"`
}

type Fault struct{ Field, Message string }

func (f Fault) String() string {
	if f.Field == "" {
		return f.Message
	}
	return f.Field + ": " + f.Message
}

var (
	pluginName  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?\.[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	label       = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	requires    = regexp.MustCompile(`^>=(\S+)( <(\S+))?$`)
	chartPin    = regexp.MustCompile(`^v?\d+(\.\d+){0,2}([-+][0-9A-Za-z.+_-]*)?@sha256:[0-9a-f]{64}$`)
	imagePin    = regexp.MustCompile(`^[^@\s]+@sha256:[0-9a-f]{64}$`)
	hexDigest   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	digest      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	manifest    = regexp.MustCompile(`^[^/]+/[^/]+/releases/download/[^/]+/[^/]+\.yaml$`)
	checksummed = regexp.MustCompile(`^v1\.\d+\.\d+\+(rke2r|k3s)\d+$`)
	talos       = regexp.MustCompile(`^v1\.\d+\.\d+$`)
)

const (
	maxName    = 63
	maxRelease = 53
	maxPort    = 65535
	maxFaults  = 100
	// A publisher's signature covers this too, so it never passes for one of a release index.
	signedAs = "kubehenge.dev/plugin\n"
)

var reservedReleases = strings.Fields("alloy alloy-node argocd calico cert-manager cilium cni flux-operator headlamp istio-base " +
	"istio-cni istiod kube-prometheus-stack kube-vip kube-vip-cloud-provider kyverno " +
	"kyverno-policies load-balancer loki metallb proxmox-ccm proxmox-cloud-controller-manager " +
	"proxmox-csi proxmox-csi-plugin rancher snapshot-class snapshot-controller traefik velero " +
	"ztunnel")

var reservedNamespaces = strings.Fields("argocd calico-system cert-manager flux-system headlamp istio-node istio-system kyverno logging " +
	"logging-node metallb-system monitoring node-exporter tigera-operator velero")

var reservedNamespacePrefixes = strings.Fields("cattle- kube- kubehenge-")

var (
	pinKeys = strings.Fields("headlamp rancher monitoring loki alloy velero kyverno kyvernoPolicies istio istioBase istioCNI " +
		"istioZtunnel certManager cloudControllerManager csiPlugin snapshotController cilium calico " +
		"traefik metallb kubeVip kubeVipCloudProvider argocd fluxOperator")
	versionKeys = strings.Fields("talos kubernetes cluster_api capmox rke2 k3s ipam_in_cluster helm_addon talos_bootstrap " +
		"talos_control_plane")
	imageKeys = strings.Fields("CoreProvider/cluster-api BootstrapProvider/kubeadm BootstrapProvider/rke2 BootstrapProvider/k3s " +
		"BootstrapProvider/talos ControlPlaneProvider/kubeadm ControlPlaneProvider/rke2 " +
		"ControlPlaneProvider/k3s ControlPlaneProvider/talos InfrastructureProvider/proxmox " +
		"IPAMProvider/in-cluster AddonProvider/helm")
)

var ErrSignature = errors.New("the signature is not one by the publisher's key")

// Sign signs a plugin file or a plugin index.
func Sign(raw []byte, key ed25519.PrivateKey) string {
	return signature.Sign(append([]byte(signedAs), raw...), key)
}

func verified(raw []byte, signatures string, keys []ed25519.PublicKey) bool {
	return signature.Verify(append([]byte(signedAs), raw...), signatures, keys)
}

func Read(raw []byte, signatures string, keys []ed25519.PublicKey, from Publisher) (*File, error) {
	if !verified(raw, signatures, keys) {
		return nil, ErrSignature
	}
	f, faults := Check(raw, from)
	if len(faults) > 0 {
		return nil, joined("plugin file", faults)
	}
	return f, nil
}

func joined(what string, faults []Fault) error {
	all := make([]string, len(faults))
	for i, f := range faults {
		all[i] = f.String()
	}
	return fmt.Errorf("%s: %s", what, strings.Join(all, "; "))
}

type faults []Fault

func (l *faults) addf(field, format string, args ...any) {
	*l = append(*l, Fault{field, fmt.Sprintf(format, args...)})
}

func Check(raw []byte, from Publisher) (*File, []Fault) {
	var f File
	if found := decode(raw, fileKind, &f); len(found) > 0 {
		return nil, found
	}
	var l faults
	l.header(&f, from)
	sections := 0
	if f.Addon != nil {
		sections++
		l.addon(f.Addon)
	}
	if f.Pins != nil {
		sections++
		l.official("pins", from)
		l.pins(f.Pins)
	}
	if f.Provider != nil {
		sections++
		l.official("provider", from)
		l.provider(f.Provider)
	}
	if sections != 1 {
		l.addf("", "the file needs exactly one of addon, pins and provider")
	}
	return &f, l
}

func (l *faults) official(section string, from Publisher) {
	if from != Official {
		l.addf(section, "only official plugins may have this section")
	}
}

func isVersion(s string) bool {
	v, err := release.ParseVersion(s)
	return err == nil && v.String() == s
}

func isRange(s string) bool {
	m := requires.FindStringSubmatch(s)
	if len(m) == 0 || !isVersion(m[1]) {
		return false
	}
	if m[3] == "" {
		return true
	}
	low, _ := release.ParseVersion(m[1])
	high, _ := release.ParseVersion(m[3])
	return isVersion(m[3]) && low.Less(high)
}

func (l *faults) header(f *File, from Publisher) {
	l.name("name", f.Name, from)
	if !isVersion(f.Version) {
		l.addf("version", "%q is not a version such as 1.2.3", f.Version)
	}
	if !isRange(f.Requires) {
		l.addf("requires", "%q is not a range of Kubehenge versions such as \">=0.9.0\" or \">=0.9.0 <0.11.0\"", f.Requires)
	}
	for _, text := range [][2]string{{"title", f.Title}, {"description", f.Description}, {"license", f.License}} {
		if strings.TrimSpace(text[1]) == "" {
			l.addf(text[0], "is missing")
		}
	}
	if u, err := url.Parse(f.Homepage); f.Homepage != "" && (err != nil || u.Scheme != schemeHTTPS || u.Host == "") {
		l.addf("homepage", "%q is not an https:// address", f.Homepage)
	}
}

func (l *faults) name(field, name string, from Publisher) {
	switch {
	case len(name) > maxName || !pluginName.MatchString(name):
		l.addf(field, "%q is not publisher.name in lowercase letters, digits and dashes, at most 63", name)
	case from != Official && strings.HasPrefix(name, ReservedPrefix):
		l.addf(field, "names starting with %s are reserved for official plugins", ReservedPrefix)
	}
}

func (l *faults) addon(a *Addon) {
	if len(a.Charts) == 0 {
		l.addf("addon.charts", "needs at least one chart")
	}
	seen := map[string]bool{}
	for i := range a.Charts {
		c := &a.Charts[i]
		at := fmt.Sprintf("addon.charts[%d]", i)
		switch {
		case len(c.Release) > maxRelease || !label.MatchString(c.Release):
			l.addf(at+".release", "%q is not a Helm release name: lowercase letters, digits and dashes, at most 53", c.Release)
		case slices.Contains(reservedReleases, c.Release):
			l.addf(at+".release", "%s is reserved for an add-on of Kubehenge's own", c.Release)
		}
		switch {
		case len(c.Namespace) > maxName || !label.MatchString(c.Namespace):
			l.addf(at+".namespace", "%q is not a namespace name: lowercase letters, digits and dashes, at most 63", c.Namespace)
		case reservedNamespace(c.Namespace):
			l.addf(at+".namespace", "%s is reserved for Kubernetes and Kubehenge", c.Namespace)
		}
		if id := c.Namespace + "/" + c.Release; seen[id] {
			l.addf(at+".release", "%s is already used in namespace %s", c.Release, c.Namespace)
		} else {
			seen[id] = true
		}
		l.chart(at, c.Repository, c.Chart, c.Version)
		l.plain(at+".values", c.Values)
	}
	for _, q := range [][2]string{{"addon.resources.memory", a.Resources.Memory}, {"addon.resources.cpu", a.Resources.CPU}} {
		if n, err := resource.ParseQuantity(q[1]); q[1] != "" && (err != nil || n.Sign() < 0) {
			l.addf(q[0], "%q is not a Kubernetes quantity such as 128Mi or 50m", q[1])
		}
	}
	if a.Settings != nil {
		if a.Settings["type"] != "object" {
			l.addf("addon.settings.type", "must be object")
		}
		l.plain("addon.settings", a.Settings)
		l.refs("addon.settings", a.Settings)
		l.secrets("addon.settings", a.Settings)
	}
	l.opening(a)
}

func (l *faults) opening(a *Addon) {
	switch {
	case a.Slot != "" && a.Slot != "dashboard":
		l.addf("addon.slot", "the only slot is dashboard, not %q", a.Slot)
	case a.Slot != "" && a.Open == nil:
		l.addf("addon.open", "a dashboard needs the service and port it opens at")
	}
	if o := a.Open; o != nil {
		if !label.MatchString(o.Service) {
			l.addf("addon.open.service", "%q is not a Service name", o.Service)
		}
		if o.Port < 1 || o.Port > maxPort {
			l.addf("addon.open.port", "%d is not a port from 1 to 65535", o.Port)
		}
	}
}

func reservedNamespace(namespace string) bool {
	return slices.Contains(reservedNamespaces, namespace) ||
		slices.ContainsFunc(reservedNamespacePrefixes, func(p string) bool { return strings.HasPrefix(namespace, p) })
}

func (l *faults) chart(at, repository, name, version string) {
	u, err := url.Parse(repository)
	if err != nil || u.Scheme != schemeHTTPS && u.Scheme != "oci" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		l.addf(at+".repository", "%q is not an https:// or oci:// address without credentials, query or fragment", repository)
	}
	if !label.MatchString(name) {
		l.addf(at+".chart", "%q is not a chart name: lowercase letters, digits and dashes", name)
	}
	if !chartPin.MatchString(version) {
		l.addf(at+".version", "%q is not a version with its digest: write 1.2.3@sha256: and 64 hex digits", version)
	}
}

func (l *faults) plain(at string, v map[string]any) {
	if _, err := json.Marshal(v); err != nil {
		l.addf(at, "holds a key or value that JSON cannot carry")
	}
}

// Helm and other validators fetch whatever a schema's reference names.
func (l *faults) refs(at string, v any) {
	if len(*l) >= maxFaults {
		return
	}
	at = clip(at)
	switch v := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(v)) {
			s, text := v[k].(string)
			switch {
			case text && (k == "$ref" || k == "$dynamicRef" || k == "$recursiveRef") && !strings.HasPrefix(s, "#"):
				l.addf(at+"."+k, "%q points outside this schema: only a reference starting with # is allowed", s)
			case text && k == "$schema" && !standardSchema(s):
				l.addf(at+"."+k, "%q is not a schema of json-schema.org", s)
			default:
				l.refs(at+"."+k, v[k])
			}
		}
	case []any:
		for i := range v {
			l.refs(fmt.Sprintf("%s[%d]", at, i), v[i])
		}
	}
}

// secrets walks the properties, the only places where a secret is read as one.
func (l *faults) secrets(at string, schema map[string]any) {
	at = clip(at)
	for _, k := range slices.Sorted(maps.Keys(schema)) {
		properties, ok := schema[k].(map[string]any)
		if k != "properties" || !ok {
			l.noSecrets(at+"."+k, map[string]any{k: schema[k]})
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(properties)) {
			if property, object := properties[name].(map[string]any); object {
				below := maps.Clone(property)
				delete(below, SecretKeyword)
				l.secrets(at+".properties."+name, below)
			}
		}
	}
}

func (l *faults) noSecrets(at string, v any) {
	if len(*l) >= maxFaults {
		return
	}
	at = clip(at)
	switch v := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(v)) {
			if k == SecretKeyword {
				l.addf(at, "only a setting of its own can name a stored credential, not one inside a list or a map")
				continue
			}
			l.noSecrets(at+"."+k, v[k])
		}
	case []any:
		for i := range v {
			l.noSecrets(fmt.Sprintf("%s[%d]", at, i), v[i])
		}
	}
}

func standardSchema(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Host == "json-schema.org"
}

func (l *faults) images(at string, images ...string) {
	for _, image := range images {
		if image != "" && !imagePin.MatchString(image) {
			l.addf(at, "%q has no digest: end it with @sha256: and 64 hex digits", image)
		}
	}
}

func (l *faults) pins(pins map[string]Pin) {
	if len(pins) == 0 {
		l.addf("pins", "names no add-on")
	}
	for _, key := range slices.Sorted(maps.Keys(pins)) {
		p, at := pins[key], clip("pins."+key)
		if !slices.Contains(pinKeys, key) {
			l.addf(at, "is not an add-on of Kubehenge's own")
		}
		l.chart(at, p.Repository, p.Chart, p.Version)
		l.plain(at+".values", p.Values)
		l.images(at+".image", p.Image)
		l.images(at+".images", p.Images...)
		l.images(at+".plugin", p.Plugin)
		l.images(at+".kubeRBACProxy", p.KubeRBACProxy)
		if t := p.Turtles; t != nil {
			l.images(at+".turtles", t.Image, t.ClusterAPI)
		}
	}
}

func (l *faults) provider(p *Provider) {
	if len(p.Versions)+len(p.Images)+len(p.Manifests)+len(p.Releases) == 0 {
		l.addf("provider", "sets nothing")
	}
	for _, k := range slices.Sorted(maps.Keys(p.Versions)) {
		if !slices.Contains(versionKeys, k) || p.Versions[k] == "" {
			l.addf("provider.versions."+k, "needs a version and one of the keys %s", strings.Join(versionKeys, ", "))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(p.Images)) {
		if !slices.Contains(imageKeys, k) || !imagePin.MatchString(p.Images[k]) {
			l.addf("provider.images."+k, "needs an image by digest and a key such as ControlPlaneProvider/rke2")
		}
	}
	for _, k := range slices.Sorted(maps.Keys(p.Manifests)) {
		if !manifest.MatchString(k) || !hexDigest.MatchString(p.Manifests[k]) {
			l.addf("provider.manifests."+k, "needs owner/repository/releases/download/version/file.yaml and its SHA-256 in hex")
		}
	}
	for _, k := range slices.Sorted(maps.Keys(p.Releases)) {
		pins := p.Releases[k]
		l.releasePins(k, &pins)
	}
}

func (l *faults) releasePins(version string, p *ReleasePins) {
	at := "provider.releases." + version
	switch {
	case checksummed.MatchString(version):
		if !hexDigest.MatchString(p.File) || !hexDigest.MatchString(p.Script) || *p != (ReleasePins{File: p.File, Script: p.Script}) {
			l.addf(at, "an RKE2 or k3s release takes file and script, each a SHA-256 in hex")
		}
	case talos.MatchString(version):
		if !digest.MatchString(p.Imager) || !digest.MatchString(p.InstallerBase) || !digest.MatchString(p.Extensions) ||
			!imagePin.MatchString(p.GuestAgent) || p.File != "" || p.Script != "" {
			l.addf(at, "a Talos release takes imager, installerBase and extensions, each sha256: and its digest, and guestAgent as version@sha256:digest")
		}
	default:
		l.addf(at, "is not an RKE2, k3s or Talos release")
	}
}
