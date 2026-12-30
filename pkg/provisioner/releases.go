package provisioner

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	runtimehooksv1 "sigs.k8s.io/cluster-api/api/runtime/hooks/v1alpha1"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

//go:embed release.sh
var releaseScript string

const releaseScriptPath = "/usr/local/sbin/kubehenge-release"

// ReleaseChecksums has every node of an RKE2 or k3s release check its files against the release's
// pins, the SHA-256 of its checksum file and of its install script. Without them a node would run
// whatever its tag names on the day it boots.
type ReleaseChecksums struct {
	// Pins are the releases a node may install. DefaultReleasePins in the controller.
	Pins ReleasePins
	// Store, when set, adds the stored pins, which win over Pins, and keeps a release's on its first use.
	Store *PinStore
	// HTTP, GitHub and Raw read a release's checksum file and install script when it is pinned:
	// https://github.com and https://raw.githubusercontent.com, unless a test serves its own.
	// API is where the checksum file comes from when GitHub's download address fails: GitHub's own
	// API for https://github.com, nothing for another GitHub unless set.
	HTTP        *http.Client
	GitHub, Raw string
	API         string
	// Mirror, when set, is the release mirror nodes download from and the reads go to in place of
	// GitHub, read again for each patch and read. A cluster's own releaseMirror takes its place for
	// that cluster's nodes.
	Mirror func() ReleaseMirror
	// SiteCA, when set, is the site CA that verifies an https mirror without an authority of its
	// own, for the controller's own reads. A cluster's nodes get the site CA the cluster was given
	// instead, so that a new site CA reaches them through the paced rollout alone.
	SiteCA func() string

	reading  singleflight.Group
	unstored sync.Map
}

// DefaultMirror is the management cluster's release mirror, the zero mirror for none.
func (r *ReleaseChecksums) DefaultMirror() ReleaseMirror {
	if r == nil {
		return ReleaseMirror{}
	}
	return r.mirror()
}

// mirror is the management cluster's mirror as the controller reads it, an https mirror without an
// authority of its own verified with the site CA.
func (r *ReleaseChecksums) mirror() ReleaseMirror {
	m := r.configuredMirror()
	if r.SiteCA != nil {
		m = m.WithSiteCA(r.SiteCA())
	}
	return m
}

func (r *ReleaseChecksums) configuredMirror() ReleaseMirror {
	if r.Mirror == nil {
		return ReleaseMirror{}
	}
	return r.Mirror()
}

// mirrorFor is the mirror a cluster's nodes download from: its own, else the management cluster's.
// An https mirror without an authority of its own is verified with the site CA the cluster was
// given, none for a cluster whose nodes trust their own trustedCAs.
func (r *ReleaseChecksums) mirrorFor(cluster *clusterv1.Cluster) (ReleaseMirror, error) {
	own, set, err := ClusterReleaseMirror(cluster)
	if err != nil || set {
		return own, err
	}
	m := r.configuredMirror()
	if InheritsSiteCA(cluster) {
		m = m.WithSiteCA(appliedSiteCA(cluster))
	}
	return m, nil
}

// releaseTemplate is where a bootstrap template of RKE2 or k3s keeps its node's configuration.
type releaseTemplate struct {
	release      *distributionRelease
	spec         string
	commands     string
	controlPlane bool
}

const templateSpec = "/spec/template/spec"

type distributionRelease struct {
	distribution templates.Distribution
	repository   string
	version      *regexp.Regexp
	// files are what every node installs.
	files []string
}

// k3sBinary is the release's k3s itself.
const k3sBinary = "k3s"

var (
	rke2Release = &distributionRelease{templates.RKE2, "rancher/rke2", regexp.MustCompile(`^v1\.\d+\.\d+\+rke2r\d+$`), []string{"rke2.linux-amd64.tar.gz", "rke2-images-core.linux-amd64.tar.zst"}}
	k3sRelease  = &distributionRelease{templates.K3s, "k3s-io/k3s", regexp.MustCompile(`^v1\.\d+\.\d+\+k3s\d+$`), []string{k3sBinary, "k3s-airgap-images-amd64.tar.zst"}}
)

var releaseTemplates = map[string]releaseTemplate{
	"RKE2ControlPlaneTemplate":    {release: rke2Release, spec: templateSpec, commands: "preRKE2Commands", controlPlane: true},
	"RKE2ConfigTemplate":          {release: rke2Release, spec: templateSpec, commands: "preRKE2Commands"},
	"KThreesControlPlaneTemplate": {release: k3sRelease, spec: templateSpec + "/kthreesConfigSpec", commands: "preK3sCommands", controlPlane: true},
	"KThreesConfigTemplate":       {release: k3sRelease, spec: templateSpec, commands: "preK3sCommands"},
}

// rke2CNIs are the CNIs RKE2 brings, each with its own images. A release is recorded only if it
// lists all of them, so that a cluster on another CNI finds the release it shares complete.
var rke2CNIs = []string{"canal", "calico", "cilium"}

func rke2CNIImages(cni string) string { return "rke2-images-" + cni + ".linux-amd64.tar.zst" }

const (
	maxChecksumFile  = 1 << 16
	maxInstallScript = 1 << 20
	// A release lists each of its files with its uploader and links, and RKE2's has a hundred.
	maxReleaseListing = 1 << 22
)

// releaseListing is the part of GitHub's answer for a release that names its files.
type releaseListing struct {
	Assets []releaseAsset `json:"assets"`
}

type releaseAsset struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// patch has an RKE2 or k3s node install its release from checked files, through its bootstrap
// provider's air-gapped install. It is nil for any other template.
func (r *ReleaseChecksums) patch(ctx context.Context, item *runtimehooksv1.GeneratePatchesRequestItem, cluster *clusterv1.Cluster) ([]byte, error) {
	var object metav1.TypeMeta
	if len(item.Object.Raw) > 0 {
		if err := json.Unmarshal(item.Object.Raw, &object); err != nil {
			return nil, fmt.Errorf("reading template %s: %w", item.UID, err)
		}
	}
	tmpl, ok := releaseTemplates[object.Kind]
	if !ok {
		return nil, nil
	}
	version, err := builtinVersion(item.Variables, tmpl.controlPlane)
	if err != nil {
		return nil, err
	}
	release := tmpl.release
	if !release.version.MatchString(version) {
		return nil, fmt.Errorf("%s is no %s release", version, release.distribution)
	}
	files := release.files
	if release == rke2Release {
		cni, set, cniErr := optionalVariable[string](cluster, "cni")
		if cniErr != nil {
			return nil, cniErr
		}
		if !set {
			cni = "canal"
		}
		if !slices.Contains(rke2CNIs, cni) {
			return nil, fmt.Errorf("RKE2 brings no CNI %q", cni)
		}
		files = append(slices.Clone(files), rke2CNIImages(cni))
	}
	sums, err := r.pinned(ctx, version)
	if err != nil {
		return nil, err
	}
	nodeOS, err := ClusterNodeOS(cluster)
	if err != nil {
		return nil, err
	}
	family, _, err := templates.ReleaseOf(nodeOS)
	if err != nil {
		return nil, err //nolint:wrapcheck // names the node OS
	}
	mirror, err := r.mirrorFor(cluster)
	if err != nil {
		return nil, err
	}
	ops := installOps(tmpl, mirror, append([]string{string(release.distribution), version, sums.File, sums.Script}, files...))
	if family.MAC() == templates.SELinux {
		// Neither bootstrap provider has a field for it, and both distributions read every file in
		// config.yaml.d. The node's template carries the distribution's policy package.
		ops = append(ops, addOp(tmpl.spec+"/files/-", map[string]any{
			"path":  "/etc/rancher/" + string(release.distribution) + "/config.yaml.d/50-kubehenge-selinux.yaml",
			"owner": rootOwner, "permissions": "0600", "content": "selinux: true\n",
		}))
	}
	patch, err := json.Marshal(ops)
	if err != nil {
		return nil, fmt.Errorf("patching template %s: %w", item.UID, err)
	}
	return patch, nil
}

// rootOwner owns the files the release's install puts on a node.
const rootOwner = "root:root"

// installOps put the release script on a node, with the mirror's authority when it has one, and
// run it with its arguments from the mirror or GitHub. The authority is a file of the same
// bootstrap as the command, so the download never waits on the node's trust store.
func installOps(tmpl releaseTemplate, mirror ReleaseMirror, args []string) []map[string]any {
	command := []string{releaseScriptPath}
	ops := []map[string]any{
		addOp(tmpl.spec+"/files/-", map[string]any{
			"path": releaseScriptPath, "owner": rootOwner, "permissions": "0700", "content": releaseScript,
		}),
	}
	if mirror.Enabled() {
		command = append(command, "--mirror", mirror.URL)
		if mirror.CABundle != "" {
			command = append(command, "--mirror-ca", releaseMirrorCAPath)
			ops = append(ops, addOp(tmpl.spec+"/files/-", map[string]any{
				"path": releaseMirrorCAPath, "owner": rootOwner, "permissions": "0644", "content": mirror.CABundle,
			}))
		}
	}
	return append(ops,
		addOp(tmpl.spec+"/"+tmpl.commands+"/-", strings.Join(append(command, args...), " ")),
		addOp(tmpl.spec+"/agentConfig/airGapped", true),
	)
}

// builtinVersion is the Kubernetes version the template's machines run: during an upgrade the
// control plane's and the workers' differ.
func builtinVersion(variables []runtimehooksv1.Variable, controlPlane bool) (string, error) {
	for _, v := range variables {
		if v.Name != runtimehooksv1.BuiltinsName {
			continue
		}
		var b runtimehooksv1.Builtins
		if err := json.Unmarshal(v.Value.Raw, &b); err != nil {
			return "", fmt.Errorf("variable %s: %w", runtimehooksv1.BuiltinsName, err)
		}
		switch {
		case controlPlane && b.ControlPlane != nil && b.ControlPlane.Version != "":
			return b.ControlPlane.Version, nil
		case !controlPlane && b.MachineDeployment != nil && b.MachineDeployment.Version != "":
			return b.MachineDeployment.Version, nil
		}
	}
	return "", errors.New("the template's variables carry no Kubernetes version")
}

// unpinnedRelease is the error for a release this Kubehenge does not pin.
func unpinnedRelease(release *distributionRelease, version string) error {
	return fmt.Errorf("this Kubehenge release pins no %s release %s. Its nodes install only releases whose checksums or digests it carries", release.distribution, version)
}

var (
	sha256Hex   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	shellScript = regexp.MustCompile(`^#! ?/\S*(?:/env )?(?:bash|dash|sh)\s`)
)

// The API server waits releaseReadTimeout for a release, and leaves pinStoreTime of its webhook's 5
// seconds to store the pin. The read itself goes on, so that trying again finds it done.
const (
	releaseReadTimeout  = 2500 * time.Millisecond
	releaseFetchTimeout = 30 * time.Second
	pinStoreTime        = time.Second
)

// read hashes the release's checksum file and install script as they are now, for pinning them,
// and checks the file lists everything a node of the release may install.
func (r *ReleaseChecksums) read(ctx context.Context, release *distributionRelease, version string) (ReleasePin, error) {
	mirror := r.mirror()
	const sumsName = "sha256sum-amd64.txt"
	var file []byte
	var err error
	if mirror.Enabled() {
		file, err = r.fetchMirrored(ctx, mirror, mirror.releaseURL(r.GitHub, release.repository, version, sumsName), release, version, sumsName, maxChecksumFile)
	} else {
		file, err = r.fetchAsset(ctx, release.repository, version, sumsName, maxChecksumFile)
	}
	if err != nil {
		return ReleasePin{}, err
	}
	listed := map[string]bool{}
	lines := bufio.NewScanner(bytes.NewReader(file))
	for lines.Scan() {
		if sum, name, ok := strings.Cut(lines.Text(), "  "); ok && sha256Hex.MatchString(sum) {
			listed[name] = true
		}
	}
	want := release.files
	if release == rke2Release {
		want = slices.Clone(want)
		for _, cni := range rke2CNIs {
			want = append(want, rke2CNIImages(cni))
		}
	}
	for _, f := range want {
		if !listed[f] {
			return ReleasePin{}, fmt.Errorf("%w: the checksums of %s list no %s", errUnlisted, version, f)
		}
	}
	var script []byte
	if mirror.Enabled() {
		script, err = r.fetchMirrored(ctx, mirror, mirror.scriptURL(r.Raw, release.repository, version), release, version, "install.sh", maxInstallScript)
	} else {
		script, err = r.fetch(ctx, mirror.scriptURL(r.Raw, release.repository, version), maxInstallScript)
	}
	if err != nil {
		return ReleasePin{}, err
	}
	if !shellScript.Match(script) {
		return ReleasePin{}, fmt.Errorf("install.sh of %s is no shell script", version)
	}
	return ReleasePin{File: hexSHA256(file), Script: hexSHA256(script)}, nil
}

// fetchMirrored reads a file of a release from the release mirror, which has no API to fall back on.
func (r *ReleaseChecksums) fetchMirrored(ctx context.Context, mirror ReleaseMirror, url string, release *distributionRelease, version, name string, limit int64) ([]byte, error) {
	body, err := r.fetch(ctx, url, limit)
	switch {
	case err == nil:
		return body, nil
	case errors.Is(err, errUnlisted):
		return nil, fmt.Errorf("the release mirror %s has no %s of %s %s: %w", mirror.URL, name, release.repository, version, err)
	default:
		return nil, fmt.Errorf("the release mirror %s: %w", mirror.URL, err)
	}
}

// api is where the GitHub API answers: the real one for the real GitHub, nowhere for an address a
// test serves, unless the test names its own.
func (r *ReleaseChecksums) api() string {
	if r.API != "" {
		return r.API
	}
	if r.GitHub == "https://github.com" {
		return "https://api.github.com"
	}
	return ""
}

// fetchAsset reads a file of a release from GitHub's download address. That address can answer 504
// for hours while the API serves the same file, so a failure other than "not there" tries the API,
// by the release's tag and the file's name. The API's limit without a token is 60 requests an
// hour per address, which is why the download address comes first.
func (r *ReleaseChecksums) fetchAsset(ctx context.Context, repository, version, name string, limit int64) ([]byte, error) {
	body, err := r.fetch(ctx, r.GitHub+"/"+repository+"/releases/download/"+version+"/"+name, limit)
	api := r.api()
	if err == nil || errors.Is(err, errUnlisted) || api == "" || ctx.Err() != nil {
		return body, err
	}
	base := api + "/repos/" + repository + "/releases"
	listed, apiErr := r.get(ctx, base+"/tags/"+version, "", maxReleaseListing)
	if apiErr != nil {
		return nil, fmt.Errorf("%w, and through GitHub's API: %w", err, apiErr)
	}
	var release releaseListing
	if apiErr = json.Unmarshal(listed, &release); apiErr != nil {
		return nil, fmt.Errorf("%w, and through GitHub's API: reading the release %s: %w", err, version, apiErr)
	}
	for _, asset := range release.Assets {
		if asset.Name == name {
			body, apiErr = r.get(ctx, fmt.Sprintf("%s/assets/%d", base, asset.ID), "application/octet-stream", limit)
			if apiErr != nil {
				return nil, fmt.Errorf("%w, and through GitHub's API: %w", err, apiErr)
			}
			return body, nil
		}
	}
	return nil, fmt.Errorf("%w, and through GitHub's API: %w: %s has no asset %s", err, errUnlisted, version, name)
}

func (r *ReleaseChecksums) fetch(ctx context.Context, url string, limit int64) ([]byte, error) {
	return r.get(ctx, url, "", limit)
}

func (r *ReleaseChecksums) get(ctx context.Context, url, accept string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", url, err)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return nil, readFailure(ctx, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		// GitHub publishes a release before its files, and keeps some that never got any.
		return nil, fmt.Errorf("%w: %s: %s", errUnlisted, url, resp.Status)
	default:
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, readFailure(ctx, url, err)
	}
	if strings.HasPrefix(http.DetectContentType(body), "text/html") {
		return nil, fmt.Errorf("%s is a web page, as a proxy or a sign-in answers", url)
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("%s: larger than %d bytes", url, limit)
	}
	return body, nil
}

func readFailure(ctx context.Context, url string, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%s did not answer in time", url)
	}
	return fmt.Errorf("reading %s: %w", url, err)
}

func hexSHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
