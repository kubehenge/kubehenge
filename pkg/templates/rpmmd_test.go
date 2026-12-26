package templates

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"

	"github.com/klauspost/compress/zstd"
)

// fixturePackage is a package of a fixture repository.
type fixturePackage struct {
	name, version, release    string
	provides, requires, files []string
	content                   string
}

func (f *fixturePackage) xml(sum string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, `<package type="rpm"><name>%s</name><arch>x86_64</arch><version epoch="0" ver="%s" rel="%s"/>`, f.name, f.version, f.release)
	fmt.Fprintf(&sb, `<checksum type="sha256" pkgid="YES">%s</checksum><size package="%d" installed="1" archive="1"/>`, sum, len(f.content))
	fmt.Fprintf(&sb, `<location xml:base="https://elsewhere.example/" href="Packages/%s-%s-%s.x86_64.rpm"/><format>`, f.name, f.version, f.release)
	sb.WriteString("<rpm:provides>")
	for _, p := range append([]string{f.name}, f.provides...) {
		fmt.Fprintf(&sb, `<rpm:entry name="%s"/>`, p)
	}
	sb.WriteString("</rpm:provides><rpm:requires>")
	for _, r := range f.requires {
		fmt.Fprintf(&sb, `<rpm:entry name="%s"/>`, r)
	}
	sb.WriteString("</rpm:requires>")
	for _, file := range f.files {
		fmt.Fprintf(&sb, "<file>%s</file>", file)
	}
	sb.WriteString("</format></package>")
	return sb.String()
}

// fixtureRepo serves packages as a signed rpm-md repository, and gives its repository, the signing
// key and what a test can break.
type fixtureRepo struct {
	repo       *rpmRepo
	entity     *openpgp.Entity
	server     *httptest.Server
	badPrimary bool
}

func newFixtureRepo(t *testing.T, signed bool, packages ...fixturePackage) *fixtureRepo {
	t.Helper()
	entity, err := openpgp.NewEntity("fixture", "", "fixture@example.invalid", nil)
	if err != nil {
		t.Fatal(err)
	}
	var key bytes.Buffer
	w, err := armor.Encode(&key, openpgp.PublicKeyType, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = entity.Serialize(w); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	files := map[string][]byte{}
	var primary bytes.Buffer
	primary.WriteString(`<?xml version="1.0"?><metadata xmlns="http://linux.duke.edu/metadata/common" xmlns:rpm="http://linux.duke.edu/metadata/rpm">`)
	for i := range packages {
		p := &packages[i]
		rpm := []byte(p.content)
		files[fmt.Sprintf("/Packages/%s-%s-%s.x86_64.rpm", p.name, p.version, p.release)] = rpm
		primary.WriteString(p.xml(sha256Hex(rpm)))
	}
	primary.WriteString("</metadata>")
	// The publisher's file lists, each package's entry named by its checksum as pkgid.
	var lists bytes.Buffer
	lists.WriteString(`<?xml version="1.0"?><filelists xmlns="http://linux.duke.edu/metadata/filelists">`)
	for i := range packages {
		p := &packages[i]
		fmt.Fprintf(&lists, `<package pkgid="%s" name="%s" arch="x86_64"><version epoch="0" ver="%s" rel="%s"/>`, sha256Hex([]byte(p.content)), p.name, p.version, p.release)
		for _, file := range p.files {
			fmt.Fprintf(&lists, "<file>%s</file>", file)
		}
		lists.WriteString("</package>")
	}
	lists.WriteString("</filelists>")
	var zippedLists bytes.Buffer
	lw := gzip.NewWriter(&zippedLists)
	_, _ = lw.Write(lists.Bytes())
	_ = lw.Close()
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	_, _ = zw.Write(primary.Bytes())
	_ = zw.Close()
	repomd := fmt.Sprintf(`<repomd xmlns="http://linux.duke.edu/metadata/repo"><data type="primary"><checksum type="sha256">%s</checksum><location href="repodata/primary.xml.gz"/></data><data type="filelists"><checksum type="sha256">%s</checksum><location href="repodata/filelists.xml.gz"/></data></repomd>`, sha256Hex(zipped.Bytes()), sha256Hex(zippedLists.Bytes()))
	files["/repodata/repomd.xml"] = []byte(repomd)
	files["/repodata/primary.xml.gz"] = zipped.Bytes()
	files["/repodata/filelists.xml.gz"] = zippedLists.Bytes()
	var sig bytes.Buffer
	if err = openpgp.ArmoredDetachSign(&sig, entity, strings.NewReader(repomd), nil); err != nil {
		t.Fatal(err)
	}
	files["/repodata/repomd.xml.asc"] = sig.Bytes()
	f := &fixtureRepo{entity: entity}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if f.badPrimary && strings.HasSuffix(r.URL.Path, "primary.xml.gz") {
			b = append(append([]byte{}, b...), 0)
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(f.server.Close)
	f.repo = &rpmRepo{
		id: "fixture", url: f.server.URL, key: key.String(),
		fingerprints: []string{fingerprint(entity)}, signedMetadata: signed,
	}
	return f
}

func poolOf(t *testing.T, repo *fixtureRepo) *pool {
	t.Helper()
	pkgs, err := (&Sources{HTTP: http.DefaultClient}).readRepo(context.Background(), repo.repo)
	if err != nil {
		t.Fatal(err)
	}
	return newPool(pkgs)
}

func names(pkgs []*rpmPackage) string {
	out := make([]string, 0, len(pkgs))
	for _, p := range pkgs {
		out = append(out, p.name+"-"+p.version)
	}
	return strings.Join(out, " ")
}

func TestResolveNewestAndDependencies(t *testing.T) {
	t.Parallel()
	repo := newFixtureRepo(t, true,
		fixturePackage{name: "app", version: "1.9", release: "1", requires: []string{"libx.so.1()(64bit)", "rpmlib(PayloadIsZstd)", "/usr/bin/tool"}},
		fixturePackage{name: "app", version: "1.10", release: "1", requires: []string{"libx.so.1()(64bit)", "rpmlib(PayloadIsZstd)", "/usr/bin/tool"}},
		fixturePackage{name: "libx", version: "2", release: "1", provides: []string{"libx.so.1()(64bit)"}},
		fixturePackage{name: "tools", version: "3", release: "1", files: []string{"/usr/bin/tool"}},
	)
	got, err := poolOf(t, repo).resolve([]string{"app"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "app-1.10 libx-2 tools-3"; names(got) != want {
		t.Errorf("resolved %s, want %s", names(got), want)
	}
}

func TestResolvePinnedVersion(t *testing.T) {
	t.Parallel()
	repo := newFixtureRepo(t, false,
		fixturePackage{name: "kubelet", version: "1.35.1", release: "1"},
		fixturePackage{name: "kubelet", version: "1.35.2", release: "1"},
	)
	got, err := poolOf(t, repo).resolve([]string{"kubelet"}, map[string]string{"kubelet": "1.35.1"})
	if err != nil || names(got) != "kubelet-1.35.1" {
		t.Errorf("resolved %s, %v", names(got), err)
	}
	if _, err = poolOf(t, repo).resolve([]string{"kubelet"}, map[string]string{"kubelet": "1.36.0"}); err == nil {
		t.Error("a version the repository lacks was resolved")
	}
}

func TestResolveMissingProvider(t *testing.T) {
	t.Parallel()
	repo := newFixtureRepo(t, false,
		fixturePackage{name: "app", version: "1", release: "1", requires: []string{"libgone.so.1()(64bit)"}},
	)
	if _, err := poolOf(t, repo).resolve([]string{"app"}, nil); err == nil || !strings.Contains(err.Error(), "libgone") {
		t.Errorf("a requirement nothing provides: %v", err)
	}
	if _, err := poolOf(t, repo).resolve([]string{"nothing"}, nil); err == nil {
		t.Error("a package the repository lacks was resolved")
	}
}

func TestResolveRichDependency(t *testing.T) {
	t.Parallel()
	repo := newFixtureRepo(t, false,
		fixturePackage{name: "app", version: "1", release: "1", requires: []string{"(libx >= 2 or liby)", "(policy if selinux)"}},
		fixturePackage{name: "libx", version: "2", release: "1"},
		fixturePackage{name: "liby", version: "9", release: "1"},
	)
	got, err := poolOf(t, repo).resolve([]string{"app"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "app-1 libx-2"; names(got) != want {
		t.Errorf("resolved %s, want %s", names(got), want)
	}
}

func TestResolveRichDependencyOnBracketedName(t *testing.T) {
	t.Parallel()
	repo := newFixtureRepo(t, false,
		fixturePackage{name: "python3-requests", version: "2.32.4", release: "1", requires: []string{"(python3.12dist(urllib3) &lt; 3~~ with python3.12dist(urllib3) >= 1.21.1)"}},
		fixturePackage{name: "python3-urllib3", version: "1.26.19", release: "1", provides: []string{"python3.12dist(urllib3)"}},
	)
	got, err := poolOf(t, repo).resolve([]string{"python3-requests"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "python3-requests-2.32.4 python3-urllib3-1.26.19"; names(got) != want {
		t.Errorf("resolved %s, want %s", names(got), want)
	}
}

func TestRepositorySignatureIsChecked(t *testing.T) {
	t.Parallel()
	repo := newFixtureRepo(t, true, fixturePackage{name: "app", version: "1", release: "1"})
	src := &Sources{HTTP: http.DefaultClient}
	if _, err := src.readRepo(context.Background(), repo.repo); err != nil {
		t.Fatalf("a signed repository: %v", err)
	}
	other := newFixtureRepo(t, true, fixturePackage{name: "app", version: "1", release: "1"})
	repo.repo.key, repo.repo.fingerprints = other.repo.key, other.repo.fingerprints
	if _, err := src.readRepo(context.Background(), repo.repo); err == nil {
		t.Error("a repository signed by another key was accepted")
	}
}

func TestMetadataChecksumIsChecked(t *testing.T) {
	t.Parallel()
	repo := newFixtureRepo(t, false, fixturePackage{name: "app", version: "1", release: "1"})
	repo.badPrimary = true
	if _, err := (&Sources{HTTP: http.DefaultClient}).readRepo(context.Background(), repo.repo); err == nil {
		t.Error("primary metadata that does not match repomd.xml was accepted")
	}
}

func TestPackageChecksumIsChecked(t *testing.T) {
	t.Parallel()
	repo := newFixtureRepo(t, false, fixturePackage{name: "app", version: "1", release: "1", content: "rpm"})
	src := &Sources{HTTP: http.DefaultClient}
	pkgs, err := src.readRepo(context.Background(), repo.repo)
	if err != nil {
		t.Fatal(err)
	}
	dst, err := os.Create(filepath.Join(t.TempDir(), "pkg.rpm"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dst.Close() }()
	if err = src.download(context.Background(), pkgs[0], dst); err != nil {
		t.Fatalf("a package: %v", err)
	}
	pkgs[0].size++
	if err = src.download(context.Background(), pkgs[0], dst); err == nil {
		t.Error("a package of another size than its metadata gives was accepted")
	}
	pkgs[0].size--
	pkgs[0].sha256 = strings.Repeat("0", 64)
	if err = src.download(context.Background(), pkgs[0], dst); err == nil {
		t.Error("a package that does not match its checksum was accepted")
	}
}

func TestWriteRepoMetadataReadsBack(t *testing.T) {
	t.Parallel()
	repo := newFixtureRepo(t, false,
		fixturePackage{name: "app", version: "1", release: "1", requires: []string{"libx"}, content: "app rpm"},
		fixturePackage{name: "libx", version: "2", release: "1", content: "libx rpm"},
	)
	src := &Sources{HTTP: http.DefaultClient}
	pkgs, err := src.readRepo(context.Background(), repo.repo)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err = src.stageEntries(context.Background(), pkgs); err != nil {
		t.Fatal(err)
	}
	lists, err := src.stageFilelists(context.Background(), pkgs)
	if err != nil {
		t.Fatal(err)
	}
	if err = writeRepoMetadata(root, pkgs, lists); err != nil {
		t.Fatal(err)
	}
	primary, err := os.ReadFile(filepath.Join(root, "repodata", "primary.xml.gz")) //nolint:gosec // the test's own folder
	if err != nil {
		t.Fatal(err)
	}
	back, err := parsePrimary(&rpmRepo{id: "medium"}, primary, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(back) != 2 || back[0].href != "Packages/app-1-1.x86_64.rpm" || back[0].sha256 != pkgs[0].sha256 {
		t.Errorf("the medium's package list is %+v", back)
	}
	if strings.Contains(string(primary), "elsewhere.example") {
		t.Error("the medium's list points to the repository it was made from")
	}
}

func TestStageEntriesFillsOnlyThePackagesKept(t *testing.T) {
	t.Parallel()
	repo := newFixtureRepo(t, false,
		fixturePackage{name: "bash", version: "5", release: "1", content: "bash rpm"},
		fixturePackage{name: "other", version: "1", release: "1", content: "other rpm"},
	)
	src := &Sources{HTTP: http.DefaultClient}
	pkgs, err := src.readRepo(context.Background(), repo.repo)
	if err != nil {
		t.Fatal(err)
	}
	if pkgs[0].raw != "" || pkgs[1].raw != "" {
		t.Fatal("the package list kept entries before any package was chosen")
	}
	if err = src.stageEntries(context.Background(), pkgs[:1]); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pkgs[0].raw, "<name>bash</name>") || pkgs[1].raw != "" {
		t.Errorf("entries are %q and %q", pkgs[0].raw, pkgs[1].raw)
	}
}

func TestThePackageListLeavesOutKernelSymbols(t *testing.T) {
	t.Parallel()
	repo := newFixtureRepo(t, false, fixturePackage{
		name: "kernel-core", version: "6", release: "1", content: "kernel rpm",
		provides: []string{"kernel(printk)", "modalias(pci:v00008086)", "kmod(xfs.ko)", "kernel-uname-r"},
	})
	pkgs, err := (&Sources{HTTP: http.DefaultClient}).readRepo(t.Context(), repo.repo)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"kernel-core", "kmod(xfs.ko)", "kernel-uname-r"}; !slices.Equal(pkgs[0].provides, want) {
		t.Errorf("the kernel provides %q, want %q", pkgs[0].provides, want)
	}
}

func TestFilelistsKeepOnlyThePackagesKept(t *testing.T) {
	t.Parallel()
	repo := newFixtureRepo(t, false,
		fixturePackage{name: "bash", version: "5", release: "1", files: []string{"/bin/sh", "/usr/bin/bash"}, content: "bash rpm"},
		fixturePackage{name: "other", version: "1", release: "1", files: []string{"/usr/bin/other"}, content: "other rpm"},
	)
	src := &Sources{HTTP: http.DefaultClient}
	pkgs, err := src.readRepo(context.Background(), repo.repo)
	if err != nil {
		t.Fatal(err)
	}
	kept := pkgs[:1]
	if err = src.stageEntries(context.Background(), kept); err != nil {
		t.Fatal(err)
	}
	lists, err := src.stageFilelists(context.Background(), kept)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err = writeRepoMetadata(root, kept, lists); err != nil {
		t.Fatal(err)
	}
	zipped, err := os.ReadFile(filepath.Join(root, "repodata", "filelists.xml.gz")) //nolint:gosec // the test's own folder
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(zipped))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if !strings.Contains(text, "<file>/bin/sh</file>") || !strings.Contains(text, `pkgid="`+kept[0].sha256+`"`) {
		t.Errorf("the medium's file lists lack bash's /bin/sh: %s", text)
	}
	if strings.Contains(text, "other") || !strings.Contains(text, `packages="1"`) {
		t.Errorf("the medium's file lists hold a package that was not kept: %s", text)
	}
	md, err := os.ReadFile(filepath.Join(root, "repodata", "repomd.xml")) //nolint:gosec // the test's own folder
	if err != nil || !strings.Contains(string(md), `<data type="filelists">`) || !strings.Contains(string(md), sha256Hex(zipped)) {
		t.Errorf("repomd.xml does not sum the file lists: %s %v", md, err)
	}
	// A package the publisher's file lists lack fails the build.
	pkgs[1].sha256 = strings.Repeat("0", 64)
	if _, err = src.stageFilelists(context.Background(), pkgs[1:]); err == nil {
		t.Error("a package without a file list entry was accepted")
	}
}

func TestFilelistsChecksumIsChecked(t *testing.T) {
	t.Parallel()
	repo := newFixtureRepo(t, false, fixturePackage{name: "app", version: "1", release: "1", content: "rpm"})
	src := &Sources{HTTP: http.DefaultClient}
	pkgs, err := src.readRepo(context.Background(), repo.repo)
	if err != nil {
		t.Fatal(err)
	}
	repo.repo.filelistsSum = strings.Repeat("0", 64)
	if _, err = src.stageFilelists(context.Background(), pkgs); err == nil {
		t.Error("file lists that do not match repomd.xml were accepted")
	}
}

func TestRpmvercmp(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"1.10", "1.9", 1},
		{"1.0", "1.0", 0},
		{"1.0a", "1.0", 1},
		{"1.0~rc1", "1.0", -1},
		{"1.0^git1", "1.0", 1},
		{"2", "10", -1},
		{"1.0", "1.0.1", -1},
		{"a", "1", -1},
		{"007", "7", 0},
	} {
		if got := rpmvercmp(c.a, c.b); got != c.want {
			t.Errorf("rpmvercmp(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestParsePrimaryReadsZstd(t *testing.T) {
	t.Parallel()
	p := fixturePackage{name: "containerd", version: "2", release: "1", content: "x"}
	plain := `<?xml version="1.0"?><metadata xmlns="http://linux.duke.edu/metadata/common" xmlns:rpm="http://linux.duke.edu/metadata/rpm">` + p.xml(sha256Hex([]byte(p.content))) + "</metadata>"
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := parsePrimary(&rpmRepo{id: "epel"}, enc.EncodeAll([]byte(plain), nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].name != "containerd" {
		t.Errorf("a zstd package list read as %+v", got)
	}
}
