// Package templates creates the Proxmox VE VM templates that clusters are cloned from.
package templates

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

type Distribution string

const (
	Talos   Distribution = "talos"
	RKE2    Distribution = "rke2"
	K3s     Distribution = "k3s"
	Kubeadm Distribution = "kubeadm"
)

const kubehengeTag = "kubehenge"

const buildingTag = "kubehenge-building"

var Distributions = []Distribution{Talos, RKE2, K3s, Kubeadm}

func DistributionNames() []string {
	names := make([]string, len(Distributions))
	for i, d := range Distributions {
		names[i] = string(d)
	}
	return names
}

// DefaultTalosVersion is the default Talos release.
// renovate: datasource=github-releases depName=siderolabs/talos
const DefaultTalosVersion = "v1.14.9"

type Request struct {
	Distribution      Distribution
	TalosVersion      string
	NodeOS            NodeOS
	KubernetesVersion string // kubeadm only
}

type Template struct {
	Name     string
	LineName string
	Tags     []string
	Image    ImageRef
	Bake     *Bake
}

type ImageRef struct {
	Kind   ImageKind
	NodeOS NodeOS
}

type ImageKind string

const (
	NodeOSImage ImageKind = "node-os"
)

type Bake struct {
	NodeOS            NodeOS
	Distribution      Distribution
	KubernetesVersion string
	TalosVersion      string
	Talos             TalosPin
	Proxy             *GuestProxy
}

var (
	versionRE = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)
	tagRE     = regexp.MustCompile(`^[a-z0-9_][a-z0-9_+.-]*$`)
)

func Plan(req *Request) (Template, error) {
	switch req.Distribution {
	case Talos:
		v := req.TalosVersion
		if v == "" {
			v = DefaultTalosVersion
		}
		if !versionRE.MatchString(v) {
			return Template{}, fmt.Errorf("the Talos version %q is not of the form v1.2.3", v)
		}
		return newTemplate("kubehenge-talos-"+v, []string{kubehengeTag, talosTagPrefix + v},
			ImageRef{Kind: NodeOSImage, NodeOS: DefaultNodeOS.Base()},
			&Bake{NodeOS: DefaultNodeOS.Base(), Distribution: Talos, TalosVersion: v})

	case RKE2, K3s:
		os, err := checkNodeOS(req.Distribution, req.NodeOS)
		if err != nil {
			return Template{}, err
		}
		return newTemplate(fmt.Sprintf("kubehenge-%s-%s", req.Distribution, os), []string{kubehengeTag, lineTag(req.Distribution, "", os)},
			ImageRef{Kind: NodeOSImage, NodeOS: os.Base()}, &Bake{NodeOS: os, Distribution: req.Distribution})

	case Kubeadm:
		os, err := checkNodeOS(req.Distribution, req.NodeOS)
		if err != nil {
			return Template{}, err
		}
		v := req.KubernetesVersion
		if !versionRE.MatchString(v) {
			return Template{}, fmt.Errorf("the Kubernetes version %q is not of the form v1.2.3", v)
		}
		return newTemplate(fmt.Sprintf("kubehenge-kubeadm-%s-%s", v, os), []string{kubehengeTag, lineTag(Kubeadm, v, os)},
			ImageRef{Kind: NodeOSImage, NodeOS: os.Base()}, &Bake{NodeOS: os, Distribution: Kubeadm, KubernetesVersion: v})
	}
	return Template{}, fmt.Errorf("unknown distribution %q: %s", req.Distribution, orList(DistributionNames()))
}

func checkNodeOS(d Distribution, o NodeOS) (NodeOS, error) {
	if o.Base() == (NodeOS{}) {
		o = NodeOS{Family: DefaultNodeOS.Family, Release: DefaultNodeOS.Release, FIPS: o.FIPS}
	}
	if o.FIPS {
		if err := FIPSDistribution(d); err != nil {
			return NodeOS{}, err
		}
	}
	if _, _, err := Available(o); err != nil {
		return NodeOS{}, err
	}
	return o, nil
}

var FIPSDistributions = []Distribution{RKE2}

func FIPSDistribution(d Distribution) error {
	if slices.Contains(FIPSDistributions, d) {
		return nil
	}
	names := make([]string, len(FIPSDistributions))
	for i, f := range FIPSDistributions {
		names[i] = f.Title()
	}
	return fmt.Errorf("%s has no FIPS mode. Choose %s for FIPS mode", d.Title(), orList(names))
}

func (d Distribution) Title() string {
	switch d {
	case RKE2:
		return "RKE2"
	case Talos:
		return "Talos"
	case K3s, Kubeadm:
	}
	return string(d)
}

func newTemplate(name string, tags []string, image ImageRef, bake *Bake) (Template, error) {
	tags = NormaliseTags(tags)
	for _, t := range tags {
		if !tagRE.MatchString(t) {
			return Template{}, fmt.Errorf("tag %q is not a valid Proxmox VE tag", t)
		}
	}
	return Template{Name: name, LineName: name, Tags: tags, Image: image, Bake: bake}, nil
}

const (
	buildTagPrefix = "build-"
	buildLayout    = "200601021504"
)

func (t *Template) Refreshed() bool {
	return t.Bake != nil && t.Bake.Distribution != Talos
}

func (t *Template) Build(at time.Time) (Template, error) {
	if !t.Refreshed() {
		return Template{}, fmt.Errorf("%s is not built again for updates", t.LineName)
	}
	if _, built := BuildOf(t.Tags); built {
		return Template{}, fmt.Errorf("%s is already a build", t.Name)
	}
	stamp := at.UTC().Format(buildLayout)
	out := *t
	out.Name = t.LineName + "-" + buildTagPrefix + stamp
	out.Tags = NormaliseTags(append(slices.Clone(t.Tags), buildTagPrefix+stamp))
	return out, nil
}

func BuildTag(at time.Time) string {
	return buildTagPrefix + at.UTC().Format(buildLayout)
}

func BuildOf(tags []string) (time.Time, bool) {
	for _, tag := range tags {
		if stamp, ok := strings.CutPrefix(tag, buildTagPrefix); ok {
			if at, err := time.Parse(buildLayout, stamp); err == nil {
				return at, true
			}
		}
	}
	return time.Time{}, false
}

func LineOf(tags []string) []string {
	return slices.DeleteFunc(slices.Clone(tags), func(tag string) bool {
		_, built := BuildOf([]string{tag})
		return built
	})
}

func LineKey(tags []string) string {
	return strings.Join(NormaliseTags(LineOf(tags)), ";")
}

func NormaliseTags(tags []string) []string {
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		if t = strings.ToLower(strings.TrimSpace(t)); t != "" {
			out = append(out, t)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

const talosTagPrefix = "talos-"

func lineTag(d Distribution, kubernetesVersion string, os NodeOS) string {
	if kubernetesVersion != "" {
		return fmt.Sprintf("%s-%s-%s", d, kubernetesVersion, os)
	}
	return fmt.Sprintf("%s-%s", d, os)
}

func ParseTags(s string) []string {
	tags := NormaliseTags(strings.FieldsFunc(s, func(r rune) bool { return r == ';' || r == ',' || r == ' ' }))
	return slices.DeleteFunc(tags, func(tag string) bool { return !isIdentityTag(tag) })
}

func isIdentityTag(tag string) bool {
	if tag == kubehengeTag {
		return true
	}
	if _, built := BuildOf([]string{tag}); built {
		return true
	}
	if v, ok := strings.CutPrefix(tag, talosTagPrefix); ok && versionRE.MatchString(v) {
		return true
	}
	_, ok := requestOfTag(tag)
	return ok
}

func RequestOf(tags []string) (Request, bool) {
	for _, tag := range tags {
		if req, ok := requestOfTag(tag); ok {
			return req, true
		}
	}
	return Request{}, false
}

func requestOfTag(tag string) (Request, bool) {
	d, rest, ok := strings.Cut(tag, "-")
	if !ok {
		return Request{}, false
	}
	req := Request{Distribution: Distribution(d)}
	if req.Distribution == Kubeadm {
		v, os, cut := strings.Cut(rest, "-")
		if !cut || !versionRE.MatchString(v) {
			return Request{}, false
		}
		req.KubernetesVersion, rest = v, os
	} else if req.Distribution != RKE2 && req.Distribution != K3s {
		return Request{}, false
	}
	o, err := ParseNodeOS(rest)
	if _, known := FamilyOf(o.Family); err != nil || !known {
		return Request{}, false
	}
	req.NodeOS = o
	return req, true
}
