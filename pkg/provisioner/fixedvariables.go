package provisioner

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

// controlPlaneEndpointVariable is the virtual IP address of the cluster's API.
const controlPlaneEndpointVariable = "controlPlaneEndpoint"

// fixedVariables are the class variables that say where a cluster's disks and API address are. The
// interface and admission both read this list, so that kubectl and GitOps hold to what the interface
// does.
//
// The etcd snapshot settings and the VM ID range are fixed too: the API has never changed them, so
// the interface shows them as set at creation, and kubectl gets the same refusal.
var fixedVariables = []string{storageVariable, controlPlaneEndpointVariable, etcdSnapshotsVariable, VMIDRangeVariable}

// VariableFixed tells whether the variable cannot change once the cluster exists.
func VariableFixed(name string) bool { return slices.Contains(fixedVariables, name) }

// FixedVariableRefusal is what a change of a variable that cannot change is refused with.
func FixedVariableRefusal(name string) string {
	return name + " cannot change after the cluster is created"
}

// validateFixed refuses an update that changes a variable VariableFixed names. The values are
// compared as JSON, so a differently written value of the same meaning passes. An unset variable
// counts as the class's default, which Cluster API stores on a later update of a cluster made before
// it passed the class.
func validateFixed(old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) field.ErrorList {
	if old == nil {
		return nil
	}
	var errs field.ErrorList
	for _, name := range fixedVariables {
		was, wasSet, err1 := fixedValue(old, class, name)
		is, isSet, err2 := fixedValue(c, class, name)
		if err1 == nil && err2 == nil && wasSet == isSet && reflect.DeepEqual(was, is) {
			continue
		}
		errs = append(errs, field.Forbidden(field.NewPath("spec", "topology", "variables").Key(name), FixedVariableRefusal(name)))
	}
	return errs
}

// fixedValue is a cluster's value of the variable with the class's defaults filled in, as the API
// server stores them once Cluster API has passed the class.
func fixedValue(c *clusterv1.Cluster, class *clusterv1.ClusterClass, name string) (any, bool, error) {
	v, set, err := optionalVariable[any](c, name)
	if err != nil || class == nil {
		return v, set, err
	}
	i := slices.IndexFunc(class.Spec.Variables, func(cv clusterv1.ClusterClassVariable) bool { return cv.Name == name })
	if i < 0 {
		return v, set, nil
	}
	s := &class.Spec.Variables[i].Schema.OpenAPIV3Schema
	if !set && s.Default != nil {
		if err := json.Unmarshal(s.Default.Raw, &v); err != nil {
			return nil, false, fmt.Errorf("class %s: default of %s: %w", class.Name, name, err)
		}
		set = true
	}
	if err := fillDefaults(v, s); err != nil {
		return nil, false, fmt.Errorf("class %s: defaults of %s: %w", class.Name, name, err)
	}
	return v, set, nil
}

// fillDefaults sets the default of each property an object leaves out, all the way down.
func fillDefaults(v any, s *clusterv1.JSONSchemaProps) error {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	for name := range s.Properties {
		p := s.Properties[name]
		if _, set := m[name]; !set && p.Default != nil {
			var d any
			if err := json.Unmarshal(p.Default.Raw, &d); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			m[name] = d
		}
		if err := fillDefaults(m[name], &p); err != nil {
			return err
		}
	}
	return nil
}
