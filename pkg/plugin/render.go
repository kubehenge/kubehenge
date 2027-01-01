package plugin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
)

const (
	maxSchema   = 4 << 20
	maxSubchart = 20 << 20
	// Helm's own limit for a chart, here for one with everything packed inside it.
	maxUnpacked = 100 << 20
	valuesMode  = 0o600
	pullArgs    = 12
	yamlBuffer  = 4096
)

// Render fetches each chart by its digest, checks its settings schemas and, for an add-on, that every
// image it runs is pinned. It takes a file that passed Check, and needs the network and helm.
func Render(ctx context.Context, f *File) []Fault {
	if _, err := exec.LookPath("helm"); err != nil {
		return []Fault{{Message: "rendering the charts needs helm on PATH: install it, or check the file alone with --offline"}}
	}
	dir, err := os.MkdirTemp("", "kubehenge-plugin-")
	if err != nil {
		return []Fault{{Message: "rendering the charts: " + err.Error()}}
	}
	defer func() { _ = os.RemoveAll(dir) }()
	var l faults
	if f.Addon != nil {
		for i := range f.Addon.Charts {
			c := &f.Addon.Charts[i]
			at := fmt.Sprintf("addon.charts[%d]", i)
			if archive, ok := l.fetch(ctx, dir, at, c.Repository, c.Chart, c.Version); ok {
				l.template(ctx, dir, at, archive, c)
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(f.Pins)) {
		p := f.Pins[key]
		l.fetch(ctx, dir, "pins."+key, p.Repository, p.Chart, p.Version)
	}
	return l
}

func helm(ctx context.Context, args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "helm", args...) //nolint:gosec // helm with a checked file's chart, never through a shell
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, errors.New(strings.Join(strings.Fields(stderr.String()+" "+err.Error()), " "))
	}
	return out, nil
}

func (l *faults) fetch(ctx context.Context, dir, at, repository, name, pinned string) (string, bool) {
	version, digest, _ := strings.Cut(pinned, "@")
	to, err := os.MkdirTemp(dir, "chart-")
	if err != nil {
		l.addf(at, "fetching the chart: %v", err)
		return "", false
	}
	args := append(make([]string, 0, pullArgs), "pull", name, "--repo", repository, "--version", version)
	oci := strings.HasPrefix(repository, "oci://")
	if oci {
		args = []string{"pull", strings.TrimSuffix(repository, "/") + "/" + name + "@" + digest}
	}
	// Helm reads the index of every repository the author has added, and fails on one it never fetched.
	args = append(args, "--repository-config", filepath.Join(dir, "repositories.yaml"), "--repository-cache", dir)
	if _, err = helm(ctx, append(args, "--destination", to)...); err != nil {
		l.addf(at, "helm could not fetch the chart over the network (--offline checks the file alone): %v", err)
		return "", false
	}
	found, err := filepath.Glob(filepath.Join(to, "*.tgz"))
	if err != nil || len(found) != 1 {
		l.addf(at, "helm fetched no chart archive")
		return "", false
	}
	if info, statErr := os.Stat(found[0]); statErr != nil || info.Size() > maxSubchart {
		l.addf(at, "the chart archive is too large to check")
		return "", false
	}
	raw, err := os.ReadFile(found[0])
	if err != nil {
		l.addf(at, "reading the chart: %v", err)
		return "", false
	}
	// An OCI digest names the manifest, which helm checks while it pulls.
	if sum := sha256.Sum256(raw); !oci && "sha256:"+hex.EncodeToString(sum[:]) != digest {
		l.addf(at+".version", "the repository's %s %s has digest sha256:%x, not the one written", name, version, sum)
		return "", false
	}
	var wrong faults
	if err = wrong.schemas(at, version, raw); err != nil {
		wrong.addf(at, "reading the chart: %v", err)
	}
	*l = append(*l, wrong...)
	return found[0], len(wrong) == 0
}

var errUnpacked = errors.New("the chart unpacks to too much to check")

type capped struct {
	r    io.Reader
	left *int
}

func (c capped) Read(p []byte) (int, error) {
	if *c.left <= 0 {
		return 0, errUnpacked
	}
	n, err := c.r.Read(p[:min(len(p), *c.left)])
	*c.left -= n
	return n, err //nolint:wrapcheck // a reader passes on io.EOF
}

func (l *faults) schemas(at, version string, archive []byte) error {
	left := maxUnpacked
	return l.unpack(at, version, archive, &left)
}

func (l *faults) unpack(at, version string, archive []byte, left *int) error {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return fmt.Errorf("unpacking: %w", err)
	}
	for r := tar.NewReader(capped{gz, left}); ; {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("unpacking: %w", err)
		}
		// Helm reads a backslash in a name as a slash.
		sub, err := l.member(at, version, path.Clean(strings.ReplaceAll(h.Name, `\`, "/")), r)
		if err == nil && sub != nil {
			err = l.unpack(at, "", sub, left)
		}
		if err != nil {
			return err
		}
	}
}

// member checks one file of a chart archive and returns a packed subchart, which has no version to compare.
func (l *faults) member(at, version, name string, r io.Reader) ([]byte, error) {
	schema, sub := path.Base(name) == "values.schema.json", strings.HasSuffix(name, ".tgz")
	meta := version != "" && strings.Count(name, "/") == 1 && path.Base(name) == "Chart.yaml"
	if !schema && !sub && !meta {
		return nil, nil
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxSubchart+1))
	if err != nil {
		return nil, fmt.Errorf("unpacking %s: %w", name, err)
	}
	if len(raw) > maxSubchart || schema && len(raw) > maxSchema {
		return nil, fmt.Errorf("%s is too large to check", name)
	}
	switch {
	case sub:
		return raw, nil
	case schema:
		var doc any
		if err = json.Unmarshal(raw, &doc); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		l.refs(at+" "+name, doc)
	default:
		var chart struct {
			Version string `yaml:"version"`
		}
		if err = yaml.Unmarshal(raw, &chart); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if chart.Version != version {
			l.addf(at+".version", "the digest is of version %s, not %s", chart.Version, version)
		}
	}
	return nil, nil
}

func (l *faults) template(ctx context.Context, dir, at, archive string, c *Chart) {
	values, err := yaml.Marshal(c.Values)
	if err != nil {
		l.addf(at+".values", "cannot be written: %v", err)
		return
	}
	file := filepath.Join(dir, "values.yaml")
	if err = os.WriteFile(file, values, valuesMode); err != nil {
		l.addf(at+".values", "cannot be written: %v", err)
		return
	}
	out, err := helm(ctx, "template", c.Release, archive, "--namespace", c.Namespace, "--values", file, "--skip-tests")
	if err != nil {
		l.addf(at, "the chart does not render with these values: %v", err)
		return
	}
	found, err := rendered(out)
	if err != nil {
		l.addf(at, "the chart renders no valid YAML: %v", oneLine(err))
		return
	}
	for _, image := range slices.Sorted(maps.Keys(found)) {
		l.images(at+".values", image)
	}
}

// rendered reads the manifests as Kubernetes does, where every key is text.
func rendered(out []byte) (map[string]bool, error) {
	found := map[string]bool{}
	for d := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), yamlBuffer); ; {
		var doc any
		if err := d.Decode(&doc); errors.Is(err, io.EOF) {
			return found, nil
		} else if err != nil {
			return nil, err //nolint:wrapcheck // the caller names the chart
		}
		runningImages(doc, found)
	}
}

func runningImages(v any, found map[string]bool) {
	switch v := v.(type) {
	case map[string]any:
		for k, below := range v {
			if k == "containers" || k == "initContainers" {
				containerImages(below, found)
			}
			runningImages(below, found)
		}
	case []any:
		for _, item := range v {
			runningImages(item, found)
		}
	}
}

func containerImages(v any, found map[string]bool) {
	list, ok := v.([]any)
	if !ok {
		return
	}
	for _, item := range list {
		if container, ok := item.(map[string]any); ok {
			if image, ok := container["image"].(string); ok {
				found[image] = true
			}
		}
	}
}
