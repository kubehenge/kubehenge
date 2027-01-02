package kubehenge_test

import (
	"strings"
	"testing"
)

func TestEveryNodeTakesTheSharedMirror(t *testing.T) {
	t.Parallel()
	mirrors := jsonValue(t, `[{"registry":"quay.io","endpoints":["https://192.0.2.5:32380/v2/quay.io"],"caBundle":`+jsonString(siteCA(t, "services"))+`}]`)
	for _, c := range siteCases {
		t.Run(c.file+"/"+c.kind, func(t *testing.T) {
			t.Parallel()
			script, _ := siteScript(t, &c, siteVariables(t, ownRanges, map[string]any{"registryMirrors": jsonValue(t, "[]"), "serviceMirrors": mirrors}))
			wants := []string{"https://192.0.2.5:32380/v2/quay.io", ",192.0.2.10,192.0.2.5,"}
			if c.distribution == "kubeadm" {
				wants = append(wants, "dial_timeout = \"3s\"")
			}
			for _, want := range wants {
				if !strings.Contains(script, want) {
					t.Errorf("script lacks %q:\n%s", want, script)
				}
			}
			syntax(t, script)
			own, _ := siteScript(t, &c, siteVariables(t, ownRanges, map[string]any{"serviceMirrors": mirrors}))
			if strings.Contains(own, "/v2/quay.io") {
				t.Errorf("a cluster's own mirror for every registry is kept alone:\n%s", own)
			}
		})
	}
}
