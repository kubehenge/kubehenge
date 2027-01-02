package provisioner

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func mirrorRecord() *ServicesRecord {
	return &ServicesRecord{Address: "192.0.2.10", CA: "ca\n", State: ServicesReady}
}

func sharing(t *testing.T, name string, variables map[string]any) *clusterv1.Cluster {
	t.Helper()
	c := &clusterv1.Cluster{}
	c.Namespace, c.Name = "team", name
	for k, v := range variables {
		if err := putVariable(c, k, v); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func TestServiceMirrorsFor(t *testing.T) {
	t.Parallel()
	on := SharedServices{Registry: true}
	all := len(registryUpstreams)
	for name, tc := range map[string]struct {
		variables map[string]any
		state     string
		want      int
	}{
		"asked":        {map[string]any{SharedServicesVariable: on}, ServicesReady, all},
		"lost":         {map[string]any{SharedServicesVariable: on}, ServicesLost, all},
		"removed":      {map[string]any{SharedServicesVariable: on}, ServicesOff, 0},
		"not asked":    {nil, ServicesReady, 0},
		"switched off": {map[string]any{SharedServicesVariable: SharedServices{}}, ServicesReady, 0},
		"own for all": {map[string]any{
			SharedServicesVariable: on, registryMirrorsVariable: []RegistryMirror{{Registry: "*"}},
		}, ServicesReady, 0},
		"own for one": {map[string]any{
			SharedServicesVariable: on, registryMirrorsVariable: []RegistryMirror{{Registry: "docker.io"}},
		}, ServicesReady, all - 1},
	} {
		record := mirrorRecord()
		record.State = tc.state
		got, err := ServiceMirrorsFor(sharing(t, name, tc.variables), record)
		if err != nil || len(got) != tc.want {
			t.Errorf("%s: %d mirrors, %v; want %d", name, len(got), err, tc.want)
		}
	}
}

func TestTalosWithMirrors(t *testing.T) {
	t.Parallel()
	node := []byte(`version: v1alpha1
machine:
  type: worker
cluster: {}
---
apiVersion: v1alpha1
kind: RegistryMirrorConfig
name: docker.io
endpoints:
  - url: https://mirror.example.com
`)
	certificate := testCABundle(t)
	want := []RegistryMirror{
		{Registry: "docker.io", Endpoints: []string{"https://192.0.2.10:32380/v2/docker.io"}, CABundle: certificate},
		{Registry: "quay.io", Endpoints: []string{"https://192.0.2.10:32380/v2/quay.io"}, CABundle: certificate},
	}
	on, changed, err := talosWithMirrors(node, want)
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	if text := string(on); !strings.Contains(text, "/v2/quay.io") || strings.Contains(text, "/v2/docker.io") ||
		!strings.Contains(text, "mirror.example.com") || !strings.Contains(text, talosTLSKind) {
		t.Fatalf("the cluster's own mirror stays and ours is added beside it:\n%s", text)
	}
	if _, again, againErr := talosWithMirrors(on, want); againErr != nil || again {
		t.Fatalf("a node that has the mirrors is left alone: %v %v", again, againErr)
	}
	off, changed, err := talosWithMirrors(on, nil)
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	if text := string(off); strings.Contains(text, "192.0.2.10") || !strings.Contains(text, "mirror.example.com") {
		t.Fatalf("switching off removes ours alone:\n%s", text)
	}
}

func TestALostRegistryLeavesTheNodesTheirMirror(t *testing.T) {
	t.Parallel()
	c := sharing(t, "lost", map[string]any{
		SharedServicesVariable: SharedServices{Registry: true},
		ServiceMirrorsVariable: []RegistryMirror{{Registry: "quay.io"}},
	})
	c.Annotations = map[string]string{ApplyServicesAnnotation: "true"}
	api := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(c).WithStatusSubresource(c).Build()
	r := &Reconciler{Client: api, Reader: api, ClassNamespace: "kubehenge-system"}
	if _, err := r.reconcileServiceMirrors(context.Background(), c.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	var after clusterv1.Cluster
	if err := api.Get(context.Background(), client.ObjectKeyFromObject(c), &after); err != nil {
		t.Fatal(err)
	}
	cond := meta.FindStatusCondition(after.Status.Conditions, ServicesConnectedCondition)
	if len(appliedServiceMirrors(&after)) != 1 || after.Annotations[ApplyServicesAnnotation] != "" || cond == nil || cond.Reason != ServicesNoRegistryReason {
		t.Errorf("%d mirrors, %v, %+v", len(appliedServiceMirrors(&after)), after.Annotations, cond)
	}
}

func TestTheRegistryIsTestedSeldom(t *testing.T) {
	t.Parallel()
	now, asked := time.Now(), 0
	r := &Reconciler{
		Now: func() time.Time { return now },
		Reach: func(context.Context, *clusterv1.Cluster, string) error {
			asked++
			return nil
		},
	}
	link := &serviceLink{cluster: sharing(t, "waiting", nil), record: *mirrorRecord()}
	test := func(want int) {
		t.Helper()
		if err := r.testReach(context.Background(), link); err != nil || asked != want {
			t.Fatalf("tested %d times, want %d: %v", asked, want, err)
		}
	}
	test(1)
	test(1)
	link.record.Address = "192.0.2.11"
	test(2)
	now = now.Add(reachEvery)
	test(3)
}

func TestANewClusterAsksBeforeTheRegistryIsThere(t *testing.T) {
	t.Parallel()
	host := sharing(t, "services", map[string]any{ServicesHostVariable: ServicesHost{Registry: RegistryService{Enabled: true}}})
	host.Spec.Topology.ClassRef.Name, host.Spec.Topology.ClassRef.Namespace = "kubehenge-k3s", "kubehenge-system"
	api := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(host).Build()
	d := &ClusterDefaulter{Hooks: &Hooks{Reader: api, ClassNamespace: "kubehenge-system"}}
	c := sharing(t, "new", nil)
	if err := d.connectNewCluster(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if shared, _, err := SharedServicesOf(c); err != nil || !shared.Registry || len(appliedServiceMirrors(c)) != 0 {
		t.Errorf("asked %+v, %v, %d mirrors", shared, err, len(appliedServiceMirrors(c)))
	}
}

type dialledNode struct{ TalosMirrorNode }

func (dialledNode) SetMirrors(context.Context, []RegistryMirror) error { return nil }

func (dialledNode) Close() error { return nil }

func TestTalosMirrorsSkipANodeThatIsNotReady(t *testing.T) {
	t.Parallel()
	c := sharing(t, "talos", nil)
	machine := func(name, address string, ready metav1.ConditionStatus) *clusterv1.Machine {
		m := &clusterv1.Machine{Namespace: c.Namespace, Name: name, Labels: map[string]string{clusterv1.ClusterNameLabel: c.Name}}
		m.Status.NodeRef.Name = name
		m.Status.Addresses = clusterv1.MachineAddresses{{Type: clusterv1.MachineInternalIP, Address: address}}
		m.Status.Conditions = []metav1.Condition{{Type: clusterv1.MachineNodeReadyCondition, Status: ready}}
		return m
	}
	secret := &corev1.Secret{
		Namespace: c.Namespace, Name: TalosconfigSecret(c.Name),
		Data: map[string][]byte{TalosconfigKey: []byte("config")},
	}
	api := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithObjects(secret, machine("up", "192.0.2.1", metav1.ConditionTrue), machine("down", "192.0.2.2", metav1.ConditionFalse)).Build()
	var dialled []string
	r := &Reconciler{Client: api, TalosMirrors: func(_ context.Context, _ []byte, address string) (TalosMirrorNode, error) {
		dialled = append(dialled, address)
		return dialledNode{}, nil
	}}
	_, err := r.setTalosMirrors(context.Background(), c, nil)
	if !slices.Equal(dialled, []string{"192.0.2.1"}) || err == nil || !strings.Contains(err.Error(), "down: not ready") {
		t.Errorf("dialled %v, %v", dialled, err)
	}
}

func TestARegistrySwitchedOffBesideTheStoreIsNotUsed(t *testing.T) {
	t.Parallel()
	written := mirrorRecord()
	written.Cluster = client.ObjectKey{Namespace: "team", Name: "services"}
	written.combine(serviceState{state: ServicesOff}, serviceState{state: ServicesReady})
	host := sharing(t, "services", nil)
	cm := &corev1.ConfigMap{Namespace: "kubehenge-system", Name: ServicesName, Data: written.data()}
	api := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(host, cm).Build()
	record, _, err := ReadServices(t.Context(), api, "kubehenge-system")
	if err != nil || record.State != ServicesReady || record.RegistryUsable() {
		t.Fatalf("record %+v, %v", record, err)
	}
	c := sharing(t, "new", nil)
	d := &ClusterDefaulter{Hooks: &Hooks{Reader: api, ClassNamespace: "kubehenge-system"}}
	if err = d.connectNewCluster(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if shared, _, serr := SharedServicesOf(c); serr != nil || shared.Registry || len(appliedServiceMirrors(c)) != 0 {
		t.Errorf("asked %+v, %v, %d mirrors", shared, serr, len(appliedServiceMirrors(c)))
	}
	delete(cm.Data, servicesRegistryKey)
	older := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(cm).Build()
	if record, _, err = ReadServices(t.Context(), older, "kubehenge-system"); err != nil || !record.RegistryUsable() {
		t.Errorf("a record without the registry's state: %+v, %v", record, err)
	}
}

func TestNoClusterIsConnectedToADeletedServicesCluster(t *testing.T) {
	t.Parallel()
	written := mirrorRecord()
	written.Cluster = client.ObjectKey{Namespace: "team", Name: "services"}
	cm := &corev1.ConfigMap{Namespace: "kubehenge-system", Name: ServicesName, Data: written.data()}
	c := sharing(t, "connected", map[string]any{
		SharedServicesVariable: SharedServices{Registry: true},
		ServiceMirrorsVariable: []RegistryMirror{{Registry: "quay.io"}},
	})
	api := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(c, cm).WithStatusSubresource(c).Build()
	r := &Reconciler{Client: api, Reader: api, ClassNamespace: "kubehenge-system"}
	if _, err := r.reconcileServiceMirrors(t.Context(), c.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	var after clusterv1.Cluster
	if err := api.Get(t.Context(), client.ObjectKeyFromObject(c), &after); err != nil {
		t.Fatal(err)
	}
	cond := meta.FindStatusCondition(after.Status.Conditions, ServicesConnectedCondition)
	if len(appliedServiceMirrors(&after)) != 1 || cond == nil || cond.Reason != ServicesNoRegistryReason {
		t.Errorf("%d mirrors, %+v", len(appliedServiceMirrors(&after)), cond)
	}
	made := sharing(t, "new", nil)
	d := &ClusterDefaulter{Hooks: &Hooks{Reader: api, ClassNamespace: "kubehenge-system"}}
	if err := d.connectNewCluster(t.Context(), made); err != nil || len(appliedServiceMirrors(made)) != 0 {
		t.Errorf("%d mirrors, %v", len(appliedServiceMirrors(made)), err)
	}
}

func TestAnUnreachableRegistryIsTestedAgain(t *testing.T) {
	t.Parallel()
	for _, class := range []string{"kubehenge-talos", "kubehenge-k3s"} {
		c := sharing(t, class, map[string]any{SharedServicesVariable: SharedServices{Registry: true}})
		c.Spec.Topology.ClassRef.Name = class
		c.Status.Conditions = []metav1.Condition{{Type: clusterv1.ClusterControlPlaneInitializedCondition, Status: metav1.ConditionTrue}}
		record := &corev1.ConfigMap{
			Namespace: "kubehenge-system", Name: ServicesName,
			Data: map[string]string{"cluster": "team/services", "addresses": "192.0.2.10", "ca.crt": "ca\n", "state": ServicesReady},
		}
		api := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(c, sharing(t, "services", nil), record).WithStatusSubresource(c).Build()
		r := &Reconciler{
			Client: api, Reader: api, ClassNamespace: "kubehenge-system",
			Reach: func(context.Context, *clusterv1.Cluster, string) error { return errors.New("no answer") },
		}
		waiting, err := r.reconcileServiceMirrors(context.Background(), c.DeepCopy())
		if err != nil || !waiting {
			t.Errorf("%s: looks again %v, %v", class, waiting, err)
		}
	}
}
