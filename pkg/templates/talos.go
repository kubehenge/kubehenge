package templates

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/compatibility"
)

// TalosDefaultKubernetes is the Kubernetes release Kubehenge offers Talos clusters as the stable
// one. Its minor is the newest Kubehenge runs on Talos, whatever Talos's own table allows.
const TalosDefaultKubernetes = "v1.37.4"

// TalosPin is the images of one Talos release, each by its digest, as Kubehenge captured them
// once. Imager, InstallerBase and Extensions are "sha256:<64 hex>", GuestAgent "<tag>@sha256:<64 hex>".
type TalosPin struct{ Imager, InstallerBase, Extensions, GuestAgent string }

// ImagerRef is Sidero's imager image, which also holds the kernel and initramfs.
func (p TalosPin) ImagerRef() string { return "ghcr.io/siderolabs/imager@" + p.Imager }

// InstallerBaseRef is the base image of the installer.
func (p TalosPin) InstallerBaseRef() string {
	return "ghcr.io/siderolabs/installer-base@" + p.InstallerBase
}

// GuestAgentRef is the QEMU guest agent's extension image.
func (p TalosPin) GuestAgentRef() string {
	return "ghcr.io/siderolabs/qemu-guest-agent:" + p.GuestAgent
}

// TalosMinor is a Talos release's minor version, such as 14 for v1.14.4.
func TalosMinor(version string) (int, error) {
	if !versionRE.MatchString(version) {
		return 0, fmt.Errorf("the Talos version %q is not of the form v1.2.3", version)
	}
	parts := strings.Split(strings.TrimPrefix(version, "v"), ".")
	if parts[0] != "1" {
		return 0, fmt.Errorf("the Talos version %q is not a 1.x release", version)
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, fmt.Errorf("the Talos version %q: %w", version, err)
	}
	return minor, nil
}

// TalosContract is the machine configuration schema of a Talos release, its minor version such as
// v1.14, which nodes generated for it are written in.
func TalosContract(version string) (string, error) {
	minor, err := TalosMinor(version)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("v1.%d", minor), nil
}

func talosRelease(version string) (*compatibility.TalosVersion, error) {
	if _, err := TalosMinor(version); err != nil {
		return nil, err
	}
	v, err := compatibility.ParseTalosVersion(&machine.VersionInfo{Tag: version})
	if err != nil {
		return nil, fmt.Errorf("the Talos version %q: %w", version, err)
	}
	return v, nil
}

// TalosRunsKubernetes tells whether a Talos release runs a Kubernetes release, by Talos's own
// compatibility table.
func TalosRunsKubernetes(talos, kubernetes string) error {
	t, err := talosRelease(talos)
	if err != nil {
		return err
	}
	if !versionRE.MatchString(kubernetes) {
		return fmt.Errorf("the Kubernetes version %q is not of the form v1.2.3", kubernetes)
	}
	k, err := compatibility.ParseKubernetesVersion(strings.TrimPrefix(kubernetes, "v"))
	if err != nil {
		return fmt.Errorf("the Kubernetes version %q: %w", kubernetes, err)
	}
	if err = k.SupportedWith(t); err != nil {
		return fmt.Errorf("this Talos release %s does not run Kubernetes %s: %w", talos, kubernetes, err)
	}
	newest, err := TalosMinor(TalosDefaultKubernetes)
	if err != nil {
		return err
	}
	minor, err := TalosMinor(kubernetes)
	if err != nil {
		return err
	}
	if minor > newest {
		return fmt.Errorf("kubernetes %s is newer than Kubehenge runs on Talos, at most 1.%d", kubernetes, newest)
	}
	return nil
}

// TalosKubernetesMinors are the Kubernetes minor versions a Talos release runs, oldest first.
func TalosKubernetesMinors(talos string) ([]int, error) {
	if _, err := talosRelease(talos); err != nil {
		return nil, err
	}
	var out []int
	// Kubernetes 1.x minors well past any release. Talos's table names a few dozen at most.
	for m := 1; m < 100; m++ {
		if TalosRunsKubernetes(talos, fmt.Sprintf("v1.%d.0", m)) == nil {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("talos %s runs no Kubernetes release Kubehenge knows", talos)
	}
	return out, nil
}

// TalosStep is the release a node on Talos from moves to next on its way to Talos to: to itself
// when it is at most one minor version on, else the newest of releases of the next minor version.
func TalosStep(from, to string, releases []string) (string, error) {
	was, err := TalosMinor(from)
	if err != nil {
		return "", err
	}
	now, err := TalosMinor(to)
	if err != nil {
		return "", err
	}
	if now <= was+1 {
		return to, nil
	}
	for _, r := range NewestOfEachMinor(releases) {
		if minor, _ := TalosMinor(r); minor == was+1 {
			return r, nil
		}
	}
	return "", fmt.Errorf("no Talos 1.%d release to step through from %s to %s", was+1, from, to)
}

// NewestOfEachMinor is the newest release of each minor version among the v1.x.y releases, Talos's
// or Kubernetes', newest minor version first. It leaves out what TalosMinor refuses. The list is
// never nil.
func NewestOfEachMinor(releases []string) []string {
	newest := map[int]string{}
	patchOf := func(v string) int {
		p, _ := strconv.Atoi(v[strings.LastIndex(v, ".")+1:])
		return p
	}
	for _, v := range releases {
		minor, err := TalosMinor(v)
		if err != nil {
			continue
		}
		if old, ok := newest[minor]; !ok || patchOf(old) < patchOf(v) {
			newest[minor] = v
		}
	}
	minors := slices.Sorted(maps.Keys(newest))
	slices.Reverse(minors)
	out := make([]string, 0, len(minors))
	for _, m := range minors {
		out = append(out, newest[m])
	}
	return out
}

// TalosUpgrade tells whether nodes on Talos from may move to Talos to: never to an older minor
// version, and at most one minor version on, the path Talos tests its upgrades along.
func TalosUpgrade(from, to string) error {
	was, err := TalosMinor(from)
	if err != nil {
		return err
	}
	now, err := TalosMinor(to)
	if err != nil {
		return err
	}
	switch {
	case now < was:
		return fmt.Errorf("cannot downgrade Talos from %s to %s", from, to)
	case now > was+1:
		return fmt.Errorf("upgrade Talos from %s to the newest 1.%d release first", from, was+1)
	}
	host, err := talosRelease(from)
	if err != nil {
		return err
	}
	target, err := talosRelease(to)
	if err != nil {
		return err
	}
	if err := target.UpgradeableFrom(host); err != nil {
		return fmt.Errorf("cannot upgrade Talos %s to %s: %w", from, to, err)
	}
	return nil
}
