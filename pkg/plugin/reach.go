package plugin

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"gopkg.in/yaml.v3"
	"helm.sh/helm/v4/pkg/chart/common"
	"helm.sh/helm/v4/pkg/chart/common/util"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/engine"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
)

const (
	chartLayer   = "application/vnd.cncf.helm.chart.content.v1.tar+gzip"
	maxRepoIndex = 50 << 20
)

// Reach is what a plugin's charts put into a cluster, shown before it is installed. Unread are the
// charts that could not be rendered, whose part is missing here.
type Reach struct {
	Namespaces []string `json:"namespaces"`
	Roles      []string `json:"roles"`
	Privileged []string `json:"privileged"`
	Hosts      []string `json:"hosts"`
	Images     []string `json:"images,omitempty"`
	Unread     []string `json:"unread,omitempty"`
}

// Via is how a chart is reached when its own address is not: Mirror gives the repository to fetch it
// from instead, by the same digest, and Client trusts that mirror.
type Via struct {
	Mirror func(repository string) string
	Client *http.Client
}

// ReachOf fetches each chart by its digest and renders it. It takes a file that passed Check.
func ReachOf(ctx context.Context, f *File, via Via) Reach {
	ctx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()
	var reading []func(*reached)
	if f.Addon != nil {
		for i := range f.Addon.Charts {
			reading = append(reading, func(r *reached) { r.chart(ctx, via, &f.Addon.Charts[i]) })
		}
	}
	for _, key := range slices.Sorted(maps.Keys(f.Pins)) {
		p := f.Pins[key]
		reading = append(reading, func(r *reached) { r.pin(ctx, via, key, &p) })
	}
	parts := make([]reached, len(reading))
	var all sync.WaitGroup
	for i, read := range reading {
		parts[i] = newReached()
		all.Go(func() { read(&parts[i]) })
	}
	all.Wait()
	found := newReached()
	for i := range parts {
		found.merge(&parts[i])
	}
	return found.reach()
}

type reached struct {
	namespaces, roles, privileged, hosts, images, unread map[string]bool
}

// chart adds what an add-on's chart puts into a cluster.
func (r *reached) chart(ctx context.Context, via Via, c *Chart) {
	r.namespaces[c.Namespace] = true
	r.hosts[hostOf(c.Repository)] = true
	rendered, err := via.render(ctx, c)
	if err != nil {
		r.unread[c.Chart] = true
		return
	}
	r.add(&rendered)
}

func (r *reached) merge(part *reached) {
	maps.Copy(r.namespaces, part.namespaces)
	maps.Copy(r.roles, part.roles)
	maps.Copy(r.privileged, part.privileged)
	maps.Copy(r.hosts, part.hosts)
	maps.Copy(r.images, part.images)
	maps.Copy(r.unread, part.unread)
}

// pin adds what an official plugin's pin downloads. Kubehenge decides where it runs and with what
// rights.
func (r *reached) pin(ctx context.Context, via Via, key string, p *Pin) {
	r.hosts[hostOf(p.Repository)] = true
	images := append([]string{p.Image, p.Plugin, p.KubeRBACProxy}, p.Images...)
	if p.Turtles != nil {
		images = append(images, p.Turtles.Image, p.Turtles.ClusterAPI)
	}
	for _, image := range images {
		r.image(image)
	}
	rendered, err := via.render(ctx, &Chart{Release: key, Namespace: "default", Repository: p.Repository, Chart: p.Chart, Version: p.Version, Values: p.Values})
	if err != nil {
		r.unread[p.Chart] = true
		return
	}
	for _, image := range rendered.Images {
		r.image(image)
	}
}

func (r *reached) image(image string) {
	// A bare tag or digest of a values field is no image.
	if !strings.Contains(image, "/") {
		return
	}
	if ref, err := name.ParseReference(image); err == nil {
		r.images[image] = true
		r.hosts[ref.Context().RegistryStr()] = true
	}
}

func newReached() reached {
	return reached{
		namespaces: map[string]bool{}, roles: map[string]bool{}, privileged: map[string]bool{}, hosts: map[string]bool{},
		images: map[string]bool{}, unread: map[string]bool{},
	}
}

func (r *reached) reach() Reach {
	sorted := func(set map[string]bool) []string {
		return slices.AppendSeq([]string{}, slices.Values(slices.Sorted(maps.Keys(set))))
	}
	return Reach{
		Namespaces: sorted(r.namespaces), Roles: sorted(r.roles), Privileged: sorted(r.privileged), Hosts: sorted(r.hosts),
		Images: slices.Sorted(maps.Keys(r.images)), Unread: slices.Sorted(maps.Keys(r.unread)),
	}
}

func (r *reached) add(other *Reach) {
	for _, into := range []struct {
		set   map[string]bool
		names []string
	}{{r.namespaces, other.Namespaces}, {r.roles, other.Roles}, {r.privileged, other.Privileged}, {r.hosts, other.Hosts}, {r.images, other.Images}} {
		for _, n := range into.names {
			into.set[n] = true
		}
	}
}

func (v Via) render(ctx context.Context, c *Chart) (Reach, error) {
	archive, err := v.archive(ctx, c)
	if err != nil {
		return Reach{}, err
	}
	return renderApart(ctx, &renderJob{*c, archive})
}

// archive asks the mirror first: a blocked address may take the whole time to fail.
func (v Via) archive(ctx context.Context, c *Chart) ([]byte, error) {
	if v.Mirror != nil {
		mirrored := *c
		if mirrored.Repository = v.Mirror(c.Repository); mirrored.Repository != c.Repository {
			if archive, err := fetchArchive(ctx, cmp.Or(v.Client, http.DefaultClient), &mirrored); err == nil {
				return archive, nil
			}
		}
	}
	return fetchArchive(ctx, http.DefaultClient, c)
}

// sampleValues are the chart's values with the globals an install gives, for a sample cluster.
func sampleValues(own map[string]any) map[string]any {
	values := maps.Clone(own)
	if values == nil {
		values = map[string]any{}
	}
	global := map[string]any{}
	if given, ok := values["global"].(map[string]any); ok {
		global = maps.Clone(given)
	}
	maps.Copy(global, Globals{ClusterName: "cluster", Distribution: "talos", Domain: "example.com", StorageClass: DefaultStorageClass}.Values())
	values["global"] = global
	return values
}

func renderChart(loaded *chart.Chart, c *Chart) ([]string, error) {
	// A schema may point at an address to fetch, so none is validated here.
	values, err := util.ToRenderValuesWithSchemaValidation(loaded, sampleValues(c.Values),
		common.ReleaseOptions{Name: c.Release, Namespace: c.Namespace, Revision: 1, IsInstall: true}, nil, true)
	if err != nil {
		return nil, fmt.Errorf("its values: %w", err)
	}
	out, err := engine.Render(loaded, values)
	if err != nil {
		return nil, fmt.Errorf("rendering it: %w", err)
	}
	var manifests []string
	for file, body := range out {
		if strings.HasSuffix(file, ".yaml") || strings.HasSuffix(file, ".yml") {
			manifests = append(manifests, body)
		}
	}
	for _, crd := range loaded.CRDObjects() {
		manifests = append(manifests, string(crd.File.Data))
	}
	return manifests, nil
}

func (r *reached) read(manifest, namespace string) error {
	for d := utilyaml.NewYAMLOrJSONDecoder(strings.NewReader(manifest), yamlBuffer); ; {
		var doc map[string]any
		if err := d.Decode(&doc); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return fmt.Errorf("it renders no valid YAML: %w", err)
		}
		r.object(doc, namespace)
	}
}

func (r *reached) object(doc map[string]any, namespace string) {
	metadata, ok := doc["metadata"].(map[string]any)
	if !ok {
		return
	}
	if own, named := metadata["namespace"].(string); named && own != "" {
		r.namespaces[own] = true
		namespace = own
	}
	r.grants(doc, metadata, namespace)
	found := map[string]bool{}
	runningImages(doc, found)
	for image := range found {
		if ref, err := name.ParseReference(image); err == nil {
			r.images[image] = true
			r.hosts[ref.Context().RegistryStr()] = true
		}
	}
	if hostAccess(doc) {
		r.privileged[fmt.Sprintf("%v %s/%v", doc["kind"], namespace, metadata["name"])] = true
	}
}

// grants notes the rights an object hands out beyond its chart's own.
func (r *reached) grants(doc, metadata map[string]any, namespace string) {
	role, bound := doc["roleRef"].(map[string]any)
	switch doc["kind"] {
	case "ClusterRoleBinding":
		if bound {
			r.roles[fmt.Sprint(role["name"])] = true
		}
	case "RoleBinding":
		if role["kind"] == "ClusterRole" {
			r.roles[fmt.Sprintf("%v in %s", role["name"], namespace)] = true
		}
	case "ClusterRole":
		labels, labelled := metadata["labels"].(map[string]any)
		if !labelled {
			return
		}
		for _, into := range []string{"view", "edit", "admin"} {
			if labels["rbac.authorization.k8s.io/aggregate-to-"+into] == "true" {
				r.roles[fmt.Sprintf("%v, added to %s", metadata["name"], into)] = true
			}
		}
	}
}

// hostAccess says whether anything in the object runs privileged or reaches into its node.
func hostAccess(v any) bool {
	switch v := v.(type) {
	case map[string]any:
		for key, below := range v {
			if reachesNode(key, below) || hostAccess(below) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(v, hostAccess)
	}
	return false
}

func reachesNode(key string, below any) bool {
	switch key {
	case "privileged", "hostNetwork", "hostPID", "hostIPC", "allowPrivilegeEscalation":
		on, ok := below.(bool)
		return ok && on
	case "capabilities":
		c, ok := below.(map[string]any)
		if !ok {
			return false
		}
		added, some := c["add"].([]any)
		return some && len(added) > 0
	case "hostPath":
		_, ok := below.(map[string]any)
		return ok
	}
	return false
}

func hostOf(repository string) string {
	u, err := url.Parse(repository)
	if err != nil {
		return repository
	}
	return u.Host
}

func fetchArchive(ctx context.Context, from *http.Client, c *Chart) ([]byte, error) {
	version, digest, _ := strings.Cut(c.Version, "@")
	if repository, oci := strings.CutPrefix(c.Repository, "oci://"); oci {
		return fetchOCI(ctx, from, strings.TrimSuffix(repository, "/")+"/"+c.Chart+"@"+digest)
	}
	base := strings.TrimSuffix(c.Repository, "/") + "/"
	raw, err := download(ctx, from, base+"index.yaml", maxRepoIndex)
	if err != nil {
		return nil, err
	}
	var index struct {
		Entries map[string][]struct {
			Version string   `yaml:"version"`
			URLs    []string `yaml:"urls"`
		} `yaml:"entries"`
	}
	if err = yaml.Unmarshal(raw, &index); err != nil {
		return nil, fmt.Errorf("the repository's index: %w", err)
	}
	for _, e := range index.Entries[c.Chart] {
		if e.Version != version || len(e.URLs) == 0 {
			continue
		}
		return fetchListed(ctx, from, base, e.URLs[0], digest)
	}
	return nil, fmt.Errorf("the repository has no version %s", version)
}

func fetchListed(ctx context.Context, with *http.Client, base, address, digest string) ([]byte, error) {
	from, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("the repository's address: %w", err)
	}
	to, err := from.Parse(address)
	if err != nil {
		return nil, fmt.Errorf("the chart's address: %w", err)
	}
	archive, err := download(ctx, with, to.String(), maxSubchart)
	if err != nil {
		return nil, err
	}
	if sum := sha256.Sum256(archive); "sha256:"+hex.EncodeToString(sum[:]) != digest {
		return nil, fmt.Errorf("it has digest sha256:%x, not the one written", sum)
	}
	return archive, nil
}

func download(ctx context.Context, from *http.Client, address string, limit int) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("fetching %s: %w", address, err)
	}
	res, err := Bounded(from).Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetching: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetching %s: %s", address, res.Status)
	}
	return readCapped(res.Body, limit)
}

func fetchOCI(ctx context.Context, from *http.Client, reference string) ([]byte, error) {
	ref, err := name.NewDigest(reference)
	if err != nil {
		return nil, fmt.Errorf("its address: %w", err)
	}
	options := []remote.Option{remote.WithContext(ctx)}
	if from.Transport != nil {
		options = append(options, remote.WithTransport(from.Transport))
	}
	image, err := remote.Image(ref, options...)
	if err != nil {
		return nil, fmt.Errorf("fetching: %w", err)
	}
	layers, err := image.Layers()
	if err != nil {
		return nil, fmt.Errorf("fetching: %w", err)
	}
	for _, layer := range layers {
		if kind, err := layer.MediaType(); err == nil && string(kind) == chartLayer {
			return readLayer(layer)
		}
	}
	return nil, errors.New("the digest names no chart")
}

func readLayer(layer interface{ Compressed() (io.ReadCloser, error) }) ([]byte, error) {
	body, err := layer.Compressed()
	if err != nil {
		return nil, fmt.Errorf("fetching: %w", err)
	}
	defer func() { _ = body.Close() }()
	return readCapped(body, maxSubchart)
}

func readCapped(r io.Reader, limit int) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("fetching: %w", err)
	}
	if len(raw) > limit {
		return nil, errors.New("it is too large")
	}
	return raw, nil
}
