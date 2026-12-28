package ui

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// Through a real client, a warning reaches the request whose write drew it and no other.
func TestWarningsReachTheirOwnRequest(t *testing.T) {
	t.Parallel()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Warning", `299 - "the same for both"`)
		w.Header().Add("Warning", `299 - "the same for both"`)
		w.Header().Add("Warning", `299 - "`+provisioner.UpgradeWarningPrefix+`v1.37.2: an API goes"`)
		w.Header().Add("Warning", `299 - "for `+r.URL.Query().Get("dryRun")+`"`)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.Copy(w, r.Body)
	}))
	t.Cleanup(api.Close)
	scheme := runtime.NewScheme()
	if err := clusterv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{clusterv1.GroupVersion})
	mapper.Add(clusterv1.GroupVersion.WithKind("Cluster"), meta.RESTScopeNamespace)
	cfg := &rest.Config{
		Host:                      api.URL,
		ContentType:               "application/json",
		WarningHandlerWithContext: WarningHandler{Otherwise: rest.NoWarnings{}},
	}
	kube, err := client.New(cfg, client.Options{Scheme: scheme, Mapper: mapper})
	if err != nil {
		t.Fatal(err)
	}
	create := func(ctx context.Context, opts ...client.CreateOption) {
		c := &clusterv1.Cluster{Namespace: "default", Name: "web"}
		if err := kube.Create(ctx, c, opts...); err != nil {
			t.Fatal(err)
		}
	}
	checking, checked := collectWarnings(t.Context())
	creating, created := collectWarnings(t.Context())
	create(checking, client.DryRunAll)
	create(creating)
	create(t.Context())
	if want := []string{"the same for both", "for All"}; !slices.Equal(*checked, want) {
		t.Errorf("the check heard %q, want %q", *checked, want)
	}
	if want := []string{"the same for both", "for "}; !slices.Equal(*created, want) {
		t.Errorf("the create heard %q, want %q", *created, want)
	}
}

// warnEvery has the harness's API server warn of each write of a cluster, as its webhook would.
func warnEvery(t *testing.T, h *harness, warnings ...string) {
	t.Helper()
	warn := func(ctx context.Context) {
		for _, w := range warnings {
			WarningHandler{}.HandleWarningHeaderWithContext(ctx, 299, "-", w)
		}
	}
	kube, ok := h.kube.(client.WithWatch)
	if !ok {
		t.Fatal("the harness client cannot be intercepted")
	}
	h.server.setKube(interceptor.NewClient(kube, interceptor.Funcs{
		Create: func(ctx context.Context, kube client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			warn(ctx)
			return kube.Create(ctx, obj, opts...)
		},
		Update: func(ctx context.Context, kube client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			warn(ctx)
			return kube.Update(ctx, obj, opts...)
		},
	}))
}

func warningsOf(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	var answer struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	return answer.Warnings
}

func TestCreateAndItsCheckCarryTheWarnings(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	warnEvery(t, h, provisioner.SSHSkipsProxy)
	b := h.browser()
	b.signIn("dev@pve")
	for _, tc := range []struct {
		path   string
		status int
	}{{"/api/clusters?dryRun=All", http.StatusOK}, {"/api/clusters", http.StatusCreated}} {
		rec := b.do("POST", tc.path, createBody)
		expect(t, rec, tc.status)
		if got := warningsOf(t, rec); !slices.Equal(got, []string{provisioner.SSHSkipsProxy}) {
			t.Errorf("%s warns %q", tc.path, got)
		}
	}
}

// The plan's own warnings and the webhook's are one list, each said once.
func TestPlanCarriesTheWarningsOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t, cluster("default", "one"))
	warnEvery(t, h, provisioner.NoWorkersLeft, provisioner.SSHSkipsProxy)
	b := h.browser()
	b.signIn("dev@pve")
	rec := b.do("POST", "/api/clusters/default/one/plan", `{"workerPools":{"md-0":0}}`)
	expect(t, rec, http.StatusOK)
	got := warningsOf(t, rec)
	for _, want := range []string{provisioner.NoWorkersLeft, provisioner.SSHSkipsProxy} {
		if n := len(slices.DeleteFunc(slices.Clone(got), func(w string) bool { return w != want })); n != 1 {
			t.Errorf("warnings = %q, want %q once", got, want)
		}
	}
}

func TestAnAssistantsPreviewCarriesTheWarnings(t *testing.T) {
	t.Parallel()
	const unchecked = "Proxmox VE did not answer, so this change was not fully checked against it"
	h := newHarness(t, cluster("default", "one"))
	warnEvery(t, h, provisioner.NoWorkersLeft, unchecked)
	u := previewUser(t, h, "dev@pve")
	u.kube = h.server.currentKube()
	changed, _, no := h.server.previewChangeCluster(t.Context(), u, client.ObjectKey{Namespace: "default", Name: "one"},
		assist.ActionRemove, []byte(`{"workerPools":{"md-0":0}}`))
	if no != nil {
		t.Fatal(no.Message)
	}
	created, _, no := h.server.previewCreate(t.Context(), u, createClusterAction, []byte(createBody))
	if no != nil {
		t.Fatal(no.Message)
	}
	for _, p := range []*preview{changed, created} {
		for _, want := range []string{unchecked, provisioner.NoWorkersLeft} {
			said := slices.DeleteFunc(slices.Clone(p.Warnings), func(w previewWarning) bool { return w.Text != want })
			if len(said) != 1 || said[0].Stops {
				t.Errorf("warnings = %+v, want %q noted once", p.Warnings, want)
			}
		}
	}
}
