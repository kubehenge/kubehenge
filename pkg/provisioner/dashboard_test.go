package provisioner

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/plugin"
)

func dashboardFile(name string) []byte {
	return []byte(strings.Replace(string(outsideFile(name, strings.ReplaceAll(name, ".", "-"))),
		"addon:\n", "addon:\n  slot: dashboard\n  open: {service: web, port: 80}\n", 1))
}

func installDashboard(t *testing.T, kube client.Client, namespace, name string) {
	t.Helper()
	public, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	obj, err := (&Plugin{
		Metadata: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec:     PluginSpec{PublicKey: base64.StdEncoding.EncodeToString(public)},
	}).unstructured()
	if err != nil {
		t.Fatal(err)
	}
	raw := dashboardFile(name)
	for _, o := range []client.Object{obj, &corev1.ConfigMap{
		Name: "file-" + name, Namespace: namespace, Labels: map[string]string{pluginFileLabel: name},
		Data: map[string]string{pluginFileKey: string(raw), pluginSigKey: plugin.Sign(raw, key)},
	}} {
		if err := kube.Create(context.Background(), o); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAClusterHasOneDashboard(t *testing.T) {
	t.Parallel()
	w := newPluginWorld(t, "east")
	w.p.R.Plugins = w.p
	installDashboard(t, w.kube, w.p.R.ClassNamespace, "acme.web")
	installDashboard(t, w.kube, w.p.R.ClassNamespace, "acme.other")
	v := &ClusterValidator{Hooks: &Hooks{Plugins: w.p}}
	bare := w.cluster("east")
	bare.Spec.Topology.Variables = nil
	with := func(headlamp, plugins string) error {
		c := bare.DeepCopy()
		c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, variableJSON("headlamp", headlamp), variableJSON(PluginsVariable, plugins))
		return v.validatePlugins(context.Background(), bare, c).ToAggregate()
	}
	for name, err := range map[string]error{
		"with Headlamp": with(`{"enabled":true}`, `{"acme.web":{}}`),
		"two plugins":   with(`{"enabled":false}`, `{"acme.web":{},"acme.other":{}}`),
	} {
		if err == nil || !strings.Contains(err.Error(), "one dashboard") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := with(`{"enabled":false}`, `{"acme.web":{}}`); err != nil {
		t.Errorf("one dashboard: %v", err)
	}
}

func TestADashboardsIdentityReachesItsServiceAndNothingElse(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	c := initialised(storageCluster())
	c.Spec.Topology.Variables = append(c.Spec.Topology.Variables, variableJSON(PluginsVariable, `{"acme.web":{}}`))
	f := newIdentities(t, c, &clock)
	installDashboard(t, f.kube, f.w.ClassNamespace, "acme.web")
	ctx := context.Background()
	if err := f.workload.Create(ctx, &corev1.Namespace{Name: "web"}); err != nil {
		t.Fatal(err)
	}
	reconcileIdentities(t, f.w, c)
	s := &corev1.Secret{}
	if err := f.kube.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: IdentitySecretName(c.Name, IdentityDashboard)}, s); err != nil {
		t.Fatal(err)
	}
	if s.Annotations[DashboardTargetAnnotation] != "web/web" {
		t.Errorf("target %q", s.Annotations[DashboardTargetAnnotation])
	}
	role := &rbacv1.Role{}
	if err := f.workload.Get(ctx, client.ObjectKey{Namespace: "web", Name: "kubehenge-dashboard"}, role); err != nil {
		t.Fatal(err)
	}
	if len(role.Rules) != 3 || role.Rules[0].ResourceNames[0] != "web" {
		t.Errorf("rules %v", role.Rules)
	}
	c.Spec.Topology.Variables = c.Spec.Topology.Variables[:len(c.Spec.Topology.Variables)-1]
	if err := f.kube.Update(ctx, c); err != nil {
		t.Fatal(err)
	}
	reconcileIdentities(t, f.w, c)
	if err := f.workload.Get(ctx, client.ObjectKeyFromObject(role), role); !apierrors.IsNotFound(err) {
		t.Errorf("the Role stays after the dashboard went: %v", err)
	}
}
