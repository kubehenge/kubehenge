package provisioner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/plugin"
	"github.com/kubehenge/kubehenge/pkg/release"
)

const (
	pluginMaxBytes  = 1 << 20
	pluginLookEvery = 24 * time.Hour
	githubAddress   = "https://github.com"
)

type PluginIndexSource struct{ URL, Key string }

func (p *Plugins) download(ctx context.Context, address string) ([]byte, error) {
	if rest, ok := strings.CutPrefix(address, githubAddress+"/"); ok && p.Mirror != "" {
		address = p.Mirror + "/" + rest
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", address, err)
	}
	res, err := plugin.Bounded(p.HTTP).Do(req)
	if err != nil {
		return nil, fmt.Errorf("downloading: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answers %s", address, res.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, pluginMaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("downloading %s: %w", address, err)
	}
	if len(raw) > pluginMaxBytes {
		return nil, fmt.Errorf("%s is larger than 1 MiB", address)
	}
	return raw, nil
}

type fetchedIndex struct {
	from      plugin.Publisher
	raw       []byte
	signature string
	accepted  *plugin.Index
	warnings  []string
}

func (p *Plugins) fetchIndex(ctx context.Context, source *pluginSource) (fetchedIndex, error) {
	got := fetchedIndex{from: source.origin.from}
	raw, err := p.download(ctx, source.url)
	if err != nil {
		return got, err
	}
	signature, err := p.download(ctx, source.url+".sig")
	if err != nil {
		return got, err
	}
	next, err := plugin.ReadIndex(raw, string(signature), source.origin.keys, source.origin.from)
	if err != nil {
		return got, fmt.Errorf("the plugin index: %w", err)
	}
	held, err := p.acceptedIndex(ctx, source.index)
	if err != nil {
		return got, err
	}
	got.raw, got.signature = raw, string(signature)
	got.accepted, got.warnings = plugin.Accept(held, next)
	return got, p.storeAccepted(ctx, source.index, got.accepted)
}

// fetchVersions stores the newest version the index lists above what is held, as far as one fits,
// and the version the object names.
func (p *Plugins) fetchVersions(ctx context.Context, obj *Plugin, got *fetchedIndex) []string {
	name := obj.Metadata.Name
	k, err := p.known(ctx, name)
	if err != nil {
		return []string{err.Error()}
	}
	var base release.SemVer
	for _, v := range []string{obj.Status.Version, bundledVersion(&k)} {
		if have, err := release.ParseVersion(v); err == nil && base.Less(have) {
			base = have
		}
	}
	var problems []string
	store := func(version string) bool {
		if _, have := k.versions[version]; have {
			return p.unusable(&k, name, version) == ""
		}
		fits, err := p.fetchVersion(ctx, name, version, got)
		if err != nil {
			problems = append(problems, fmt.Sprintf("Version %s was refused: %v.", version, err))
		}
		return fits
	}
	reviewed := reviewedOf(obj)
	other := movedFrom(got.accepted, name, reviewed)
	if other != "" {
		problems = append(problems, "The index lists another file as "+other+" than you reviewed: install it again.")
	} else if _, listed := indexed(got.accepted, name, reviewed.Version); listed {
		store(reviewed.Version)
	}
	if pin := obj.Spec.Version; pin != reviewed.Version {
		if _, listed := indexed(got.accepted, name, pin); listed {
			store(pin)
		}
	}
	// A first install takes only what was reviewed.
	if reviewed.Version != "" && obj.Status.Version == "" {
		return problems
	}
	for _, version := range newerThan(got.accepted, name, base) {
		if version != other && store(version) {
			break
		}
	}
	return problems
}

// movedFrom is the reviewed version when the index lists another file under it now.
func movedFrom(ix *plugin.Index, name string, reviewed Reviewed) string {
	if listed, ok := indexed(ix, name, reviewed.Version); ok && listed.SHA256 != reviewed.SHA256 {
		return reviewed.Version
	}
	return ""
}

func bundledVersion(k *knownPlugin) string {
	for version, v := range k.versions {
		if v.bundled {
			return version
		}
	}
	return ""
}

// newerThan lists the index's versions of a plugin above base, the highest first.
func newerThan(ix *plugin.Index, name string, base release.SemVer) []string {
	var found []release.SemVer
	for _, e := range ix.Plugins {
		if e.Name != name {
			continue
		}
		for _, v := range e.Versions {
			if have, err := release.ParseVersion(v.Version); err == nil && base.Less(have) {
				found = append(found, have)
			}
		}
	}
	slices.SortFunc(found, compareVersions)
	slices.Reverse(found)
	out := make([]string, len(found))
	for i, v := range found {
		out[i] = v.String()
	}
	return out
}

func compareVersions(a, b release.SemVer) int {
	switch {
	case a.Less(b):
		return -1
	case b.Less(a):
		return 1
	}
	return 0
}

func (p *Plugins) fetchVersion(ctx context.Context, name, version string, got *fetchedIndex) (bool, error) {
	listed, ok := indexed(got.accepted, name, version)
	if !ok {
		return false, errors.New("the index does not list it")
	}
	raw, err := p.download(ctx, listed.URL)
	if err != nil {
		return false, err
	}
	digest := sha256Of(raw)
	if digest != listed.SHA256 {
		return false, errors.New("its bytes are not those the index names")
	}
	v, err := checkedVersion(name, raw, got.from)
	if err != nil {
		if f := v.file; f != nil && f.Requires != "" && !f.Fits(p.Kubehenge) {
			return false, fmt.Errorf("it needs Kubehenge %s", f.Requires)
		}
		return false, err
	}
	if v.file.Version != version {
		return false, fmt.Errorf("the file says version %s", v.file.Version)
	}
	if !v.file.Fits(p.Kubehenge) {
		return false, nil
	}
	data := map[string]string{pluginFileKey: string(raw), pluginIndexKey: string(got.raw), pluginSignatureKey: got.signature}
	size := 0
	for key, value := range data {
		size += len(key) + len(value)
	}
	if size > pluginMaxBytes {
		return false, errors.New("the file and the index are together over 1 MiB, more than a ConfigMap holds")
	}
	return true, p.keep(ctx, pluginConfigMapName(name, version, digest), map[string]string{pluginFileLabel: name}, data)
}

// due says whether the index is to be read: once a day, and at once for a version named in spec that
// is not held yet. The time of the last look is stored, so a restart neither resets nor skips it.
func (p *Plugins) due(ctx context.Context, objects []*Plugin) bool {
	return len(p.indexKeys()) > 0 && p.overdue(ctx, objects)
}

func (p *Plugins) overdue(ctx context.Context, objects []*Plugin) bool {
	for _, o := range objects {
		if o.Status.Checked == nil {
			return true
		}
		// A look dated ahead of the clock is from before the clock was set back.
		if age := p.R.now().Sub(o.Status.Checked.Time); age < 0 || age >= pluginLookEvery {
			return true
		}
		if o.Spec.Version == "" || o.Metadata.Generation == o.Status.ObservedGeneration {
			continue
		}
		if k, err := p.known(ctx, o.Metadata.Name); err == nil && k.versions[o.Spec.Version].file == nil {
			return true
		}
	}
	return false
}
