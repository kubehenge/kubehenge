package provisioner

import (
	"context"
	"fmt"
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	PluginTryAnnotation = "kubehenge.dev/try"
	// PluginTryClusterAnnotation marks a file tried on the one cluster it names.
	PluginTryClusterAnnotation = "kubehenge.dev/try-cluster"
	pluginVersionAnnotation    = "kubehenge.dev/plugin-version"

	PluginStepFirst  = "first"
	PluginStepOthers = "others"
	PluginStepHeld   = "held"
)

var PluginGVK = schema.GroupVersionKind{Group: "kubehenge.dev", Version: "v1beta1", Kind: "Plugin"}

type Plugin struct {
	Metadata metav1.ObjectMeta `json:"metadata"`
	Spec     PluginSpec        `json:"spec"`
	Status   PluginStatus      `json:"status"`
}

type PluginSpec struct {
	Version   string   `json:"version,omitempty"`
	Automatic *bool    `json:"automatic,omitempty"`
	Order     []string `json:"order,omitempty"`
	Updates   string   `json:"updates,omitempty"`
	// Index and PublicKey say where an outside plugin's files come from: a PluginIndex, or the
	// publisher's key of a signed file.
	Index     string `json:"index,omitempty"`
	PublicKey string `json:"publicKey,omitempty"`
}

var PluginIndexGVK = PluginGVK.GroupVersion().WithKind("PluginIndex")

type PluginIndex struct {
	Metadata metav1.ObjectMeta `json:"metadata"`
	Spec     PluginIndexSpec   `json:"spec"`
	Status   PluginIndexStatus `json:"status"`
}

type PluginIndexStatus struct {
	Checked *metav1.Time `json:"checked,omitempty"`
	Read    *metav1.Time `json:"read,omitempty"`
	Message string       `json:"message,omitempty"`
}

type PluginIndexSpec struct {
	URL       string `json:"url"`
	PublicKey string `json:"publicKey"`
}

type PluginStatus struct {
	ObservedGeneration int64        `json:"observedGeneration,omitempty"`
	Version            string       `json:"version,omitempty"`
	Previous           string       `json:"previous,omitempty"`
	Candidate          string       `json:"candidate,omitempty"`
	Step               string       `json:"step,omitempty"`
	FirstCluster       string       `json:"firstCluster,omitempty"`
	Since              *metav1.Time `json:"since,omitempty"`
	Held               []PluginHold `json:"held,omitempty"`
	Available          string       `json:"available,omitempty"`
	Message            string       `json:"message,omitempty"`
	Unusable           string       `json:"unusable,omitempty"`
	Checked            *metav1.Time `json:"checked,omitempty"`
	Read               *metav1.Time `json:"read,omitempty"`
	Look               string       `json:"look,omitempty"`
	// Changes compares a patch of an outside plugin with the version before it.
	Changes *PluginChanges `json:"changes,omitempty"`
}

type PluginChanges struct {
	From    string       `json:"from"`
	Version string       `json:"version"`
	New     []string     `json:"new,omitempty"`
	Failed  string       `json:"failed,omitempty"`
	Checked *metav1.Time `json:"checked,omitempty"`
}

type PluginHold struct {
	Version string `json:"version"`
	Cluster string `json:"cluster"`
	Release string `json:"release"`
	Reason  string `json:"reason"`
}

func (s *PluginStatus) holds(version string) bool {
	return slices.ContainsFunc(s.Held, func(h PluginHold) bool { return h.Version == version })
}

// PluginObject is an empty Plugin, for a cache or a watch.
func PluginObject() *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(PluginGVK)
	return u
}

func pluginFrom(u *unstructured.Unstructured) (*Plugin, error) {
	p := &Plugin{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, p); err != nil {
		return nil, fmt.Errorf("the plugin %s: %w", u.GetName(), err)
	}
	return p, nil
}

func (p *Plugin) unstructured() (*unstructured.Unstructured, error) {
	object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(p)
	if err != nil {
		return nil, fmt.Errorf("the plugin %s: %w", p.Metadata.Name, err)
	}
	u := &unstructured.Unstructured{Object: object}
	u.SetGroupVersionKind(PluginGVK)
	return u, nil
}

func ReadPluginIndex(ctx context.Context, reader client.Reader, namespace, name string) (*PluginIndex, error) {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(PluginIndexGVK)
	index := &PluginIndex{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, u); err != nil {
		return nil, fmt.Errorf("reading the plugin index %s: %w", name, err)
	}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, index); err != nil {
		return nil, fmt.Errorf("the plugin index %s: %w", name, err)
	}
	return index, nil
}

func ReadPlugin(ctx context.Context, reader client.Reader, namespace, name string) (*Plugin, error) {
	u := PluginObject()
	if err := reader.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, u); err != nil {
		return nil, fmt.Errorf("reading the plugin %s: %w", name, err)
	}
	return pluginFrom(u)
}

func ListPlugins(ctx context.Context, reader client.Reader, namespace string) ([]*Plugin, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(PluginGVK.GroupVersion().WithKind("PluginList"))
	if err := reader.List(ctx, list, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("listing the plugins: %w", err)
	}
	out := make([]*Plugin, 0, len(list.Items))
	for i := range list.Items {
		p, err := pluginFrom(&list.Items[i])
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// SavePlugin writes the object's metadata and spec, refused when it changed since it was read.
func SavePlugin(ctx context.Context, writer client.Writer, p *Plugin) error {
	u, err := p.unstructured()
	if err != nil {
		return err
	}
	if err = writer.Update(ctx, u); err != nil {
		return fmt.Errorf("saving the plugin %s: %w", p.Metadata.Name, err)
	}
	return nil
}
