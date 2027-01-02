package provisioner

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const ClassValuesAnnotation = "kubehenge.dev/values"

func classValues(class *clusterv1.ClusterClass, name, property string) []string {
	for i := range class.Status.Variables {
		v := &class.Status.Variables[i]
		for j := range v.Definitions {
			if v.Name == name {
				return SchemaValues(&v.Definitions[j].Schema.OpenAPIV3Schema, property)
			}
		}
	}
	for i := range class.Spec.Variables {
		if v := &class.Spec.Variables[i]; v.Name == name {
			return SchemaValues(&v.Schema.OpenAPIV3Schema, property)
		}
	}
	return nil
}

func SchemaValues(s *clusterv1.JSONSchemaProps, property string) []string {
	metadata := s.XMetadata
	if property != "" {
		p := s.Properties[property]
		metadata = p.XMetadata
	}
	var out []string
	if json.Unmarshal([]byte(metadata.Annotations[ClassValuesAnnotation]), &out) == nil {
		return out
	}
	enum := s.Enum
	if property != "" {
		enum = s.Properties[property].Enum
	}
	for _, e := range enum {
		var v string
		if json.Unmarshal(e.Raw, &v) == nil {
			out = append(out, v)
		}
	}
	return out
}

func (h *Hooks) validateLocation(ctx context.Context, old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) field.ErrorList {
	variables := field.NewPath("spec", "topology", "variables")
	path := variables.Key(LocationVariable)
	id, err := LocationOf(c)
	if err != nil {
		return field.ErrorList{field.Invalid(path, nil, err.Error())}
	}
	if old != nil {
		if was, err := LocationOf(old); err == nil && was != id {
			return field.ErrorList{field.Forbidden(path, "set when the cluster is created, and cannot change")}
		}
	}
	storages, bridges := classValues(class, "storage", ""), classValues(class, networkVariable, "bridge")
	if id != "" {
		l, err := ReadLocation(ctx, h.Reader, h.ClassNamespace, id)
		switch {
		case apierrors.IsNotFound(err):
			if old != nil {
				return nil
			}
			return field.ErrorList{field.Invalid(path, id, "no location "+id+" exists")}
		case err != nil:
			return field.ErrorList{field.InternalError(path, err)}
		case old == nil && l.NotReady() != "":
			return field.ErrorList{field.Forbidden(path, fmt.Sprintf("location %s is not ready: %s", id, l.NotReady()))}
		}
		storages, bridges = l.Spec.Storages, l.Spec.Bridges
	}
	return listedChoices(old, c, storages, bridges)
}

func (h *Hooks) checkLocationStorage(ctx context.Context, c *clusterv1.Cluster) error {
	id, err := LocationOf(c)
	if err != nil || id == "" {
		return err
	}
	l, err := ReadLocation(ctx, h.Reader, h.ClassNamespace, id)
	if err != nil {
		return client.IgnoreNotFound(err) //nolint:wrapcheck // ReadLocation's error names the location
	}
	chosen, err := clusterStorages(c)
	if err != nil || len(l.Spec.Storages) == 0 {
		return err
	}
	for _, s := range chosen {
		if !slices.Contains(l.Spec.Storages, s) {
			return fmt.Errorf("storage %s is not in the storages of location %s (%s). Add it to spec.storages of the Location",
				s, id, strings.Join(l.Spec.Storages, ", "))
		}
	}
	return nil
}

func listedChoices(old, c *clusterv1.Cluster, storages, bridges []string) field.ErrorList {
	variables := field.NewPath("spec", "topology", "variables")
	var errs field.ErrorList
	check := func(path *field.Path, value string, allowed []string) {
		if value != "" && len(allowed) > 0 && !slices.Contains(allowed, value) {
			errs = append(errs, field.NotSupported(path, value, allowed))
		}
	}
	changed := func(name string) bool { return old == nil || variableChanged(old, c, name) }
	if changed("storage") {
		storage, _, err := optionalVariable[string](c, "storage")
		if err == nil {
			check(variables.Key("storage"), strings.TrimSpace(storage), storages)
		}
	}
	if changed(StorageClassesVariable) {
		classes, err := storageClassesOf(c)
		if err == nil {
			for i := range classes {
				check(variables.Key(StorageClassesVariable).Index(i).Child("storage"), classes[i].Storage, storages)
			}
		}
	}
	if changed(networkVariable) {
		network, _, err := optionalVariable[nodeNetwork](c, networkVariable)
		if err == nil {
			check(variables.Key(networkVariable).Child("bridge"), network.Bridge, bridges)
		}
	}
	return errs
}
