package provisioner

import (
	"bufio"
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	relver "github.com/kubehenge/kubehenge/pkg/release"
	"github.com/kubehenge/kubehenge/pkg/templates"
)

//go:embed releasepins.txt
var releasePinsFile string

type ReleasePin struct {
	File, Script string
	Talos        templates.TalosPin
}

type ReleasePins map[string]ReleasePin

const talosGuestAgent = "ghcr.io/siderolabs/qemu-guest-agent:"

func (p ReleasePins) Talos() map[string]templates.TalosPin {
	out := map[string]templates.TalosPin{}
	for version, pin := range p {
		if talosRelease.holds(version) && pin.Talos != (templates.TalosPin{}) {
			out[version] = pin.Talos
		}
	}
	return out
}

func DefaultReleasePins() ReleasePins {
	pins, err := ParseReleasePins(releasePinsFile)
	if err != nil {
		panic(err)
	}
	return pins
}

func ParseReleasePins(file string) (ReleasePins, error) {
	pins := ReleasePins{}
	lines := bufio.NewScanner(strings.NewReader(file))
	for n := 1; lines.Scan(); n++ {
		line := strings.TrimSpace(lines.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line, _, _ = strings.Cut(line, " #")
		fields := strings.Fields(line)
		pin, ok := parsePin(fields)
		if !ok {
			return nil, fmt.Errorf("release pins, line %d: not an RKE2 or k3s version and two SHA-256s, nor a Talos release and its four images: %q", n, line)
		}
		if _, dup := pins[fields[0]]; dup {
			return nil, fmt.Errorf("release pins, line %d: %s twice", n, fields[0])
		}
		pins[fields[0]] = pin
	}
	return pins, nil
}

const (
	checksumPinFields = 3
	talosPinFields    = 5
)

func parsePin(fields []string) (ReleasePin, bool) {
	switch len(fields) {
	case checksumPinFields:
		if distributionReleaseOf(fields[0]) == nil || !sha256Hex.MatchString(fields[1]) || !sha256Hex.MatchString(fields[2]) {
			return ReleasePin{}, false
		}
		return ReleasePin{File: fields[1], Script: fields[2]}, true
	case talosPinFields:
		if !talosRelease.holds(fields[0]) {
			return ReleasePin{}, false
		}
		for _, d := range fields[1:4] {
			if hex, ok := strings.CutPrefix(d, "sha256:"); !ok || !sha256Hex.MatchString(hex) {
				return ReleasePin{}, false
			}
		}
		agent, err := ParseImage(talosGuestAgent + fields[4])
		if err != nil || agent.Registry != "ghcr.io" || agent.Repository != "siderolabs/qemu-guest-agent" {
			return ReleasePin{}, false
		}
		return ReleasePin{Talos: templates.TalosPin{Imager: fields[1], InstallerBase: fields[2], Extensions: fields[3], GuestAgent: fields[4]}}, true
	}
	return ReleasePin{}, false
}

func distributionReleaseOf(version string) *distributionRelease {
	for _, r := range []*distributionRelease{rke2Release, k3sRelease} {
		if r.version.MatchString(version) {
			return r
		}
	}
	return nil
}

func pinnedReleaseOf(version string) *distributionRelease {
	if r := distributionReleaseOf(version); r != nil {
		return r
	}
	if talosRelease.holds(version) {
		return talosRelease
	}
	return nil
}

var talosRelease = &distributionRelease{templates.Talos, "siderolabs/talos", regexp.MustCompile(`^v1\.\d+\.\d+$`), nil}

func (r *distributionRelease) holds(version string) bool {
	if !r.version.MatchString(version) {
		return false
	}
	if r == talosRelease {
		_, err := relver.ParseVersion(version)
		return err == nil
	}
	return true
}

func (p ReleasePins) Format(header string) string {
	var b strings.Builder
	b.WriteString(header)
	versions := slices.SortedFunc(maps.Keys(p), func(a, c string) int {
		if d := cmp.Compare(pinnedReleaseOf(a).repository, pinnedReleaseOf(c).repository); d != 0 {
			return -d
		}
		va, _ := parseKubeVersion(a)
		vc, _ := parseKubeVersion(c)
		switch {
		case va.less(vc):
			return -1
		case vc.less(va):
			return 1
		}
		return cmp.Compare(a, c)
	})
	for _, v := range versions {
		if t := p[v].Talos; talosRelease.holds(v) {
			fmt.Fprintf(&b, "%s %s %s %s %s\n", v, t.Imager, t.InstallerBase, t.Extensions, t.GuestAgent)
			continue
		}
		fmt.Fprintf(&b, "%s %s %s\n", v, p[v].File, p[v].Script)
	}
	return b.String()
}

func PinsHeader(file string) string {
	var b strings.Builder
	for line := range strings.Lines(file) {
		if !strings.HasPrefix(line, "#") {
			break
		}
		b.WriteString(line)
	}
	return b.String()
}

var errUnlisted = errors.New("unlisted")

type ReleasePinner struct {
	HTTP       *http.Client
	API, Token string
	Registry   string
	Checksums  *ReleaseChecksums
	retryWait  time.Duration
	tokens     map[string]string
}

const githubReleases = 20

func (p *ReleasePinner) Pin(ctx context.Context, pins ReleasePins) ([]string, error) {
	p.tokens = map[string]string{}
	var added []string
	for _, release := range []*distributionRelease{rke2Release, k3sRelease, talosRelease} {
		tags, err := p.tags(ctx, release)
		if err != nil {
			return added, err
		}
		minors := pinnedMinors(release, tags)
		for _, tag := range tags {
			v, ok := parseKubeVersion(tag)
			if _, pinned := pins[tag]; pinned || !ok || !release.holds(tag) || !minors[v.Minor] {
				continue
			}
			pin, captureErr := p.capture(ctx, release, tag)
			if errors.Is(captureErr, errUnlisted) {
				continue
			}
			if captureErr != nil {
				return added, captureErr
			}
			pins[tag] = pin
			added = append(added, tag)
		}
	}
	return added, nil
}

func (p *ReleasePinner) capture(ctx context.Context, release *distributionRelease, tag string) (ReleasePin, error) {
	if release != talosRelease {
		return p.Checksums.read(ctx, release, tag)
	}
	images, err := p.talosImages(ctx, tag, tag, tag, tag)
	return ReleasePin{Talos: images}, err
}

func pinnedMinors(release *distributionRelease, tags []string) map[int]bool {
	newest := -1
	for _, tag := range tags {
		if v, ok := parseKubeVersion(tag); ok && release.holds(tag) {
			newest = max(newest, v.Minor)
		}
	}
	minors := map[int]bool{}
	for m := newest - supportedMinors; newest >= 0 && m <= newest; m++ {
		minors[m] = true
	}
	return minors
}

func (p *ReleasePinner) tags(ctx context.Context, release *distributionRelease) ([]string, error) {
	var tags []string
	for page := 1; page <= githubReleases; page++ {
		url := p.API + "/repos/" + release.repository + "/releases?per_page=100&page=" + strconv.Itoa(page)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", url, err)
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		if p.Token != "" {
			req.Header.Set("Authorization", "Bearer "+p.Token)
		}
		resp, err := p.HTTP.Do(req)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", url, err)
		}
		var body []struct {
			Tag        string `json:"tag_name"`
			Draft      bool   `json:"draft"`
			Prerelease bool   `json:"prerelease"`
		}
		err = json.NewDecoder(resp.Body).Decode(&body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("%s: %s", url, resp.Status)
		}
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", url, err)
		}
		if len(body) == 0 {
			return tags, nil
		}
		for _, r := range body {
			if !r.Draft && !r.Prerelease {
				tags = append(tags, r.Tag)
			}
		}
	}
	return nil, fmt.Errorf("%s publishes more than %d pages of releases", release.repository, githubReleases)
}

func (p ReleasePins) pinned(version string) bool {
	_, ok := p[version]
	return ok
}

func (p ReleasePins) offered(release *distributionRelease) []string {
	minors := map[int]bool{}
	for v := range p {
		if kv, ok := parseKubeVersion(v); ok && release.version.MatchString(v) {
			minors[kv.Minor] = true
		}
	}
	var out []string
	for _, m := range slices.Backward(slices.Sorted(maps.Keys(minors))) {
		if v, ok := p.newest(release, m); ok {
			out = append(out, v.Raw)
		}
	}
	return out
}

func (p ReleasePins) refusal(release *distributionRelease, version string) error {
	return fmt.Errorf("%w. The newest it pins of each minor version: %s", unpinnedRelease(release, version), strings.Join(p.offered(release), ", "))
}

func (p ReleasePins) newest(release *distributionRelease, minor int) (kubeVersion, bool) {
	var best kubeVersion
	found := false
	for v := range p {
		kv, ok := parseKubeVersion(v)
		if !ok || kv.Minor != minor || !release.holds(v) {
			continue
		}
		if !found || best.less(kv) {
			best, found = kv, true
		}
	}
	return best, found
}
