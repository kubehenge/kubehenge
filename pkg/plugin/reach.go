package plugin

import (
	"bytes"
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

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"gopkg.in/yaml.v3"
	"helm.sh/helm/v4/pkg/chart/common"
	"helm.sh/helm/v4/pkg/chart/common/util"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	"helm.sh/helm/v4/pkg/engine"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
)

const (
	chartLayer   = "application/vnd.cncf.helm.chart.content.v1.tar+gzip"
	maxRepoIndex = 50 << 20
)

// Reach is what a plugin's charts put into a cluster, shown before it is installed.
type Reach struct {
	Namespaces []string `json:"namespaces"`
	Roles      []string `json:"roles"`
	Privileged []string `json:"privileged"`
	Hosts      []string `json:"hosts"`
}

// ReachOf fetches each chart by its digest and renders it. It takes a file that passed Check.
func ReachOf(ctx context.Context, f *File) (Reach, error) {
	found := reached{namespaces: map[string]bool{}, roles: map[string]bool{}, privileged: map[string]bool{}, hosts: map[string]bool{}}
	if f.Addon != nil {
		for i := range f.Addon.Charts {
			if err := found.chart(ctx, &f.Addon.Charts[i]); err != nil {
				return Reach{}, fmt.Errorf("the chart %s: %w", f.Addon.Charts[i].Chart, err)
			}
		}
	}
	sorted := func(set map[string]bool) []string {
		return slices.AppendSeq([]string{}, slices.Values(slices.Sorted(maps.Keys(set))))
	}
	return Reach{Namespaces: sorted(found.namespaces), Roles: sorted(found.roles), Privileged: sorted(found.privileged), Hosts: sorted(found.hosts)}, nil
}

type reached struct {
	namespaces, roles, privileged, hosts map[string]bool
}

func (r *reached) chart(ctx context.Context, c *Chart) error {
	r.namespaces[c.Namespace] = true
	r.hosts[hostOf(c.Repository)] = true
	archive, err := fetchArchive(ctx, c)
	if err != nil {
		return err
	}
	loaded, err := loader.LoadArchive(bytes.NewReader(archive))
	if err != nil {
		return fmt.Errorf("reading it: %w", err)
	}
	manifests, err := renderChart(loaded, c)
	if err != nil {
		return err
	}
	for _, manifest := range manifests {
		if err = r.read(manifest, c.Namespace); err != nil {
			return err
		}
	}
	return nil
}

func renderChart(loaded *chart.Chart, c *Chart) ([]string, error) {
	// A schema may point at an address to fetch, so none is validated here.
	values, err := util.ToRenderValuesWithSchemaValidation(loaded, c.Values,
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
	if doc["kind"] == "ClusterRoleBinding" {
		if role, ok := doc["roleRef"].(map[string]any); ok {
			r.roles[fmt.Sprint(role["name"])] = true
		}
	}
	found := map[string]bool{}
	runningImages(doc, found)
	for image := range found {
		if ref, err := name.ParseReference(image); err == nil {
			r.hosts[ref.Context().RegistryStr()] = true
		}
	}
	if hostAccess(doc) {
		r.privileged[fmt.Sprintf("%v %s/%v", doc["kind"], namespace, metadata["name"])] = true
	}
}

// hostAccess says whether anything in the object runs privileged or reaches into its node.
func hostAccess(v any) bool {
	switch v := v.(type) {
	case map[string]any:
		for key, below := range v {
			switch key {
			case "privileged", "hostNetwork", "hostPID", "hostIPC":
				if on, ok := below.(bool); ok && on {
					return true
				}
			case "hostPath":
				if _, ok := below.(map[string]any); ok {
					return true
				}
			}
			if hostAccess(below) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(v, hostAccess)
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

func fetchArchive(ctx context.Context, c *Chart) ([]byte, error) {
	version, digest, _ := strings.Cut(c.Version, "@")
	if repository, oci := strings.CutPrefix(c.Repository, "oci://"); oci {
		return fetchOCI(ctx, strings.TrimSuffix(repository, "/")+"/"+c.Chart+"@"+digest)
	}
	base := strings.TrimSuffix(c.Repository, "/") + "/"
	raw, err := download(ctx, base+"index.yaml", maxRepoIndex)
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
		return fetchListed(ctx, base, e.URLs[0], digest)
	}
	return nil, fmt.Errorf("the repository has no version %s", version)
}

func fetchListed(ctx context.Context, base, address, digest string) ([]byte, error) {
	from, err := url.Parse(base)
	if err != nil {
		return nil, fmt.Errorf("the repository's address: %w", err)
	}
	to, err := from.Parse(address)
	if err != nil {
		return nil, fmt.Errorf("the chart's address: %w", err)
	}
	archive, err := download(ctx, to.String(), maxSubchart)
	if err != nil {
		return nil, err
	}
	if sum := sha256.Sum256(archive); "sha256:"+hex.EncodeToString(sum[:]) != digest {
		return nil, fmt.Errorf("it has digest sha256:%x, not the one written", sum)
	}
	return archive, nil
}

func download(ctx context.Context, address string, limit int) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("fetching %s: %w", address, err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetching: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetching %s: %s", address, res.Status)
	}
	return readCapped(res.Body, limit)
}

func fetchOCI(ctx context.Context, reference string) ([]byte, error) {
	ref, err := name.NewDigest(reference)
	if err != nil {
		return nil, fmt.Errorf("its address: %w", err)
	}
	image, err := remote.Image(ref, remote.WithContext(ctx))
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
