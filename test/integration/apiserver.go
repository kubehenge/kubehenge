//go:build integration

// Package integration runs the integration tier's API server.
package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	jsonpatch "github.com/evanphx/json-patch/v5"
	"github.com/go-logr/logr/testr"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/rest"
	addonsv1 "sigs.k8s.io/cluster-api/api/addons/v1beta2"
	clusterv1beta1 "sigs.k8s.io/cluster-api/api/core/v1beta1" //nolint:staticcheck // Cluster API's webhooks still convert from it
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	runtimev1 "sigs.k8s.io/cluster-api/api/runtime/v1beta2"
	"sigs.k8s.io/cluster-api/core/reconcilers/clusterclass"
	capiadmission "sigs.k8s.io/cluster-api/core/webhooks/admission"
	"sigs.k8s.io/cluster-api/pkg/features"
	runtimeclient "sigs.k8s.io/cluster-api/pkg/runtimesdk/client"
	"sigs.k8s.io/cluster-api/util/conditions"
	"sigs.k8s.io/cluster-api/util/index"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
	"sigs.k8s.io/yaml"
)

type Options struct {
	Objects    []*unstructured.Unstructured
	Namespaces []string
	Webhooks   Webhooks
	ClusterAPI bool
	Serve      func(client.Client) map[string]http.Handler
}

type API struct {
	Config   *rest.Config
	Client   client.Client
	Webhooks *envtest.WebhookInstallOptions
}

func Scheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{
		corev1.AddToScheme, appsv1.AddToScheme, rbacv1.AddToScheme, admissionregistrationv1.AddToScheme, authorizationv1.AddToScheme,
		apiextensionsv1.AddToScheme, clusterv1.AddToScheme, addonsv1.AddToScheme, runtimev1.AddToScheme,
	} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	return scheme
}

const (
	serverStart    = 30 * time.Second
	classReconcile = time.Minute
	poll           = 100 * time.Millisecond
	decodeBuffer   = 4096
)

func Start(t *testing.T, o *Options) *API {
	t.Helper()
	crds := os.Getenv("KUBEHENGE_INTEGRATION_CRDS")
	if crds == "" || os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Fatal("KUBEBUILDER_ASSETS and KUBEHENGE_INTEGRATION_CRDS are unset: run the tier with `make integration`")
	}
	install := envtest.WebhookInstallOptions{MutatingWebhooks: o.Webhooks.Mutating, ValidatingWebhooks: o.Webhooks.Validating}
	if o.ClusterAPI {
		mutating, validating := clusterAPIWebhooks(t, filepath.Join(crds, "cluster-api.yaml"))
		install.MutatingWebhooks = append(install.MutatingWebhooks, mutating...)
		install.ValidatingWebhooks = append(install.ValidatingWebhooks, validating...)
	}
	env := &envtest.Environment{CRDs: patchedCRDs(t, crds, o.Objects), WebhookInstallOptions: install}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Stop(t, env) })
	c, err := client.New(cfg, client.Options{Scheme: Scheme(t)})
	if err != nil {
		t.Fatal(err)
	}
	if o.ClusterAPI || o.Serve != nil {
		serve(t, cfg, c, &env.WebhookInstallOptions, o)
	}
	if o.ClusterAPI {
		convertClusterAPI(t, c, &env.WebhookInstallOptions)
	}
	Install(t, c, o.Namespaces, o.Objects)
	return &API{Config: cfg, Client: c, Webhooks: &env.WebhookInstallOptions}
}

type operatorProvider struct {
	Spec operatorProviderSpec `json:"spec"`
}

type operatorProviderSpec struct {
	Patches []operatorPatch `json:"patches"`
}

type operatorPatch struct {
	Patch  string              `json:"patch"`
	Target operatorPatchTarget `json:"target"`
}

type operatorPatchTarget struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

func patchedCRDs(t *testing.T, dir string, objects []*unstructured.Unstructured) []*apiextensionsv1.CustomResourceDefinition {
	t.Helper()
	files := &envtest.CRDInstallOptions{Paths: []string{dir}, ErrorIfPathMissing: true}
	if err := envtest.ReadCRDFiles(files); err != nil {
		t.Fatal(err)
	}
	for _, o := range objects {
		if o.GroupVersionKind().Group != "operator.cluster.x-k8s.io" {
			continue
		}
		var provider operatorProvider
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(o.Object, &provider); err != nil {
			t.Fatal(err)
		}
		for _, p := range provider.Spec.Patches {
			if p.Target.Kind != "CustomResourceDefinition" {
				continue
			}
			i := slices.IndexFunc(files.CRDs, func(crd *apiextensionsv1.CustomResourceDefinition) bool { return crd.Name == p.Target.Name })
			if i < 0 {
				t.Fatalf("%s patches the CRD %q, which the tier does not install", o.GetName(), p.Target.Name)
			}
			files.CRDs[i] = patchedCRD(t, files.CRDs[i], p.Patch)
		}
	}
	return files.CRDs
}

func patchedCRD(t *testing.T, crd *apiextensionsv1.CustomResourceDefinition, patch string) *apiextensionsv1.CustomResourceDefinition {
	t.Helper()
	operations, err := yaml.YAMLToJSON([]byte(patch))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := jsonpatch.DecodePatch(operations)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(crd)
	if err != nil {
		t.Fatal(err)
	}
	patched, err := decoded.Apply(raw)
	if err != nil {
		t.Fatalf("patch of %s: %v", crd.Name, err)
	}
	out := &apiextensionsv1.CustomResourceDefinition{}
	if err := json.Unmarshal(patched, out); err != nil {
		t.Fatal(err)
	}
	return out
}

var convertedKinds = []string{"clusters.cluster.x-k8s.io", "clusterclasses.cluster.x-k8s.io"}

func convertClusterAPI(t *testing.T, c client.Client, w *envtest.WebhookInstallOptions) {
	t.Helper()
	ctx := context.Background()
	url := "https://" + net.JoinHostPort(w.LocalServingHost, strconv.Itoa(w.LocalServingPort)) + "/convert"
	for _, name := range convertedKinds {
		crd := &apiextensionsv1.CustomResourceDefinition{}
		if err := c.Get(ctx, client.ObjectKey{Name: name}, crd); err != nil {
			t.Fatal(err)
		}
		crd.Spec.Conversion = &apiextensionsv1.CustomResourceConversion{
			Strategy: apiextensionsv1.WebhookConverter,
			Webhook: &apiextensionsv1.WebhookConversion{
				ClientConfig:             &apiextensionsv1.WebhookClientConfig{URL: &url, CABundle: w.LocalServingCAData},
				ConversionReviewVersions: []string{"v1"},
			},
		}
		if err := c.Update(ctx, crd); err != nil {
			t.Fatal(err)
		}
	}
}

func Stop(t *testing.T, env *envtest.Environment) {
	t.Helper()
	if err := EndChildren(); err != nil {
		t.Error(err)
		return
	}
	if err := env.Stop(); err != nil && !EndsChildrenItself {
		t.Error(err)
	}
}

func clusterAPIWebhooks(t *testing.T, components string) ([]*admissionregistrationv1.MutatingWebhookConfiguration, []*admissionregistrationv1.ValidatingWebhookConfiguration) {
	t.Helper()
	data, err := os.ReadFile(components) //nolint:gosec // the tier's own assets
	if err != nil {
		t.Fatal(err)
	}
	ours := func(rules []admissionregistrationv1.RuleWithOperations) bool {
		return slices.ContainsFunc(rules, func(r admissionregistrationv1.RuleWithOperations) bool {
			return slices.Contains(r.Resources, "clusters") || slices.Contains(r.Resources, "clusterclasses")
		})
	}
	var mutating []*admissionregistrationv1.MutatingWebhookConfiguration
	var validating []*admissionregistrationv1.ValidatingWebhookConfiguration
	for _, o := range Decode(t, data) {
		switch o.GetKind() {
		case "MutatingWebhookConfiguration":
			w := &admissionregistrationv1.MutatingWebhookConfiguration{}
			if err := runtime.DefaultUnstructuredConverter.FromUnstructured(o.Object, w); err != nil {
				t.Fatal(err)
			}
			w.Webhooks = slices.DeleteFunc(w.Webhooks, func(h admissionregistrationv1.MutatingWebhook) bool { return !ours(h.Rules) })
			mutating = append(mutating, w)
		case "ValidatingWebhookConfiguration":
			w := &admissionregistrationv1.ValidatingWebhookConfiguration{}
			if err := runtime.DefaultUnstructuredConverter.FromUnstructured(o.Object, w); err != nil {
				t.Fatal(err)
			}
			w.Webhooks = slices.DeleteFunc(w.Webhooks, func(h admissionregistrationv1.ValidatingWebhook) bool { return !ours(h.Rules) })
			validating = append(validating, w)
		}
	}
	if len(mutating) != 1 || len(mutating[0].Webhooks) != 1 || len(validating) != 1 || len(validating[0].Webhooks) != 2 {
		t.Fatalf("%s: Cluster API's webhooks for Clusters and ClusterClasses are not the three expected", components)
	}
	return mutating, validating
}

type noExtensions struct {
	runtimeclient.Client
}

func clusterAPIScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := Scheme(t)
	if err := clusterv1beta1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func serveClusterAPI(ctx context.Context, t *testing.T, mgr ctrl.Manager) {
	t.Helper()
	if err := features.MutableGates.SetFromMap(map[string]bool{string(features.ClusterTopology): true, string(features.RuntimeSDK): true}); err != nil {
		t.Fatal(err)
	}
	if err := index.ByClusterClassRef(ctx, mgr); err != nil {
		t.Fatal(err)
	}
	if err := (&capiadmission.Cluster{Client: mgr.GetClient()}).SetupWebhookWithManager(mgr); err != nil {
		t.Fatal(err)
	}
	if err := (&capiadmission.ClusterClass{Client: mgr.GetClient()}).SetupWebhookWithManager(mgr); err != nil {
		t.Fatal(err)
	}
	r := &clusterclass.Reconciler{Client: mgr.GetClient(), RuntimeClient: noExtensions{}}
	if err := r.SetupWithManager(ctx, mgr, controller.Options{}); err != nil {
		t.Fatal(err)
	}
}

func serve(t *testing.T, cfg *rest.Config, admin client.Client, w *envtest.WebhookInstallOptions, o *Options) {
	t.Helper()
	srv := webhook.NewServer(webhook.Options{Host: w.LocalServingHost, Port: w.LocalServingPort, CertDir: w.LocalServingCertDir})
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                 clusterAPIScheme(t),
		Logger:                 testr.New(t),
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
		WebhookServer:          srv,
		Controller:             ctrlconfig.Controller{SkipNameValidation: new(true)},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if o.ClusterAPI {
		serveClusterAPI(ctx, t, mgr)
	}
	if o.Serve != nil {
		for path, h := range o.Serve(admin) {
			srv.Register(path, h)
		}
	}
	done := make(chan error, 1)
	go func() { done <- mgr.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	started := srv.StartedChecker()
	for deadline := time.Now().Add(serverStart); started(nil) != nil; time.Sleep(poll) {
		if time.Now().After(deadline) {
			t.Fatal("the webhook server did not start")
		}
	}
}

const ClassNamespace = "kubehenge-system"

func Charts(t *testing.T, root string, values ...string) ([]*unstructured.Unstructured, Webhooks) {
	t.Helper()
	testdata := filepath.Join(root, "pkg", "provisioner", "testdata")
	objects := RenderChart(t, "cluster-api-providers", filepath.Join(root, "management-cluster", "charts", "cluster-api-providers"), "capi-operator-system",
		filepath.Join(testdata, "cluster-api-providers-values.yaml"))
	var webhooks Webhooks
	for _, o := range RenderChart(t, "kubehenge", filepath.Join(root, "charts", "kubehenge"), ClassNamespace,
		append([]string{filepath.Join(testdata, "integration-values.yaml")}, values...)...) {
		var into any
		switch o.GetKind() {
		case "MutatingWebhookConfiguration":
			w := &admissionregistrationv1.MutatingWebhookConfiguration{}
			webhooks.Mutating, into = append(webhooks.Mutating, w), w
		case "ValidatingWebhookConfiguration":
			w := &admissionregistrationv1.ValidatingWebhookConfiguration{}
			webhooks.Validating, into = append(webhooks.Validating, w), w
		default:
			objects = append(objects, o)
			continue
		}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(o.Object, into); err != nil {
			t.Fatal(err)
		}
	}
	return objects, webhooks
}

type Webhooks struct {
	Mutating   []*admissionregistrationv1.MutatingWebhookConfiguration
	Validating []*admissionregistrationv1.ValidatingWebhookConfiguration
}

func (w Webhooks) Paths(t *testing.T) []string {
	t.Helper()
	var paths []string
	add := func(name string, c admissionregistrationv1.WebhookClientConfig) {
		if c.Service == nil || c.Service.Path == nil {
			t.Fatalf("webhook %s calls no path of the controller's", name)
		}
		paths = append(paths, *c.Service.Path)
	}
	for _, m := range w.Mutating {
		for i := range m.Webhooks {
			add(m.Webhooks[i].Name, m.Webhooks[i].ClientConfig)
		}
	}
	for _, v := range w.Validating {
		for i := range v.Webhooks {
			add(v.Webhooks[i].Name, v.Webhooks[i].ClientConfig)
		}
	}
	return paths
}

func RenderChart(t *testing.T, release, chart, namespace string, values ...string) []*unstructured.Unstructured {
	t.Helper()
	base := []string{"template", release, chart, "--namespace", namespace}
	args := make([]string, 0, len(base)+2*len(values))
	args = append(args, base...)
	for _, v := range values {
		args = append(args, "-f", v)
	}
	helm := exec.CommandContext(t.Context(), "helm", args...) //nolint:gosec // the test's own charts and values
	var stderr bytes.Buffer
	helm.Stderr = &stderr
	out, err := helm.Output()
	if err != nil {
		t.Fatalf("helm template: %v: %s", err, stderr.String())
	}
	return Decode(t, out)
}

func Decode(t *testing.T, data []byte) []*unstructured.Unstructured {
	t.Helper()
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), decodeBuffer)
	var out []*unstructured.Unstructured
	for {
		u := &unstructured.Unstructured{}
		if err := dec.Decode(&u.Object); errors.Is(err, io.EOF) {
			return out
		} else if err != nil {
			t.Fatal(err)
		}
		if len(u.Object) > 0 {
			out = append(out, u)
		}
	}
}

func Install(t *testing.T, c client.Client, namespaces []string, objects []*unstructured.Unstructured) {
	t.Helper()
	ctx := context.Background()
	namespaces = slices.Clone(namespaces)
	for _, o := range objects {
		if ns := o.GetNamespace(); ns != "" {
			namespaces = append(namespaces, ns)
		}
	}
	slices.Sort(namespaces)
	for _, ns := range slices.Compact(namespaces) {
		if err := c.Create(ctx, &corev1.Namespace{Name: ns}); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatal(err)
		}
	}
	for _, o := range objects {
		if err := c.Apply(ctx, client.ApplyConfigurationFromUnstructured(o), client.FieldOwner("helm"), client.ForceOwnership); err != nil {
			t.Errorf("the API server refuses the chart's %s %s: %v", o.GetKind(), o.GetName(), err)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

func ApplyClassTemplates(t *testing.T, c client.Client, namespace, class, key string) {
	t.Helper()
	ctx := context.Background()
	cm := &corev1.ConfigMap{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: namespace, Name: class}, cm); err != nil {
		t.Fatalf("the templates of %s: %v", class, err)
	}
	for _, tpl := range Decode(t, []byte(cm.Data[key])) {
		tpl.SetNamespace(namespace)
		if err := c.Apply(ctx, client.ApplyConfigurationFromUnstructured(tpl), client.FieldOwner("kubehenge"), client.ForceOwnership); err != nil {
			t.Fatalf("%s's %s %s: %v", class, tpl.GetKind(), tpl.GetName(), err)
		}
	}
}

func WaitReconciled(t *testing.T, c client.Client, namespace, class string) *clusterv1.ClusterClass {
	t.Helper()
	// Until a ClusterClass is reconciled, Cluster API's webhook lets its clusters through unchecked.
	cc := &clusterv1.ClusterClass{}
	for deadline := time.Now().Add(classReconcile); ; time.Sleep(poll) {
		if err := c.Get(context.Background(), client.ObjectKey{Namespace: namespace, Name: class}, cc); err != nil {
			t.Fatal(err)
		}
		if cc.Status.ObservedGeneration == cc.Generation && conditions.IsTrue(cc, clusterv1.ClusterClassVariablesReadyCondition) {
			return cc
		}
		if time.Now().After(deadline) {
			var why []string
			for _, cond := range cc.Status.Conditions {
				why = append(why, fmt.Sprintf("%s=%s %s: %s", cond.Type, cond.Status, cond.Reason, cond.Message))
			}
			t.Fatalf("Cluster API did not pass ClusterClass %s/%s (generation %d, observed %d): %s",
				namespace, class, cc.Generation, cc.Status.ObservedGeneration, strings.Join(why, "; "))
		}
	}
}
