package templates

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/diskfs/go-diskfs/backend/file"
	"github.com/diskfs/go-diskfs/filesystem/iso9660"
)

func readISO(t *testing.T, iso string) *iso9660.FileSystem {
	t.Helper()
	disk, err := file.OpenFromPath(iso, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = disk.Close() })
	fsys, err := iso9660.Read(disk, 0, 0, isoBlockSize)
	if err != nil {
		t.Fatal(err)
	}
	return fsys
}

func listDir(t *testing.T, fsys *iso9660.FileSystem, dir string) []string {
	t.Helper()
	entries, err := fsys.ReadDir(dir)
	for _, try := range []string{strings.ToUpper(dir), strings.TrimPrefix(dir, "/"), strings.TrimPrefix(strings.ToUpper(dir), "/"), "./" + strings.TrimPrefix(dir, "/")} {
		if err == nil {
			break
		}
		entries, err = fsys.ReadDir(try)
	}
	if err != nil {
		t.Fatalf("%s: %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	slices.Sort(names)
	return names
}

// k8sHTTP is a client whose registry.k8s.io and raw.githubusercontent.com are the fake registry and
// a constants file, so that a medium with Kubernetes' images builds without the network.
func k8sHTTP(g *registry, host string) *http.Client {
	const constants = "DefaultEtcdVersion = \"3.6.4-0\"\nCoreDNSVersion = \"v1.12.1\"\nPauseVersion = \"3.10\"\n"
	next := g.http.Transport
	tag := regexp.MustCompile(`^/v2/.+/(manifests|blobs)/(.+)$`)
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Host {
		case "raw.githubusercontent.com":
			return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(strings.NewReader(constants)), Request: r}, nil
		case registryK8s:
			r = r.Clone(r.Context())
			if m := tag.FindStringSubmatch(r.URL.Path); m != nil {
				name := m[2]
				if m[1] == "manifests" && !strings.HasPrefix(name, "sha256:") {
					name = "stream10"
				}
				r.URL.Path = "/v2/tools/" + m[1] + "/" + name
			}
			r.URL.Host = host
		}
		return next.RoundTrip(r)
	})}
}

func TestBuildMedium(t *testing.T) {
	t.Parallel()
	g, ref := fakeRegistry(t, layerOf(t, map[string]string{
		composeDir + "minimal/manifest.yaml": "packages:\n  - kernel\n",
		"usr/libexec/bootc-base-imagectl":    "#!/bin/sh\n",
	}))
	repo := newFixtureRepo(t, true,
		fixturePackage{name: "podman", version: "5", release: "1", content: "podman rpm", requires: []string{"libx"}},
		fixturePackage{name: "libx", version: "1", release: "1", content: "libx rpm"},
		fixturePackage{name: "rpm-ostree", version: "1", release: "1", content: "x"},
		fixturePackage{name: "bootc", version: "1", release: "1", content: "x"},
		fixturePackage{name: "ostree", version: "1", release: "1", content: "x"},
		fixturePackage{name: "skopeo", version: "1", release: "1", content: "x"},
		fixturePackage{name: "crun", version: "1", release: "1", content: "x"},
		fixturePackage{name: "kernel", version: "6", release: "1", content: "kernel rpm"},
		fixturePackage{name: "chrony", version: "4", release: "1", content: "chrony rpm"},
		fixturePackage{name: "unwanted", version: "1", release: "1", content: "x"},
	)
	plan := &MediumPlan{
		Repos:      []*rpmRepo{repo.repo},
		Packages:   []string{"chrony"},
		Tools:      ref.String(),
		Compose:    "include:\n  - minimal/manifest.yaml\n",
		Kubernetes: "v1.34.0",
	}
	iso := filepath.Join(t.TempDir(), "medium.iso")
	var verified []string
	src := &Sources{HTTP: k8sHTTP(g, ref.registry), VerifyImages: func(_ context.Context, refs []string) error {
		verified = refs
		return nil
	}}
	if err := src.BuildMedium(context.Background(), plan, iso); err != nil {
		t.Fatal(err)
	}
	if len(verified) != 7 {
		t.Errorf("the signatures of %d images were checked, not 7: %v", len(verified), verified)
	}
	for _, v := range verified {
		if !strings.HasPrefix(v, registryK8s+"/") || !strings.Contains(v, "@sha256:") {
			t.Errorf("%s is not checked by its digest", v)
		}
	}
	fsys := readISO(t, iso)
	if got := strings.TrimRight(fsys.Label(), "\x00 "); got != mediumLabel {
		t.Errorf("the medium's label is %q", got)
	}
	if got := strings.Join(listDir(t, fsys, "."), " "); !strings.EqualFold(got, "images repo tools") {
		t.Errorf("the medium holds %s", got)
	}
	packages := listDir(t, fsys, "/repo/Packages")
	for _, name := range []string{"podman", "libx", "kernel", "chrony"} {
		if !slices.ContainsFunc(packages, func(p string) bool { return strings.HasPrefix(strings.ToLower(p), name+"-") }) {
			t.Errorf("the medium lacks %s: %v", name, packages)
		}
	}
	if slices.ContainsFunc(packages, func(p string) bool { return strings.HasPrefix(strings.ToLower(p), "unwanted") }) {
		t.Errorf("the medium holds a package nothing asked for: %v", packages)
	}
	if images := listDir(t, fsys, "/images"); len(images) != 8 {
		t.Errorf("the medium holds %v, not seven images and their list", images)
	}
	if !slices.ContainsFunc(listDir(t, fsys, "/repo/repodata"), func(n string) bool { return strings.EqualFold(n, "filelists.xml.gz") }) {
		t.Error("the medium's repository has no file lists")
	}
	if !slices.Contains(listDir(t, fsys, "/repo/repodata"), "primary.xml.gz") && !slices.Contains(listDir(t, fsys, "/repo/repodata"), "PRIMARY.XML.GZ") {
		t.Error("the medium's repository has no package list")
	}
	left, err := filepath.Glob(filepath.Join(filepath.Dir(iso), mediumTempPrefix+"*"))
	if err != nil || len(left) != 0 {
		t.Errorf("the working folder was left: %v %v", left, err)
	}
}

// A medium of pinned images alone, as a Talos bake's, holds each as an OCI layout tar whose index
// names the platform the imager looks for, and needs no tools image.
func TestBuildMediumOfPinnedImages(t *testing.T) {
	t.Parallel()
	g, ref := fakeRegistry(t, layerOf(t, map[string]string{"usr/bin/imager": "#!/bin/sh\n"}))
	index, err := g.manifest(t.Context(), ref, ref.tag)
	if err != nil {
		t.Fatal(err)
	}
	ref.tag, ref.digest = "", sha256Digest(index)
	repo := newFixtureRepo(t, true,
		fixturePackage{name: "podman", version: "5", release: "1", content: "podman rpm"},
		fixturePackage{name: "crun", version: "1", release: "1", content: "x"},
	)
	plan := &MediumPlan{
		Repos: []*rpmRepo{repo.repo}, Tooling: imagerTooling,
		Images: []MediumImage{{Ref: ref.String(), Name: "localhost/imager:pinned"}},
	}
	iso := filepath.Join(t.TempDir(), "medium.iso")
	if err = (&Sources{HTTP: g.http}).BuildMedium(t.Context(), plan, iso); err != nil {
		t.Fatal(err)
	}
	fsys := readISO(t, iso)
	if got := strings.Join(listDir(t, fsys, "."), " "); !strings.EqualFold(got, "images repo") {
		t.Errorf("the medium holds %s", got)
	}
	if got := listDir(t, fsys, "/images"); len(got) != 1 || !strings.EqualFold(got[0], "00.tar") {
		t.Errorf("the medium holds %v, not the one image", got)
	}
	img, err := g.image(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	layoutIndex, err := ociIndex(img, "localhost/imager:pinned")
	if err != nil || !strings.Contains(string(layoutIndex), `"platform":{"architecture":"amd64","os":"linux"}`) {
		t.Errorf("the layout's index is %s, %v", layoutIndex, err)
	}
	// A tag can move, so it is no pin.
	ref.digest = ""
	ref.tag = "stream10"
	plan.Images[0].Ref = ref.String()
	if err = (&Sources{HTTP: g.http}).BuildMedium(t.Context(), plan, filepath.Join(t.TempDir(), "x.iso")); err == nil || !strings.Contains(err.Error(), "by its digest") {
		t.Errorf("an image by its tag gave %v", err)
	}
}

func TestBuildMediumFailureLeavesNothing(t *testing.T) {
	t.Parallel()
	g, ref := fakeRegistry(t, layerOf(t, map[string]string{composeDir + "minimal/manifest.yaml": "packages:\n  - kernel\n", "usr/libexec/bootc-base-imagectl": "x"}))
	repo := newFixtureRepo(t, true, fixturePackage{name: "podman", version: "5", release: "1"})
	plan := &MediumPlan{Repos: []*rpmRepo{repo.repo}, Tools: ref.String(), Compose: "include:\n  - minimal/manifest.yaml\n"}
	dir := t.TempDir()
	iso := filepath.Join(dir, "medium.iso")
	// kernel, rpm-ostree and the rest are not in the repository, so the build fails after the tools.
	if err := (&Sources{HTTP: g.http}).BuildMedium(context.Background(), plan, iso); err == nil {
		t.Fatal("a repository without the packages built a medium")
	}
	left, _ := os.ReadDir(dir)
	if len(left) != 0 {
		t.Errorf("a failed build left %v", left)
	}
}

func TestBuildMediumFailsOnAnImageWithoutASignature(t *testing.T) {
	t.Parallel()
	g, ref := fakeRegistry(t, layerOf(t, map[string]string{composeDir + "minimal/manifest.yaml": "packages:\n  - kernel\n", "usr/libexec/bootc-base-imagectl": "x"}))
	repo := newFixtureRepo(t, true,
		fixturePackage{name: "podman", version: "5", release: "1", content: "x"},
		fixturePackage{name: "rpm-ostree", version: "1", release: "1", content: "x"},
		fixturePackage{name: "bootc", version: "1", release: "1", content: "x"},
		fixturePackage{name: "ostree", version: "1", release: "1", content: "x"},
		fixturePackage{name: "skopeo", version: "1", release: "1", content: "x"},
		fixturePackage{name: "crun", version: "1", release: "1", content: "x"},
		fixturePackage{name: "kernel", version: "6", release: "1", content: "x"},
	)
	plan := &MediumPlan{Repos: []*rpmRepo{repo.repo}, Tools: ref.String(), Compose: "include:\n  - minimal/manifest.yaml\n", Kubernetes: "v1.34.0"}
	dir := t.TempDir()
	iso := filepath.Join(dir, "medium.iso")
	src := &Sources{HTTP: k8sHTTP(g, ref.registry), VerifyImages: func(context.Context, []string) error {
		return errors.New("no signature of Kubernetes' release")
	}}
	err := src.BuildMedium(context.Background(), plan, iso)
	if err == nil || !strings.Contains(err.Error(), "no signature") {
		t.Fatalf("an image without a signature built a medium: %v", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("a failed build left %v", left)
	}
}

func TestCheckRoomRefusesWhatDoesNotFit(t *testing.T) {
	t.Parallel()
	if _, known := freeSpace(t.TempDir()); !known {
		t.Skip("free space is not known here")
	}
	err := checkRoom(t.TempDir(), []bigFile{{name: "x", size: 1 << 60}})
	if err == nil || !strings.Contains(err.Error(), "MiB free") {
		t.Errorf("a medium of an exabyte was not refused: %v", err)
	}
	if err = checkRoom(t.TempDir(), []bigFile{{name: "x", size: 1 << 20}}); err != nil {
		t.Errorf("a small medium was refused: %v", err)
	}
}
