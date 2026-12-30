package templates

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

const (
	imageDiskGiB    = 12
	imageBuilderGiB = 20
	imageBuilderMiB = 4096
)

const imageModeFilesDir = "el"

type elFamily struct {
	distro        string
	reposPackage  string
	enabled       []elRepository
	mirror, vault string
	containerd    func(minor string) *repository
	key           []byte
	fingerprint   string
}

var elComposeRepos = []string{elBaseOS, elAppStream}

const mediumRepoID = "kubehenge-medium"

const bootcTools = "quay.io/centos-bootc/centos-bootc:stream10@sha256:0df2ed8fd881b36b34f559c59eb5c4a51992f69b1ce05203307ce29ed1a76f87"

const (
	elBaseOS    = "baseos"
	elAppStream = "appstream"
)

type elRepository struct{ id, folder string }

func elMinor(r *Release) string {
	minor, _, _ := strings.Cut(r.Build, "-")
	return minor
}

var (
	rke2SELinux = &repository{
		id: "rke2-selinux", name: "RKE2's SELinux policy", baseURL: "https://rpm.rancher.io/rke2/stable/common/centos/10/noarch",
		key: rancherKey, signedMetadata: true,
	}
	k3sSELinux = &repository{
		id: "k3s-selinux", name: "k3s's SELinux policy", baseURL: "https://rpm-testing.rancher.io/k3s/testing/common/centos/10/noarch",
		key: rancherTestingKey, signedMetadata: true,
	}
)

func (f *elFamily) repositories(r *Release, b *Bake) []*repository {
	switch b.Distribution {
	case RKE2:
		return []*repository{rke2SELinux}
	case K3s:
		return []*repository{k3sSELinux}
	case Kubeadm:
		return []*repository{kubernetesRepository(b.KubernetesVersion), f.containerd(elMinor(r))}
	case Talos:
	}
	return nil
}

func (f *elFamily) manifest(d Distribution, minor string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "releasever: %q\nrepos:\n  - %s\n", minor, mediumRepoID)
	fmt.Fprintf(&sb, "variables:\n  distro: %q\npackages:\n  - %s\n  - cloud-utils-growpart\n  - kernel-modules-extra\n", f.distro, f.reposPackage)
	if d == RKE2 || d == K3s {
		// In /var the policy labels it as it would /usr/local. kubeadm's nodes keep it in /usr, where
		// the image's packages, the CNI plugins in /opt among them, can install into it.
		sb.WriteString("opt-usrlocal: \"var\"\n")
	}
	sb.WriteString("include:\n  - minimal/manifest.yaml\n  - standard/generic-growfs.yaml\n")
	return sb.String()
}

func (f *elFamily) recipe(r *Release, b *Bake, keys map[string]string) (Recipe, error) {
	if b.Distribution == Talos {
		return f.talosRecipe(r, b)
	}
	repos := f.repositories(r, b)
	if repos == nil {
		return Recipe{}, fmt.Errorf("no node image of %s", b.Distribution)
	}
	offline := *b
	offline.Proxy = nil
	files, build, err := recipeBuild(&offline, nil, nil, imageModeFilesDir)
	if err != nil {
		return Recipe{}, err
	}
	build[1] = path.Join(buildDir, imageModeFilesDir, "offline.sh")
	for _, name := range []string{"build.sh", "talos.sh"} {
		delete(files, path.Join(imageModeFilesDir, name))
	}
	plan, err := f.mediumPlan(r, b, repos, keys)
	if err != nil {
		return Recipe{}, err
	}
	files[imageModeFilesDir+"/packages"] = strings.Join(plan.Packages, "\n") + "\n"
	userData, err := bakeUserData(files, build)
	if err != nil {
		return Recipe{}, err
	}
	// Not an empty cloud-config, which EL 10's cloud-init fails on in its first stage.
	image := &NodeImageBoot{UserData: "#cloud-config\n{}\n", Checks: nodeChecks(b)}
	if b.Distribution == Kubeadm {
		// The images go into containerd's store in /var, which only a booted node has.
		image.UserData = importUserData(b.KubernetesVersion)
	}
	return Recipe{
		UserData:       userData,
		Checks:         [][]string{builtCheck},
		Image:          image,
		Cleanup:        nodeCleanup,
		DiskGiB:        imageDiskGiB,
		BuilderDiskGiB: imageBuilderGiB,
		MemoryMiB:      imageBuilderMiB,
		Log:            buildLog,
		BootLog:        true,
		Medium:         plan,
	}, nil
}

func (f *elFamily) composeRepos(minor string) []*rpmRepo {
	var repos []*rpmRepo
	for _, e := range f.enabled {
		if !slices.Contains(elComposeRepos, e.id) {
			continue
		}
		repos = append(repos, &rpmRepo{
			id: e.id, url: f.mirror + minor + "/" + e.folder, fallback: f.vault + minor + "/" + e.folder,
			key: string(f.key), keyName: f.distro, fingerprints: []string{f.fingerprint},
		})
	}
	return repos
}

func (f *elFamily) mediumPlan(r *Release, b *Bake, repos []*repository, keys map[string]string) (*MediumPlan, error) {
	minor := elMinor(r)
	plan := &MediumPlan{Tools: bootcTools, Compose: f.manifest(b.Distribution, minor), Pins: map[string]string{}, Repos: f.composeRepos(minor)}
	for _, repo := range repos {
		armoured, ok := keys[repo.key.Name]
		if !ok {
			return nil, fmt.Errorf("the bake needs the %s key", repo.key.Name)
		}
		plan.Repos = append(plan.Repos, &rpmRepo{
			id: repo.id, url: repo.baseURL, fallback: repo.vault, key: armoured, keyName: repo.key.Name,
			fingerprints: repo.key.Fingerprints, signedMetadata: repo.signedMetadata, only: repo.only,
		})
	}
	// NetworkManager is cloud-init's only renderer on EL, and the minimal manifest promises no time daemon.
	plan.Packages = []string{"cloud-init", "qemu-guest-agent", "NetworkManager", "chrony", "container-selinux", "curl", "gawk", "tar", "patch"}
	switch b.Distribution {
	case Kubeadm:
		v := strings.TrimPrefix(b.KubernetesVersion, "v")
		plan.Packages = append(plan.Packages, "containerd", "runc", "kubelet", "kubeadm", "kubectl", "cri-tools", "iptables-nft")
		plan.Pins = map[string]string{"kubelet": v, "kubeadm": v, "kubectl": v}
		plan.Kubernetes = b.KubernetesVersion
	case RKE2:
		plan.Packages = append(plan.Packages, "rke2-selinux", "iptables-nft")
	case K3s:
		plan.Packages = append(plan.Packages, "k3s-selinux")
	case Talos:
		return nil, fmt.Errorf("no node image of %s", b.Distribution)
	}
	if b.NodeOS.FIPS {
		plan.Packages = append(plan.Packages, "crypto-policies-scripts")
	}
	return plan, nil
}
