package appliance

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

func pod(name string, status *corev1.PodStatus) *corev1.Pod {
	return &corev1.Pod{Namespace: "kubehenge-system", Name: name, Status: *status}
}

func TestPodWait(t *testing.T) {
	t.Parallel()
	unscheduled := corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
		Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable",
		Message: "0/1 nodes are available: 1 Insufficient memory.",
	}}}
	waiting := func(reason, message string) corev1.PodStatus {
		return corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{
			Name: "manager", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason, Message: message}},
		}}}
	}
	ready := func(s corev1.ConditionStatus) corev1.PodStatus {
		return corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{
			{Type: corev1.PodScheduled, Status: corev1.ConditionTrue}, {Type: corev1.PodReady, Status: s},
		}}
	}
	for _, tc := range []struct {
		name   string
		status corev1.PodStatus
		want   string
	}{
		{"not scheduled", unscheduled, "is not scheduled: 0/1 nodes are available: 1 Insufficient memory."},
		{"an image it cannot pull", waiting("ImagePullBackOff", `Back-off pulling image "registry.example/x"`), `waits: container manager is in ImagePullBackOff: Back-off pulling image "registry.example/x"`},
		{"a container being created", waiting("ContainerCreating", ""), "waits: container manager is in ContainerCreating"},
		{"init containers running", waiting("PodInitializing", ""), ""},
		{"a message cut short", waiting("ErrImagePull", strings.Repeat("é", maxWaitMessage+5)), "waits: container manager is in ErrImagePull: " + strings.Repeat("é", maxWaitMessage) + "…"},
		{"failed", corev1.PodStatus{Phase: corev1.PodFailed, Message: "The node was low on resource: memory."}, "failed: The node was low on resource: memory."},
		{"running, not ready", ready(corev1.ConditionFalse), "runs but is not ready"},
		{"running and ready", ready(corev1.ConditionTrue), ""},
		{"done", corev1.PodStatus{Phase: corev1.PodSucceeded}, ""},
	} {
		if got := podWait(pod("p", &tc.status)); got != tc.want {
			t.Errorf("%s: podWait = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestWaitingPodsNamesAtMostMaxWaits(t *testing.T) {
	t.Parallel()
	kube := fake.NewClientset()
	for i := range maxWaits + 2 {
		p := pod(fmt.Sprintf("p%02d", i), &corev1.PodStatus{Phase: corev1.PodFailed, Message: "evicted"})
		if _, err := kube.CoreV1().Pods(p.Namespace).Create(t.Context(), p, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := waitingPods(t.Context(), kube)
	if len(got) != maxWaits+1 || got[0] != "Pod kubehenge-system/p00 failed: evicted" || got[maxWaits] != "and more" {
		t.Errorf("waitingPods = %q", got)
	}
}

func TestWaitingPodsAddsTheEndOfAFailedContainersLog(t *testing.T) {
	t.Parallel()
	kube := fake.NewClientset()
	failed := pod("wait-for-providers-rs9vv", &corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{
		Name: "wait", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}},
	}}})
	if _, err := kube.CoreV1().Pods(failed.Namespace).Create(t.Context(), failed, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	got, reason := waitingPods(t.Context(), kube)
	// The fake clientset serves the text "fake logs" for every log.
	want := []string{"Pod kubehenge-system/wait-for-providers-rs9vv failed: ", "  wait: fake logs"}
	if !slices.Equal(got, want) || reason != "fake logs" {
		t.Errorf("waitingPods = %q, %q, want %q", got, reason, want)
	}
}

// TestAFailedApplyNamesWhatThePodsWaitFor fails an apply as a Helm release's wait does, against a
// management cluster whose controller has no room.
func TestAFailedApplyNamesWhatThePodsWaitFor(t *testing.T) {
	t.Parallel()
	pods := corev1.PodList{Items: []corev1.Pod{*pod("kubehenge-controller-1", &corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
		Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Message: "0/1 nodes are available: 1 Insufficient memory.",
	}}})}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/version":
			_, _ = w.Write([]byte("{}"))
		case "/api/v1/pods":
			if err := json.NewEncoder(w).Encode(pods); err != nil {
				t.Error(err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	a, _ := newAppliance(t)
	writeAdmin(t, a, srv.URL)
	if err := a.Apply(settings("fail"), nil, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	j := waitFor(t, a)
	log := strings.Join(j.Log, "\n")
	if j.State != "failed" || !strings.Contains(log, "What the management cluster's pods wait for:\nPod kubehenge-system/kubehenge-controller-1 is not scheduled: 0/1 nodes are available: 1 Insufficient memory.") {
		t.Errorf("job = %+v", j)
	}
}

// TestAFailedApplyOnAnUnansweringAPISaysSoInOneLine has no server behind the kubeconfig.
func TestAFailedApplyOnAnUnansweringAPISaysSoInOneLine(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	a, _ := newAppliance(t)
	writeAdmin(t, a, url)
	start := time.Now()
	if err := a.Apply(settings("fail"), nil, "correct horse battery staple", ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	j := waitFor(t, a)
	log := strings.Join(j.Log, "\n")
	if j.State != "failed" || strings.Count(log, "does not answer") != 1 || strings.Contains(log, "wait for") || time.Since(start) > explainTimeout {
		t.Errorf("job = %+v", j)
	}
}

func writeAdmin(t *testing.T, a *Appliance, server string) {
	t.Helper()
	admin := fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters:\n- name: m\n  cluster:\n    server: %s\ncontexts:\n- name: m\n  context:\n    cluster: m\n    user: u\nusers:\n- name: u\n  user:\n    token: t\ncurrent-context: m\n", server)
	if err := os.WriteFile(filepath.Join(a.Dir, "admin.kubeconfig"), []byte(admin), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestExplainFailureReadsHookJobsProvidersAndWarnings fails the wait hook against a cluster whose
// core provider is not ready. It also holds that the look only reads.
func TestExplainFailureReadsHookJobsProvidersAndWarnings(t *testing.T) {
	t.Parallel()
	const ns = "capi-system"
	hook := &batchv1.Job{Namespace: ns, Name: "wait-for-providers", Status: batchv1.JobStatus{
		Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"}},
	}}
	done := &batchv1.Job{Namespace: ns, Name: "finished", Status: batchv1.JobStatus{Succeeded: 1}}
	hookPod := &corev1.Pod{
		Namespace: ns, Name: "wait-for-providers-rs9vv", Labels: map[string]string{"job-name": "wait-for-providers"},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "wait"}}},
	}
	warning := &corev1.Event{
		Namespace: ns, Name: "e1", Type: corev1.EventTypeWarning, Reason: "FailedScheduling",
		Message: "0/1 nodes are available", InvolvedObject: corev1.ObjectReference{Name: "capi-controller-manager-1"},
	}
	normal := &corev1.Event{Namespace: ns, Name: "e2", Type: corev1.EventTypeNormal, Reason: "Pulled"}
	secret := &corev1.Secret{Namespace: ns, Name: "token", Data: map[string][]byte{"k": []byte("hunter2")}}
	kube := fake.NewClientset(hook, done, hookPod, warning, normal, secret)
	core := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "operator.cluster.x-k8s.io/v1alpha2", "kind": "CoreProvider",
		"metadata": map[string]any{"namespace": ns, "name": "cluster-api"},
		"spec":     map[string]any{"version": "v1.12.0"},
		"status": map[string]any{"conditions": []any{
			map[string]any{"type": "Ready", "status": "False", "message": "waiting for the deployment"},
			map[string]any{"type": "ProviderInstalled", "status": "True"},
		}},
	}}
	ready := core.DeepCopy()
	ready.SetName("ready-one")
	ready.Object["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		{Group: "operator.cluster.x-k8s.io", Version: "v1alpha2", Resource: "coreproviders"}:           "CoreProviderList",
		{Group: "operator.cluster.x-k8s.io", Version: "v1alpha2", Resource: "bootstrapproviders"}:      "BootstrapProviderList",
		{Group: "operator.cluster.x-k8s.io", Version: "v1alpha2", Resource: "controlplaneproviders"}:   "ControlPlaneProviderList",
		{Group: "operator.cluster.x-k8s.io", Version: "v1alpha2", Resource: "infrastructureproviders"}: "InfrastructureProviderList",
		{Group: "operator.cluster.x-k8s.io", Version: "v1alpha2", Resource: "ipamproviders"}:           "IPAMProviderList",
		{Group: "operator.cluster.x-k8s.io", Version: "v1alpha2", Resource: "addonproviders"}:          "AddonProviderList",
	}, core, ready)
	lines, reason := whyFailed(t.Context(), kube, dynamicProviders(dyn))
	got := strings.Join(lines, "\n")
	// The fake clientset serves the text "fake logs" for every log.
	for _, want := range []string{
		"Job capi-system/wait-for-providers failed\n  wait: fake logs",
		"CoreProvider capi-system/cluster-api v1.12.0: Ready is False (waiting for the deployment)",
		"capi-system/capi-controller-manager-1 FailedScheduling: 0/1 nodes are available",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the log lacks %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"finished", "ready-one", "Pulled", "hunter2"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("the log holds %q:\n%s", unwanted, got)
		}
	}
	if !strings.HasPrefix(reason, "fake logs CoreProvider capi-system/cluster-api v1.12.0") {
		t.Errorf("reason = %q", reason)
	}
	for _, act := range kube.Actions() {
		if v := act.GetVerb(); v != "list" && v != "get" {
			t.Errorf("the look did a %s on %s", v, act.GetResource().Resource)
		}
	}
	for _, act := range dyn.Actions() {
		if v := act.GetVerb(); v != "list" && v != "get" {
			t.Errorf("the look did a %s on %s", v, act.GetResource().Resource)
		}
	}
}
