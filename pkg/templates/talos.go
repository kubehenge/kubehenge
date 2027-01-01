package templates

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/compatibility"
	"github.com/siderolabs/talos/pkg/machinery/constants"
)

var TalosDefaultKubernetes = "v" + constants.DefaultKubernetesVersion

type TalosPin struct{ Imager, InstallerBase, Extensions, GuestAgent string }

func (p TalosPin) ImagerRef() string { return "ghcr.io/siderolabs/imager@" + p.Imager }

func (p TalosPin) InstallerBaseRef() string {
	return "ghcr.io/siderolabs/installer-base@" + p.InstallerBase
}

func (p TalosPin) GuestAgentRef() string {
	return "ghcr.io/siderolabs/qemu-guest-agent:" + p.GuestAgent
}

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
	if err := k.SupportedWith(t); err != nil {
		return fmt.Errorf("this Talos release %s does not run Kubernetes %s: %w", talos, kubernetes, err)
	}
	return nil
}

func TalosKubernetesMinors(talos string) ([]int, error) {
	if _, err := talosRelease(talos); err != nil {
		return nil, err
	}
	var out []int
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
