package provisioner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/luthermonson/go-proxmox"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func templatesKube(t *testing.T, objects ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clusterv1.AddToScheme, corev1.AddToScheme, batchv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).
		WithStatusSubresource(&clusterv1.Cluster{}, NewLocationObject()).Build()
}

func healClusterAt(t *testing.T, name, location string) *clusterv1.Cluster {
	t.Helper()
	return changedVariable(healCluster(name), LocationVariable, jsonString(t, location))
}

func oneTemplate(t *testing.T, tags string) *proxmox.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data any = []any{}
		switch {
		case r.URL.Path == "/api2/json/cluster/resources":
			data = []any{map[string]any{"vmid": 9000, "type": "qemu", "node": "pve1", "template": 1, "tags": tags}}
		case strings.HasSuffix(r.URL.Path, "/config"):
			data = map[string]any{"template": 1, "scsi0": "ceph:base-9000-disk-0,size=30G"}
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"data": data}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	return proxmox.NewClient(srv.URL + "/api2/json")
}

func TestATemplateCountsOnItsOwnProxmoxVEOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	class := &clusterv1.ClusterClass{}
	class.Namespace, class.Name = healNamespace, ClassPrefix+"rke2"
	class.Annotations = map[string]string{NodeOSTemplatesAnnotation: "almalinux-10"}
	home, away := healCluster("home"), healClusterAt(t, "away", "berlin")
	kube := templatesKube(t, class, home, away, healRequests(), locationObject("berlin", "https://192.0.2.9:8006", nil))
	seenBy := func(c *clusterv1.Cluster) string {
		t.Helper()
		at, err := classAt(ctx, kube, class, c)
		if err != nil {
			t.Fatal(err)
		}
		return at.Annotations[NodeOSTemplatesAnnotation]
	}
	if got := seenBy(away); got != "" {
		t.Errorf("before its own build, berlin sees %q", got)
	}

	p := &TemplateVersions{
		Client: ScopedClient(kube, "berlin"), Reader: kube, ClassNamespace: healNamespace, Location: "berlin",
		Proxmox: oneTemplate(t, "build-202610010000;kubehenge;rke2-rocky-10"),
	}
	if err := p.publish(ctx); err != nil {
		t.Fatal(err)
	}
	if first, own := seenBy(home), seenBy(away); first != "almalinux-10" || own != "rocky-10" {
		t.Errorf("the first sees %q, berlin %q", first, own)
	}

	// The first Proxmox VE has the line, berlin has not: its cluster asks for its own.
	if err := p.healMissing(ctx, &poolTemplates{builds: NodeImageBuilds{}}); err != nil {
		t.Fatal(err)
	}
	if got := healAsked(t, kube); len(got) != 1 || got[LocationKey(healKey, "berlin")] == "" {
		t.Errorf("requests %v", got)
	}
}

func TestEachLocationGetsItsOwnBuildJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cron := refreshCronJob()
	cron.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Env = []corev1.EnvVar{{
		Name: proxmoxAccessEnv,
		ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			Name: "first-token", Key: "token",
		}},
	}}
	stuck := &batchv1.Job{
		Namespace: "kubehenge-system", Name: "stuck",
		Labels: map[string]string{TemplateRefreshLabel: "true", LocationLabel: "berlin"},
	}
	requests := &corev1.ConfigMap{
		Namespace: "kubehenge-system", Name: TemplateRequestsName,
		Data: map[string]string{
			healKey: request(t, "dev@pve"), LocationKey(healKey, "berlin"): request(t, "dev@pve"),
			LocationKey(healKey, "paris"): request(t, "dev@pve"),
		},
	}
	kube := templatesKube(t, cron, stuck, requests)
	r := &TemplateRequests{Client: kube, Reader: kube, Namespace: "kubehenge-system"}
	if err := r.runOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var jobs batchv1.JobList
	if err := kube.List(ctx, &jobs); err != nil {
		t.Fatal(err)
	}
	tokens := map[string]string{}
	for _, j := range jobs.Items {
		if c := j.Spec.Template.Spec.Containers; len(c) > 0 {
			tokens[j.Labels[LocationLabel]] = c[0].Env[0].ValueFrom.SecretKeyRef.Name
			if id := j.Labels[LocationLabel]; id != "" && !slices.Contains(c[0].Args, "--location="+id) {
				t.Errorf("%s: %v", id, c[0].Args)
			}
		}
	}
	if len(tokens) != 2 || tokens[""] != "first-token" || tokens["paris"] != SecretOfLocation("paris", LocationBuilderUse) {
		t.Errorf("jobs by location use %v", tokens)
	}
	left := &corev1.ConfigMap{}
	if err := kube.Get(ctx, client.ObjectKeyFromObject(requests), left); err != nil {
		t.Fatal(err)
	}
	if len(left.Data) != 1 || left.Data[LocationKey(healKey, "berlin")] == "" {
		t.Errorf("only berlin's waits for its running Job, got %v", left.Data)
	}
}

func TestARefreshCountsTheClustersOfItsOwnProxmoxVE(t *testing.T) {
	t.Parallel()
	home, away := healCluster("home"), healClusterAt(t, "away", "berlin")
	for location, want := range map[string]*clusterv1.Cluster{"": home, "berlin": away} {
		r := &TemplateRefresh{Location: location, ClassNamespace: healNamespace}
		for _, c := range []*clusterv1.Cluster{home, away} {
			if r.builds(c) != (c == want) {
				t.Errorf("a refresh of %q and cluster %s", location, c.Name)
			}
		}
	}
}

func TestAFullRefreshAsksEveryLocation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	requests := &corev1.ConfigMap{Namespace: "kubehenge-system", Name: TemplateRequestsName}
	kube := templatesKube(t, requests, locationObject("berlin", "https://192.0.2.9:8006", &metav1.Condition{Status: metav1.ConditionTrue}))
	if err := AskLocationRefreshes(ctx, kube, "kubehenge-system", "schedule", day(8)); err != nil {
		t.Fatal(err)
	}
	if got := healAsked(t, kube); len(got) != 1 || !strings.Contains(got[LocationKey(RefreshRequest, "berlin")], "schedule") {
		t.Errorf("requests %v", got)
	}
}
