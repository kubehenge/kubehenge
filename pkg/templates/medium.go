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

const (
	mediumLabel      = "kubemedium"
	mediumDevice     = "ide3"
	mediumFormat     = "kubehenge-medium-%d.iso"
	mediumDownloads  = 4
	mediumTempPrefix = "kubehenge-medium-"
	mediumRepoDir    = "repo"
	mediumToolsDir   = "tools"
	mediumImagesDir  = "images"
)

type MediumPlan struct {
	Repos      []*rpmRepo
	Packages   []string
	Pins       map[string]string
	Tooling    []string
	Tools      string
	Compose    string
	Images     []MediumImage
	Kubernetes string
}

type MediumImage struct{ Ref, Name string }

const composeManifest = "kubehenge-node.yaml"

func (s *Sources) BuildMedium(ctx context.Context, plan *MediumPlan, iso string) (err error) {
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
	if err = checkRoom(filepath.Dir(iso), big); err != nil {
		return err
	}
	logf("packing the medium")
	return packMedium(ctx, work, iso, big, logf)
}

type bigFile struct {
	name string
	size int64
	fill func(ctx context.Context, w *placeWriter) error
}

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

const mediumOverhead = 128 << 20

const (
	readBits fs.FileMode = 0o444
	permBits             = 0o777
	mebibyte             = 1 << 20
)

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

var builderTooling = []string{"podman", "crun", "rpm-ostree", "bootc", "ostree", "skopeo"}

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

const registryK8s = "registry.k8s.io"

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

func ociIndex(img *image, name string) ([]byte, error) {
	index, err := json.Marshal(map[string]any{
		"schemaVersion": ociSchemaVersion,
		"manifests": []map[string]any{{
			"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": img.digest, "size": len(img.manifest),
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
	ociLayoutFile    = `{"imageLayoutVersion":"1.0.0"}`
	tarBlock         = 512
	tarEnd           = 2 * tarBlock
	ociSchemaVersion = 2
)

func ociBlob(digest string) string { return "blobs/sha256/" + strings.TrimPrefix(digest, "sha256:") }

func tarEntry(n int64) int64 { return tarBlock + (n+tarBlock-1)/tarBlock*tarBlock }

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

type placeWriter struct {
	out  io.WriterAt
	off  int64
	room int64
	done int64
	at   int64
}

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

func placeOf(entries []fs.DirEntry, base, name string) (int64, error) {
	for _, e := range entries {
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

const kubeadmConstants = "https://raw.githubusercontent.com/kubernetes/kubernetes/%s/cmd/kubeadm/app/constants/constants.go"

var (
	etcdVersion    = regexp.MustCompile(`(?m)^\s*DefaultEtcdVersion\s*=\s*"([^"]+)"`)
	coreDNSVersion = regexp.MustCompile(`(?m)^\s*CoreDNSVersion\s*=\s*"([^"]+)"`)
	pauseVersion   = regexp.MustCompile(`(?m)^\s*PauseVersion\s*=\s*"([^"]+)"`)
)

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
