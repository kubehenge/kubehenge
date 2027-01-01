package kubehenge_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
)

func TestControllerMountsTheBundledPluginFiles(t *testing.T) {
	t.Parallel()
	cmd := exec.CommandContext(t.Context(), "helm", "template", "kubehenge", ".", "--namespace", "kubehenge-system",
		"--values", "../../pkg/provisioner/testdata/integration-values.yaml", "--show-only", "templates/controller.yaml")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, stderr.String())
	}
	want, err := os.ReadFile("plugins/headlamp.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var bundled, mounted string
	decoder := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(out), len(out))
	for {
		var document json.RawMessage
		if err = decoder.Decode(&document); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		var object struct {
			Kind string         `json:"kind"`
			Data map[string]any `json:"data"`
		}
		if err = json.Unmarshal(document, &object); err != nil {
			t.Fatal(err)
		}
		if text, ok := object.Data["headlamp.yaml"].(string); ok {
			bundled = text
		}
		if object.Kind != "Deployment" {
			continue
		}
		var deployment appsv1.Deployment
		if err = json.Unmarshal(document, &deployment); err != nil {
			t.Fatal(err)
		}
		for _, v := range deployment.Spec.Template.Spec.Volumes {
			if v.Name == "plugins" && v.ConfigMap != nil && v.ConfigMap.Optional != nil && *v.ConfigMap.Optional {
				mounted = v.ConfigMap.Name
			}
		}
	}
	if bundled != string(want) {
		t.Errorf("the bundled plugin file renders as\n%s", bundled)
	}
	if mounted != "kubehenge-controller-plugins" {
		t.Errorf("the controller mounts %q", mounted)
	}
}
