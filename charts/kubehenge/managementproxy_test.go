package kubehenge_test

import (
	"strings"
	"testing"
)

const managementProxyAnnotation = `kubehenge.dev/management-proxy: "true"`

func TestClassesSayWhetherTheManagementProxyHasACA(t *testing.T) {
	t.Parallel()
	for _, class := range []string{"k3s", "kubeadm", "rke2", "talos"} {
		file := "templates/" + class + ".yaml"
		if out := helmTemplate(t, file, "proxy.clusterDefault.caBundle=pem"); !strings.Contains(out, "kubehenge.dev/management-proxy-ca") {
			t.Errorf("%s lacks the CA annotation with a proxy CA set", class)
		}
		if out := helmTemplate(t, file); strings.Contains(out, "management-proxy-ca") {
			t.Errorf("%s names a proxy CA with none set", class)
		}
	}
}

func TestClassesSayWhetherTheManagementSideHasAProxy(t *testing.T) {
	t.Parallel()
	for _, class := range []string{"k3s", "kubeadm", "rke2", "talos"} {
		file := "templates/" + class + ".yaml"
		if out := helmTemplate(t, file, "proxy.secret=kubehenge-proxy"); !strings.Contains(out, managementProxyAnnotation) {
			t.Errorf("%s lacks %s with a proxy set", class, managementProxyAnnotation)
		}
		if out := helmTemplate(t, file); strings.Contains(out, "management-proxy") {
			t.Errorf("%s names a management proxy with none set", class)
		}
	}
}
