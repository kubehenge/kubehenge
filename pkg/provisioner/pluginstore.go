package provisioner

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/plugin"
	"github.com/kubehenge/kubehenge/pkg/release"
)

const (
	pluginFileLabel    = "kubehenge.dev/plugin-file"
	pluginIndexLabel   = "kubehenge.dev/plugin-index"
	pluginFileKey      = "plugin.yaml"
	pluginIndexKey     = "index.yaml"
	pluginSignatureKey = "index.yaml.sig"
	acceptedIndexKey   = "index.json"
	digestLength       = 12
)

type pluginVersion struct {
	semver    release.SemVer
	raw       []byte
	file      *plugin.File
	bundled   bool
	fetched   bool
	configMap string
}

type knownPlugin struct {
	versions map[string]pluginVersion
	accepted *plugin.Index
	problems []string
}

func sha256Of(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func bundledPluginFile(dir, name string) string {
	return filepath.Join(dir, strings.TrimPrefix(name, plugin.ReservedPrefix)+".yaml")
}

func (p *Plugins) officialNames() ([]string, error) {
	paths, err := filepath.Glob(filepath.Join(p.Dir, "*.yaml"))
	if err != nil {
		return nil, fmt.Errorf("the bundled plugin files: %w", err)
	}
	names := make([]string, len(paths))
	for i, path := range paths {
		names[i] = plugin.ReservedPrefix + strings.TrimSuffix(filepath.Base(path), ".yaml")
	}
	return names, nil
}

func checkedVersion(name string, raw []byte) (pluginVersion, error) {
	file, faults := plugin.Check(raw, plugin.Official)
	if len(faults) > 0 {
		return pluginVersion{}, errors.New(faults[0].String())
	}
	if file.Name != name {
		return pluginVersion{}, fmt.Errorf("it names %s", file.Name)
	}
	v, err := release.ParseVersion(file.Version)
	if err != nil {
		return pluginVersion{}, fmt.Errorf("its version: %w", err)
	}
	return pluginVersion{semver: v, raw: raw, file: file}, nil
}

func (p *Plugins) indexKeys() []ed25519.PublicKey {
	key, err := base64.StdEncoding.DecodeString(p.Source.Key)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil
	}
	return []ed25519.PublicKey{key}
}

func indexed(ix *plugin.Index, name, version string) (plugin.Version, bool) {
	if ix == nil {
		return plugin.Version{}, false
	}
	for _, e := range ix.Plugins {
		if e.Name != name {
			continue
		}
		for _, v := range e.Versions {
			if v.Version == version {
				return v, true
			}
		}
	}
	return plugin.Version{}, false
}

func (p *Plugins) storedVersion(name string, cm *corev1.ConfigMap) (pluginVersion, error) {
	v, err := checkedVersion(name, []byte(cm.Data[pluginFileKey]))
	if err != nil {
		return v, err
	}
	digest := sha256Of(v.raw)
	if cm.Name != pluginConfigMapName(name, v.file.Version, digest) {
		return v, errors.New("its content is not what was accepted")
	}
	v.configMap = cm.Name
	index, fetched := cm.Data[pluginIndexKey]
	if !fetched {
		return v, nil
	}
	ix, err := plugin.ReadIndex([]byte(index), cm.Data[pluginSignatureKey], p.indexKeys(), plugin.Official)
	if err != nil {
		return v, fmt.Errorf("its index: %w", err)
	}
	if listed, ok := indexed(ix, name, v.file.Version); !ok || listed.SHA256 != digest {
		return v, errors.New("its index does not list it")
	}
	v.fetched = true
	return v, nil
}

func (p *Plugins) storedFiles(ctx context.Context, name string) ([]corev1.ConfigMap, error) {
	list := &corev1.ConfigMapList{}
	if err := p.R.Reader.List(ctx, list, client.InNamespace(p.R.ClassNamespace), client.MatchingLabels{pluginFileLabel: name}); err != nil {
		return nil, fmt.Errorf("listing the files of the plugin %s: %w", name, err)
	}
	return list.Items, nil
}

// known reads every version of a plugin this controller holds: the bundled file, which wins for its
// version, and the accepted files. Each is checked again on every read.
func (p *Plugins) known(ctx context.Context, name string) (knownPlugin, error) {
	k := knownPlugin{versions: map[string]pluginVersion{}}
	stored, err := p.storedFiles(ctx, name)
	if err != nil {
		return k, err
	}
	if k.accepted, err = p.acceptedIndex(ctx); err != nil {
		return k, err
	}
	for i := range stored {
		v, bad := p.storedVersion(name, &stored[i])
		if bad != nil {
			k.problems = append(k.problems, fmt.Sprintf("The stored file %s cannot be read: %v.", stored[i].Name, bad))
			continue
		}
		k.versions[v.file.Version] = v
	}
	raw, err := os.ReadFile(bundledPluginFile(p.Dir, name))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return k, nil
	case err != nil:
		k.problems = append(k.problems, fmt.Sprintf("The bundled file cannot be read: %v.", err))
		return k, nil
	}
	v, err := checkedVersion(name, raw)
	if err != nil {
		k.problems = append(k.problems, fmt.Sprintf("The bundled file cannot be read: %v.", err))
		return k, nil
	}
	v.bundled = true
	if old, ok := k.versions[v.file.Version]; ok && sha256Of(old.raw) == sha256Of(raw) {
		v.configMap = old.configMap
	}
	k.versions[v.file.Version] = v
	return k, nil
}

func (k *knownPlugin) withdrawn(name, version string) bool {
	v, ok := k.versions[version]
	if !ok || !v.fetched {
		return false
	}
	_, listed := indexed(k.accepted, name, version)
	return !listed
}

// unusable says why a version cannot be installed, or nothing.
func (p *Plugins) unusable(k *knownPlugin, name, version string) string {
	v, ok := k.versions[version]
	switch {
	case !ok:
		return "Version " + version + " is not there."
	case k.withdrawn(name, version):
		return "Version " + version + " was withdrawn."
	case !v.file.Fits(p.Kubehenge):
		return "Version " + version + " needs Kubehenge " + v.file.Requires + "."
	}
	return ""
}

func pluginConfigMapName(name, version, digest string) string {
	return "kubehenge-plugin-" + strings.ReplaceAll(name, ".", "-") + "-" + version + "-" + digest[:digestLength]
}

// keep writes an immutable ConfigMap, replacing one of the same name that no longer holds the data.
func (p *Plugins) keep(ctx context.Context, name string, labels, data map[string]string) error {
	immutable := true
	cm := &corev1.ConfigMap{
		Name: name, Namespace: p.R.ClassNamespace, Labels: labels,
		Immutable: &immutable, Data: data,
	}
	err := p.R.Client.Create(ctx, cm.DeepCopy())
	if apierrors.IsAlreadyExists(err) {
		have := &corev1.ConfigMap{}
		if err = p.R.Reader.Get(ctx, client.ObjectKeyFromObject(cm), have); err != nil {
			return fmt.Errorf("reading %s: %w", name, err)
		}
		if maps.Equal(have.Data, data) {
			return nil
		}
		if err = client.IgnoreNotFound(p.R.Client.Delete(ctx, have)); err == nil {
			err = p.R.Client.Create(ctx, cm)
		}
	}
	if err != nil {
		return fmt.Errorf("storing %s: %w", name, err)
	}
	return nil
}

func (p *Plugins) storeBundled(ctx context.Context, name string, v *pluginVersion) error {
	if !v.bundled || v.configMap != "" {
		return nil
	}
	cm := pluginConfigMapName(name, v.file.Version, sha256Of(v.raw))
	return p.keep(ctx, cm, map[string]string{pluginFileLabel: name}, map[string]string{pluginFileKey: string(v.raw)})
}

// prune deletes the stored files of versions nothing names. A file that cannot be read stays.
func (p *Plugins) prune(ctx context.Context, name string, k *knownPlugin, wanted []string) error {
	stored, err := p.storedFiles(ctx, name)
	if err != nil {
		return err
	}
	for i := range stored {
		v, err := p.storedVersion(name, &stored[i])
		if err != nil {
			continue
		}
		current := k.versions[v.file.Version]
		if slices.Contains(wanted, v.file.Version) && sha256Of(current.raw) == sha256Of(v.raw) {
			continue
		}
		if err = client.IgnoreNotFound(p.R.Client.Delete(ctx, &stored[i])); err != nil {
			return fmt.Errorf("removing %s: %w", stored[i].Name, err)
		}
	}
	return nil
}

func (p *Plugins) indexMaps(ctx context.Context) ([]corev1.ConfigMap, error) {
	list := &corev1.ConfigMapList{}
	if err := p.R.Reader.List(ctx, list, client.InNamespace(p.R.ClassNamespace), client.HasLabels{pluginIndexLabel}); err != nil {
		return nil, fmt.Errorf("listing the accepted plugin index: %w", err)
	}
	return list.Items, nil
}

// acceptedIndex is the index as it was last accepted, with the highest serial, or nil.
func (p *Plugins) acceptedIndex(ctx context.Context) (*plugin.Index, error) {
	stored, err := p.indexMaps(ctx)
	if err != nil {
		return nil, err
	}
	var accepted *plugin.Index
	for i := range stored {
		var ix plugin.Index
		if json.Unmarshal([]byte(stored[i].Data[acceptedIndexKey]), &ix) == nil && (accepted == nil || ix.Serial > accepted.Serial) {
			accepted = &ix
		}
	}
	return accepted, nil
}

func (p *Plugins) storeAccepted(ctx context.Context, ix *plugin.Index) error {
	raw, err := json.Marshal(ix)
	if err != nil {
		return fmt.Errorf("the accepted plugin index: %w", err)
	}
	name := "kubehenge-plugin-index-" + sha256Of(raw)[:digestLength]
	if err = p.keep(ctx, name, map[string]string{pluginIndexLabel: "true"}, map[string]string{acceptedIndexKey: string(raw)}); err != nil {
		return err
	}
	stored, err := p.indexMaps(ctx)
	if err != nil {
		return err
	}
	for i := range stored {
		if stored[i].Name == name {
			continue
		}
		if err = client.IgnoreNotFound(p.R.Client.Delete(ctx, &stored[i])); err != nil {
			return fmt.Errorf("removing %s: %w", stored[i].Name, err)
		}
	}
	return nil
}
