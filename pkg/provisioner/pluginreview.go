package provisioner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/kubehenge/kubehenge/pkg/plugin"
)

// PluginReview is the page shown before an outside plugin installs. It warns and refuses nothing.
type PluginReview struct {
	plugin.Reach

	Name      string `json:"name"`
	Title     string `json:"title"`
	Version   string `json:"version"`
	Publisher string `json:"publisher"`
	Source    string `json:"source"`
	Warning   string `json:"warning"`
}

// ReviewPlugin reads what a plugin file would put into a cluster. source says where it came from.
func ReviewPlugin(ctx context.Context, raw []byte, source string) (PluginReview, error) {
	f, faults := plugin.Check(raw, plugin.Outside)
	if len(faults) > 0 {
		return PluginReview{}, fmt.Errorf("the plugin file: %s", faults[0].String())
	}
	reach, err := plugin.ReachOf(ctx, f)
	if err != nil {
		return PluginReview{}, err //nolint:wrapcheck // says what failed
	}
	publisher, _, _ := strings.Cut(f.Name, ".")
	warning := "Nobody at Kubehenge has reviewed this plugin."
	if len(reach.Roles)+len(reach.Privileged) > 0 {
		warning = "It can take over any cluster you add it to."
	}
	return PluginReview{
		Name: f.Name, Title: f.Title, Version: f.Version, Publisher: publisher, Source: source, Warning: warning, Reach: reach,
	}, nil
}

// ReviewedName refuses a file that is not of the plugin asked for.
func ReviewedName(raw []byte, name string) (*plugin.File, error) {
	f, faults := plugin.Check(raw, plugin.Outside)
	if len(faults) > 0 {
		return nil, fmt.Errorf("the plugin file: %s", faults[0].String())
	}
	if f.Name != name {
		return nil, fmt.Errorf("the file is of %s, not %s", f.Name, name)
	}
	return f, nil
}

// Listed fetches the newest file an added index lists for a plugin.
func (s PluginStore) Listed(ctx context.Context, index, name string) ([]byte, error) {
	offers, err := s.Offers(ctx, index)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(offers, func(e plugin.Entry) bool { return e.Name == name })
	if i < 0 || len(offers[i].Versions) == 0 {
		return nil, fmt.Errorf("the index %s does not list %s", index, name)
	}
	listed := NewestListed(offers[i])
	p := &Plugins{HTTP: http.DefaultClient}
	raw, err := p.download(ctx, listed.URL)
	if err != nil {
		return nil, err
	}
	if sha256Of(raw) != listed.SHA256 {
		return nil, errors.New("its bytes are not those the index names")
	}
	return raw, nil
}

// NewestListed is the newest version an index entry lists.
func NewestListed(e plugin.Entry) plugin.Version {
	return slices.MaxFunc(e.Versions, func(a, b plugin.Version) int {
		switch {
		case NewerVersion(a.Version, b.Version):
			return 1
		case NewerVersion(b.Version, a.Version):
			return -1
		}
		return 0
	})
}

// File is the file of the version an installed plugin is at, nil until one is held.
func (s PluginStore) File(ctx context.Context, obj *Plugin) (*plugin.File, error) {
	p := &Plugins{R: &Reconciler{Reader: s.Kube, ClassNamespace: s.Namespace}}
	k, err := p.known(ctx, obj.Metadata.Name)
	if err != nil {
		return nil, err
	}
	if v, ok := k.versions[obj.Status.Version]; ok {
		return v.file, nil
	}
	var newest pluginVersion
	for _, v := range k.versions {
		if newest.file == nil || newest.semver.Less(v.semver) {
			newest = v
		}
	}
	return newest.file, nil
}
