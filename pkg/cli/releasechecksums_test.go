package cli

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The checksums the controller itself makes read a release this build does not pin, from GitHub and
// from a mirror whose certificate the site CA signs.
func TestTheControllersChecksumsReadANewRelease(t *testing.T) { //nolint:paralleltest // points the package's GitHub addresses at its server
	const newer = "v1.99.9+k3s1"
	sum := strings.Repeat("c", 64)
	release := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/"+newer+"/sha256sum-amd64.txt"):
			_, _ = w.Write([]byte(sum + "  k3s\n" + sum + "  k3s-airgap-images-amd64.tar.zst\n"))
		case strings.HasSuffix(r.URL.Path, "/"+newer+"/install.sh"):
			_, _ = w.Write([]byte("#!/bin/sh\n"))
		default:
			http.NotFound(w, r)
		}
	})
	github := httptest.NewServer(release)
	defer github.Close()
	mirror := httptest.NewTLSServer(release)
	defer mirror.Close()
	authority := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: mirror.Certificate().Raw}))
	saved := pinsSources
	pinsSources.github, pinsSources.raw = github.URL, github.URL
	t.Cleanup(func() { pinsSources = saved })
	for name, address := range map[string]string{"GitHub": "", "a mirror": mirror.URL} {
		o := &controllerOptions{}
		o.r.SiteCA, o.releaseMirror.URL = authority, address
		if pin, err := o.releaseChecksums(nil, nil).Digests(t.Context(), newer); err != nil || pin.File == "" || pin.Script == "" {
			t.Errorf("%s: read %v, %v", name, pin, err)
		}
	}
}
