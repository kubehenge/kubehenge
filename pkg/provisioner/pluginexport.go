package provisioner

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/kubehenge/kubehenge/pkg/plugin"
)

const (
	chartMirrorFlag = "--chart-mirror="
	kindConfigMap   = "ConfigMap"
)

// ClusterChartMirrors are the chart mirrors the management cluster's controller runs with, none
// when it cannot be read.
func ClusterChartMirrors(ctx context.Context, kube client.Reader, namespace string) ChartMirrors {
	d := &appsv1.Deployment{}
	if err := kube.Get(ctx, client.ObjectKey{Namespace: namespace, Name: controllerAccount}, d); err != nil {
		return nil
	}
	var pairs []string
	for i := range d.Spec.Template.Spec.Containers {
		for _, arg := range d.Spec.Template.Spec.Containers[i].Args {
			if pair, ok := strings.CutPrefix(arg, chartMirrorFlag); ok {
				pairs = append(pairs, pair)
			}
		}
	}
	mirrors, err := ParseChartMirrors(pairs)
	if err != nil {
		return nil
	}
	return mirrors
}

// ChartVia fetches a chart from the management cluster's mirror of its host when its own address
// cannot be reached. caBundle is the authority of the mirrors, empty for the public ones.
func (s PluginStore) ChartVia(ctx context.Context, caBundle string) plugin.Via {
	mirrors := ClusterChartMirrors(ctx, s.Kube, s.Namespace)
	via := plugin.Via{Mirror: mirrors.Repository}
	if caBundle == "" && len(mirrors) > 0 {
		caBundle = s.heldAuthority(ctx)
	}
	pool, err := x509.SystemCertPool()
	transport, ok := http.DefaultTransport.(*http.Transport)
	if caBundle != "" && err == nil && ok && pool.AppendCertsFromPEM([]byte(caBundle)) {
		trusting := transport.Clone()
		trusting.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
		via.Client = &http.Client{Transport: trusting}
	}
	return via
}

// heldAuthority is what the management cluster's chart installer trusts beside the usual
// authorities, empty when it holds none or this user may not read it.
func (s PluginStore) heldAuthority(ctx context.Context) string {
	held := &corev1.Secret{}
	if err := s.Kube.Get(ctx, client.ObjectKey{Namespace: "helm-addon-system", Name: "kubehenge-proxy-addon"}, held); err != nil {
		return ""
	}
	return string(held.Data["ca.crt"])
}

func (s PluginStore) officialKey() string { return cmp.Or(s.OfficialKey, plugin.OfficialIndexKey) }

func (s PluginStore) plugins() *Plugins {
	return &Plugins{
		R:      &Reconciler{Client: s.Kube, Reader: s.Kube, ClassNamespace: s.Namespace},
		Source: PluginIndexSource{Key: s.officialKey()},
	}
}

// heldVersion is one stored version of a plugin, with what proves it.
type heldVersion struct {
	pluginVersion

	data map[string]string
	key  string
}

// proven says whether the stored file carries a signature, which a copy of a bundled one does not.
func (h *heldVersion) proven() bool {
	return h.data[pluginSigKey] != "" || h.data[pluginIndexKey] != ""
}

func (h *heldVersion) rank(running string) int {
	rank := 0
	if h.proven() {
		rank += 2
	}
	if h.file.Version == running {
		rank++
	}
	return rank
}

// held is the stored version asked for. Without one it is a signed version before an unsigned one,
// then the one the plugin runs, then the newest.
func (s PluginStore) held(ctx context.Context, name, version string) (heldVersion, error) {
	var found heldVersion
	p := s.plugins()
	origin, err := p.originOf(ctx, name)
	if err != nil {
		return found, err
	}
	stored, err := p.storedFiles(ctx, name)
	if err != nil {
		return found, err
	}
	running := ""
	if version == "" {
		obj, err := ReadPlugin(ctx, s.Kube, s.Namespace, name)
		if err != nil && !apierrors.IsNotFound(err) {
			return found, err
		}
		if err == nil {
			running = obj.Status.Version
		}
	}
	for i := range stored {
		v, bad := origin.storedVersion(name, &stored[i])
		if bad != nil || stored[i].Annotations[PluginTryClusterAnnotation] != "" || version != "" && v.file.Version != version {
			continue
		}
		next := heldVersion{pluginVersion: v, data: stored[i].Data}
		if len(origin.keys) > 0 {
			next.key = base64.StdEncoding.EncodeToString(origin.keys[0])
		}
		if found.file == nil || next.rank(running) > found.rank(running) || next.rank(running) == found.rank(running) && found.semver.Less(v.semver) {
			found = next
		}
	}
	if found.file == nil {
		return found, fmt.Errorf("the management cluster holds no %s", strings.TrimSpace(name+" "+version))
	}
	return found, nil
}

// HeldFile is the file of a version the management cluster holds.
func (s PluginStore) HeldFile(ctx context.Context, name, version string) (*plugin.File, error) {
	h, err := s.held(ctx, name, version)
	return h.file, err
}

// Export is a version the management cluster holds, with its signature and key.
func (s PluginStore) Export(ctx context.Context, name, version string) (*plugin.Export, error) {
	h, err := s.held(ctx, name, version)
	if err != nil {
		return nil, err
	}
	if !h.proven() {
		return nil, fmt.Errorf("%s %s came with Kubehenge and carries no signature: every Kubehenge of this release has it", name, h.file.Version)
	}
	e := plugin.NewExport(h.file, h.raw, h.key)
	e.Signature = h.data[pluginSigKey]
	if e.Signature == "" {
		e.Index, e.IndexSignature = []byte(h.data[pluginIndexKey]), h.data[pluginSignatureKey]
	}
	return e, nil
}

// VerifiedExport checks an exported file. An official plugin is taken with the official key alone,
// never with the key the file carries.
func (s PluginStore) VerifiedExport(e *plugin.Export) (*plugin.File, error) {
	from, key := plugin.Outside, e.PublicKey
	if officialName(e.Name) {
		from, key = plugin.Official, s.officialKey()
		if key == "" || strings.TrimSpace(e.PublicKey) != key {
			return nil, fmt.Errorf("%s is official and this file is not signed with the official key", e.Name)
		}
	}
	keys := publicKeys(key)
	if keys == nil {
		return nil, errors.New("the exported plugin's key is not an Ed25519 public key in base64")
	}
	return e.Verify(keys, from) //nolint:wrapcheck // says what failed
}

// ReviewExport is the page shown before an exported file installs.
func (s PluginStore) ReviewExport(ctx context.Context, e *plugin.Export, via plugin.Via) (PluginReview, error) {
	f, err := s.VerifiedExport(e)
	if err != nil {
		return PluginReview{}, err
	}
	found := reviewOf(ctx, f, e.File, "an exported file", via)
	from := &PluginSpec{}
	if officialName(f.Name) {
		found.Publisher = strings.TrimSuffix(plugin.ReservedPrefix, ".")
	} else {
		from.PublicKey = e.PublicKey
	}
	err = s.compareExport(ctx, &found, from)
	return found, err
}

// compareExport says what the export replaces, and whether its key is new here.
func (s PluginStore) compareExport(ctx context.Context, found *PluginReview, from *PluginSpec) error {
	var err error
	if found.Replaces, found.KeyChanged, err = s.replaced(ctx, found.Name, from); err != nil || from.PublicKey == "" {
		return err
	}
	obj, err := ReadPlugin(ctx, s.Kube, s.Namespace, found.Name)
	if apierrors.IsNotFound(err) {
		found.NewKey = from.PublicKey
		return nil
	}
	if err != nil {
		return err
	}
	old, err := s.signingKey(ctx, &obj.Spec)
	if old != from.PublicKey {
		found.NewKey = from.PublicKey
	}
	return err
}

// exported is what installing an export writes: the file, the index that an official one is accepted
// from, and the Plugin.
type exported struct {
	file, index *corev1.ConfigMap
	plugin      *Plugin
	accepted    *plugin.Index
}

func (s PluginStore) configMap(name string, labels, data map[string]string) *corev1.ConfigMap {
	immutable := true
	return &corev1.ConfigMap{
		APIVersion: "v1", Kind: kindConfigMap,
		Name: name, Namespace: s.Namespace, Labels: labels,
		Immutable: &immutable, Data: data,
	}
}

func (s PluginStore) exportedObjects(ctx context.Context, e *plugin.Export) (exported, error) {
	var out exported
	f, err := s.VerifiedExport(e)
	if err != nil {
		return out, err
	}
	data := map[string]string{pluginFileKey: string(e.File)}
	if e.Signature != "" {
		data[pluginSigKey] = e.Signature
	} else {
		data[pluginIndexKey], data[pluginSignatureKey] = string(e.Index), e.IndexSignature
	}
	digest := sha256Of(e.File)
	out.file = s.configMap(pluginConfigMapName(f.Name, f.Version, digest), map[string]string{pluginFileLabel: f.Name}, data)
	from := &PluginSpec{PublicKey: strings.TrimSpace(e.PublicKey)}
	if officialName(f.Name) {
		from = &PluginSpec{}
		if err = s.acceptExported(ctx, e, &out); err != nil {
			return out, err
		}
	}
	out.plugin = s.newPluginObject(f.Name, from, f.Version+"@"+digest)
	return out, nil
}

// acceptExported adds the export's index to the official one held, or it would count as withdrawn.
func (s PluginStore) acceptExported(ctx context.Context, e *plugin.Export, out *exported) error {
	if len(e.Index) == 0 {
		return nil
	}
	next, err := plugin.ReadIndex(e.Index, e.IndexSignature, publicKeys(s.officialKey()), plugin.Official)
	if err != nil {
		return fmt.Errorf("the exported plugin's index: %w", err)
	}
	held, err := s.plugins().acceptedIndex(ctx, "")
	if err != nil {
		return err
	}
	out.accepted, _ = plugin.Accept(held, next)
	name, data, err := acceptedIndexFile("", out.accepted)
	out.index = s.configMap(name, indexLabels(""), data)
	return err
}

// InstallExport installs an exported file: an official one as a version of that plugin.
func (s PluginStore) InstallExport(ctx context.Context, e *plugin.Export) (string, error) {
	out, err := s.exportedObjects(ctx, e)
	if err != nil {
		return "", err
	}
	name, p := out.plugin.Metadata.Name, s.plugins()
	if err = p.keep(ctx, out.file.Name, out.file.Labels, out.file.Data); err != nil {
		return "", err
	}
	if out.accepted != nil {
		if err = p.storeAccepted(ctx, "", out.accepted); err != nil {
			return "", err
		}
	}
	reviewed := reviewedOf(out.plugin)
	if !officialName(name) {
		if err = s.dropOtherBytes(ctx, name, reviewed); err != nil {
			return "", err
		}
	}
	return name, s.save(ctx, name, &out.plugin.Spec, reviewed)
}

// Manifests are the objects installing the export makes, to commit for GitOps.
func (s PluginStore) Manifests(ctx context.Context, e *plugin.Export) ([]byte, error) {
	out, err := s.exportedObjects(ctx, e)
	if err != nil {
		return nil, err
	}
	u, err := out.plugin.unstructured()
	if err != nil {
		return nil, err
	}
	delete(u.Object, "status")
	objects := []any{out.file, u.Object}
	if out.index != nil {
		objects = slices.Insert(objects, 1, any(out.index))
	}
	var manifests []byte
	for _, o := range objects {
		raw, err := yaml.Marshal(o)
		if err != nil {
			return nil, fmt.Errorf("the manifests: %w", err)
		}
		manifests = append(append(manifests, "---\n"...), raw...)
	}
	return manifests, nil
}
