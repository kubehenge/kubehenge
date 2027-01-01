package templates

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

type NodeOS struct {
	Family  string `json:"family"`
	Release string `json:"release"`
	FIPS    bool   `json:"fips,omitempty"`
}

var DefaultNodeOS = NodeOS{Family: almaLinuxName, Release: "10"}

func (o NodeOS) String() string {
	if o.FIPS {
		return o.Family + "-" + o.Release + fipsSuffix
	}
	return o.Family + "-" + o.Release
}

func (o NodeOS) Base() NodeOS { return NodeOS{Family: o.Family, Release: o.Release} }

const fipsSuffix = "-fips"

func ParseNodeOS(s string) (NodeOS, error) {
	family, release, ok := strings.Cut(s, "-")
	release, fips := strings.CutSuffix(release, fipsSuffix)
	if !ok || family == "" || release == "" {
		return NodeOS{}, fmt.Errorf("node OS %q is not of the form <family>-<release>, such as %s, or %s for FIPS mode",
			s, DefaultNodeOS, NodeOS{Family: DefaultNodeOS.Family, Release: DefaultNodeOS.Release, FIPS: true})
	}
	return NodeOS{Family: family, Release: release, FIPS: fips}, nil
}

func NodeOSOf(tags []string) (NodeOS, bool) {
	req, ok := RequestOf(tags)
	return req.NodeOS, ok
}

type MAC string

const SELinux MAC = "selinux"

type BuildMode uint8

const (
	ImageMode BuildMode = iota + 1
	Transactional
)

func (m BuildMode) String() string {
	switch m {
	case ImageMode:
		return "image"
	case Transactional:
		return "transactional"
	}
	return fmt.Sprintf("BuildMode(%d)", m)
}

func BuildsOffline(d Distribution, o NodeOS) bool {
	if d == Talos {
		return true
	}
	if o.Base() == (NodeOS{}) {
		o = DefaultNodeOS
	}
	_, r, err := ReleaseOf(o.Base())
	return err == nil && r.Mode == ImageMode
}

type Release struct {
	Name       string
	Build      string
	SHA256     string
	CPUType    string
	Mode       BuildMode
	FIPS       bool
	Unreleased string
}

type Family interface {
	Name() string
	Title() string
	Releases() []Release
	MAC() MAC
	Image(ctx context.Context, s *Sources, r *Release) (Resolved, error)
	Keys(r *Release, b *Bake) []RepositoryKey
	Recipe(r *Release, b *Bake, keys map[string]string) (Recipe, error)
}

type Recipe struct {
	UserData       string
	Checks         [][]string
	Image          *NodeImageBoot
	Reboot         bool
	RebootChecks   [][]string
	Cleanup        [][]string
	DiskGiB        int
	BuilderDiskGiB int
	MemoryMiB      int
	Log            string
	BootLog        bool
	Medium         *MediumPlan
	mediumISO      string
}

type NodeImageBoot struct {
	UserData string
	Checks   [][]string
}

type RepositoryKey struct {
	Name         string
	URL          string
	Fingerprints []string
}

var Families = []Family{almaLinux{}, rocky{}, leap{}}

func FamilyOf(name string) (Family, bool) {
	i := slices.IndexFunc(Families, func(f Family) bool { return f.Name() == name })
	if i < 0 {
		return nil, false
	}
	return Families[i], true
}

func ReleaseOf(o NodeOS) (Family, Release, error) {
	f, ok := FamilyOf(o.Family)
	if !ok {
		return nil, Release{}, fmt.Errorf("unknown node OS family %q: %s", o.Family, orList(familyNames()))
	}
	i := slices.IndexFunc(f.Releases(), func(r Release) bool { return r.Name == o.Release })
	if i < 0 {
		return nil, Release{}, fmt.Errorf("%s has no release %q Kubehenge builds, only %s", f.Title(), o.Release, orList(releaseNames(f)))
	}
	return f, f.Releases()[i], nil
}

func Available(o NodeOS) (Family, Release, error) {
	f, r, err := ReleaseOf(o)
	if err != nil {
		return nil, Release{}, err
	}
	if r.Unreleased != "" {
		return nil, Release{}, fmt.Errorf("%s %s: %s", f.Title(), r.Name, r.Unreleased)
	}
	if o.FIPS && !r.FIPS {
		return nil, Release{}, fmt.Errorf("%s %s has no FIPS mode. FIPS mode is built on %s", f.Title(), r.Name, orList(FIPSNodeOSes()))
	}
	return f, r, nil
}

type NodeOSInfo struct {
	NodeOS

	Title      string `json:"title"`
	CPUType    string `json:"cpuType"`
	MAC        MAC    `json:"mac"`
	Default    bool   `json:"default,omitempty"`
	Unreleased string `json:"unreleased,omitempty"`
}

func NodeOSes() []NodeOSInfo {
	var out []NodeOSInfo
	for _, f := range Families {
		for _, r := range f.Releases() {
			o := NodeOS{Family: f.Name(), Release: r.Name}
			info := NodeOSInfo{
				NodeOS: o, Title: f.Title() + " " + r.Name, CPUType: CPUTypeOf(&r), MAC: f.MAC(),
				Default: o == DefaultNodeOS, Unreleased: r.Unreleased,
			}
			out = append(out, info)
			if r.FIPS {
				info.FIPS, info.Title, info.Default = true, info.Title+" FIPS", false
				out = append(out, info)
			}
		}
	}
	return out
}

func AvailableNodeOSes() []string {
	return nodeOSesWhere(func(NodeOS) bool { return true })
}

func FIPSNodeOSes() []string {
	return nodeOSesWhere(func(o NodeOS) bool { return o.FIPS })
}

func nodeOSesWhere(keep func(NodeOS) bool) []string {
	var out []string
	for _, o := range NodeOSes() {
		if o.Unreleased == "" && keep(o.NodeOS) {
			out = append(out, o.String())
		}
	}
	return out
}

func CPUTypeOf(r *Release) string {
	if r.CPUType != "" {
		return r.CPUType
	}
	return DefaultCPUType
}

func familyNames() []string {
	out := make([]string, len(Families))
	for i, f := range Families {
		out[i] = f.Name()
	}
	return out
}

func releaseNames(f Family) []string {
	releases := f.Releases()
	out := make([]string, len(releases))
	for i, r := range releases {
		out[i] = r.Name
	}
	return out
}

func orList(names []string) string {
	last := len(names) - 1
	if last <= 0 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:last], ", ") + " or " + names[last]
}
