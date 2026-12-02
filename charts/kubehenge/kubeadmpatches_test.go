package kubehenge_test

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// kubeadmPatchTargets are the targets kubeadm accepts in a patch file's name
// (cmd/kubeadm/app/util/patches/patches.go, knownTargets) at the oldest and newest minor version
// of each set. Cluster API's kubeadm bootstrap writes v1beta3 for Kubernetes below 1.31 and v1beta4
// from 1.31 (bootstrap/kubeadm/pkg/types/utils.go). Both carry patches.directory unchanged.
var kubeadmPatchTargets = map[int][]string{
	33: {"etcd", "kube-apiserver", "kube-controller-manager", "kube-scheduler", "kubeletconfiguration", "corednsdeployment"},
	34: {"etcd", "kube-apiserver", "kube-controller-manager", "kube-scheduler", "kubeletconfiguration", "corednsdeployment"},
	35: {"etcd", "kube-apiserver", "kube-controller-manager", "kube-scheduler", "kubeletconfiguration", "corednsdeployment"},
	36: {"etcd", "kube-apiserver", "kube-controller-manager", "kube-scheduler", "kubeletconfiguration", "corednsdeployment"},
	37: {"etcd", "kube-apiserver", "kube-controller-manager", "kube-scheduler", "kubeletconfiguration", "corednsdeployment", "kubeproxydaemonset"},
}

// TestKubeadmPatchFilesAreAcceptedByEveryOfferedVersion checks every file the kubeadm class puts in
// kubeadm's patches directory against the targets and name form each offered Kubernetes minor
// version's kubeadm takes: target, optional suffix, optional +type, then .json or .yaml.
func TestKubeadmPatchFilesAreAcceptedByEveryOfferedVersion(t *testing.T) {
	t.Parallel()
	class := renderClass(t, "kubeadm.yaml")
	vars := variablesOf(t, `{"cis": true}`)
	var names []string
	for _, kind := range []string{"KubeadmControlPlaneTemplate", "KubeadmConfigTemplate"} {
		tpl := asMap(t, field(t, class.patched(t, kind, vars), "spec", "template", "spec"))
		spec := tpl
		if kind == "KubeadmControlPlaneTemplate" {
			spec = asMap(t, tpl["kubeadmConfigSpec"])
		}
		files, ok := spec["files"].([]any)
		if !ok {
			t.Fatalf("%s writes no files", kind)
		}
		for _, f := range files {
			if p, ok := asMap(t, f)["path"].(string); ok && path.Dir(p) == "/etc/kubernetes/patches" {
				names = append(names, path.Base(p))
			}
		}
		for _, config := range []string{"initConfiguration", "joinConfiguration"} {
			c, ok := spec[config].(map[string]any)
			if !ok {
				continue
			}
			if dir := asMap(t, c["patches"])["directory"]; dir != "/etc/kubernetes/patches" {
				t.Errorf("%s %s patches directory = %v", kind, config, dir)
			}
		}
	}
	if len(names) == 0 {
		t.Fatal("the class writes no patch file")
	}
	for minor, targets := range kubeadmPatchTargets {
		pattern := regexp.MustCompile(`^(` + strings.Join(targets, "|") + `)[^.+\n]*(\+(json|merge|strategic))?\.(json|yaml)$`)
		for _, n := range names {
			if !pattern.MatchString(n) {
				t.Errorf("Kubernetes 1.%d: kubeadm does not take the patch file %s", minor, n)
			}
		}
	}
	if !slices.Contains(names, "kubeletconfiguration+merge.yaml") {
		t.Errorf("patch files = %v", names)
	}
}
