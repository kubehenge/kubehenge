package provisioner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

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
	SHA256    string `json:"sha256"`
	// Replaces is the installed plugin this one takes the place of, empty for a new one.
	Replaces   string `json:"replaces"`
	KeyChanged bool   `json:"keyChanged"`
	Dashboard  bool   `json:"dashboard,omitempty"`
}

// DashboardReview is the line the page before an install shows for a dashboard.
const DashboardReview = "Runs in the cluster with its own sign-in, if it has one."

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
		SHA256: sha256Of(raw), Dashboard: DashboardOf(f.Name, f) != nil,
	}, nil
}

// Compare adds to a review what only the management cluster and the signature say: what the file
// replaces, and whether its publisher is proven.
func (s PluginStore) Compare(ctx context.Context, found *PluginReview, raw []byte, signature string, from *PluginSpec) error {
	if from.Index == "" {
		proven, err := signed(raw, signature, from.PublicKey)
		if err != nil {
			return err
		}
		if !proven {
			found.Publisher += " (not verified)"
		}
	}
	var err error
	found.Replaces, found.KeyChanged, err = s.replaced(ctx, found.Name, from)
	return err
}

// ReviewedFile is what a person saw of a file: installing takes exactly that.
func ReviewedFile(f *plugin.File, raw []byte) Reviewed {
	return Reviewed{f.Version, sha256Of(raw)}
}

// signed says whether a pasted file's publisher is proven, which takes the key. A key that did not
// sign the file is an error.
func signed(raw []byte, signature, publicKey string) (bool, error) {
	if strings.TrimSpace(publicKey) == "" {
		return false, nil
	}
	keys := publicKeys(publicKey)
	if keys == nil {
		return false, errors.New("the publisher's key is not an Ed25519 public key in base64")
	}
	if _, err := plugin.Read(raw, signature, keys, plugin.Outside); err != nil {
		return false, fmt.Errorf("the plugin file: %w", err)
	}
	return true, nil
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

func (s PluginStore) newestOf(ctx context.Context, index, name string) (plugin.Version, error) {
	offers, err := s.Offers(ctx, index)
	if err != nil {
		return plugin.Version{}, err
	}
	i := slices.IndexFunc(offers, func(e plugin.Entry) bool { return e.Name == name })
	if i < 0 || len(offers[i].Versions) == 0 {
		return plugin.Version{}, fmt.Errorf("the index %s does not list %s", index, name)
	}
	return NewestListed(offers[i]), nil
}

// Listed fetches the newest file an added index lists for a plugin.
func (s PluginStore) Listed(ctx context.Context, index, name string) ([]byte, error) {
	listed, err := s.newestOf(ctx, index, name)
	if err != nil {
		return nil, err
	}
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
	return readPluginFile(ctx, s.Kube, s.Namespace, obj)
}

func readPluginFile(ctx context.Context, reader client.Reader, namespace string, obj *Plugin) (*plugin.File, error) {
	p := &Plugins{R: &Reconciler{Reader: reader, ClassNamespace: namespace}}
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
