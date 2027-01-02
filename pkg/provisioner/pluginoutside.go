package provisioner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	k8svalidation "k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/util/retry"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/plugin"
)

// pluginFinalizer keeps an outside Plugin while a cluster names it, however it is deleted.
const pluginFinalizer = "kubehenge.dev/in-use"

// pluginReviewedAnnotation is the version and digest a person installed, until it runs.
const pluginReviewedAnnotation = "kubehenge.dev/plugin-reviewed"

// Reviewed is the file a person saw before installing: its version and the SHA-256 of its bytes.
type Reviewed struct{ Version, SHA256 string }

func reviewedOf(p *Plugin) Reviewed {
	version, digest, _ := strings.Cut(p.Metadata.Annotations[pluginReviewedAnnotation], "@")
	return Reviewed{version, digest}
}

// PluginStore is where the management cluster keeps the plugins from outside, for the interface and
// the CLI alike.
type PluginStore struct {
	Kube      client.Client
	Namespace string
	// OfficialKey signs official plugins, plugin.OfficialIndexKey when empty.
	OfficialKey string
}

func outsideName(name string) error {
	if !strings.Contains(name, ".") || officialName(name) {
		return fmt.Errorf("%s is not a plugin from outside, which is named publisher.name", name)
	}
	return nil
}

// InstallFile stores a signed plugin file and keeps its publisher's key for the next one.
func (s PluginStore) InstallFile(ctx context.Context, raw []byte, signature, publicKey string) (string, error) {
	keys := publicKeys(publicKey)
	if keys == nil {
		return "", errors.New("the publisher's key is not an Ed25519 public key in base64")
	}
	file, err := plugin.Read(raw, signature, keys, plugin.Outside)
	if err != nil {
		return "", fmt.Errorf("the plugin file: %w", err)
	}
	data := map[string]string{pluginFileKey: string(raw), pluginSigKey: signature}
	name := pluginConfigMapName(file.Name, file.Version, sha256Of(raw))
	if err = s.keepFile(ctx, name, file.Name, nil, data); err != nil {
		return "", err
	}
	reviewed := Reviewed{file.Version, sha256Of(raw)}
	if err = s.dropOtherBytes(ctx, file.Name, reviewed); err != nil {
		return "", err
	}
	return file.Name, s.save(ctx, file.Name, &PluginSpec{PublicKey: strings.TrimSpace(publicKey)}, reviewed)
}

// InstallListed installs a plugin that an added index lists, if the index still lists what was
// reviewed. The controller fetches its file.
func (s PluginStore) InstallListed(ctx context.Context, index, name string, reviewed Reviewed) error {
	if err := outsideName(name); err != nil {
		return err
	}
	if _, err := ReadPluginIndex(ctx, s.Kube, s.Namespace, index); err != nil {
		return err
	}
	listed, err := s.newestOf(ctx, index, name)
	if err != nil {
		return err
	}
	if reviewed != (Reviewed{listed.Version, listed.SHA256}) {
		return fmt.Errorf("the index %s now lists %s %s, which you have not reviewed: review it again", index, name, listed.Version)
	}
	if err := s.dropOtherBytes(ctx, name, reviewed); err != nil {
		return err
	}
	return s.save(ctx, name, &PluginSpec{Index: index}, reviewed)
}

// Remove deletes an outside plugin that no cluster names.
func (s PluginStore) Remove(ctx context.Context, name string) error {
	if err := outsideName(name); err != nil {
		return err
	}
	users, err := PluginUsers(ctx, s.Kube, s.Namespace, name)
	if err != nil {
		return err
	}
	if len(users) > 0 {
		clusters := make([]string, len(users))
		for i := range users {
			clusters[i] = users[i].Cluster()
		}
		return fmt.Errorf("%s is on %s: remove it from there first", name, strings.Join(clusters, ", "))
	}
	obj := PluginObject()
	obj.SetName(name)
	obj.SetNamespace(s.Namespace)
	if err := s.Kube.Delete(ctx, obj); err != nil {
		return fmt.Errorf("removing %s: %w", name, err)
	}
	return nil
}

// AddIndex adds an index by its address and the key it is signed with.
func (s PluginStore) AddIndex(ctx context.Context, name, address, publicKey string) error {
	if faults := k8svalidation.IsDNS1123Label(name); len(faults) > 0 {
		return fmt.Errorf("the index name %q: %s", name, faults[0])
	}
	if !strings.HasPrefix(address, schemeHTTPS+"://") {
		return errors.New("the index's address must start with https://")
	}
	if publicKeys(publicKey) == nil {
		return errors.New("the index's key is not an Ed25519 public key in base64")
	}
	index := &PluginIndex{
		Metadata: metav1.ObjectMeta{Name: name, Namespace: s.Namespace},
		Spec:     PluginIndexSpec{URL: address, PublicKey: strings.TrimSpace(publicKey)},
	}
	object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(index)
	if err != nil {
		return fmt.Errorf("the plugin index %s: %w", name, err)
	}
	u := &unstructured.Unstructured{Object: object}
	u.SetGroupVersionKind(PluginIndexGVK)
	if err = s.Kube.Create(ctx, u); err != nil {
		return fmt.Errorf("adding the plugin index %s: %w", name, err)
	}
	return nil
}

// RemoveIndex removes an index. What was installed from it stays and gets no new versions.
func (s PluginStore) RemoveIndex(ctx context.Context, name string) error {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(PluginIndexGVK)
	u.SetName(name)
	u.SetNamespace(s.Namespace)
	if err := s.Kube.Delete(ctx, u); err != nil {
		return fmt.Errorf("removing the plugin index %s: %w", name, err)
	}
	return nil
}

// Try stores an unsigned file for one cluster alone and switches it on there. kubehenge is the
// version that runs.
func (s PluginStore) Try(ctx context.Context, kubehenge string, cluster client.ObjectKey, raw []byte, settings map[string]any) (string, error) {
	file, faults := plugin.Check(raw, plugin.Outside)
	if len(faults) > 0 {
		return "", fmt.Errorf("the plugin file: %s", faults[0].String())
	}
	if !file.Fits(kubehenge) {
		return "", fmt.Errorf("%s %s needs Kubehenge %s", file.Name, file.Version, file.Requires)
	}
	if err := dropTries(ctx, s.Kube, s, cluster, func(name string) bool { return name == file.Name }); err != nil {
		return "", err
	}
	name := pluginConfigMapName(file.Name, "try", sha256Of(append([]byte(cluster.String()), raw...)))
	annotations := map[string]string{PluginTryClusterAnnotation: cluster.String()}
	if err := s.keepFile(ctx, name, file.Name, annotations, map[string]string{pluginFileKey: string(raw)}); err != nil {
		return "", err
	}
	return file.Name, s.SetOnCluster(ctx, cluster, file.Name, &PluginChoice{Settings: settings})
}

// dropTries deletes the files tried on the cluster for the plugins gone names.
func dropTries(ctx context.Context, reader client.Reader, s PluginStore, cluster client.ObjectKey, gone func(string) bool) error {
	list := &corev1.ConfigMapList{}
	if err := reader.List(ctx, list, client.InNamespace(s.Namespace), client.HasLabels{pluginFileLabel}); err != nil {
		return fmt.Errorf("listing the tried plugin files: %w", err)
	}
	for i := range list.Items {
		cm := &list.Items[i]
		if cm.Annotations[PluginTryClusterAnnotation] != cluster.String() || !gone(cm.Labels[pluginFileLabel]) {
			continue
		}
		if err := client.IgnoreNotFound(s.Kube.Delete(ctx, cm)); err != nil {
			return fmt.Errorf("removing %s: %w", cm.Name, err)
		}
	}
	return nil
}

// SetOnCluster writes one plugin's entry of the cluster's plugins, and removes it for a nil choice.
func (s PluginStore) SetOnCluster(ctx context.Context, cluster client.ObjectKey, name string, choice *PluginChoice) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		c := &clusterv1.Cluster{}
		if err := s.Kube.Get(ctx, cluster, c); err != nil {
			return fmt.Errorf("reading it: %w", err)
		}
		return s.writeChoice(ctx, c, name, choice)
	})
	if err != nil {
		return fmt.Errorf("changing cluster %s: %w", cluster, err)
	}
	return nil
}

// Offers are the plugins an added index lists, as it was last read.
func (s PluginStore) Offers(ctx context.Context, index string) ([]plugin.Entry, error) {
	p := &Plugins{R: &Reconciler{Reader: s.Kube, ClassNamespace: s.Namespace}}
	accepted, err := p.acceptedIndex(ctx, index)
	if err != nil || accepted == nil {
		return nil, err
	}
	return accepted.Plugins, nil
}

// dropOtherBytes deletes stored files that carry the reviewed version with other bytes.
func (s PluginStore) dropOtherBytes(ctx context.Context, name string, reviewed Reviewed) error {
	list := &corev1.ConfigMapList{}
	if err := s.Kube.List(ctx, list, client.InNamespace(s.Namespace), client.MatchingLabels{pluginFileLabel: name}); err != nil {
		return fmt.Errorf("listing the files of %s: %w", name, err)
	}
	for i := range list.Items {
		cm := &list.Items[i]
		raw := []byte(cm.Data[pluginFileKey])
		f, faults := plugin.Check(raw, plugin.Outside)
		if cm.Annotations[PluginTryClusterAnnotation] != "" || len(faults) > 0 || f.Version != reviewed.Version || sha256Of(raw) == reviewed.SHA256 {
			continue
		}
		if err := client.IgnoreNotFound(s.Kube.Delete(ctx, cm)); err != nil {
			return fmt.Errorf("removing %s: %w", cm.Name, err)
		}
	}
	return nil
}

// replaced says what an install from there would replace, and whether another key signs it.
func (s PluginStore) replaced(ctx context.Context, name string, from *PluginSpec) (string, bool, error) {
	obj, err := ReadPlugin(ctx, s.Kube, s.Namespace, name)
	if apierrors.IsNotFound(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	source := "a signed file"
	if officialName(name) {
		source = "Kubehenge"
	}
	if obj.Spec.Index != "" {
		source = "the index " + obj.Spec.Index
	}
	old, err := s.signingKey(ctx, &obj.Spec)
	if err != nil {
		return "", false, err
	}
	next, err := s.signingKey(ctx, from)
	if err != nil {
		return "", false, err
	}
	version := cmp.Or(obj.Status.Version, reviewedOf(obj).Version, "no version yet")
	return version + " from " + source, old != "" && next != "" && old != next, nil
}

func (s PluginStore) signingKey(ctx context.Context, spec *PluginSpec) (string, error) {
	if spec.Index == "" {
		return strings.TrimSpace(spec.PublicKey), nil
	}
	index, err := ReadPluginIndex(ctx, s.Kube, s.Namespace, spec.Index)
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return index.Spec.PublicKey, nil
}

// newPluginObject is the Plugin an install writes. An outside one stays while a cluster names it.
func (s PluginStore) newPluginObject(name string, from *PluginSpec, mark string) *Plugin {
	obj := &Plugin{Metadata: metav1.ObjectMeta{Name: name, Namespace: s.Namespace}, Spec: *from}
	obj.Metadata.Annotations = map[string]string{pluginReviewedAnnotation: mark}
	if !officialName(name) {
		obj.Metadata.Finalizers = []string{pluginFinalizer}
	}
	return obj
}

// save installs the plugin or replaces its source. A version older than the running one is what
// the person asked for, so the plugin is kept at it.
func (s PluginStore) save(ctx context.Context, name string, from *PluginSpec, reviewed Reviewed) error {
	mark := reviewed.Version + "@" + reviewed.SHA256
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		obj, err := ReadPlugin(ctx, s.Kube, s.Namespace, name)
		if apierrors.IsNotFound(err) {
			u, convert := s.newPluginObject(name, from, mark).unstructured()
			if convert != nil {
				return convert
			}
			return s.Kube.Create(ctx, u)
		}
		if err != nil {
			return err
		}
		obj.Spec.Index, obj.Spec.PublicKey = from.Index, from.PublicKey
		switch running := obj.Status.Version; {
		case NewerVersion(running, reviewed.Version):
			obj.Spec.Version = reviewed.Version
		case running != reviewed.Version:
			obj.Spec.Version = ""
		}
		if obj.Metadata.Annotations == nil {
			obj.Metadata.Annotations = map[string]string{}
		}
		obj.Metadata.Annotations[pluginReviewedAnnotation] = mark
		if err = SavePlugin(ctx, s.Kube, obj); err != nil {
			return err
		}
		return s.lookAgain(ctx, name)
	})
	if err != nil {
		return fmt.Errorf("installing %s: %w", name, err)
	}
	return nil
}

// lookAgain has the next pass read the index at once.
func (s PluginStore) lookAgain(ctx context.Context, name string) error {
	obj, err := ReadPlugin(ctx, s.Kube, s.Namespace, name)
	if err != nil || obj.Status.Checked == nil {
		return err
	}
	obj.Status.Checked = nil
	u, err := obj.unstructured()
	if err != nil {
		return err
	}
	if err = s.Kube.Status().Update(ctx, u); err != nil {
		return fmt.Errorf("writing the status of %s: %w", name, err)
	}
	return nil
}

func (s PluginStore) keepFile(ctx context.Context, name, pluginName string, annotations, data map[string]string) error {
	immutable := true
	cm := &corev1.ConfigMap{
		Name: name, Namespace: s.Namespace, Labels: map[string]string{pluginFileLabel: pluginName}, Annotations: annotations,
		Immutable: &immutable, Data: data,
	}
	if err := s.Kube.Create(ctx, cm); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("storing the file of %s: %w", pluginName, err)
	}
	return nil
}

func (s PluginStore) writeChoice(ctx context.Context, c *clusterv1.Cluster, name string, choice *PluginChoice) error {
	choices, err := PluginChoices(c)
	if err != nil {
		return err
	}
	if choices == nil {
		choices = map[string]PluginChoice{}
	}
	if choice == nil {
		delete(choices, name)
	} else {
		choices[name] = *choice
	}
	raw, err := json.Marshal(choices)
	if err != nil {
		return fmt.Errorf("the plugins: %w", err)
	}
	c.Spec.Topology.Variables = slices.DeleteFunc(c.Spec.Topology.Variables, func(v clusterv1.ClusterVariable) bool { return v.Name == PluginsVariable })
	if len(choices) > 0 {
		c.Spec.Topology.Variables = append(c.Spec.Topology.Variables,
			clusterv1.ClusterVariable{Name: PluginsVariable, Value: apiextensionsv1.JSON{Raw: raw}})
	}
	if err = s.Kube.Update(ctx, c); err != nil {
		return fmt.Errorf("saving it: %w", err)
	}
	return nil
}

// tried is the file that is on trial on this cluster, if one is.
func (p *Plugins) tried(ctx context.Context, cluster *clusterv1.Cluster, name string) (pluginVersion, bool, error) {
	stored, err := p.storedFiles(ctx, name)
	if err != nil {
		return pluginVersion{}, false, err
	}
	key := client.ObjectKeyFromObject(cluster).String()
	for i := range stored {
		if stored[i].Annotations[PluginTryClusterAnnotation] != key {
			continue
		}
		v, err := checkedVersion(name, []byte(stored[i].Data[pluginFileKey]), plugin.Outside)
		if err != nil {
			return v, false, fmt.Errorf("the tried file: %w", err)
		}
		return v, true, nil
	}
	return pluginVersion{}, false, nil
}

// released deletes the files of a deleted outside plugin once no cluster names it, and lets the
// object go. It says whether the object is on its way out.
func (p *Plugins) released(ctx context.Context, obj *Plugin) (bool, error) {
	name := obj.Metadata.Name
	held := slices.Contains(obj.Metadata.Finalizers, pluginFinalizer)
	if obj.Metadata.DeletionTimestamp == nil {
		if held {
			return false, nil
		}
		obj.Metadata.Finalizers = append(obj.Metadata.Finalizers, pluginFinalizer)
		return false, SavePlugin(ctx, p.R.Client, obj)
	}
	users, err := PluginUsers(ctx, p.R.Reader, p.R.ClassNamespace, name)
	if err != nil || len(users) > 0 || !held {
		return true, err
	}
	stored, err := p.storedFiles(ctx, name)
	if err != nil {
		return true, err
	}
	for i := range stored {
		if err = client.IgnoreNotFound(p.R.Client.Delete(ctx, &stored[i])); err != nil {
			return true, fmt.Errorf("removing %s: %w", stored[i].Name, err)
		}
	}
	obj.Metadata.Finalizers = slices.DeleteFunc(obj.Metadata.Finalizers, func(f string) bool { return f == pluginFinalizer })
	return true, SavePlugin(ctx, p.R.Client, obj)
}
