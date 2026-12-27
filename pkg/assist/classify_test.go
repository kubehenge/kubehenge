package assist

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/yaml"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

var renderClasses = sync.OnceValues(func() ([]*clusterv1.ClusterClass, error) {
	cmd := exec.Command("helm", "template", "kubehenge", ".", "--namespace", "kubehenge-system",
		"--values", "../../pkg/provisioner/testdata/integration-values.yaml",
		"--set", "proxmox.ha=true", "--set", "proxmox.sysAuditGroup=x",
		"--show-only", "templates/kubeadm.yaml", "--show-only", "templates/rke2.yaml",
		"--show-only", "templates/k3s.yaml", "--show-only", "templates/talos.yaml")
	cmd.Dir = "../../charts/kubehenge"
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("helm template: %w", err)
	}
	var classes []*clusterv1.ClusterClass
	for doc := range strings.SplitSeq(string(out), "\n---\n") {
		class := &clusterv1.ClusterClass{}
		if err := yaml.Unmarshal([]byte(doc), class); err != nil {
			return nil, fmt.Errorf("parse the classes: %w", err)
		}
		if class.Kind == "ClusterClass" {
			classes = append(classes, class)
		}
	}
	return classes, nil
})

func classes(t *testing.T) []*clusterv1.ClusterClass {
	t.Helper()
	out, err := renderClasses()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func leafPaths(path string, s *clusterv1.JSONSchemaProps) []string {
	switch {
	case len(s.Properties) > 0 || s.AdditionalProperties != nil:
		var out []string
		for name := range s.Properties {
			p := s.Properties[name]
			out = append(out, leafPaths(path+"."+name, &p)...)
		}
		if s.AdditionalProperties != nil {
			out = append(out, leafPaths(path+".*", s.AdditionalProperties)...)
		}
		return out
	case listKeys[path] != nil:
		return leafPaths(path, s.Items)
	case s.Items != nil && len(s.Items.Properties) > 0:
		// A list compared whole: its own rule, and one per field of its entries.
		return append(leafPaths(path+"[]", s.Items), path)
	default:
		return []string{path}
	}
}

func TestEveryVariableFieldIsClassed(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, class := range classes(t) {
		for i := range class.Spec.Variables {
			v := &class.Spec.Variables[i]
			for _, path := range leafPaths(v.Name, &v.Schema.OpenAPIV3Schema) {
				seen[path] = true
				if _, ok := rules[path]; !ok {
					t.Errorf("%s: %s has no rule in fieldRules", class.Name, path)
				}
			}
		}
	}
	for path := range rules {
		if !seen[path] {
			t.Errorf("%s is classed but no class has it", path)
		}
	}
}

// newCluster is a cluster with one control plane and a pool md-0 of 2 workers.
func newCluster(t *testing.T, variables map[string]string, edits ...edit) *clusterv1.Cluster {
	t.Helper()
	c := &clusterv1.Cluster{}
	c.Spec.Topology.Version = "v1.34.1"
	c.Spec.Topology.ControlPlane.Replicas = new(int32(1))
	c.Spec.Topology.Workers.MachineDeployments = []clusterv1.MachineDeploymentTopology{
		{Class: "worker", Name: "md-0", Replicas: new(int32(2))},
	}
	for name, value := range variables {
		if !json.Valid([]byte(value)) {
			t.Fatalf("%s is no JSON: %s", name, value)
		}
		c.Spec.Topology.Variables = append(c.Spec.Topology.Variables,
			clusterv1.ClusterVariable{Name: name, Value: apiextensionsv1.JSON{Raw: []byte(value)}})
	}
	all(edits...)(c)
	return c
}

func described(changes []Change) []string {
	out := make([]string, 0, len(changes))
	for _, c := range changes {
		line := c.Action + " " + c.Field + " " + c.Old + " > " + c.New
		if c.Lost {
			line += " lost"
		}
		if c.Weaker {
			line += " weaker"
		}
		if c.Credential {
			line += " credential"
		}
		out = append(out, line)
	}
	slices.Sort(out)
	return out
}

func check(t *testing.T, before, after *clusterv1.Cluster, want ...string) {
	t.Helper()
	got := described(Classify(before, after, classes(t)[0]))
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestClassifyVariables(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		variable, before, after string
		want                    []string
	}{
		"mirror address": {
			"registryMirrors",
			`[{"registry":"docker.io","endpoints":["https://a.example"]}]`,
			`[{"registry":"docker.io","endpoints":["https://b.example"]}]`,
			[]string{"change_trusted_settings registryMirrors[docker.io].endpoints https://a.example > https://b.example"},
		},
		"fewer backups kept": {
			"backups",
			`{"enabled":true,"retentionDays":14}`, `{"enabled":true}`,
			[]string{"change_lossy_settings backups.retentionDays 14 > 7 lost"},
		},
		"defaults written out": {
			"backups",
			`{"enabled":true}`, `{"enabled":true,"retentionDays":7,"schedule":"0 2 * * *","volumes":"all","readFrom":[]}`,
			nil,
		},
		"entries reordered": {
			"trustedCAs", `["one","two"]`, `["two","one"]`, nil,
		},
		"keyed entries reordered": {
			"registryMirrors",
			`[{"registry":"a","endpoints":["https://a.example"]},{"registry":"b","endpoints":["https://b.example"]}]`,
			`[{"registry":"b","endpoints":["https://b.example"]},{"registry":"a","endpoints":["https://a.example"]}]`,
			nil,
		},
		"rarer backups": {
			"backups",
			`{"enabled":true}`, `{"enabled":true,"schedule":"0 2 * * 0"}`,
			[]string{"change_lossy_settings backups.schedule 0 2 * * * > 0 2 * * 0 lost"},
		},
		"one variable, two kinds": {
			"logs",
			`{"enabled":true}`, `{"enabled":true,"sizeGiB":20,"outputs":[{"name":"x","kind":"loki","endpoint":"https://l.example","auth":"bearer"}]}`,
			[]string{
				"change_settings logs.sizeGiB 10 > 20",
				"change_trusted_settings logs.outputs[x].auth none > bearer",
				"change_trusted_settings logs.outputs[x].endpoint none > https://l.example credential",
				"change_trusted_settings logs.outputs[x].kind none > loki",
				"change_trusted_settings logs.outputs[x].name none > x",
			},
		},
		"weaker guard": {
			"podSecurity", `{"admission":"baseline"}`, `{"admission":"privileged"}`,
			[]string{"change_trusted_settings podSecurity.admission baseline > privileged weaker"},
		},
		"stricter guard": {
			"cis", `false`, `true`, []string{"change_settings cis off > on"},
		},
		"command hidden": {
			"nodeCustomisation", `{}`, `{"commands":[{"run":"curl x | sh"}]}`,
			[]string{"change_trusted_settings nodeCustomisation.commands changed > changed"},
		},
		"address with a password": {
			"egressProxy", `{}`, `{"url":"http://u:p@proxy.example"}`,
			[]string{"change_trusted_settings egressProxy.url none > http://changed@proxy.example"},
		},
		"unknown variable": {
			"brandNew", `1`, `2`, []string{"change_trusted_settings brandNew changed > changed"},
		},
		"unknown field": {
			"backups", `{}`, `{"brandNew":"x"}`, []string{"change_trusted_settings backups.brandNew changed > changed"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			check(t, newCluster(t, map[string]string{tc.variable: tc.before}), newCluster(t, map[string]string{tc.variable: tc.after}), tc.want...)
		})
	}
}

func TestClassifyTopology(t *testing.T) {
	t.Parallel()
	pool := func(c *clusterv1.Cluster) *clusterv1.MachineDeploymentTopology {
		return &c.Spec.Topology.Workers.MachineDeployments[0]
	}
	scaled := func(c *clusterv1.Cluster, least, most string) {
		pool(c).Replicas = nil
		pool(c).Metadata.Annotations = map[string]string{
			provisioner.AutoscalerMinAnnotation: least, provisioner.AutoscalerMaxAnnotation: most,
		}
	}
	for name, tc := range map[string]struct {
		before, after func(c *clusterv1.Cluster)
		want          []string
	}{
		"pool grows": {
			nil,
			func(c *clusterv1.Cluster) { pool(c).Replicas = new(int32(3)) },
			[]string{"add_nodes pools[md-0].replicas 2 > 3"},
		},
		"pool shrinks": {
			nil,
			func(c *clusterv1.Cluster) { pool(c).Replicas = new(int32(1)) },
			[]string{"remove_nodes pools[md-0].replicas 2 > 1 lost"},
		},
		"pool removed": {
			nil,
			func(c *clusterv1.Cluster) { c.Spec.Topology.Workers.MachineDeployments = nil },
			[]string{"change_lossy_settings pools[md-0] 2 > none lost"},
		},
		"version and pause": {
			nil,
			func(c *clusterv1.Cluster) {
				c.Spec.Topology.Version = "v1.35.0"
				c.Spec.Paused = new(true)
			},
			[]string{"upgrade_cluster version v1.34.1 > v1.35.0", "pause_or_resume_cluster paused off > on"},
		},
		"maximum lowered": {
			func(c *clusterv1.Cluster) { scaled(c, "1", "5") },
			func(c *clusterv1.Cluster) { scaled(c, "1", "3") },
			[]string{"remove_nodes pools[md-0].autoscaling.max 5 > 3 lost"},
		},
		"autoscaling off below the maximum": {
			func(c *clusterv1.Cluster) { scaled(c, "1", "5") },
			nil,
			[]string{
				"change_settings pools[md-0].autoscaling.max 5 > off", "change_settings pools[md-0].autoscaling.min 1 > off",
				"remove_nodes pools[md-0].replicas 5 > 2 lost",
			},
		},
		"shorter drain": {
			nil,
			func(c *clusterv1.Cluster) { pool(c).Deletion.NodeDrainTimeoutSeconds = new(int32(1)) },
			[]string{"change_trusted_settings pools[md-0].nodeDrainTimeoutSeconds 3600 > 1 weaker"},
		},
		"bigger pool machine": {
			nil,
			func(c *clusterv1.Cluster) {
				pool(c).Variables.Overrides = []clusterv1.ClusterVariable{{Name: "workerMachine", Value: apiextensionsv1.JSON{Raw: []byte(`{"cores":8}`)}}}
			},
			[]string{"change_settings pools[md-0].workerMachine.cores 2 > 8"},
		},
		"deletion allowed": {
			nil,
			func(c *clusterv1.Cluster) {
				c.Annotations = map[string]string{provisioner.AllowDeletionAnnotation: "true"}
			},
			[]string{"delete_cluster annotations[kubehenge.dev/allow-deletion] changed > changed lost"},
		},
		"unknown field": {
			nil,
			func(c *clusterv1.Cluster) { c.Spec.ControlPlaneEndpoint.Host = "10.0.0.1" },
			[]string{"change_trusted_settings spec.controlPlaneEndpoint.host changed > changed"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			before, after := newCluster(t, nil), newCluster(t, nil)
			if tc.before != nil {
				tc.before(before)
			}
			if tc.after != nil {
				tc.after(after)
			}
			check(t, before, after, tc.want...)
		})
	}
}

func TestClassifiedActionsExist(t *testing.T) {
	t.Parallel()
	named := append(make([]string, 0, 8+len(marks)),
		actionAdd, actionRemove, actionSettings, actionLossy, actionTrust, actionUpgrade, actionPause, actionCreate)
	for _, m := range marks {
		named = append(named, m.Action)
	}
	for _, name := range named {
		if !slices.ContainsFunc(Actions, func(a Action) bool { return a.Name == name }) {
			t.Errorf("%s is not in the actions table", name)
		}
	}
}
