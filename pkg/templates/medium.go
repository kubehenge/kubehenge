package templates

import (
	"archive/tar"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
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
	mediumKeysDir    = "keys"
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
	// Tools is the pinned image of bootc-base-imagectl and its manifests, and Compose the manifest
	// the root file system is composed from, whose packages the medium holds too.
	Tools   string
	Compose string
	// Kubernetes, if set, is the release whose control-plane images the medium carries.
	Kubernetes string
}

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
	tools, err := s.stageTools(ctx, reg, plan, filepath.Join(work, mediumToolsDir))
	if err != nil {
		return err
	}
	packages, err := s.resolvePackages(ctx, plan, tools)
	if err != nil {
		return err
	}
	logf("the medium takes %d packages from %d repositories", len(packages), len(plan.Repos))
	if err = s.stageRepo(ctx, plan, packages, filepath.Join(work, mediumRepoDir)); err != nil {
		return err
	}
	if err = stageKeys(plan, filepath.Join(work, mediumKeysDir)); err != nil {
		return err
	}
	if plan.Kubernetes != "" {
		if err = s.stageImages(ctx, reg, plan.Kubernetes, filepath.Join(work, mediumImagesDir)); err != nil {
			return err
		}
	}
	logf("packing the medium")
	return packMedium(work, iso)
}

// stageTools writes bootc-base-imagectl and its manifests, read from the pinned tools image, and
// returns the packages the plan's manifest asks for.
func (s *Sources) stageTools(ctx context.Context, reg *registry, plan *MediumPlan, dir string) ([]string, error) {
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
	files[composeDir+composeManifest] = imageFile{Mode: 0o644, Data: []byte(plan.Compose)}
	for name, f := range files {
		if err = writeStaged(filepath.Join(dir, filepath.FromSlash(name)), f.Data, fs.FileMode(f.Mode&0o777)); err != nil { //nolint:gosec // permission bits
			return nil, err
		}
	}
	return composePackages(files, composeManifest)
}

// builderTooling is what the builder installs to compose and install the image.
var builderTooling = []string{"podman", "rpm-ostree", "bootc", "ostree", "skopeo"}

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
	wanted := slices.Concat(builderTooling, composed, plan.Packages)
	slices.Sort(wanted)
	return newPool(all).resolve(slices.Compact(wanted), plan.Pins)
}

// stageRepo downloads the packages, each checked against its repository's metadata, and writes the
// repository's own metadata beside them.
func (s *Sources) stageRepo(ctx context.Context, plan *MediumPlan, packages []*rpmPackage, dir string) error {
	pkgDir := filepath.Join(dir, mediumPackages)
	if err := os.MkdirAll(pkgDir, 0o755); err != nil { //nolint:gosec // read by the build's package manager
		return fmt.Errorf("making %s: %w", pkgDir, err)
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(mediumDownloads)
	for _, p := range packages {
		g.Go(func() error { return s.download(gctx, p, pkgDir) })
	}
	if err := g.Wait(); err != nil {
		return err
	}
	return writeRepoMetadata(dir, packages)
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
		if err := writeStaged(filepath.Join(dir, name+".asc"), []byte(r.key), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func writeStaged(name string, data []byte, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil { //nolint:gosec // read by the build's package manager
		return fmt.Errorf("making %s: %w", filepath.Dir(name), err)
	}
	if err := os.WriteFile(name, data, mode|0o444); err != nil { //nolint:gosec // as above
		return fmt.Errorf("writing %s: %w", name, err)
	}
	return nil
}

// registryK8s is where kubeadm pulls its images from.
const registryK8s = "registry.k8s.io"

// stageImages writes each control-plane image of the release as an OCI layout, which containerd
// imports, named by the address kubeadm asks for. Each image is the one the release's tag holds
// now, and the build checks against kubeadm's own list that none is missing.
func (s *Sources) stageImages(ctx context.Context, reg *registry, version, dir string) error {
	list, err := s.kubeadmImages(ctx, version)
	if err != nil {
		return err
	}
	for i, name := range list {
		ref, err := parseImageRef(name)
		if err != nil {
			return err
		}
		img, err := reg.image(ctx, ref)
		if err != nil {
			return err
		}
		if err = writeOCILayout(ctx, reg, img, name, filepath.Join(dir, fmt.Sprintf("%02d.tar", i))); err != nil {
			return err
		}
	}
	return writeStaged(filepath.Join(dir, "list"), []byte(strings.Join(list, "\n")+"\n"), 0o644)
}

// writeOCILayout writes an image, its manifest, config and layers as the registry served them, as
// the tar of an OCI image layout that ctr imports under name.
func writeOCILayout(ctx context.Context, reg *registry, img *image, name, dest string) (err error) {
	if err = os.MkdirAll(filepath.Dir(dest), 0o755); err != nil { //nolint:gosec // read by the build's package manager
		return fmt.Errorf("making %s: %w", filepath.Dir(dest), err)
	}
	f, err := os.Create(dest) //nolint:gosec // below the medium's folder
	if err != nil {
		return fmt.Errorf("writing %s: %w", dest, err)
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}()
	tw := tar.NewWriter(f)
	put := func(name string, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			return fmt.Errorf("writing %s: %w", dest, err)
		}
		_, err := tw.Write(data)
		return err //nolint:wrapcheck // the caller names the file
	}
	blob := func(digest string) string { return "blobs/sha256/" + strings.TrimPrefix(digest, "sha256:") }
	if err = put("oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`)); err != nil {
		return err
	}
	index, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"manifests": []map[string]any{{
			"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": img.digest, "size": len(img.manifest),
			"annotations": map[string]string{"io.containerd.image.name": name, "org.opencontainers.image.ref.name": name},
		}},
	})
	if err != nil {
		return fmt.Errorf("writing the image index: %w", err)
	}
	if err = put("index.json", index); err != nil {
		return err
	}
	if err = put(blob(img.digest), img.manifest); err != nil {
		return err
	}
	for _, d := range slices.Concat([]descriptor{img.config}, img.layers) {
		if err = copyBlob(ctx, reg, img, d, tw, blob(d.Digest)); err != nil {
			return err
		}
	}
	return tw.Close() //nolint:wrapcheck // the caller names the file
}

// copyBlob adds a blob to the tar. The tar's header needs its size, so the blob is read to a file
// first, where its digest is checked.
func copyBlob(ctx context.Context, reg *registry, img *image, d descriptor, tw *tar.Writer, name string) error {
	tmp, err := os.CreateTemp("", mediumTempPrefix+"blob-*")
	if err != nil {
		return fmt.Errorf("making a file for %s: %w", d.Digest, err)
	}
	defer func() { _ = os.Remove(tmp.Name()); _ = tmp.Close() }()
	if err = reg.blob(ctx, img.ref, d, tmp); err != nil {
		return err
	}
	size, err := tmp.Seek(0, io.SeekCurrent)
	if err != nil {
		return fmt.Errorf("reading %s: %w", d.Digest, err)
	}
	if _, err = tmp.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("reading %s: %w", d.Digest, err)
	}
	if err = tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: size, Typeflag: tar.TypeReg}); err != nil {
		return fmt.Errorf("writing %s: %w", d.Digest, err)
	}
	if _, err = io.Copy(tw, tmp); err != nil {
		return fmt.Errorf("writing %s: %w", d.Digest, err)
	}
	return nil
}

// packMedium writes the files below dir into a new ISO image at iso, labelled mediumLabel. dir is
// the image's own working folder, so nothing is copied twice.
func packMedium(dir, iso string) (err error) {
	failed := func(err error) error { return fmt.Errorf("making the medium: %w", err) }
	f, err := os.OpenFile(iso, os.O_CREATE|os.O_EXCL|os.O_WRONLY, privateFile) //nolint:gosec // a path the runner chose
	if err == nil {
		err = f.Close()
	}
	if err != nil {
		return failed(err)
	}
	disk, err := file.OpenFromPath(iso, false)
	if err != nil {
		return failed(err)
	}
	defer func() {
		if cerr := disk.Close(); err == nil && cerr != nil {
			err = failed(cerr)
		}
	}()
	fsys, err := iso9660.Create(disk, 0, 0, isoBlockSize, dir)
	if err != nil {
		return failed(err)
	}
	if err = fsys.Finalize(iso9660.FinalizeOptions{RockRidge: true, Joliet: true, VolumeIdentifier: mediumLabel}); err != nil { //nolint:misspell // go-diskfs's name
		return failed(err)
	}
	return nil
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
