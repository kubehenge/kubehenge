package templates

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/diskfs/go-diskfs/backend/file"
	"github.com/diskfs/go-diskfs/filesystem/iso9660"
	"golang.org/x/sync/errgroup"
)

// A bake's VM has no network device. Everything it installs comes from its medium, a second CD that
// the runner, the appliance or the controller, fills from the publishers and checks while it
// downloads: the packages in a repository of their own, the tools image's compose files, the
// control-plane images of a kubeadm node, and the keys that sign the packages.
const (
	// mediumLabel is the volume label build.sh and images.sh mount the medium by.
	mediumLabel = "kubemedium"
	// mediumDevice is the medium's CD drive, beside bakeDevice's seed.
	mediumDevice = "ide3"
	// mediumFormat names the medium's ISO in the storage, by the VM it belongs to.
	mediumFormat = "kubehenge-medium-%d.iso"
	// mediumDownloads is how many packages are downloaded at once.
	mediumDownloads = 4
	// mediumTempPrefix names the runner's folders of a medium under way.
	mediumTempPrefix = "kubehenge-medium-"
	mediumRepoDir    = "repo"
	mediumToolsDir   = "tools"
	mediumImagesDir  = "images"
)

// MediumPlan is what a bake's medium holds.
type MediumPlan struct {
	// Repos are the repositories the packages come from.
	Repos []*rpmRepo
	// Packages are the packages the build installs beyond the compose set, and Pins the versions of
	// those that must be one.
	Packages []string
	Pins     map[string]string
	// Tooling are the packages the builder installs to run the build, whose dependencies the
	// medium holds too. None means builderTooling.
	Tooling []string
	// Tools is the pinned image of bootc-base-imagectl and its manifests, and Compose the manifest
	// the root file system is composed from, whose packages the medium holds too. A plan with no
	// Tools composes nothing.
	Tools   string
	Compose string
	// Images are pinned images the builder runs or reads, each as an OCI layout tar in the
	// medium's images folder, numbered in this order.
	Images []MediumImage
	// Kubernetes, if set, is the release whose control-plane images the medium carries.
	Kubernetes string
}

// MediumImage is an image of the medium: Ref is its address with a digest, and Name the name a
// builder that loads the layout gives it.
type MediumImage struct{ Ref, Name string }

// composeManifest is the generated manifest's name below composeDir.
const composeManifest = "kubehenge-node.yaml"

// BuildMedium downloads and checks everything the plan names and packs it into an ISO image at iso.
// Everything it makes besides the image is removed again, and a failure leaves no image.
func (s *Sources) BuildMedium(ctx context.Context, plan *MediumPlan, iso string) (err error) {
	// The medium's downloads are gigabytes, which the timeout of a metadata request would cut off.
	untimed := *s
	client := *s.HTTP
	client.Timeout = 0
	untimed.HTTP = &client
	s = &untimed
	logf := logFrom(ctx)
	work, err := os.MkdirTemp(filepath.Dir(iso), mediumTempPrefix+"*")
	if err != nil {
		return fmt.Errorf("making the medium's folder: %w", err)
	}
	defer func() {
		_ = os.RemoveAll(work)
		if err != nil {
			_ = os.Remove(iso)
		}
	}()
	reg := &registry{http: s.HTTP}
	var tools []string
	if plan.Tools != "" {
		if tools, err = stageTools(ctx, reg, plan, filepath.Join(work, mediumToolsDir)); err != nil {
			return err
		}
	}
	packages, err := s.resolvePackages(ctx, plan, tools)
	if err != nil {
		return err
	}
	logf("the medium takes %d packages from %d repositories", len(packages), len(plan.Repos))
	if err = s.stageEntries(ctx, packages); err != nil {
		return err
	}
	lists, err := s.stageFilelists(ctx, packages)
	if err != nil {
		return err
	}
	if err = writeRepoMetadata(filepath.Join(work, mediumRepoDir), packages, lists); err != nil {
		return err
	}
	// libdnf, which rpm-ostree composes with, never fetches the keys of a local repository: it
	// looks for each one in the repository's own folder, by the name of its file.
	if err = stageKeys(plan, filepath.Join(work, mediumRepoDir)); err != nil {
		return err
	}
	big := s.packageFiles(packages)
	for i, im := range plan.Images {
		f, ierr := pinnedImageFile(ctx, reg, im, i)
		if ierr != nil {
			return ierr
		}
		big = append(big, f)
	}
	if plan.Kubernetes != "" {
		images, ierr := s.imageFiles(ctx, reg, plan.Kubernetes, work)
		if ierr != nil {
			return ierr
		}
		big = append(big, images...)
	}
	// The big files are not staged. Each has a place of its size in the image, which the downloads
	// then fill, so that the medium never exists twice on the disk.
	if err = checkRoom(filepath.Dir(iso), big); err != nil {
		return err
	}
	logf("packing the medium")
	return packMedium(ctx, work, iso, big, logf)
}

// bigFile is a file of the medium too big to be held twice. It has a place of its size in the
// image, which fill writes exactly size bytes into, checked as they arrive.
type bigFile struct {
	// name is the file's path below the medium's root.
	name string
	size int64
	fill func(ctx context.Context, w *placeWriter) error
}

// packageFiles are the packages, each downloaded straight into the image.
func (s *Sources) packageFiles(packages []*rpmPackage) []bigFile {
	out := make([]bigFile, 0, len(packages))
	for _, p := range packages {
		out = append(out, bigFile{
			name: path.Join(mediumRepoDir, mediumPackages, p.filename()), size: p.size,
			fill: func(ctx context.Context, w *placeWriter) error { return s.download(ctx, p, w) },
		})
	}
	return out
}

// mediumOverhead is what the image takes beyond its big files: the metadata, the tools, the keys
// and the file system's own structures.
const mediumOverhead = 128 << 20

// readBits are the permission bits every staged file gets, and permBits the ones a file keeps.
const (
	readBits fs.FileMode = 0o444
	permBits             = 0o777
	mebibyte             = 1 << 20
)

// checkRoom refuses a medium that does not fit the free space of the disk dir is on.
func checkRoom(dir string, big []bigFile) error {
	need := int64(mediumOverhead)
	for _, f := range big {
		need += f.size
	}
	free, known := freeSpace(dir)
	if known && free < uint64(need) {
		return fmt.Errorf("%s has %d MiB free and the medium needs %d MiB. Free space or set TMPDIR to a larger disk", dir, free/mebibyte, need/mebibyte)
	}
	return nil
}

// stageTools writes bootc-base-imagectl and its manifests, read from the pinned tools image, and
// returns the packages the plan's manifest asks for.
func stageTools(ctx context.Context, reg *registry, plan *MediumPlan, dir string) ([]string, error) {
	ref, err := parseImageRef(plan.Tools)
	if err != nil {
		return nil, err
	}
	img, err := reg.image(ctx, ref)
	if err != nil {
		return nil, err
	}
	files, err := reg.imageFiles(ctx, img, composeDir, "usr/libexec/bootc-base-imagectl")
	if err != nil {
		return nil, err
	}
	if _, ok := files["usr/libexec/bootc-base-imagectl"]; !ok {
		return nil, fmt.Errorf("%s holds no bootc-base-imagectl", ref)
	}
	files[composeDir+composeManifest] = imageFile{Mode: publicFile, Data: []byte(plan.Compose)}
	for name, f := range files {
		if err = writeStaged(filepath.Join(dir, filepath.FromSlash(name)), f.Data, fs.FileMode(f.Mode&permBits)); err != nil {
			return nil, err
		}
	}
	return composePackages(files, composeManifest)
}

// pinnedImageFile plans the image as the i-th layout tar of the medium. The registry must serve
// the digest the image's address names.
func pinnedImageFile(ctx context.Context, reg *registry, im MediumImage, i int) (bigFile, error) {
	ref, err := parseImageRef(im.Ref)
	if err != nil {
		return bigFile{}, err
	}
	if ref.digest == "" {
		return bigFile{}, fmt.Errorf("image %s: the medium takes only an image by its digest", im.Ref)
	}
	img, err := reg.image(ctx, ref)
	if err != nil {
		return bigFile{}, err
	}
	size, err := ociLayoutSize(img, im.Name)
	if err != nil {
		return bigFile{}, err
	}
	return bigFile{
		name: path.Join(mediumImagesDir, fmt.Sprintf("%02d.tar", i)), size: size,
		fill: func(ctx context.Context, w *placeWriter) error { return writeOCILayout(ctx, reg, img, im.Name, w) },
	}, nil
}

// builderTooling is what the builder installs to compose and install the image. crun is named since
// podman runs it by default, while its dependency on a runtime also takes runc, which a kubeadm
// medium carries for the node.
var builderTooling = []string{"podman", "crun", "rpm-ostree", "bootc", "ostree", "skopeo"}

// resolvePackages reads the repositories and resolves everything the build installs.
func (s *Sources) resolvePackages(ctx context.Context, plan *MediumPlan, composed []string) ([]*rpmPackage, error) {
	var all []*rpmPackage
	for _, repo := range plan.Repos {
		pkgs, err := s.readRepo(ctx, repo)
		if err != nil {
			return nil, err
		}
		all = append(all, pkgs...)
	}
	tooling := plan.Tooling
	if tooling == nil {
		tooling = builderTooling
	}
	wanted := slices.Concat(tooling, composed, plan.Packages)
	slices.Sort(wanted)
	return newPool(all).resolve(slices.Compact(wanted), plan.Pins)
}

// stageKeys writes the keys of the repositories, each once.
func stageKeys(plan *MediumPlan, dir string) error {
	written := map[string]bool{}
	for _, r := range plan.Repos {
		name := r.keyName
		if name == "" {
			name = r.id
		}
		if written[name] {
			continue
		}
		written[name] = true
		if err := writeStaged(filepath.Join(dir, name+".asc"), []byte(r.key), publicFile); err != nil {
			return err
		}
	}
	return nil
}

func writeStaged(name string, data []byte, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(name), publicDir); err != nil { //nolint:gosec // read by the build's package manager
		return fmt.Errorf("making %s: %w", filepath.Dir(name), err)
	}
	if err := os.WriteFile(name, data, mode|readBits); err != nil {
		return fmt.Errorf("writing %s: %w", name, err)
	}
	return nil
}

// registryK8s is where kubeadm pulls its images from.
const registryK8s = "registry.k8s.io"

// imageFiles plans each control-plane image of the release as an OCI layout tar, which containerd
// imports, named by the address kubeadm asks for. Each image is the one the release's tag holds
// now, and the build checks against kubeadm's own list that none is missing. The list of names is
// written to dir.
func (s *Sources) imageFiles(ctx context.Context, reg *registry, version, dir string) ([]bigFile, error) {
	list, err := s.kubeadmImages(ctx, version)
	if err != nil {
		return nil, err
	}
	var out []bigFile
	var signed []string
	imgs := make([]*image, len(list))
	for i, name := range list {
		ref, perr := parseImageRef(name)
		if perr != nil {
			return nil, perr
		}
		img, ierr := reg.image(ctx, ref)
		if ierr != nil {
			return nil, ierr
		}
		imgs[i] = img
		// The digest of the manifest the tag holds is what is checked, and what the medium holds.
		signed = append(signed, ref.registry+"/"+ref.repository+"@"+img.digest)
	}
	if err = s.verifyImages(ctx, signed); err != nil {
		return nil, err
	}
	for i, name := range list {
		img := imgs[i]
		size, err := ociLayoutSize(img, name)
		if err != nil {
			return nil, err
		}
		out = append(out, bigFile{
			name: path.Join(mediumImagesDir, fmt.Sprintf("%02d.tar", i)), size: size,
			fill: func(ctx context.Context, w *placeWriter) error { return writeOCILayout(ctx, reg, img, name, w) },
		})
	}
	return out, writeStaged(filepath.Join(dir, mediumImagesDir, "list"), []byte(strings.Join(list, "\n")+"\n"), publicFile)
}

// ociIndex is the layout's index.json, which names the image as containerd imports it.
func ociIndex(img *image, name string) ([]byte, error) {
	index, err := json.Marshal(map[string]any{
		"schemaVersion": ociSchemaVersion,
		"manifests": []map[string]any{{
			"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": img.digest, "size": len(img.manifest),
			// The imager picks the image of its architecture from a layout by this.
			"platform":    map[string]string{"os": platformOS, "architecture": platformArch},
			"annotations": map[string]string{"io.containerd.image.name": name, "org.opencontainers.image.ref.name": name},
		}},
	})
	if err != nil {
		return nil, fmt.Errorf("writing the image index: %w", err)
	}
	return index, nil
}

const (
	ociLayoutFile = `{"imageLayoutVersion":"1.0.0"}`
	tarBlock      = 512
	// tarEnd is the two blocks of zeros that end a tar stream.
	tarEnd = 2 * tarBlock
	// ociSchemaVersion is the one version of the OCI image layout and index.
	ociSchemaVersion = 2
)

func ociBlob(digest string) string { return "blobs/sha256/" + strings.TrimPrefix(digest, "sha256:") }

// tarEntry is what a file of n bytes takes in a tar: its header and its data to a block. The names
// of a layout are under 100 characters, so none needs an extended header.
func tarEntry(n int64) int64 { return tarBlock + (n+tarBlock-1)/tarBlock*tarBlock }

// ociLayoutSize is the size writeOCILayout's tar has, known before any layer is downloaded.
func ociLayoutSize(img *image, name string) (int64, error) {
	index, err := ociIndex(img, name)
	if err != nil {
		return 0, err
	}
	size := tarEntry(int64(len(ociLayoutFile))) + tarEntry(int64(len(index))) + tarEntry(int64(len(img.manifest))) + tarEnd
	for _, d := range slices.Concat([]descriptor{img.config}, img.layers) {
		size += tarEntry(d.Size)
	}
	return size, nil
}

// writeOCILayout writes an image, its manifest, config and layers as the registry served them, as
// the tar of an OCI image layout that ctr imports under name. Each blob is streamed, its size from
// its descriptor, and checked against its digest as it arrives.
func writeOCILayout(ctx context.Context, reg *registry, img *image, name string, w io.Writer) error {
	tw := tar.NewWriter(w)
	put := func(name string, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: publicFile, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			return fmt.Errorf("writing %s: %w", name, err)
		}
		if _, err := tw.Write(data); err != nil {
			return fmt.Errorf("writing %s: %w", name, err)
		}
		return nil
	}
	index, err := ociIndex(img, name)
	if err != nil {
		return err
	}
	if err = put("oci-layout", []byte(ociLayoutFile)); err != nil {
		return err
	}
	if err = put("index.json", index); err != nil {
		return err
	}
	if err = put(ociBlob(img.digest), img.manifest); err != nil {
		return err
	}
	for _, d := range slices.Concat([]descriptor{img.config}, img.layers) {
		if err = tw.WriteHeader(&tar.Header{Name: ociBlob(d.Digest), Mode: publicFile, Size: d.Size, Typeflag: tar.TypeReg}); err != nil {
			return fmt.Errorf("writing %s: %w", d.Digest, err)
		}
		if err = reg.blob(ctx, img.ref, d, tw); err != nil {
			return err
		}
	}
	if err = tw.Close(); err != nil {
		return fmt.Errorf("writing the image %s: %w", name, err)
	}
	return nil
}

// skeleton makes the image with every big file in place as zeros, from sparse files of their size.
func skeleton(dir, iso string, big []bigFile) error {
	for _, f := range big {
		name := filepath.Join(dir, filepath.FromSlash(f.name))
		if err := os.MkdirAll(filepath.Dir(name), publicDir); err != nil { //nolint:gosec // read by the build's package manager
			return fmt.Errorf("making %s: %w", filepath.Dir(name), err)
		}
		if err := makeSparse(name, f.size); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(iso, os.O_CREATE|os.O_EXCL|os.O_WRONLY, privateFile) //nolint:gosec // a path the runner chose
	if err != nil {
		return fmt.Errorf("making %s: %w", iso, err)
	}
	if err = f.Close(); err != nil {
		return fmt.Errorf("making %s: %w", iso, err)
	}
	return finishISO(dir, iso)
}

// packMedium writes the files below dir into a new ISO image at iso, labelled mediumLabel, and
// then fills the big files' places in it. Each big file is a sparse file of its size in dir, which
// costs no disk, so the image is the only copy of what is downloaded.
func packMedium(ctx context.Context, dir, iso string, big []bigFile, logf func(string, ...any)) (err error) {
	failed := func(err error) error { return fmt.Errorf("making the medium: %w", err) }
	if err = skeleton(dir, iso, big); err != nil {
		return failed(err)
	}
	if len(big) == 0 {
		return nil
	}
	logf("downloading %d files into the medium", len(big))
	places, err := bigPlaces(iso, big)
	if err != nil {
		return failed(err)
	}
	out, err := os.OpenFile(iso, os.O_WRONLY, 0) //nolint:gosec // the image just made
	if err != nil {
		return failed(err)
	}
	defer func() {
		if cerr := out.Close(); err == nil && cerr != nil {
			err = failed(cerr)
		}
	}()
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(mediumDownloads)
	for i, f := range big {
		g.Go(func() error {
			w := &placeWriter{out: out, off: places[i], room: f.size}
			if ferr := f.fill(gctx, w); ferr != nil {
				return ferr
			}
			if w.done != f.size {
				return fmt.Errorf("%s is %d bytes short of the size its metadata gives", f.name, f.size-w.done)
			}
			return nil
		})
	}
	if err = g.Wait(); err != nil {
		return fmt.Errorf("downloading into the medium: %w", err)
	}
	return nil
}

// placeWriter writes to a place in the image, one the file's size long, and refuses to write past
// it. It is also a WriterAt of that place, for a download that starts over after a failed attempt.
type placeWriter struct {
	out  io.WriterAt
	off  int64
	room int64
	// done is how far into the place the writes have reached. A download that starts over after a
	// failed attempt writes from the start again.
	done int64
	// at is where the next Write goes.
	at int64
}

// WriteAt writes at an offset of the place, never past its end.
func (p *placeWriter) WriteAt(b []byte, off int64) (int, error) {
	if off < 0 || off+int64(len(b)) > p.room {
		return 0, errors.New("more bytes than the medium has room for")
	}
	n, err := p.out.WriteAt(b, p.off+off)
	p.done = max(p.done, off+int64(n))
	if err != nil {
		return n, fmt.Errorf("writing the medium: %w", err)
	}
	return n, nil
}

func (p *placeWriter) Write(b []byte) (int, error) {
	n, err := p.WriteAt(b, p.at)
	p.at += int64(n)
	return n, err
}

func makeSparse(name string, size int64) error {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, publicFile) //nolint:gosec // read by the build's package manager
	if err != nil {
		return fmt.Errorf("making %s: %w", name, err)
	}
	if err = f.Truncate(size); err != nil {
		_ = f.Close()
		return fmt.Errorf("making %s: %w", name, err)
	}
	return f.Close() //nolint:wrapcheck // the caller names the file
}

func finishISO(dir, iso string) (err error) {
	disk, err := file.OpenFromPath(iso, false)
	if err != nil {
		return err //nolint:wrapcheck // the caller says what it was making
	}
	defer func() {
		if cerr := disk.Close(); err == nil {
			err = cerr
		}
	}()
	fsys, err := iso9660.Create(disk, 0, 0, isoBlockSize, dir)
	if err != nil {
		return err //nolint:wrapcheck // as above
	}
	return fsys.Finalize(iso9660.FinalizeOptions{RockRidge: true, Joliet: true, VolumeIdentifier: mediumLabel}) //nolint:misspell,wrapcheck // go-diskfs's name
}

// readISODir reads a folder of the image, whose reader names it in the spelling the volume was
// written with, which Rock Ridge's lower case may or may not be.
func readISODir(fsys *iso9660.FileSystem, dir string) ([]fs.DirEntry, error) {
	entries, err := fsys.ReadDir(dir)
	bare := strings.TrimPrefix(dir, "/")
	for _, try := range []string{strings.ToUpper(dir), bare, strings.ToUpper(bare), "./" + bare} {
		if err == nil {
			break
		}
		entries, err = fsys.ReadDir(try)
	}
	return entries, err //nolint:wrapcheck // the caller names the folder
}

// bigPlaces reads where in the image each big file's data starts.
func bigPlaces(iso string, big []bigFile) ([]int64, error) {
	disk, err := file.OpenFromPath(iso, true)
	if err != nil {
		return nil, err //nolint:wrapcheck // the caller says what it was making
	}
	defer func() { _ = disk.Close() }()
	fsys, err := iso9660.Read(disk, 0, 0, isoBlockSize)
	if err != nil {
		return nil, fmt.Errorf("reading the image: %w", err)
	}
	places := make([]int64, len(big))
	for i, f := range big {
		dir, base := path.Split(f.name)
		entries, err := readISODir(fsys, path.Clean("/"+dir))
		if err != nil {
			return nil, fmt.Errorf("reading %s in the image: %w", dir, err)
		}
		if places[i], err = placeOf(entries, base, f.name); err != nil {
			return nil, err
		}
	}
	return places, nil
}

// placeOf is where the file base of a folder's entries starts in the image.
func placeOf(entries []fs.DirEntry, base, name string) (int64, error) {
	for _, e := range entries {
		// Without Rock Ridge a reader sees the upper-case name of the standard.
		if !strings.EqualFold(e.Name(), base) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return 0, fmt.Errorf("reading %s in the image: %w", name, err)
		}
		stat, ok := info.Sys().(*iso9660.StatT)
		if !ok {
			return 0, fmt.Errorf("%s has no place in the image", name)
		}
		return int64(stat.Location) * isoBlockSize, nil
	}
	return 0, fmt.Errorf("%s is not in the image", name)
}

// kubeadmConstants is where a release's kubeadm names the versions of the images besides the
// control plane's own, which carry the release's.
const kubeadmConstants = "https://raw.githubusercontent.com/kubernetes/kubernetes/%s/cmd/kubeadm/app/constants/constants.go"

var (
	etcdVersion    = regexp.MustCompile(`(?m)^\s*DefaultEtcdVersion\s*=\s*"([^"]+)"`)
	coreDNSVersion = regexp.MustCompile(`(?m)^\s*CoreDNSVersion\s*=\s*"([^"]+)"`)
	pauseVersion   = regexp.MustCompile(`(?m)^\s*PauseVersion\s*=\s*"([^"]+)"`)
)

// kubeadmImages lists what `kubeadm config images list` prints for the release. The build runs
// that command in the node and refuses an image the medium lacks, so a list read wrongly here
// fails the build rather than the template.
func (s *Sources) kubeadmImages(ctx context.Context, version string) ([]string, error) {
	src, err := s.get(ctx, fmt.Sprintf(kubeadmConstants, version))
	if err != nil {
		return nil, fmt.Errorf("reading kubeadm's image versions for %s: %w", version, err)
	}
	find := func(re *regexp.Regexp, what string) (string, error) {
		m := re.FindSubmatch(src)
		if m == nil {
			return "", fmt.Errorf("kubeadm %s names no %s version", version, what)
		}
		return string(m[1]), nil
	}
	etcd, err := find(etcdVersion, "etcd")
	if err != nil {
		return nil, err
	}
	dns, err := find(coreDNSVersion, "CoreDNS")
	if err != nil {
		return nil, err
	}
	pause, err := find(pauseVersion, "pause")
	if err != nil {
		return nil, err
	}
	r := registryK8s + "/"
	return []string{
		r + "kube-apiserver:" + version, r + "kube-controller-manager:" + version, r + "kube-scheduler:" + version,
		r + "kube-proxy:" + version, r + "coredns/coredns:" + dns, r + "pause:" + pause, r + "etcd:" + etcd,
	}, nil
}
