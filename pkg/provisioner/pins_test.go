package provisioner

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

func TestTwicePinnedReleasesMatch(t *testing.T) {
	t.Parallel()
	pin := func(path, pattern string) string {
		raw, err := os.ReadFile(filepath.Clean("../../" + path))
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(pattern).FindSubmatch(raw)
		if m == nil {
			t.Fatalf("no pin %s in %s", pattern, path)
		}
		return string(m[1])
	}
	for name, got := range map[string][2]string{
		"OpenTofu, scripts/tools.sh and appliance/install.sh": {
			pin("scripts/tools.sh", `(?m)^TOFU=(\S+)$`), pin("appliance/install.sh", `(?m)^TOFU_TAG=(\S+)$`),
		},
		"Headlamp, Makefile and its plugin file": {
			pin("Makefile", `(?m)^HEADLAMP_TAG := (\S+)$`), pin("charts/kubehenge/plugins/headlamp.yaml", `headlamp-k8s/headlamp\s+tag: (v[0-9.]+)@`),
		},
	} {
		if got[0] != got[1] {
			t.Errorf("%s: %s and %s", name, got[0], got[1])
		}
	}
}
