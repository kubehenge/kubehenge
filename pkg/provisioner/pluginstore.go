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
	pluginSigKey       = "plugin.yaml.sig"
	acceptedIndexKey   = "index.json"
	officialIndex      = "true"
	outsideIndex       = "outside"
	pluginIndexNameKey = "kubehenge.dev/plugin-index-name"
	digestLength       = 12
)

type pluginVersion struct {
	semver  release.SemVer
	raw     []byte
	file    *plugin.File
	bundled bool
	fetched bool
	signed  bool
	// key is the publisher's key the index named for this version.
	key       string
	configMap string
}

// pluginOrigin is where a plugin's files come from and whose signature they carry.
type pluginOrigin struct {
	from  plugin.Publisher
	index string
	keys  []ed25519.PublicKey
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

func checkedVersion(name string, raw []byte, from plugin.Publisher) (pluginVersion, error) {
	file, faults := plugin.Check(raw, from)
	if len(faults) > 0 {
		return pluginVersion{file: file}, errors.New(faults[0].String())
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

func publicKeys(encoded string) []ed25519.PublicKey {
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil
	}
	return []ed25519.PublicKey{key}
}

func (p *Plugins) indexKeys() []ed25519.PublicKey { return publicKeys(p.Source.Key) }

// PluginFilesNamespace keeps the plugin files and indexes by themselves: they are ConfigMaps listed
// by label, which RBAC cannot narrow, so the interface's right to read them is a whole namespace.
func PluginFilesNamespace(namespace string) string { return namespace + "-plugins" }

func officialName(name string) bool { return strings.HasPrefix(name, plugin.ReservedPrefix) }

// originOf reads where an outside plugin's files come from. An official one's come from
// Kubehenge's own index.
func (p *Plugins) originOf(ctx context.Context, name string) (pluginOrigin, error) {
	if officialName(name) {
		return pluginOrigin{from: plugin.Official, keys: p.indexKeys()}, nil
	}
	origin := pluginOrigin{from: plugin.Outside}
	obj, err := ReadPlugin(ctx, p.R.Reader, p.R.ClassNamespace, name)
	if apierrors.IsNotFound(err) {
		return origin, nil
	}
	if err != nil {
		return origin, err
	}
	if obj.Spec.Index == "" {
		origin.keys = publicKeys(obj.Spec.PublicKey)
		return origin, nil
	}
	origin.index = obj.Spec.Index
	index, err := ReadPluginIndex(ctx, p.R.Reader, p.R.ClassNamespace, obj.Spec.Index)
	if apierrors.IsNotFound(err) {
		return origin, nil
	}
	if err != nil {
		return origin, err
	}
	origin.keys = publicKeys(index.Spec.PublicKey)
	return origin, nil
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

func (origin *pluginOrigin) storedVersion(name string, cm *corev1.ConfigMap) (pluginVersion, error) {
	v, err := checkedVersion(name, []byte(cm.Data[pluginFileKey]), origin.from)
	if err != nil {
		return v, err
	}
	digest := sha256Of(v.raw)
	v.configMap = cm.Name
	signature, signed := cm.Data[pluginSigKey]
	if signed && origin.from == plugin.Outside {
		if _, refused := plugin.Read(v.raw, signature, origin.keys, origin.from); refused != nil {
			return v, fmt.Errorf("its signature: %w", refused)
		}
		v.fetched, v.signed = true, true
		return v, nil
	}
	if cm.Name != pluginConfigMapName(name, v.file.Version, digest) {
		return v, errors.New("its content is not what was accepted")
	}
	index, fetched := cm.Data[pluginIndexKey]
	if !fetched {
		if origin.from == plugin.Outside {
			return v, errors.New("it carries no signature")
		}
		return v, nil
	}
	ix, err := plugin.ReadIndex([]byte(index), cm.Data[pluginSignatureKey], origin.keys, origin.from)
	if err != nil {
		return v, fmt.Errorf("its index: %w", err)
	}
	if listed, ok := indexed(ix, name, v.file.Version); !ok || listed.SHA256 != digest {
		return v, errors.New("its index does not list it")
	}
	v.fetched = true
	for _, e := range ix.Plugins {
		if e.Name == name {
			v.key = e.PublicKey
		}
	}
	return v, nil
}

func (p *Plugins) storedFiles(ctx context.Context, name string) ([]corev1.ConfigMap, error) {
	list := &corev1.ConfigMapList{}
	if err := p.R.Reader.List(ctx, list, client.InNamespace(PluginFilesNamespace(p.R.ClassNamespace)), client.MatchingLabels{pluginFileLabel: name}); err != nil {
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
	origin, err := p.originOf(ctx, name)
	if err != nil {
		return k, err
	}
	if k.accepted, err = p.acceptedIndex(ctx, origin.index); err != nil {
		return k, err
	}
	for i := range stored {
		if _, tried := stored[i].Annotations[PluginTryClusterAnnotation]; tried {
			continue
		}
		v, bad := origin.storedVersion(name, &stored[i])
		if bad != nil {
			k.problems = append(k.problems, fmt.Sprintf("The stored file %s cannot be read: %v.", stored[i].Name, bad))
			continue
		}
		k.versions[v.file.Version] = v
	}
	if !officialName(name) {
		return k, nil
	}
	raw, err := os.ReadFile(bundledPluginFile(p.Dir, name))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return k, nil
	case err != nil:
		k.problems = append(k.problems, fmt.Sprintf("The bundled file cannot be read: %v.", err))
		return k, nil
	}
	v, err := checkedVersion(name, raw, plugin.Official)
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
	if !ok || !v.fetched || v.signed {
		return false
	}
	_, listed := indexed(k.accepted, name, version)
	return !listed
}

// unread says whether the accepted index skipped what may be the plugin's entry.
func (k *knownPlugin) unread(name string) bool {
	return !slices.ContainsFunc(k.accepted.Plugins, func(e plugin.Entry) bool { return e.Name == name }) &&
		slices.ContainsFunc(k.accepted.Unread, func(n string) bool { return n == name || n == "" })
}

// unusable says why a version cannot be installed, or nothing.
func (p *Plugins) unusable(k *knownPlugin, name, version string) string {
	v, ok := k.versions[version]
	switch {
	case !ok:
		return "Version " + version + " is not there."
	case k.withdrawn(name, version) && k.accepted != nil && k.unread(name):
		return "The index entry of version " + version + " cannot be read."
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
		Name: name, Namespace: PluginFilesNamespace(p.R.ClassNamespace), Labels: labels,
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
	origin, err := p.originOf(ctx, name)
	if err != nil {
		return err
	}
	for i := range stored {
		v, err := origin.storedVersion(name, &stored[i])
		if err != nil || stored[i].Annotations[PluginTryClusterAnnotation] != "" {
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

// indexLabels select the accepted index of one PluginIndex, or Kubehenge's own without a name.
func indexLabels(index string) map[string]string {
	if index == "" {
		return map[string]string{pluginIndexLabel: officialIndex}
	}
	return map[string]string{pluginIndexLabel: outsideIndex, pluginIndexNameKey: index}
}

func (p *Plugins) indexMaps(ctx context.Context, index string) ([]corev1.ConfigMap, error) {
	list := &corev1.ConfigMapList{}
	if err := p.R.Reader.List(ctx, list, client.InNamespace(PluginFilesNamespace(p.R.ClassNamespace)), client.MatchingLabels(indexLabels(index))); err != nil {
		return nil, fmt.Errorf("listing the accepted plugin index: %w", err)
	}
	return list.Items, nil
}

// acceptedIndex is the index as it was last accepted, with the highest serial, or nil.
func (p *Plugins) acceptedIndex(ctx context.Context, index string) (*plugin.Index, error) {
	stored, err := p.indexMaps(ctx, index)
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

func (p *Plugins) storeAccepted(ctx context.Context, index string, ix *plugin.Index) error {
	raw, err := json.Marshal(ix)
	if err != nil {
		return fmt.Errorf("the accepted plugin index: %w", err)
	}
	name := "kubehenge-plugin-index-" + sha256Of(append([]byte(index), raw...))[:digestLength]
	if err = p.keep(ctx, name, indexLabels(index), map[string]string{acceptedIndexKey: string(raw)}); err != nil {
		return err
	}
	stored, err := p.indexMaps(ctx, index)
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
