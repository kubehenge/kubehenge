//go:build integration

package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/strategicpatch"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const capmoxNS = "proxmox-infrastructure-system"

// stopsAt fails every write from the one numbered, as a controller that dies there.
type stopsAt struct {
	client.Client

	left int
}

var errStopped = errors.New("stopped here")

func (s *stopsAt) Create(ctx context.Context, o client.Object, opts ...client.CreateOption) error {
	if err := s.write(); err != nil {
		return err
	}
	return s.Client.Create(ctx, o, opts...)
}

func (s *stopsAt) Update(ctx context.Context, o client.Object, opts ...client.UpdateOption) error {
	if err := s.write(); err != nil {
		return err
	}
	return s.Client.Update(ctx, o, opts...)
}

func (s *stopsAt) Patch(ctx context.Context, o client.Object, p client.Patch, opts ...client.PatchOption) error {
	if err := s.write(); err != nil {
		return err
	}
	return s.Client.Patch(ctx, o, p, opts...)
}

func (s *stopsAt) write() error {
	s.left--
	if s.left < 0 {
		return errStopped
	}
	return nil
}

func capmoxBeforeTheRelay(ctx context.Context, t *testing.T, c client.Client) {
	t.Helper()
	ns := &corev1.Namespace{Name: capmoxNS}
	if err := c.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	labels := map[string]string{"app": "capmox"}
	d := &appsv1.Deployment{
		Namespace: capmoxNS, Name: capmoxDeployment,
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					InitContainers: []corev1.Container{{Name: locationRelayName, Image: "registry.example/kubehenge:v1"}},
					Containers:     []corev1.Container{{Name: "manager", Image: "registry.example/capmox:v1"}},
				},
			},
		},
	}
	own := map[string]string{"PROXMOX_URL": "https://pve.example.org:8006", "PROXMOX_TOKEN": "a@pve!b", "PROXMOX_SECRET": "s", "ClusterTopology": "true"}
	vars := &corev1.Secret{Namespace: capmoxNS, Name: capmoxVariables, Annotations: map[string]string{relaySignInAnnotation: "relay"}, StringData: own}
	rendered := &corev1.Secret{Namespace: capmoxNS, Name: capmoxOwnSignIn, StringData: map[string]string{"url": "u", "token": "t", "secret": "s"}}
	// One made by hand, paused, one of a class, whose reference the class gave it.
	hand := signInCluster("byhand", nil)
	hand.SetAnnotations(map[string]string{"cluster.x-k8s.io/paused": "true"})
	classed := signInCluster("web-abc12", map[string]any{"name": "web.capmox"})
	classed.SetLabels(map[string]string{"cluster.x-k8s.io/cluster-name": "web"})
	for _, o := range []client.Object{d, vars, rendered, hand, classed} {
		// The module's chart, which the API server starts with, has the variables already.
		if err := c.Delete(ctx, o); err != nil && !apierrors.IsNotFound(err) {
			t.Fatal(err)
		}
		if err := c.Create(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	rollOut(ctx, t, c)
}

func signInCluster(name string, ref map[string]any) *unstructured.Unstructured {
	spec := map[string]any{
		"allowedNodes": []any{"pve"}, "dnsServers": []any{"192.0.2.1"},
		"ipv4Config": map[string]any{"addresses": []any{"192.0.2.10-192.0.2.20"}, "prefix": int64(24), "gateway": "192.0.2.1"},
	}
	if ref != nil {
		spec["credentialsRef"] = ref
	}
	pc := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
	pc.SetGroupVersionKind(signInClusterGVK)
	pc.SetNamespace("team-a")
	pc.SetName(name)
	return pc
}

func rollOut(ctx context.Context, t *testing.T, c client.Client) {
	t.Helper()
	d := &appsv1.Deployment{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: capmoxNS, Name: capmoxDeployment}, d); err != nil {
		t.Fatal(err)
	}
	d.Status = appsv1.DeploymentStatus{ObservedGeneration: d.Generation, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1}
	if err := c.Status().Update(ctx, d); err != nil {
		t.Fatal(err)
	}
}

func secretStrings(ctx context.Context, t *testing.T, c client.Client, ns, name string) map[string]string {
	t.Helper()
	s := &corev1.Secret{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, s); apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for k, v := range s.Data {
		out[k] = string(v)
	}
	return out
}

// capmox works as long as it has its own sign-in, or every ProxmoxCluster has one through the relay.
func checkCapmoxWorks(ctx context.Context, t *testing.T, s *CapmoxSignIn, c client.Client) {
	t.Helper()
	if secretStrings(ctx, t, c, capmoxNS, capmoxOwnSignIn)["url"] != "" {
		return
	}
	clusters, err := s.proxmoxClusters(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range clusters {
		key, set := signInRef(&clusters[i])
		if !set || secretStrings(ctx, t, c, key.Namespace, key.Name)["url"] != "http://127.0.0.1:8006/location/local" {
			t.Fatalf("capmox has no sign-in of its own, and %s none through the relay", clusters[i].GetName())
		}
	}
}

func TestIntegrationCapmoxSignInStopsAtEachStep(t *testing.T) { //nolint:paralleltest // starts an API server and ends every child process of the binary after it
	through := false
	stop := 0
	for ; !through && !t.Failed(); stop++ {
		t.Run(strconv.Itoa(stop), func(t *testing.T) { through = stopsAtWrite(t, stop) })
	}
	if stop < 6 {
		t.Fatalf("only %d writes", stop-1)
	}
}

// It reports whether the first run got through without reaching the stop.
func stopsAtWrite(t *testing.T, stop int) bool {
	t.Helper()
	ctx := t.Context()
	c := startAPI(t)
	capmoxBeforeTheRelay(ctx, t, c)
	s := &CapmoxSignIn{Client: &stopsAt{Client: c, left: stop}, Reader: c, Namespace: capmoxNS}
	first := s.RunOnce(ctx)
	checkCapmoxWorks(ctx, t, s, c)
	s.Client = c
	for range 3 {
		if err := s.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		checkCapmoxWorks(ctx, t, s, c)
	}
	vars := secretStrings(ctx, t, c, capmoxNS, capmoxVariables)
	if !maps.Equal(vars, map[string]string{"ClusterTopology": "true"}) || secretStrings(ctx, t, c, capmoxNS, capmoxOwnSignIn)["token"] != "" {
		t.Fatalf("capmox still has its sign-in: %v", vars)
	}
	d := &appsv1.Deployment{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: capmoxNS, Name: capmoxDeployment}, d); err != nil {
		t.Fatal(err)
	}
	if d.Spec.Template.Annotations[signInRestartAnnotation] == "" {
		t.Fatal("capmox was not restarted")
	}
	if secretStrings(ctx, t, c, "team-a", "byhand.capmox") == nil {
		t.Fatal("no Secret for the cluster made by hand")
	}
	return first == nil
}

func TestIntegrationCapmoxSignInRollBackAndRemoval(t *testing.T) { //nolint:paralleltest // starts an API server and ends every child process of the binary after it
	ctx := t.Context()
	c := startAPI(t)
	capmoxBeforeTheRelay(ctx, t, c)
	s := &CapmoxSignIn{Client: c, Reader: c, Namespace: capmoxNS}
	// The earlier release's apply: the sign-in back in the variables and the annotation gone.
	vars := &corev1.Secret{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: capmoxNS, Name: capmoxVariables}, vars); err != nil {
		t.Fatal(err)
	}
	vars.Annotations = nil
	if err := c.Update(ctx, vars); err != nil {
		t.Fatal(err)
	}
	if err := s.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if secretStrings(ctx, t, c, capmoxNS, capmoxVariables)["PROXMOX_SECRET"] != "s" || secretStrings(ctx, t, c, capmoxNS, capmoxOwnSignIn)["secret"] != "s" {
		t.Fatal("a roll-back's sign-in was removed")
	}

	// capmox holds the Secret. The ProxmoxCluster is then removed by force.
	held := &corev1.Secret{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: "team-a", Name: "byhand.capmox"}, held); err != nil {
		t.Fatal(err)
	}
	held.Finalizers = []string{capmoxSecretFinalizer}
	if err := c.Update(ctx, held); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, held); err != nil {
		t.Fatal(err)
	}
	if err := s.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if secretStrings(ctx, t, c, "team-a", "byhand.capmox") == nil {
		t.Fatal("the Secret of a ProxmoxCluster that still stands was released")
	}
	if err := c.Delete(ctx, signInCluster("byhand", nil)); err != nil {
		t.Fatal(err)
	}
	if err := s.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if secretStrings(ctx, t, c, "team-a", "byhand.capmox") != nil {
		t.Fatal("the orphaned Secret is still held")
	}
}

// The module's apply is a Helm upgrade, which patches a Secret with the three-way strategic merge of
// the manifests' stringData and the live object. A key the new manifest drops stays in the data.
func TestIntegrationCapmoxSignInOutlastsTheModulesUpgrade(t *testing.T) { //nolint:paralleltest // starts an API server and ends every child process of the binary after it
	ctx := t.Context()
	c := startAPI(t)
	key := client.ObjectKey{Namespace: "team-a", Name: capmoxVariables}
	manifest := func(data map[string]string) *corev1.Secret {
		return &corev1.Secret{
			APIVersion: "v1", Kind: "Secret",
			Namespace: key.Namespace, Name: key.Name, Type: corev1.SecretTypeOpaque, StringData: data,
		}
	}
	was := manifest(map[string]string{"PROXMOX_URL": "u", "PROXMOX_TOKEN": "t", "PROXMOX_SECRET": "s", "ClusterTopology": "true"})
	will := manifest(map[string]string{"ClusterTopology": "true"})
	will.Annotations = map[string]string{relaySignInAnnotation: "relay"}
	if err := c.Create(ctx, was.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	live := &corev1.Secret{}
	if err := c.Get(ctx, key, live); err != nil {
		t.Fatal(err)
	}
	live.TypeMeta = was.TypeMeta
	var raw [3][]byte
	for i, o := range []*corev1.Secret{was, will, live} {
		var err error
		if raw[i], err = json.Marshal(o); err != nil {
			t.Fatal(err)
		}
	}
	meta, err := strategicpatch.NewPatchMetaFromStruct(&corev1.Secret{})
	if err != nil {
		t.Fatal(err)
	}
	patch, err := strategicpatch.CreateThreeWayMergePatch(raw[0], raw[1], raw[2], meta, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Patch(ctx, live, client.RawPatch(types.StrategicMergePatchType, patch)); err != nil {
		t.Fatal(err)
	}
	got := secretStrings(ctx, t, c, key.Namespace, key.Name)
	if got["PROXMOX_URL"] != "u" || got["PROXMOX_TOKEN"] != "t" || got["PROXMOX_SECRET"] != "s" {
		t.Fatalf("the patch %s took capmox's sign-in: %v", patch, got)
	}
	if err := c.Get(ctx, key, live); err != nil || live.Annotations[relaySignInAnnotation] == "" {
		t.Fatalf("no annotation after the upgrade: %v", err)
	}
}
