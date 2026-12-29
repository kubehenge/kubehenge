package ui

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func rebuilt(t *testing.T, h *harness, edit func(c *clusterv1.Cluster)) (*browser, *clusterv1.Cluster, string) {
	t.Helper()
	managementWithTarget(t, h)
	sizeMachines(t, h)
	ctx := t.Context()
	class := &clusterv1.ClusterClass{}
	if err := h.kube.Get(ctx, client.ObjectKey{Namespace: "kubehenge-system", Name: "kubehenge-rke2"}, class); err != nil {
		t.Fatal(err)
	}
	class.Spec.Variables = append(class.Spec.Variables, clusterv1.ClusterClassVariable{
		Name: workerNodesVariable, Schema: clusterv1.VariableSchema{OpenAPIV3Schema: clusterv1.JSONSchemaProps{Type: "object"}},
	})
	if err := h.kube.Update(ctx, class); err != nil {
		t.Fatal(err)
	}
	admin := h.browser()
	admin.signIn("admin@pve")
	dev := h.browser()
	dev.signIn("dev@pve")
	expect(t, dev.do("POST", "/api/clusters", createBody), http.StatusCreated)
	setUpBackups(t, admin)
	secret := &corev1.Secret{
		Namespace: "default", Name: "web-ca", Type: "cluster.x-k8s.io/secret",
		Labels: map[string]string{"cluster.x-k8s.io/cluster-name": "web"},
		Data:   map[string][]byte{"tls.crt": []byte("crt"), "tls.key": []byte("key")},
	}
	if err := h.kube.Create(ctx, secret.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	c := &clusterv1.Cluster{}
	if err := h.kube.Get(ctx, client.ObjectKey{Namespace: "default", Name: "web"}, c); err != nil {
		t.Fatal(err)
	}
	edit(c)
	if err := h.kube.Update(ctx, c); err != nil {
		t.Fatal(err)
	}
	rec := dev.do("GET", "/api/clusters/default/web/spec", "")
	expect(t, rec, http.StatusOK)
	cleanWeb(t, h, []string{"web-ca"})
	return dev, c, rec.Body.String()
}

// plain drops the order of a variable's JSON keys, which the spec does not keep.
func plain(t *testing.T, v any) any {
	t.Helper()
	var out any
	raw, err := json.Marshal(v)
	if err == nil {
		err = json.Unmarshal(raw, &out)
	}
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func override(name, value string) clusterv1.ClusterVariable {
	return clusterv1.ClusterVariable{Name: name, Value: apiextensionsv1.JSON{Raw: []byte(value)}}
}

func twoPools(c *clusterv1.Cluster) {
	c.Labels = map[string]string{"team": "a"}
	c.Annotations["example.com/owner"] = "a"
	c.Annotations[provisioner.AutoSilenceAnnotation] = "false"
	t := &c.Spec.Topology
	t.ControlPlane.Metadata.Labels = map[string]string{"tier": "cp"}
	t.ControlPlane.Variables.Overrides = []clusterv1.ClusterVariable{override("controlPlaneMachine", `{"cores":4,"diskGiB":20,"memoryMiB":8192}`)}
	t.ControlPlane.Deletion.NodeDrainTimeoutSeconds = new(int32(120))
	first := &t.Workers.MachineDeployments[0]
	first.Name, first.Replicas = "general", nil
	first.Metadata.Annotations = map[string]string{provisioner.AutoscalerMinAnnotation: "1", provisioner.AutoscalerMaxAnnotation: "4"}
	second := clusterv1.MachineDeploymentTopology{Class: workerClass, Name: "big", Replicas: new(int32(1))}
	second.Metadata.Labels = map[string]string{"tier": "big"}
	second.Variables.Overrides = []clusterv1.ClusterVariable{
		override("workerMachine", `{"cores":8,"diskGiB":20,"memoryMiB":16384}`),
		override(workerNodesVariable, `{"taints":[{"effect":"NoSchedule","key":"big"}]}`),
	}
	second.Deletion.NodeVolumeDetachTimeoutSeconds = new(int32(90))
	t.Workers.MachineDeployments = append(t.Workers.MachineDeployments, second)
}

func TestCreateFromSpecKeepsThePoolsAndTheControlPlane(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(*clusterv1.Cluster){"two pools": twoPools, "one pool": func(*clusterv1.Cluster) {}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			dev, want, spec := rebuilt(t, h, edit)
			expect(t, dev.do("POST", "/api/cluster-specs", specRequest(t, spec, false)), http.StatusCreated)
			got := &clusterv1.Cluster{}
			if err := h.kube.Get(t.Context(), client.ObjectKeyFromObject(want), got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(plain(t, got.Spec), plain(t, want.Spec)) {
				t.Errorf("spec %+v, want %+v", got.Spec, want.Spec)
			}
			if !reflect.DeepEqual(got.Labels, want.Labels) || !reflect.DeepEqual(got.Annotations, want.Annotations) {
				t.Errorf("metadata %v %v, want %v %v", got.Labels, got.Annotations, want.Labels, want.Annotations)
			}
		})
	}
}

func TestCreateFromSpecRefusesAPoolByName(t *testing.T) {
	t.Parallel()
	pool := func(c *clusterv1.Cluster) *clusterv1.MachineDeploymentTopology {
		return &c.Spec.Topology.Workers.MachineDeployments[1]
	}
	for name, test := range map[string]struct {
		edit   func(*clusterv1.Cluster)
		status int
		says   string
	}{
		"workers": {func(c *clusterv1.Cluster) { pool(c).Replicas = new(int32(500)) }, http.StatusUnprocessableEntity, "pool big: workers"},
		"bounds": {func(c *clusterv1.Cluster) {
			c.Spec.Topology.Workers.MachineDeployments[0].Metadata.Annotations[provisioner.AutoscalerMaxAnnotation] = "500"
		}, http.StatusUnprocessableEntity, "pool general: autoscaling"},
		"name": {func(c *clusterv1.Cluster) { pool(c).Name = "control-plane" }, http.StatusUnprocessableEntity, "pool control-plane: "},
		"setting": {func(c *clusterv1.Cluster) {
			pool(c).Variables.Overrides = append(pool(c).Variables.Overrides, override("nothing", "1"))
		}, http.StatusUnprocessableEntity, "pool big: cluster class"},
		"rights": {func(c *clusterv1.Cluster) {
			pool(c).Variables.Overrides = append(pool(c).Variables.Overrides, override("storage", `"tank"`))
		}, http.StatusForbidden, "pool big: "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			dev, c, spec := rebuilt(t, h, func(c *clusterv1.Cluster) {
				twoPools(c)
				test.edit(c)
			})
			rec := dev.do("POST", "/api/cluster-specs", specRequest(t, spec, false))
			expect(t, rec, test.status)
			if !strings.Contains(rec.Body.String(), test.says) {
				t.Errorf("answer %s, want %q", rec.Body, test.says)
			}
			for key, obj := range map[string]client.Object{c.Name: &clusterv1.Cluster{}, "web-ca": &corev1.Secret{}} {
				if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: key}, obj); !apierrors.IsNotFound(err) {
					t.Errorf("%s was written: %v", key, err)
				}
			}
		})
	}
}
