package templates

import (
	"context"
	"os"
	"path/filepath"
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
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	slices.Sort(names)
	return names
}

func TestBuildMedium(t *testing.T) {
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
		fixturePackage{name: "kernel", version: "6", release: "1", content: "kernel rpm"},
		fixturePackage{name: "chrony", version: "4", release: "1", content: "chrony rpm"},
		fixturePackage{name: "unwanted", version: "1", release: "1", content: "x"},
	)
	plan := &MediumPlan{
		Repos:    []*rpmRepo{repo.repo},
		Packages: []string{"chrony"},
		Tools:    ref.String(),
		Compose:  "include:\n  - minimal/manifest.yaml\n",
	}
	iso := filepath.Join(t.TempDir(), "medium.iso")
	if err := (&Sources{HTTP: g.http}).BuildMedium(context.Background(), plan, iso); err != nil {
		t.Fatal(err)
	}
	fsys := readISO(t, iso)
	if got := strings.TrimRight(fsys.Label(), "\x00 "); got != mediumLabel {
		t.Errorf("the medium's label is %q", got)
	}
	if got := strings.Join(listDir(t, fsys, "."), " "); !strings.EqualFold(got, "keys repo tools") {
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
	if !slices.Contains(listDir(t, fsys, "/repo/repodata"), "primary.xml.gz") && !slices.Contains(listDir(t, fsys, "/repo/repodata"), "PRIMARY.XML.GZ") {
		t.Errorf("the medium's repository has no package list")
	}
	left, err := filepath.Glob(filepath.Join(filepath.Dir(iso), mediumTempPrefix+"*"))
	if err != nil || len(left) != 0 {
		t.Errorf("the working folder was left: %v %v", left, err)
	}
}

func TestBuildMediumFailureLeavesNothing(t *testing.T) {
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
