package kubehenge_test

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	fieldpath "k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/yaml"
)

// variableValidator is the API server's validator of a kubeadm class variable's schema, so that a
// value is refused here as kubectl, GitOps and the interface get it refused.
func variableValidator(t *testing.T, name string) validation.SchemaValidator { //nolint:ireturn // the API server's own validator type
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "helm", "template", "kubehenge", ".", "--namespace", "kubehenge-system",
		"--values", "../../pkg/provisioner/testdata/integration-values.yaml", "--show-only", "templates/kubeadm.yaml")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("helm template: %v", err)
	}
	for doc := range strings.SplitSeq(string(out), "\n---\n") {
		var class variablesDocument
		if err := yaml.Unmarshal([]byte(doc), &class); err != nil {
			t.Fatal(err)
		}
		for i := range class.Spec.Variables {
			v := &class.Spec.Variables[i]
			if class.Kind != "ClusterClass" || v.Name != name {
				continue
			}
			var internal apiextensions.JSONSchemaProps
			if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(&v.Schema.OpenAPIV3Schema, &internal, nil); err != nil {
				t.Fatal(err)
			}
			validator, _, err := validation.NewSchemaValidator(&internal)
			if err != nil {
				t.Fatal(err)
			}
			return validator
		}
	}
	t.Fatalf("no class variable %s", name)
	return nil
}

func TestMachineSizesHaveAnUpperBound(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"controlPlaneMachine", "workerMachine"} {
		validator := variableValidator(t, name)
		for _, c := range []struct {
			name  string
			value map[string]any
			valid bool
		}{
			{"a usual size", map[string]any{"cores": 4, "memoryMiB": 8192, "diskGiB": 64}, true},
			{"the most cores", map[string]any{"cores": 512, "memoryMiB": 8192, "diskGiB": 64}, true},
			{"too many cores", map[string]any{"cores": 513, "memoryMiB": 8192, "diskGiB": 64}, false},
			{"too much memory", map[string]any{"cores": 4, "memoryMiB": 4194312, "diskGiB": 64}, false},
			{"too much disk", map[string]any{"cores": 4, "memoryMiB": 8192, "diskGiB": 131073}, false},
		} {
			errs := validation.ValidateCustomResource(fieldpath.NewPath(name), c.value, validator)
			if (len(errs) == 0) != c.valid {
				t.Errorf("%s, %s: valid = %v, errors %v", name, c.name, len(errs) == 0, errs)
			}
		}
	}
}

func TestAddOnValuesAreRefusedAtTheClass(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		variable string
		name     string
		value    string
		valid    bool
	}{
		{"headlamp", "a host name", `{"enabled":true,"hostname":"headlamp.example.org"}`, true},
		{"headlamp", "a name with a space", `{"enabled":true,"hostname":"head lamp"}`, false},
		{"headlamp", "a URL", `{"enabled":true,"hostname":"https://headlamp.example.org"}`, false},
		{"monitoring", "a name with an underscore", `{"enabled":true,"hostname":"grafana_1.example.org"}`, false},
		{"monitoring", "an email receiver with a host and port", `{"enabled":true,"alertReceivers":[{"type":"email","smarthost":"mail.example.org:587","from":"a@example.org","to":["b@example.org"]}]}`, true},
		{"monitoring", "a mail server without a port", `{"enabled":true,"alertReceivers":[{"type":"email","smarthost":"mail.example.org","from":"a@example.org","to":["b@example.org"]}]}`, false},
		{"monitoring", "an email receiver without addresses to send to", `{"enabled":true,"alertReceivers":[{"type":"email","smarthost":"mail.example.org:587","from":"a@example.org","to":[]}]}`, false},
		{"monitoring", "a receiver of no known type", `{"enabled":true,"alertReceivers":[{"type":"sms"}]}`, false},
	} {
		t.Run(c.variable+" "+c.name, func(t *testing.T) {
			t.Parallel()
			var value any
			if err := json.Unmarshal([]byte(c.value), &value); err != nil {
				t.Fatal(err)
			}
			errs := validation.ValidateCustomResource(fieldpath.NewPath(c.variable), value, variableValidator(t, c.variable))
			if (len(errs) == 0) != c.valid {
				t.Errorf("valid = %v, errors %v", len(errs) == 0, errs)
			}
		})
	}
}
