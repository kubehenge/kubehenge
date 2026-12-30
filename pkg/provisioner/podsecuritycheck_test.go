package provisioner

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	psapi "k8s.io/pod-security-admission/api"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestRestrictedCheckNamesThePodsItWouldRefuse(t *testing.T) {
	t.Parallel()
	hardened := corev1.Pod{
		Namespace: "apps", Name: "safe",
		Spec: corev1.PodSpec{
			SecurityContext: &corev1.PodSecurityContext{RunAsNonRoot: new(true), SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
			Containers: []corev1.Container{{Name: "c", SecurityContext: &corev1.SecurityContext{
				AllowPrivilegeEscalation: new(false), Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			}}},
		},
	}
	root := corev1.Pod{Namespace: "apps", Name: "plain", Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c"}}}}
	privileged := corev1.Pod{
		Namespace: "kube-system", Name: "cni",
		Spec: corev1.PodSpec{HostNetwork: true, Containers: []corev1.Container{{Name: "c", SecurityContext: &corev1.SecurityContext{Privileged: new(true)}}}},
	}
	done := root
	done.Name, done.Status.Phase = "done", corev1.PodSucceeded

	got, err := judgePods([]corev1.Pod{hardened, root, privileged, done}, psapi.LevelRestricted, []string{"kube-system"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Checked != 2 || len(got.Refused) != 1 || got.Refused[0].Namespace != "apps" || got.Refused[0].Name != "plain" || got.Refused[0].Reasons == "" {
		t.Errorf("check = %+v", got)
	}
	if none, err := judgePods([]corev1.Pod{hardened}, psapi.LevelRestricted, nil); err != nil || len(none.Refused) != 0 || none.Checked != 1 {
		t.Errorf("a hardened pod: %+v, %v", none, err)
	}
}

func withSetting(c *clusterv1.Cluster, name, value string) *clusterv1.Cluster {
	n := c.DeepCopy()
	n.Spec.Topology.Variables = append(n.Spec.Topology.Variables, clusterv1.ClusterVariable{Name: name, Value: apiextensionsv1.JSON{Raw: []byte(value)}})
	return n
}

// podsServer answers a pod list, and returns the health identity Secret that leads to it.
func podsServer(t *testing.T, c *clusterv1.Cluster, list http.HandlerFunc) *corev1.Secret {
	t.Helper()
	server := httptest.NewTLSServer(list)
	t.Cleanup(server.Close)
	s := &corev1.Secret{
		Namespace: c.Namespace, Name: IdentitySecretName(c.Name, IdentityHealth),
		Data: map[string][]byte{
			IdentityServerKey: []byte(server.URL), IdentityTokenKey: []byte("t"),
			IdentityCAKey: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}),
		},
	}
	s.Annotations = map[string]string{IdentityExpiresAnnotation: time.Now().Add(time.Hour).Format(time.RFC3339)}
	return s
}

// kubectl and GitOps hear which running pods the restricted level would refuse, and the change goes
// through.
func TestClusterValidatorWarnsOfPodsRestrictedWouldRefuse(t *testing.T) {
	t.Parallel()
	old := networkCluster("192.168.1.1", 16)
	secret := podsServer(t, old, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/namespaces") {
			_, _ = w.Write([]byte(`{"kind":"NamespaceList","apiVersion":"v1","items":[{"metadata":{"name":"ci"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","items":[` +
			`{"metadata":{"namespace":"shop","name":"web-1"},"spec":{"containers":[{"name":"c"}]}},` +
			`{"metadata":{"namespace":"kube-system","name":"cni"},"spec":{"containers":[{"name":"c"}]}},` +
			`{"metadata":{"namespace":"velero","name":"agent"},"spec":{"containers":[{"name":"c"}]}},` +
			`{"metadata":{"namespace":"ci","name":"runner"},"spec":{"containers":[{"name":"c"}]}}]}`))
	})
	h, _ := hooksFor(t, secret)
	h.PodSecurityExempt = PodSecurityExempt{Backups: []string{"velero"}}
	v := &ClusterValidator{Hooks: h}
	const want = "Pods: 1 would be refused: shop/web-1"
	restricted := withSetting(old, "podSecurity", `{"admission":"restricted"}`)
	warnings, err := v.ValidateUpdate(context.Background(), old, restricted)
	if err != nil || !slices.Contains([]string(warnings), want) {
		t.Fatalf("warnings %q, %v", warnings, err)
	}
	if got := h.tighteningWarnings(context.Background(), old, withSetting(old, "cis", "true")); !slices.Equal([]string(got), []string{want}) {
		t.Errorf("CIS hardening: %q", got)
	}
	for _, tc := range []struct {
		name     string
		old, now *clusterv1.Cluster
	}{
		{"a new cluster", nil, restricted},
		{"already restricted", restricted, restricted},
		{"a looser level", restricted, old},
		{"baseline", old, withSetting(old, "podSecurity", `{"admission":"baseline"}`)},
		{"Kyverno's level", old, withSetting(old, "podSecurity", `{"kyverno":"restricted"}`)},
	} {
		if got := h.tighteningWarnings(context.Background(), tc.old, tc.now); len(got) != 0 {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
}

func TestClusterValidatorWarnsOfPodsBaselineWouldRefuse(t *testing.T) {
	t.Parallel()
	old := networkCluster("192.168.1.1", 16)
	secret := podsServer(t, old, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/namespaces") {
			_, _ = w.Write([]byte(`{"kind":"NamespaceList","apiVersion":"v1","items":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","items":[` +
			`{"metadata":{"namespace":"shop","name":"web-1"},"spec":{"containers":[{"name":"c"}]}},` +
			`{"metadata":{"namespace":"shop","name":"agent"},"spec":{"hostNetwork":true,"containers":[{"name":"c"}]}}]}`))
	})
	h, _ := hooksFor(t, secret)
	baseline := withSetting(old, "podSecurity", `{"admission":"baseline"}`)
	warnings, err := (&ClusterValidator{Hooks: h}).ValidateUpdate(t.Context(), old, baseline)
	if want := "Pods: 1 would be refused: shop/agent"; err != nil || !slices.Contains([]string(warnings), want) {
		t.Errorf("warnings %q, %v", warnings, err)
	}
}

func TestRestrictedWarningsSayWhenTheClusterCannotBeAsked(t *testing.T) {
	t.Parallel()
	old := networkCluster("192.168.1.1", 16)
	restricted := withSetting(old, "podSecurity", `{"admission":"restricted"}`)
	refusing := podsServer(t, old, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) })
	silent := podsServer(t, old, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	for _, tc := range []struct {
		name   string
		secret *corev1.Secret
	}{{"no identity", nil}, {"refused", refusing}, {"no answer", silent}} {
		h, _ := hooksFor(t)
		if tc.secret != nil {
			h, _ = hooksFor(t, tc.secret)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		if got := h.tighteningWarnings(ctx, old, restricted); !slices.Equal([]string(got), []string{"Running pods were not checked"}) {
			t.Errorf("%s: %q", tc.name, got)
		}
		cancel()
	}
}

// The pods are read in pages from the API server's storage, and a read that stops short says so.
func TestRestrictedWarningsSayWhatWasNotRead(t *testing.T) {
	t.Parallel()
	old := networkCluster("192.168.1.1", 16)
	restricted := withSetting(old, "podSecurity", `{"admission":"restricted"}`)
	const plain = `{"metadata":{"namespace":"shop","name":"web-1"},"spec":{"containers":[{"name":"c"}]}}`
	finished := `{"status":{"phase":"Succeeded"}}`
	for name, tc := range map[string]struct {
		first, second, want string
	}{
		"every page":        {finished, plain, "Pods: 1 would be refused: shop/web-1"},
		"refused, then cut": {plain, "", "Pods: 1 or more would be refused: shop/web-1; the rest were not checked"},
		"none, then cut":    {finished, "", "Running pods were not checked in full: none of the 0 checked would be refused"},
		"too many pods": {
			strings.Repeat(finished+",", podCheckListLimit-1) + finished, plain,
			"Running pods were not checked in full: none of the 0 checked would be refused",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			secret := podsServer(t, old, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				q := r.URL.Query()
				switch {
				case strings.HasSuffix(r.URL.Path, "/namespaces"):
					_, _ = w.Write([]byte(`{"kind":"NamespaceList","apiVersion":"v1","items":[]}`))
				case q.Has("resourceVersion") || q.Get("limit") != strconv.Itoa(podCheckPage):
					w.WriteHeader(http.StatusBadRequest)
				case q.Get("continue") == "":
					_, _ = w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","metadata":{"continue":"next"},"items":[` + tc.first + `]}`))
				case tc.second == "":
					w.WriteHeader(http.StatusGone)
				default:
					_, _ = w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","items":[` + tc.second + `]}`))
				}
			})
			h, _ := hooksFor(t, secret)
			if got := h.tighteningWarnings(t.Context(), old, restricted); !slices.Equal([]string(got), []string{tc.want}) {
				t.Errorf("warnings %q, want %q", got, tc.want)
			}
		})
	}
}

// The pod check gets 3 s at most, and only what the validation's one deadline has left after
// Proxmox VE. The change goes through either way.
func TestPodCheckTakesOnlyTheTimeValidationHasLeft(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ pve, want time.Duration }{
		"its own limit": {time.Millisecond, 3*time.Second + time.Millisecond},
		"what is left":  {4 * time.Second, validationBudget},
		"nothing left":  {time.Minute, validationBudget},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				old := storedCluster("web", "ceph")
				_, stored := hooksFor(t)
				watching, ok := stored.(client.WithWatch)
				if !ok {
					t.Fatal("the fake client cannot be intercepted")
				}
				slow := interceptor.NewClient(watching, interceptor.Funcs{
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if key.Name == IdentitySecretName(old.Name, IdentityHealth) {
							<-ctx.Done()
							return ctx.Err()
						}
						return c.Get(ctx, key, obj, opts...)
					},
				})
				h := &Hooks{Reader: slow, ClassNamespace: "kubehenge-system", Nodes: &lateNodes{}, Sites: lateSites{}, AdmissionBudget: tc.pve}
				restricted := withSetting(old, "podSecurity", `{"admission":"restricted"}`)
				// A change of the allowed nodes makes validation read them from Proxmox VE first.
				restricted = withSetting(restricted, allowedNodesVariable, `["pve1"]`)
				start := time.Now()
				warnings, err := (&ClusterValidator{Hooks: h}).ValidateUpdate(t.Context(), old, restricted)
				if err != nil || !slices.Contains([]string(warnings), "Running pods were not checked") {
					t.Errorf("warnings %q, %v", warnings, err)
				}
				if took := time.Since(start); took != tc.want {
					t.Errorf("validation took %s, want %s", took, tc.want)
				}
			})
		})
	}
}

// The check reads the namespaces' labels with the health identity.
func TestRestrictedCheckMayListNamespaces(t *testing.T) {
	t.Parallel()
	for _, w := range workloadIdentities {
		if w.id != IdentityHealth {
			continue
		}
		for _, r := range w.clusterRules {
			if slices.Contains(r.Resources, "namespaces") && slices.Contains(r.Verbs, "list") {
				return
			}
		}
	}
	t.Error("the health identity may not list namespaces")
}
