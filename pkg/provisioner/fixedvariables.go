package provisioner

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const controlPlaneEndpointVariable = "controlPlaneEndpoint"

var fixedVariables = []string{storageVariable, controlPlaneEndpointVariable}

func VariableFixed(name string) bool { return slices.Contains(fixedVariables, name) }

func FixedVariableRefusal(name string) string {
	return name + " cannot change after the cluster is created"
}

// An unset variable counts as the class's default, which Cluster API stores on a later update.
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

func fixedValue(c *clusterv1.Cluster, class *clusterv1.ClusterClass, name string) (any, bool, error) {
	v, set, err := optionalVariable[any](c, name)
	if err != nil || set || class == nil {
		return v, set, err
	}
	i := slices.IndexFunc(class.Spec.Variables, func(cv clusterv1.ClusterClassVariable) bool { return cv.Name == name })
	if i < 0 || class.Spec.Variables[i].Schema.OpenAPIV3Schema.Default == nil {
		return nil, false, nil
	}
	var d any
	if err := json.Unmarshal(class.Spec.Variables[i].Schema.OpenAPIV3Schema.Default.Raw, &d); err != nil {
		return nil, false, fmt.Errorf("class %s: default of %s: %w", class.Name, name, err)
	}
	return d, true, nil
}
