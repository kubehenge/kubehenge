package kubehenge_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

type restrictedContext struct {
	RunAsNonRoot   *bool `json:"runAsNonRoot"`
	SeccompProfile *struct {
		Type string `json:"type"`
	} `json:"seccompProfile"`
	AllowPrivilegeEscalation *bool `json:"allowPrivilegeEscalation"`
	Capabilities             *struct {
		Drop []string `json:"drop"`
	} `json:"capabilities"`
}

type restrictedContainer struct {
	Name            string            `json:"name"`
	SecurityContext restrictedContext `json:"securityContext"`
}

type restrictedPodSpec struct {
	SecurityContext restrictedContext     `json:"securityContext"`
	InitContainers  []restrictedContainer `json:"initContainers"`
	Containers      []restrictedContainer `json:"containers"`
}

type restrictedPodTemplate struct {
	Spec restrictedPodSpec `json:"spec"`
}

// restrictedObject holds the places a pod template sits in the kinds that run pods.
type restrictedObject struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Template    restrictedPodTemplate `json:"template"`
		JobTemplate struct {
			Spec struct {
				Template restrictedPodTemplate `json:"template"`
			} `json:"spec"`
		} `json:"jobTemplate"`
	} `json:"spec"`
}

// restrictedFaults names the fields a container of a pod spec lacks of Pod Security's restricted
// level, a pod-level setting counting for every container.
func restrictedFaults(pod restrictedPodSpec) map[string][]string {
	faults := map[string][]string{}
	for _, c := range slices.Concat(pod.InitContainers, pod.Containers) {
		sc := c.SecurityContext
		var missing []string
		if !(sc.RunAsNonRoot != nil && *sc.RunAsNonRoot) && !(pod.SecurityContext.RunAsNonRoot != nil && *pod.SecurityContext.RunAsNonRoot) {
			missing = append(missing, "runAsNonRoot")
		}
		profile := sc.SeccompProfile
		if profile == nil {
			profile = pod.SecurityContext.SeccompProfile
		}
		if profile == nil || (profile.Type != "RuntimeDefault" && profile.Type != "Localhost") {
			missing = append(missing, "seccompProfile")
		}
		if sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation {
			missing = append(missing, "allowPrivilegeEscalation")
		}
		if sc.Capabilities == nil || !slices.Contains(sc.Capabilities.Drop, "ALL") {
			missing = append(missing, "capabilities.drop ALL")
		}
		if len(missing) > 0 {
			faults[c.Name] = missing
		}
	}
	return faults
}

// TestEveryPodOfKubehengesChartsIsRestricted keeps each pod the management cluster's charts
// create, hooks and the optional Jobs included, at Pod Security's restricted level, so that the
// cluster, which warns at that level by default, never warns about one.
func TestEveryPodOfKubehengesChartsIsRestricted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	providers := filepath.Join(dir, "providers.yaml")
	if err := os.WriteFile(providers, []byte(`image: ghcr.io/kubehenge/kubehenge@sha256:0000000000000000000000000000000000000000000000000000000000000000
proxy: {secret: kubehenge-proxy, ca: true}
providers:
  - kind: CoreProvider
    name: cluster-api
    namespace: capi-system
    spec: {version: v1.0.0, fetchConfig: {selector: {matchLabels: {a: b}}}}
    manifests: {metadata: "https://example.org/metadata.yaml@sha256:0000000000000000000000000000000000000000000000000000000000000000", components: "https://example.org/components.yaml@sha256:0000000000000000000000000000000000000000000000000000000000000000"}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		chart string
		args  []string
	}{
		{"kubehenge", ".", []string{"--values", "../../pkg/provisioner/testdata/integration-values.yaml", "--set", "proxmox.ha=true,proxmox.etcdRestore=true"}},
		{"cluster-api-providers", "../../management-cluster/charts/cluster-api-providers", []string{"--values", providers}},
		{"storage", "../../management-cluster/charts/storage", []string{"--set", "image=ghcr.io/kubehenge/kubehenge@sha256:0000000000000000000000000000000000000000000000000000000000000000"}},
		{"proxy", "../../management-cluster/charts/proxy", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(t.Context(), "helm", append([]string{"template", c.name, c.chart, "--namespace", "kubehenge-system"}, c.args...)...) //nolint:gosec // helm with the test's own arguments
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("helm template: %v: %s", err, stderr.String())
			}
			pods := 0
			for doc := range strings.SplitSeq(string(out), "\n---") {
				var o restrictedObject
				if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
					t.Fatal(err)
				}
				template := o.Spec.Template
				if o.Kind == "CronJob" {
					template = o.Spec.JobTemplate.Spec.Template
				}
				if len(template.Spec.Containers) == 0 {
					continue
				}
				pods++
				for container, missing := range restrictedFaults(template.Spec) {
					t.Errorf("%s %s, container %s: lacks %s", o.Kind, o.Metadata.Name, container, strings.Join(missing, ", "))
				}
			}
			if pods == 0 && c.name != "proxy" {
				t.Error("the chart renders no pod, so nothing was checked")
			}
		})
	}
}
