package templates

import (
	"fmt"
	"path"
)

const transactionalDiskGiB = 20

const transactionalFilesDir = "leap"

var (
	rke2SELinuxSUSE = &repository{
		id: "rke2-selinux", name: "RKE2's SELinux policy", baseURL: "https://rpm.rancher.io/rke2/stable/common/slemicro/noarch",
		key: rancherKey, signedMetadata: true,
	}
	k3sSELinuxSUSE = &repository{
		id: "k3s-selinux", name: "k3s's SELinux policy", baseURL: "https://rpm-testing.rancher.io/k3s/testing/common/slemicro/noarch",
		key: rancherTestingKey, signedMetadata: true,
	}
)

func leapRepositories(b *Bake) []*repository {
	switch b.Distribution {
	case RKE2:
		return []*repository{rke2SELinuxSUSE}
	case K3s:
		return []*repository{k3sSELinuxSUSE}
	case Kubeadm:
		return []*repository{kubernetesRepository(b.KubernetesVersion)}
	case Talos:
	}
	return nil
}

func leapRecipe(b *Bake, keys map[string]string) (Recipe, error) {
	repos := leapRepositories(b)
	if repos == nil {
		return Recipe{}, fmt.Errorf("no node of %s", b.Distribution)
	}
	files, build, err := recipeBuild(b, repos, keys, transactionalFilesDir)
	if err != nil {
		return Recipe{}, err
	}
	userData, err := bakeUserData(files, build)
	if err != nil {
		return Recipe{}, err
	}
	var rebootChecks [][]string
	if b.Distribution == Kubeadm {
		pull := []string{imagesPath, b.KubernetesVersion}
		if b.Proxy.Configured() {
			pull = proxyBuild(pull)
		}
		rebootChecks = append(rebootChecks, pull)
	}
	cleanup := [][]string{{"sh", "-c", "rm -f /etc/ssh/ssh_host_*"}}
	if b.Proxy.Configured() {
		cleanup = append(cleanup, []string{"rm", "-rf", path.Join(buildDir, proxyDir)})
	}
	return Recipe{
		UserData:     userData,
		Checks:       [][]string{builtCheck},
		Reboot:       true,
		RebootChecks: append(rebootChecks, nodeChecks(b)...),
		Cleanup:      append(cleanup, nodeCleanup...),
		DiskGiB:      transactionalDiskGiB,
		Log:          buildLog,
		BootLog:      true,
	}, nil
}
