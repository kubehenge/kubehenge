package ui

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const pinnedK3s = "v1.99.9+k3s1"

// releaseServer publishes the checksum file and install script of pinnedK3s.
func releaseServer(t *testing.T) *httptest.Server {
	t.Helper()
	sum := strings.Repeat("c", 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/sha256sum-amd64.txt") && strings.Contains(r.URL.Path, pinnedK3s):
			_, _ = w.Write([]byte(sum + "  k3s\n" + sum + "  k3s-airgap-images-amd64.tar.zst\n"))
		case strings.HasSuffix(r.URL.Path, "/install.sh") && strings.Contains(r.URL.Path, pinnedK3s):
			_, _ = w.Write([]byte("#!/bin/sh\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func pinHarness(t *testing.T) (*harness, *lockedBuffer) {
	t.Helper()
	h := newHarness(t)
	srv := releaseServer(t)
	h.server.PinChecks = &provisioner.ReleaseChecksums{HTTP: srv.Client(), GitHub: srv.URL, Raw: srv.URL}
	logs := &lockedBuffer{}
	h.server.Log = slog.New(slog.NewTextHandler(logs, nil))
	return h, logs
}

func TestAdministratorPinsAReleaseAfterSeeingItsDigests(t *testing.T) {
	t.Parallel()
	h, logs := pinHarness(t)
	a := h.browser()
	a.signIn("admin@pve")
	rec := a.do("POST", "/api/release-pins/check", `{"version":"`+pinnedK3s+`"}`)
	expect(t, rec, http.StatusOK)
	var shown releasePinView
	if err := json.Unmarshal(rec.Body.Bytes(), &shown); err != nil || len(shown.File) != 64 || len(shown.Script) != 64 {
		t.Fatalf("digests shown: %s", rec.Body)
	}
	expect(t, a.do("POST", "/api/release-pins", `{"version":"`+pinnedK3s+`","file":"`+shown.File+`","script":"`+shown.Script+`"}`), http.StatusCreated)
	rec = a.do("GET", "/api/release-pins", "")
	expect(t, rec, http.StatusOK)
	var listed releasePinsView
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil || len(listed.Pins) != 1 || listed.Pins[0].By != "admin@pve" || listed.Pins[0].Version != pinnedK3s {
		t.Fatalf("pins listed: %s", rec.Body)
	}
	// The change reaches the activity log through the user the line is logged with.
	if out := logs.String(); !strings.Contains(out, "pinned a release") || !strings.Contains(out, "user=admin@pve") {
		t.Errorf("log: %s", out)
	}
	expect(t, a.do("DELETE", "/api/release-pins/"+strings.ReplaceAll(pinnedK3s, "+", "%2B"), ""), http.StatusNoContent)
	if out := logs.String(); !strings.Contains(out, "removed a release pin") {
		t.Errorf("the removal is not logged: %s", out)
	}
}

func TestPinningRefusesABadVersionAndAMissingChecksumFile(t *testing.T) {
	t.Parallel()
	h, _ := pinHarness(t)
	a := h.browser()
	a.signIn("admin@pve")
	for _, version := range []string{"1.36", "v1.98.0+k3s1"} {
		expect(t, a.do("POST", "/api/release-pins/check", `{"version":"`+version+`"}`), http.StatusUnprocessableEntity)
	}
	stale := `{"version":"` + pinnedK3s + `","file":"` + strings.Repeat("0", 64) + `","script":"` + strings.Repeat("0", 64) + `"}`
	expect(t, a.do("POST", "/api/release-pins", stale), http.StatusConflict)
}

func TestAReleaseAClusterRunsStaysPinned(t *testing.T) {
	t.Parallel()
	running := cluster("default", "one")
	running.Spec.Topology.Version = pinnedK3s
	h := newHarness(t, running)
	srv := releaseServer(t)
	h.server.PinChecks = &provisioner.ReleaseChecksums{HTTP: srv.Client(), GitHub: srv.URL, Raw: srv.URL}
	a := h.browser()
	a.signIn("admin@pve")
	rec := a.do("POST", "/api/release-pins/check", `{"version":"`+pinnedK3s+`"}`)
	expect(t, rec, http.StatusOK)
	var shown releasePinView
	if err := json.Unmarshal(rec.Body.Bytes(), &shown); err != nil {
		t.Fatal(err)
	}
	expect(t, a.do("POST", "/api/release-pins", `{"version":"`+pinnedK3s+`","file":"`+shown.File+`","script":"`+shown.Script+`"}`), http.StatusCreated)
	rec = a.do("GET", "/api/release-pins", "")
	expect(t, rec, http.StatusOK)
	var listed releasePinsView
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil || len(listed.Pins) != 1 || listed.Pins[0].InUse != "default/one" {
		t.Fatalf("pins listed: %s", rec.Body)
	}
	expect(t, a.do("DELETE", "/api/release-pins/"+strings.ReplaceAll(pinnedK3s, "+", "%2B"), ""), http.StatusConflict)
}

func TestAStoredPinThatDiffersFromTheShippedOneIsMarked(t *testing.T) {
	t.Parallel()
	var same, other string
	for version, pin := range provisioner.DefaultReleasePins() {
		switch {
		case pin.File == "":
		case same == "":
			same = version + " " + pin.File + " " + pin.Script
		case other == "":
			other = version + " " + pin.File + " " + strings.Repeat("0", 64)
		}
	}
	h := newHarness(t, &corev1.ConfigMap{Namespace: "kubehenge-system", Name: provisioner.ReleasePinsName, Data: map[string]string{"pins": same + "\n" + other + "\n"}})
	a := h.browser()
	a.signIn("admin@pve")
	rec := a.do("GET", "/api/release-pins", "")
	expect(t, rec, http.StatusOK)
	var listed releasePinsView
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil || len(listed.Pins) != 2 || listed.Pins[0].Differs || !listed.Pins[1].Differs {
		t.Errorf("pins listed: %s", rec.Body)
	}
}

func TestOnlyAdministratorsChangeReleasePins(t *testing.T) {
	t.Parallel()
	h, _ := pinHarness(t)
	d := h.browser()
	d.signIn("dev@pve")
	expect(t, d.do("GET", "/api/release-pins", ""), http.StatusForbidden)
	expect(t, d.do("POST", "/api/release-pins/check", `{"version":"`+pinnedK3s+`"}`), http.StatusForbidden)
	expect(t, d.do("POST", "/api/release-pins", `{"version":"`+pinnedK3s+`"}`), http.StatusForbidden)
	expect(t, d.do("DELETE", "/api/release-pins/"+strings.ReplaceAll(pinnedK3s, "+", "%2B"), ""), http.StatusForbidden)
}

func TestClassesWithAReleaseMirrorShowTheManagementOne(t *testing.T) {
	t.Parallel()
	class := func(variables ...string) *clusterv1.ClusterClass {
		c := &clusterv1.ClusterClass{Name: "kubehenge-k3s"}
		for _, name := range variables {
			c.Spec.Variables = append(c.Spec.Variables, clusterv1.ClusterClassVariable{
				Name: name, Schema: clusterv1.VariableSchema{OpenAPIV3Schema: clusterv1.JSONSchemaProps{Type: "object"}},
			})
		}
		return c
	}
	const address = "https://mirror.example.org/github"
	mirrored := &provisioner.ReleaseChecksums{Mirror: func() provisioner.ReleaseMirror { return provisioner.ReleaseMirror{URL: address} }}
	for _, tc := range []struct {
		name   string
		checks *provisioner.ReleaseChecksums
		class  *clusterv1.ClusterClass
		want   string
	}{
		{"a mirror", mirrored, class("trustedCAs", "releaseMirror"), address},
		{"no variable", mirrored, class("trustedCAs"), ""},
		{"no mirror", &provisioner.ReleaseChecksums{}, class("releaseMirror"), ""},
		{"no checks", nil, class("releaseMirror"), ""},
	} {
		s := &Server{PinChecks: tc.checks, Log: slog.New(slog.DiscardHandler)}
		if got := s.classView(t.Context(), tc.class, "k3s").ReleaseMirror; got != tc.want {
			t.Errorf("%s: the class shows %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestClassesShowTheApplianceSiteDefaults(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "management"), 0o700); err != nil {
		t.Fatal(err)
	}
	saved := `{"searchDomains":["corp.example"],"registryMirrors":{"ghcr.io":["https://mirror.example:5000"],"docker.io":["https://hub.example"]},"siteCA":"pem"}`
	if err := os.WriteFile(filepath.Join(dir, "management", "settings.json"), []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	class := func(variables ...string) *clusterv1.ClusterClass {
		c := &clusterv1.ClusterClass{Name: "kubehenge-k3s"}
		for _, name := range variables {
			c.Spec.Variables = append(c.Spec.Variables, clusterv1.ClusterClassVariable{
				Name: name, Schema: clusterv1.VariableSchema{OpenAPIV3Schema: clusterv1.JSONSchemaProps{Type: "object"}},
			})
		}
		return c
	}
	s := &Server{Appliance: &appliance.Appliance{Dir: dir}, Log: slog.New(slog.DiscardHandler)}
	got := s.classView(t.Context(), class("registryMirrors", "trustedCAs"), "k3s")
	want := []siteMirror{{"docker.io", []string{"https://hub.example"}}, {"ghcr.io", []string{"https://mirror.example:5000"}}}
	if !slices.Equal(got.SearchDomains, []string{"corp.example"}) || !slices.EqualFunc(got.RegistryMirrors, want, func(a, b siteMirror) bool {
		return a.Registry == b.Registry && slices.Equal(a.Endpoints, b.Endpoints)
	}) || !got.SiteCA {
		t.Errorf("a class with the variables shows %+v", got)
	}
	bare := s.classView(t.Context(), class(), "k3s")
	if len(bare.RegistryMirrors) != 0 || bare.SiteCA || len(bare.SearchDomains) != 1 {
		t.Errorf("a class without them shows mirrors %v and site CA %v", bare.RegistryMirrors, bare.SiteCA)
	}
}
