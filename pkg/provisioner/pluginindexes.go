package provisioner

import (
	"context"
	"fmt"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/plugin"
)

// pluginSource is an index to read: Kubehenge's own, which has no name, or an added one.
type pluginSource struct {
	index, url string
	origin     pluginOrigin
}

type pluginLook struct {
	got    fetchedIndex
	failed error
}

func (p *Plugins) officialSource() pluginSource {
	return pluginSource{url: p.Source.URL, origin: pluginOrigin{from: plugin.Official, keys: p.indexKeys()}}
}

func ListPluginIndexes(ctx context.Context, reader client.Reader, namespace string) ([]*PluginIndex, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(PluginIndexGVK.GroupVersion().WithKind("PluginIndexList"))
	if err := reader.List(ctx, list, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("listing the plugin indexes: %w", err)
	}
	out := make([]*PluginIndex, 0, len(list.Items))
	for i := range list.Items {
		index := &PluginIndex{}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(list.Items[i].Object, index); err != nil {
			return nil, fmt.Errorf("the plugin index %s: %w", list.Items[i].GetName(), err)
		}
		out = append(out, index)
	}
	return out, nil
}

// lookIndexes reads the added indexes that are due: once a day, and at once for a new one and for a
// plugin just installed from one.
func (p *Plugins) lookIndexes(ctx context.Context, outside []*Plugin, looks map[string]pluginLook) error {
	indexes, err := ListPluginIndexes(ctx, p.R.Reader, p.R.ClassNamespace)
	if err != nil {
		return err
	}
	for _, index := range indexes {
		name := index.Metadata.Name
		listed := slices.DeleteFunc(slices.Clone(outside), func(o *Plugin) bool { return o.Spec.Index != name })
		checked := index.Status.Checked
		age := pluginLookEvery
		if checked != nil {
			age = p.R.now().Sub(checked.Time)
		}
		if age >= 0 && age < pluginLookEvery && !p.overdue(ctx, listed) {
			continue
		}
		var look pluginLook
		look.got, look.failed = p.fetchIndex(ctx, &pluginSource{
			index: name, url: index.Spec.URL,
			origin: pluginOrigin{from: plugin.Outside, index: name, keys: publicKeys(index.Spec.PublicKey)},
		})
		looks[name] = look
		if err = p.indexRead(ctx, index, &look); err != nil {
			return err
		}
	}
	return nil
}

func (p *Plugins) indexRead(ctx context.Context, index *PluginIndex, look *pluginLook) error {
	index.Status.Checked = &metav1.Time{Time: p.R.now()}
	index.Status.Message = strings.Join(look.got.warnings, " ")
	if look.failed != nil {
		index.Status.Message = fmt.Sprintf("The index could not be read: %v.", look.failed)
	} else {
		index.Status.Read = index.Status.Checked
	}
	object, err := runtime.DefaultUnstructuredConverter.ToUnstructured(index)
	if err != nil {
		return fmt.Errorf("the plugin index %s: %w", index.Metadata.Name, err)
	}
	u := &unstructured.Unstructured{Object: object}
	u.SetGroupVersionKind(PluginIndexGVK)
	if err = p.R.Client.Status().Update(ctx, u); err != nil {
		return fmt.Errorf("the status of the plugin index %s: %w", index.Metadata.Name, err)
	}
	return nil
}
