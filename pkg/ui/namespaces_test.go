package ui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/tools/clientcmd"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// managedConfigMap is the chart's list of the namespaces the interface manages.
func managedConfigMap(namespaces string) *corev1.ConfigMap {
	return &corev1.ConfigMap{Namespace: "kubehenge-system", Name: interfaceConfigMap, Data: map[string]string{namespacesKey: namespaces}}
}

func sessionOf(t *testing.T, b *browser) sessionView {
	t.Helper()
	rec := b.do("GET", "/api/session", "")
	expect(t, rec, http.StatusOK)
	var v sessionView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestMoreNamespaces(t *testing.T) {
	t.Parallel()
	h := newHarness(t, managedConfigMap(`["default","team-a"]`), cluster("team-a", "two"), cluster("team-b", "three"),
		adminKubeconfig("team-a", "two", "https://10.0.0.30:6443"), adminKubeconfig("team-b", "three", "https://10.0.0.40:6443"))
	b := h.browser()
	b.signIn("admin@pve")

	if s := sessionOf(t, b); s.Namespace != "default" || !slices.Equal(s.Namespaces, []string{"default", "team-a"}) {
		t.Fatalf("session = %+v", s)
	}

	rec := b.do("GET", "/api/clusters", "")
	expect(t, rec, http.StatusOK)
	var views []clusterView
	if err := json.Unmarshal(rec.Body.Bytes(), &views); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]allowedView{}
	for _, v := range views {
		allowed[v.Namespace+"/"+v.Name] = v.Allowed
	}
	if allowed["team-a/two"] != (allowedView{Change: true, Kubeconfig: true}) || allowed["team-b/three"] != (allowedView{}) {
		t.Fatalf("allowed = %+v", allowed)
	}

	rec = b.do("POST", "/api/clusters", strings.Replace(createBody, `"name"`, `"namespace":"team-a","name"`, 1))
	expect(t, rec, http.StatusCreated)
	var created clusterView
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Namespace != "team-a" || created.Pool != "/pool/kubehenge/team-a.web" || !created.Allowed.Change {
		t.Fatalf("created = %+v", created)
	}
	c := &clusterv1.Cluster{}
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "team-a", Name: "web"}, c); err != nil || c.Annotations[createdBy] != "admin@pve" {
		t.Fatalf("team-a/web: %v %v", err, c.Annotations)
	}
	// Unnamed, a cluster goes to the first.
	expect(t, b.do("POST", "/api/clusters", createBody), http.StatusCreated)
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: "web"}, c); err != nil {
		t.Fatal(err)
	}

	expect(t, b.do("PATCH", "/api/clusters/team-a/two", `{"workerPools":{"md-0":3}}`), http.StatusOK)
	expect(t, b.do("GET", "/api/clusters/team-a/two/kubeconfig", ""), http.StatusOK)
	for _, req := range [][2]string{
		{"PATCH", `{"workerPools":{"md-0":3}}`}, {"DELETE", ""},
	} {
		rec = b.do(req[0], "/api/clusters/team-b/three", req[1])
		expect(t, rec, http.StatusForbidden)
		if !strings.Contains(rec.Body.String(), "managed elsewhere. The interface manages namespaces default, team-a") {
			t.Fatalf("%s: %s", req[0], rec.Body)
		}
	}
	expect(t, b.do("GET", "/api/clusters/team-b/three/kubeconfig", ""), http.StatusForbidden)
}

func TestNamespacesWithoutTheChartsList(t *testing.T) {
	t.Parallel()
	h := newHarness(t, cluster("team-a", "two"))
	b := h.browser()
	b.signIn("admin@pve")
	if s := sessionOf(t, b); s.Namespace != "default" || !slices.Equal(s.Namespaces, []string{"default"}) {
		t.Fatalf("session = %+v", s)
	}
	expect(t, b.do("PATCH", "/api/clusters/team-a/two", `{"workerPools":{"md-0":3}}`), http.StatusForbidden)
}

func TestNamespacesUnreadable(t *testing.T) {
	t.Parallel()
	for _, listed := range []string{"", "[]", `["default",""]`, "default"} {
		h := newHarness(t, managedConfigMap(listed))
		b := h.browser()
		b.signIn("admin@pve")
		// A list that cannot be read is no reason to manage fewer namespaces, or more.
		expect(t, b.do("GET", "/api/clusters", ""), http.StatusBadGateway)
		if s := sessionOf(t, b); s.Namespaces != nil {
			t.Errorf("%q: session = %+v", listed, s)
		}
	}
}

func TestHeadlampKubeconfigListsEveryManagedNamespace(t *testing.T) {
	t.Parallel()
	h := newHarness(t, managedConfigMap(`["default","team-a"]`), cluster("default", "one"), cluster("team-a", "two"), cluster("team-b", "three"),
		adminKubeconfig("default", "one", "https://10.0.0.20:6443"), adminKubeconfig("team-a", "two", "https://10.0.0.30:6443"),
		adminKubeconfig("team-b", "three", "https://10.0.0.40:6443"))
	withHeadlamp(t, h)
	if err := h.server.writeHeadlampKubeconfig(t.Context(), h.kube); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(h.server.Headlamp.Kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := clientcmd.Load(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Contexts) != 2 || cfg.Contexts["default.one"] == nil || cfg.Contexts["team-a.two"] == nil {
		t.Fatalf("contexts = %v", cfg.Contexts)
	}
}

// answerNamespaceRequests plays the controller for a create request that waits for its namespace.
func answerNamespaceRequests(t *testing.T, h *harness) {
	t.Helper()
	controller := &provisioner.NamespaceRequests{Client: h.kube, Reader: h.kube, Namespace: h.server.ClassNamespace}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			_ = controller.Reconcile(ctx)
			time.Sleep(5 * time.Millisecond)
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
}

func namespacesConfigMap() *corev1.ConfigMap {
	return &corev1.ConfigMap{Namespace: "kubehenge-system", Name: provisioner.ManagedNamespacesName}
}

func TestCreateInANewNamespace(t *testing.T) {
	t.Parallel()
	h := newHarness(t, namespacesConfigMap())
	answerNamespaceRequests(t, h)
	b := h.browser()
	b.signIn("admin@pve")

	body := strings.Replace(createBody, `"name"`, `"namespace":"team-c","name"`, 1)
	// A dry run makes nothing.
	expect(t, b.do("POST", "/api/clusters?dryRun=All", body), http.StatusOK)
	if err := h.kube.Get(t.Context(), client.ObjectKey{Name: "team-c"}, &corev1.Namespace{}); !apierrors.IsNotFound(err) {
		t.Fatalf("namespace after a dry run: %v", err)
	}

	rec := b.do("POST", "/api/clusters", body)
	expect(t, rec, http.StatusCreated)
	var created clusterView
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Namespace != "team-c" || !created.Allowed.Change {
		t.Fatalf("created = %+v", created)
	}
	ns := &corev1.Namespace{}
	if err := h.kube.Get(t.Context(), client.ObjectKey{Name: "team-c"}, ns); err != nil || ns.Labels[provisioner.InterfaceNamespaceLabel] != "true" {
		t.Fatalf("namespace: %v %v", err, ns.Labels)
	}
	binding := &rbacv1.RoleBinding{}
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "team-c", Name: provisioner.InterfaceClusterRole}, binding); err != nil ||
		binding.RoleRef.Name != provisioner.InterfaceClusterRole || binding.Subjects[0].Namespace != "kubehenge-system" {
		t.Fatalf("role binding: %v %+v", err, binding)
	}
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "team-c", Name: "web"}, &clusterv1.Cluster{}); err != nil {
		t.Fatal(err)
	}
	// The namespace is managed from then on, and the cluster is listed.
	if s := sessionOf(t, b); !slices.Equal(s.Namespaces, []string{"default", "team-c"}) {
		t.Fatalf("session = %+v", s)
	}
	rec = b.do("GET", "/api/clusters", "")
	expect(t, rec, http.StatusOK)
	var views []clusterView
	if err := json.Unmarshal(rec.Body.Bytes(), &views); err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || views[0].Namespace != "team-c" || !views[0].Allowed.Change {
		t.Fatalf("clusters = %+v", views)
	}
	// A second cluster in it asks for nothing.
	expect(t, b.do("POST", "/api/clusters", strings.Replace(body, `"web"`, `"api"`, 1)), http.StatusCreated)
}

// A namespace or role binding deleted since the controller made them is made again.
func TestCreateInANewNamespaceThatWasDeleted(t *testing.T) {
	t.Parallel()
	cm := namespacesConfigMap()
	cm.Data = map[string]string{"team-c": provisioner.NamespaceReady}
	h := newHarness(t, cm)
	answerNamespaceRequests(t, h)
	b := h.browser()
	b.signIn("admin@pve")
	expect(t, b.do("POST", "/api/clusters", strings.Replace(createBody, `"name"`, `"namespace":"team-c","name"`, 1)), http.StatusCreated)
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "team-c", Name: provisioner.InterfaceClusterRole}, &rbacv1.RoleBinding{}); err != nil {
		t.Fatalf("role binding: %v", err)
	}
	if err := h.kube.Get(t.Context(), client.ObjectKey{Name: "team-c"}, &corev1.Namespace{}); err != nil {
		t.Fatalf("namespace: %v", err)
	}
}

func TestCreateInARefusedNamespace(t *testing.T) {
	t.Parallel()
	h := newHarness(t, namespacesConfigMap(), &corev1.Namespace{Name: "prod"})
	answerNamespaceRequests(t, h)
	b := h.browser()
	b.signIn("admin@pve")
	for namespace, want := range map[string]string{
		"kube-system":      "holds Kubernetes', the providers' or Kubehenge's own objects",
		"kubehenge-system": "holds Kubernetes', the providers' or Kubehenge's own objects",
		"Team_A":           "is not a namespace name",
		"prod":             "prod is taken. Enter another name.",
	} {
		rec := b.do("POST", "/api/clusters", strings.Replace(createBody, `"name"`, `"namespace":"`+namespace+`","name"`, 1))
		expect(t, rec, http.StatusUnprocessableEntity)
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: refusal = %s", namespace, rec.Body)
		}
		if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: namespace, Name: "web"}, &clusterv1.Cluster{}); !apierrors.IsNotFound(err) {
			t.Errorf("%s: cluster: %v", namespace, err)
		}
	}
	for _, namespace := range []string{"kube-system", "kubehenge-system", "Team_A"} {
		if err := h.kube.Get(t.Context(), client.ObjectKey{Name: namespace}, &corev1.Namespace{}); !apierrors.IsNotFound(err) {
			t.Errorf("namespace %s: %v", namespace, err)
		}
	}
	if err := h.kube.Get(t.Context(), client.ObjectKey{Namespace: "prod", Name: provisioner.InterfaceClusterRole}, &rbacv1.RoleBinding{}); !apierrors.IsNotFound(err) {
		t.Errorf("role binding in prod: %v", err)
	}
}

// A new namespace's name is checked ahead of the cluster, by what the controller would answer.
func TestCheckNewNamespace(t *testing.T) {
	t.Parallel()
	h := newHarness(t, namespacesConfigMap(), &corev1.Namespace{Name: "prod"},
		&corev1.Namespace{Name: "ours", Labels: map[string]string{provisioner.InterfaceNamespaceLabel: "true"}})
	b := h.browser()
	b.signIn("admin@pve")
	for namespace, want := range map[string]string{
		"kube-system":      "holds Kubernetes', the providers' or Kubehenge's own objects",
		"kubehenge-system": "holds Kubernetes', the providers' or Kubehenge's own objects",
		"Team_A":           "is not a namespace name",
		"prod":             "prod is taken. Enter another name.",
	} {
		rec := b.do("POST", "/api/namespaces/"+namespace+"?dryRun=All", "")
		expect(t, rec, http.StatusUnprocessableEntity)
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: refusal = %s", namespace, rec.Body)
		}
		// The check on Confirm says the same.
		rec = b.do("POST", "/api/clusters?dryRun=All", strings.Replace(createBody, `"name"`, `"namespace":"`+namespace+`","name"`, 1))
		expect(t, rec, http.StatusUnprocessableEntity)
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: confirm refusal = %s", namespace, rec.Body)
		}
	}
	for _, namespace := range []string{"team-c", "ours"} {
		expect(t, b.do("POST", "/api/namespaces/"+namespace+"?dryRun=All", ""), http.StatusOK)
		expect(t, b.do("POST", "/api/clusters?dryRun=All", strings.Replace(createBody, `"name"`, `"namespace":"`+namespace+`","name"`, 1)), http.StatusOK)
	}
	if err := h.kube.Get(t.Context(), client.ObjectKey{Name: "team-c"}, &corev1.Namespace{}); !apierrors.IsNotFound(err) {
		t.Errorf("namespace after a check: %v", err)
	}
}

func TestCheckNewNamespaceNeedsTheRightToAsk(t *testing.T) {
	t.Parallel()
	h := newHarness(t, namespacesConfigMap())
	kube, ok := h.kube.(client.WithWatch)
	if !ok {
		t.Fatal("the harness's client does not watch")
	}
	h.server.setKube(interceptor.NewClient(kube, interceptor.Funcs{
		Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
			return apierrors.NewForbidden(corev1.Resource("configmaps"), provisioner.ManagedNamespacesName, errors.New("no patch for you"))
		},
	}))
	b := h.browser()
	b.signIn("admin@pve")
	for _, path := range []string{"/api/namespaces/team-c?dryRun=All", "/api/clusters?dryRun=All"} {
		body := ""
		if strings.Contains(path, "clusters") {
			body = strings.Replace(createBody, `"name"`, `"namespace":"team-c","name"`, 1)
		}
		rec := b.do("POST", path, body)
		expect(t, rec, http.StatusForbidden)
		if strings.Contains(rec.Body.String(), "no patch") || !strings.Contains(rec.Body.String(), "namespace: new namespaces are not allowed here") {
			t.Errorf("%s: answer = %s", path, rec.Body)
		}
	}
}

func TestNewNamespaceIsMadeAheadOfTheCluster(t *testing.T) {
	t.Parallel()
	h := newHarness(t, namespacesConfigMap())
	answerNamespaceRequests(t, h)
	b := h.browser()
	b.signIn("admin@pve")
	expect(t, b.do("POST", "/api/namespaces/team-c", ""), http.StatusOK)
	if err := h.kube.Get(t.Context(), client.ObjectKey{Name: "team-c"}, &corev1.Namespace{}); err != nil {
		t.Fatalf("namespace: %v", err)
	}
	expect(t, b.do("POST", "/api/clusters", strings.Replace(createBody, `"name"`, `"namespace":"team-c","name"`, 1)), http.StatusCreated)
}
