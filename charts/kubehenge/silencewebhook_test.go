package kubehenge_test

import "testing"

const (
	silence     = "kubehenge.dev/silence"
	autoSilence = "kubehenge.dev/auto-silence"
)

func webhookMachine(annotations map[string]string) map[string]any {
	meta := map[string]any{"name": "web-w-1", "namespace": "clusters"}
	if annotations != nil {
		a := map[string]any{}
		for k, v := range annotations {
			a[k] = v
		}
		meta["annotations"] = a
	}
	return map[string]any{"metadata": meta, "spec": map[string]any{"clusterName": "web"}}
}

// A silence set or changed on a cluster calls the webhook that holds its end time to the limit, and
// so does the opt-out of the automatic one.
func TestClusterWebhookIsCalledForSilences(t *testing.T) {
	t.Parallel()
	w := clusterWebhook(t)
	before := webhookCluster("v1.36.5", nil, nil, nil)
	for name, tc := range map[string]struct {
		object map[string]any
		called bool
	}{
		"a silence set":     {webhookCluster("v1.36.5", map[string]string{silence: "change"}, nil, nil), true},
		"auto-silence set":  {webhookCluster("v1.36.5", map[string]string{autoSilence: "false"}, nil, nil), true},
		"the silence's id":  {webhookCluster("v1.36.5", map[string]string{"kubehenge.dev/silence-id": "x"}, nil, nil), false},
		"nothing changed":   {before, false},
		"another one noted": {webhookCluster("v1.36.5", map[string]string{"example.org/note": "x"}, nil, nil), false},
	} {
		if got := called(t, w, "UPDATE", tc.object, before); got != tc.called {
			t.Errorf("%s: webhook called %v, want %v", name, got, tc.called)
		}
	}
}

// The Machine webhook is called only where a silence annotation is new or changed, so that Cluster
// API's own updates of machines never wait on the controller.
func TestMachineWebhookIsCalledOnlyForSilences(t *testing.T) {
	t.Parallel()
	w := webhookNamed(t, "machines.kubehenge.dev")
	plain := webhookMachine(nil)
	set := webhookMachine(map[string]string{silence: "2026-01-02T15:04:05Z"})
	changed := webhookMachine(map[string]string{silence: "2026-01-02T16:04:05Z"})
	for name, tc := range map[string]struct {
		operation string
		object    map[string]any
		old       map[string]any
		called    bool
	}{
		"a machine created":      {"CREATE", plain, nil, false},
		"created with a silence": {"CREATE", set, nil, true},
		"a silence set":          {"UPDATE", set, plain, true},
		"a silence changed":      {"UPDATE", changed, set, true},
		"a silence removed":      {"UPDATE", plain, set, true},
		"nothing changed":        {"UPDATE", set, set, false},
		"another annotation":     {"UPDATE", webhookMachine(map[string]string{"example.org/note": "x"}), plain, false},
	} {
		if got := called(t, w, tc.operation, tc.object, tc.old); got != tc.called {
			t.Errorf("%s: webhook called %v, want %v", name, got, tc.called)
		}
	}
}
