package provisioner

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const LocationBuilderUse = "builder"

// Neither a location's name nor a template line holds it, and a ConfigMap key may.
const locationKeySeparator = "_"

func templateAnnotations() []string {
	return []string{
		KubeadmVersionsAnnotation, NodeOSTemplatesAnnotation, TalosTemplatesAnnotation, TemplatesDownAnnotation,
		NodeImageBuildsAnnotation, NodeImageOlderAnnotation, SnapshotStoragesAnnotation,
	}
}

type locationTemplates struct {
	Distribution string            `json:"distribution"`
	Annotations  map[string]string `json:"annotations"`
}

type locationTemplatesStatus struct {
	Templates []locationTemplates `json:"templates"`
}

type locationTemplatesPatch struct {
	Status locationTemplatesStatus `json:"status"`
}

// LocationKey names something of a location's templates apart from the same of another's.
func LocationKey(key, location string) string {
	if location == "" {
		return key
	}
	return key + locationKeySeparator + location
}

func cutLocationKey(key string) (string, string) {
	base, location, _ := strings.Cut(key, locationKeySeparator)
	return base, location
}

// FirstLocationRequest tells a template request of the first Proxmox VE from a further one's.
func FirstLocationRequest(key string) bool {
	_, location := cutLocationKey(key)
	return location == ""
}

func templateRecord(ctx context.Context, r client.Reader, namespace, location string) (map[string]map[string]string, error) {
	u := NewLocationObject()
	if err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: location}, u); err != nil {
		return nil, fmt.Errorf("reading location %s: %w", location, err)
	}
	list, _, err := unstructured.NestedSlice(u.Object, "status", "templates")
	if err != nil {
		return nil, fmt.Errorf("the templates of location %s: %w", location, err)
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return nil, fmt.Errorf("the templates of location %s: %w", location, err)
	}
	var entries []locationTemplates
	if err = json.Unmarshal(raw, &entries); err != nil {
		return nil, fmt.Errorf("the templates of location %s: %w", location, err)
	}
	record := map[string]map[string]string{}
	for _, e := range entries {
		record[e.Distribution] = e.Annotations
	}
	return record, nil
}

func writeTemplateRecord(ctx context.Context, c client.Client, namespace, location string, record map[string]map[string]string) error {
	entries := make([]locationTemplates, 0, len(record))
	for _, distribution := range slices.Sorted(maps.Keys(record)) {
		entries = append(entries, locationTemplates{Distribution: distribution, Annotations: record[distribution]})
	}
	patch, err := json.Marshal(locationTemplatesPatch{Status: locationTemplatesStatus{Templates: entries}})
	if err != nil {
		return fmt.Errorf("the templates of location %s: %w", location, err)
	}
	u := NewLocationObject()
	u.SetNamespace(namespace)
	u.SetName(location)
	if err = c.Status().Patch(ctx, u, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return fmt.Errorf("recording the templates of location %s: %w", location, err)
	}
	return nil
}

// classAt is the ClusterClass with the templates of the cluster's own Proxmox VE recorded on it.
func classAt(ctx context.Context, r client.Reader, class *clusterv1.ClusterClass, c *clusterv1.Cluster) (*clusterv1.ClusterClass, error) {
	id, err := locationID(c)
	if err != nil {
		return class, err
	}
	return ClassOn(ctx, r, class, id)
}

// ClassOn is the class as the Proxmox VE of that id sees it: its templates, storages and bridges.
func ClassOn(ctx context.Context, r client.Reader, class *clusterv1.ClusterClass, id string) (*clusterv1.ClusterClass, error) {
	if id == "" || id == FirstLocation || class == nil {
		return class, nil
	}
	record, err := templateRecord(ctx, r, class.Namespace, id)
	if client.IgnoreNotFound(err) != nil {
		return nil, err
	}
	at := class.DeepCopy()
	for _, key := range templateAnnotations() {
		delete(at.Annotations, key)
	}
	if own := record[strings.TrimPrefix(class.Name, ClassPrefix)]; len(own) > 0 {
		if at.Annotations == nil {
			at.Annotations = map[string]string{}
		}
		maps.Copy(at.Annotations, own)
	}
	l, err := ReadLocation(ctx, r, class.Namespace, id)
	if client.IgnoreNotFound(err) != nil {
		return nil, err
	}
	if l != nil {
		listValues(at, l.Spec.Storages, l.Spec.Bridges)
	}
	return at, nil
}

// listValues puts a location's storages and bridges where the class lists the first one's.
func listValues(class *clusterv1.ClusterClass, storages, bridges []string) {
	for i := range class.Spec.Variables {
		v := &class.Spec.Variables[i]
		switch v.Name {
		case "storage":
			listValue(&v.Schema.OpenAPIV3Schema, storages)
		case networkVariable:
			bridge := v.Schema.OpenAPIV3Schema.Properties["bridge"]
			listValue(&bridge, bridges)
			if v.Schema.OpenAPIV3Schema.Properties != nil {
				v.Schema.OpenAPIV3Schema.Properties["bridge"] = bridge
			}
		}
	}
}

func listValue(schema *clusterv1.JSONSchemaProps, values []string) {
	listed, err := json.Marshal(values)
	if err != nil || len(values) == 0 {
		delete(schema.XMetadata.Annotations, ClassValuesAnnotation)
		return
	}
	if schema.XMetadata.Annotations == nil {
		schema.XMetadata.Annotations = map[string]string{}
	}
	schema.XMetadata.Annotations[ClassValuesAnnotation] = string(listed)
}
