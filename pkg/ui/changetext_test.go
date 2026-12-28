package ui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func TestChangeTextNamesOldAndNewValues(t *testing.T) {
	t.Parallel()
	with := func(name, value, maximum string) *clusterv1.Cluster {
		c := cluster("default", "one")
		c.Spec.Topology.Variables = []clusterv1.ClusterVariable{{Name: name, Value: apiextensionsv1.JSON{Raw: []byte(value)}}}
		c.Spec.Topology.Workers.MachineDeployments[0].Metadata.Annotations = map[string]string{
			provisioner.AutoscalerMinAnnotation: "1", provisioner.AutoscalerMaxAnnotation: maximum,
		}
		return c
	}
	sized := func(cores string, workers int32) *clusterv1.Cluster {
		c := cluster("default", "one")
		md := &c.Spec.Topology.Workers.MachineDeployments[0]
		md.Replicas = &workers
		md.Variables.Overrides = []clusterv1.ClusterVariable{{Name: "workerMachine", Value: apiextensionsv1.JSON{Raw: []byte(`{"cores":` + cores + `}`)}}}
		return c
	}
	paused := cluster("default", "one")
	paused.Spec.Paused = new(true)
	for _, test := range []struct {
		setting       string
		before, after *clusterv1.Cluster
		want          string
	}{
		{
			"backups", with("backups", `{"enabled":false}`, "3"), with("backups", `{"enabled":true,"target":"store"}`, "3"),
			"backups off to on and target none to store",
		},
		{
			"registry", with("registry", `{"password":"old"}`, "3"), with("registry", `{"password":"new"}`, "3"),
			"registry password changed",
		},
		{
			"proxy", with("proxy", `{}`, "3"), with("proxy", `{"url":"http://me:pw@proxy.example.org"}`, "3"),
			"proxy url none to http://me:[REDACTED]@proxy.example.org",
		},
		{
			"proxy", with("proxy", `{"url":"me:pw@proxy.example.org"}`, "3"), with("proxy", `{"url":"http://proxy.example.org"}`, "3"),
			"proxy url changed",
		},
		{
			"certificates", with("certificates", `{"keyRotation":"Never","tlsSecret":"a"}`, "3"), with("certificates", `{"keyRotation":"Always","tlsSecret":"b"}`, "3"),
			"certificates key rotation Never to Always and tls secret a to b",
		},
		{"autoscaling", with("x", `1`, "3"), with("x", `1`, "5"), "autoscaling workers 1-3 to 1-5"},
		{"paused", cluster("default", "one"), paused, "paused off to on"},
		{"pools", sized("4", 2), sized("8", 4), "workers 2 to 4, pools workers worker machine cores 4 to 8"},
	} {
		if got, _ := changeText(&changed{before: test.before, c: test.after}, test.setting); got != test.want {
			t.Errorf("%s = %q, want %q", test.setting, got, test.want)
		}
	}
}

func TestChangeTextKeepsFreeTextApartWithoutSecrets(t *testing.T) {
	t.Parallel()
	with := func(value string) *clusterv1.Cluster {
		c := cluster("default", "one")
		c.Spec.Topology.Variables = []clusterv1.ClusterVariable{{Name: "nodeCustomisation", Value: apiextensionsv1.JSON{Raw: []byte(value)}}}
		return c
	}
	long := strings.Repeat("x", 3000)
	text, got := changeText(&changed{
		before: with(`{"files":[{"path":"/etc/a","content":"a"}]}`),
		c: with(`{"files":[{"path":"/etc/a","content":"` + long + `"},{"path":"/etc/kubeconfig","content":"client-key-data: c2VjcmV0a2V5"},
			{"path":"/etc/hosts.toml","content":"Authorization: Basic c2VjcmV0"}],
			"commands":[{"run":"curl -u ` + `admin:s3cret https://a.example.org"}],"apiServerArgs":[{"name":"x-token","value":"abc123"}]}`),
	}, "nodeCustomisation")
	for _, leak := range []string{"curl", "Basic", "client-key", "xxx", "s3cret", "abc123", "c2VjcmV0"} {
		if strings.Contains(text, leak) {
			t.Errorf("text = %q holds %q", text, leak)
		}
	}
	shown := fmt.Sprintf("%+v", got)
	for _, secret := range []string{"s3cret", "abc123", "c2VjcmV0"} {
		if strings.Contains(shown, secret) {
			t.Errorf("changes = %s hold %q", shown, secret)
		}
	}
	for _, kept := range []string{"curl -u admin:[REDACTED]", "client-key-data: [REDACTED]", "Basic [REDACTED]", long[:shownBytes]} {
		if !strings.Contains(shown, kept) {
			t.Errorf("changes = %s lack %q", shown, kept)
		}
	}
}

func TestChangeTextKeepsEveryValueItDoesNotName(t *testing.T) {
	t.Parallel()
	with := func(value string) *clusterv1.Cluster {
		c := cluster("default", "one")
		c.Spec.Topology.Variables = []clusterv1.ClusterVariable{{Name: "backups", Value: apiextensionsv1.JSON{Raw: []byte(value)}}}
		return c
	}
	text, got := changeText(&changed{
		before: with(`{"a":"a1","b":"b1","c":"c1","d":"d1"}`), c: with(`{"a":"a2","b":"b2","c":"c2","d":"d2"}`),
	}, "backups")
	shown := text + fmt.Sprintf("%+v", got)
	for _, value := range []string{"a1 to a2", "b1 to b2", "c1 to c2", "Was:d1 Is:d2"} {
		if !strings.Contains(shown, value) {
			t.Errorf("%q and %+v lack %q", text, got, value)
		}
	}
}

func TestAnEntryKeepsItsValuesBounded(t *testing.T) {
	t.Parallel()
	side := strings.Repeat("x", shownBytes)
	kept, more := boundedValues(slices.Repeat([]valueChange{{Was: side, Is: side}}, 34))
	if len(kept) != 4 || more != 30 {
		t.Errorf("kept %d, more %d", len(kept), more)
	}
}
