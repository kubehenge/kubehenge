package appliance

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

type locationGuests struct{ deleted []int }

func (*locationGuests) PoolMembers(context.Context, *pve.Ticket, string) ([]pve.Member, error) {
	return []pve.Member{{VMID: 9000, Node: "pve", Type: "qemu", Name: "talos", Template: 1}, {Type: "storage"}}, nil
}

func (g *locationGuests) DeleteVM(_ context.Context, _ *pve.Ticket, _ string, vmid int) error {
	g.deleted = append(g.deleted, vmid)
	return nil
}

// locationStore answers a new Location as checked and ready, and refuses to write one while broken is set.
func locationStore(t *testing.T, broken *bool, objects ...client.Object) *LocationStore {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := errors.Join(corev1.AddToScheme(scheme), clusterv1.AddToScheme(scheme)); err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, o client.Object, opts ...client.CreateOption) error {
			if u, ok := o.(*unstructured.Unstructured); ok {
				if *broken {
					return errors.New("the management cluster is away")
				}
				u.Object["status"] = map[string]any{"conditions": []any{map[string]any{
					"type": provisioner.LocationReady, "status": "True", "reason": "Ready", "lastTransitionTime": "2027-01-01T00:00:00Z",
				}}}
			}
			return c.Create(ctx, o, opts...)
		},
	}).Build()
	return &LocationStore{Client: kube, Namespace: "kubehenge-system", ClassNamespace: "kubehenge-system"}
}

func locationAppliance(t *testing.T) (*Appliance, *LocationRecord) {
	t.Helper()
	a, _, _ := backedUp(t)
	lock := "provider \"registry.opentofu.org/bpg/proxmox\" {\n}\n"
	if err := os.WriteFile(filepath.Join(a.Module, ".terraform.lock.hcl"), []byte(lock), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := a.NewLocationRecord("berlin")
	if err != nil {
		t.Fatal(err)
	}
	r.Spec.URL, r.Spec.Storages, r.Spec.Bridges, r.Spec.BootstrapStorage = "https://berlin.example:8006", []string{"local-lvm"}, []string{"vmbr0"}, "local"
	return a, r
}

func TestAStoppedLocationRunIsFinishedLaterAndRemoveLeavesNothing(t *testing.T) {
	t.Parallel()
	a, r := locationAppliance(t)
	ctx := t.Context()
	broken := true
	store := locationStore(t, &broken)
	change := &LocationChange{Record: r, Store: store, Ticket: ticket(), Passphrase: passphrase}
	if err := a.ApplyChange(ctx, &Job{}, change); err == nil {
		t.Fatal("a run that could not write the location succeeded")
	}
	kept, err := a.Location(r.ID)
	if err != nil || kept.Applied != "" || !a.HasLocationState(r.ID) {
		t.Fatalf("after the stopped run: %+v, %v", kept, err)
	}
	broken = false
	if err = a.ApplyChange(ctx, &Job{}, change); err != nil {
		t.Fatal(err)
	}
	secret := &corev1.Secret{}
	main := client.ObjectKey{Namespace: store.Namespace, Name: "location-berlin"}
	if err = store.Client.Get(ctx, main, secret); err != nil || string(secret.Data["token"]) != "kubehenge@pve!t=p" {
		t.Fatalf("the location's Secret = %q, %v", secret.Data, err)
	}
	if kept, err = a.Location(r.ID); err != nil || kept.Applied == "" {
		t.Fatalf("after the finished run: %+v, %v", kept, err)
	}

	guests := &locationGuests{}
	removal := &LocationRemoval{ID: r.ID, Record: kept, Store: store, Guests: guests, Ticket: ticket(), Passphrase: passphrase, Templates: true}
	if err = a.RemoveLocation(ctx, &Job{}, removal); err != nil {
		t.Fatal(err)
	}
	var secrets corev1.SecretList
	if err = store.Client.List(ctx, &secrets); err != nil || len(secrets.Items) != 0 {
		t.Errorf("Secrets left: %d, %v", len(secrets.Items), err)
	}
	if l, readErr := store.Read(ctx, r.ID); l != nil && !l.Deleting || readErr != nil {
		t.Errorf("the location is left: %+v, %v", l, err)
	}
	if _, err = a.Location(r.ID); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the record is left: %v", err)
	}
	if len(guests.deleted) != 1 {
		t.Errorf("templates deleted = %v", guests.deleted)
	}
}

func TestALocationWithClustersIsNotRemoved(t *testing.T) {
	t.Parallel()
	a, r := locationAppliance(t)
	cluster := &clusterv1.Cluster{Namespace: "team", Name: "web"}
	cluster.Spec.Topology.ClassRef = clusterv1.ClusterClassRef{Name: provisioner.ClassPrefix + "talos", Namespace: "kubehenge-system"}
	cluster.Spec.Topology.Variables = []clusterv1.ClusterVariable{{Name: provisioner.LocationVariable}}
	cluster.Spec.Topology.Variables[0].Value.Raw = []byte(`"berlin"`)
	store := locationStore(t, new(bool), cluster)
	err := a.RemoveLocation(t.Context(), &Job{}, &LocationRemoval{ID: r.ID, Record: r, Store: store})
	if err == nil || !strings.Contains(err.Error(), "team/web") {
		t.Fatalf("remove with a cluster = %v", err)
	}
	if _, err = store.Read(t.Context(), r.ID); apierrors.IsNotFound(err) {
		t.Error("the store lost the location")
	}
}

type locationHostFake struct {
	LocationHost

	version string
	quorate bool
}

func (h *locationHostFake) Version(context.Context, *pve.Ticket) (string, error) {
	return h.version, nil
}

func (h *locationHostFake) Status(context.Context, *pve.Ticket) (pve.ClusterStatus, error) {
	return pve.ClusterStatus{Name: "Berlin Lab", Quorate: h.quorate}, nil
}

func (*locationHostFake) AccessNames(context.Context, *pve.Ticket) (pve.Names, error) {
	return pve.Names{}, nil
}

func (*locationHostFake) Storages(context.Context, *pve.Ticket) ([]pve.Storage, error) {
	return []pve.Storage{
		{Storage: "local", Node: "pve", Content: []string{contentISO, contentImport}},
		{Storage: "local-lvm", Node: "pve", Content: []string{contentImages}},
	}, nil
}

func (*locationHostFake) Nodes(context.Context, *pve.Ticket) ([]pve.Node, error) {
	return []pve.Node{{Node: "pve", Online: true}}, nil
}

func (*locationHostFake) Bridges(context.Context, *pve.Ticket, string) ([]pve.Bridge, error) {
	return []pve.Bridge{{Bridge: "vmbr0", Gateway: "10.1.0.1"}, {Bridge: "vmbr1"}}, nil
}

func (*locationHostFake) DNS(context.Context, *pve.Ticket, string) (pve.NodeDNS, error) {
	return pve.NodeDNS{Servers: []string{"10.1.0.1"}}, nil
}

func (*locationHostFake) NextID(context.Context, *pve.Ticket) (pve.NextID, error) {
	return pve.NextID{}, nil
}

func TestForgettingALocationAbandonsItsClustersAndListsWhatIsLeft(t *testing.T) {
	t.Parallel()
	a, r := locationAppliance(t)
	ctx := t.Context()
	store := locationStore(t, new(bool))
	store.Poll, store.Wait = time.Millisecond, time.Minute
	change := &LocationChange{Record: r, Store: store, Ticket: ticket(), Passphrase: passphrase}
	if err := a.ApplyChange(ctx, &Job{}, change); err != nil {
		t.Fatal(err)
	}
	cluster := &clusterv1.Cluster{Namespace: "team", Name: "web", Finalizers: []string{"test/held"}}
	cluster.Spec.Topology.ClassRef = clusterv1.ClusterClassRef{Name: provisioner.ClassPrefix + "talos", Namespace: "kubehenge-system"}
	cluster.Spec.Topology.Variables = []clusterv1.ClusterVariable{{Name: provisioner.LocationVariable}}
	cluster.Spec.Topology.Variables[0].Value.Raw = []byte(`"berlin"`)
	if err := store.Client.Create(ctx, cluster); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	j := &Job{}
	go func() { done <- a.AbandonLocation(ctx, j, store, r.ID, "root@pam") }()
	for {
		got := &clusterv1.Cluster{}
		if err := store.Client.Get(ctx, client.ObjectKeyFromObject(cluster), got); err != nil {
			t.Fatal(err)
		}
		if provisioner.Abandoned(got) {
			if got.Annotations[provisioner.AllowDeletionAnnotation] != "root@pam" {
				t.Errorf("annotations = %v", got.Annotations)
			}
			got.Finalizers = nil
			if err := store.Client.Update(ctx, got); err != nil {
				t.Fatal(err)
			}
			break
		}
		time.Sleep(time.Millisecond)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if l, err := store.Read(ctx, r.ID); l != nil && !l.Deleting || err != nil {
		t.Errorf("the location is left: %+v, %v", l, err)
	}
	if _, err := a.Location(r.ID); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the record is left: %v", err)
	}
	if log := strings.Join(j.log, "\n"); !strings.Contains(log, "user ") {
		t.Errorf("what is left is not listed: %s", log)
	}
}

func TestTheFormOfALocationIsFilledFromIt(t *testing.T) {
	t.Parallel()
	for want, h := range map[string]*locationHostFake{"newer is needed": {version: "8.4.1", quorate: true}, "quorum": {version: "9.0.1"}} {
		if _, err := InspectLocation(t.Context(), h, ticket()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("refusal = %v, want %q", err, want)
		}
	}
	found, err := InspectLocation(t.Context(), &locationHostFake{version: "9.0.1", quorate: true}, ticket())
	if err != nil {
		t.Fatal(err)
	}
	form := FillLocation(found, &LocationRequest{})
	if err = form.Open(); err != nil {
		t.Fatal(err)
	}
	a := form.Answers
	if a.ID != "berlin-lab" || a.BootstrapStorage != "local" || a.Bridges[0] != "vmbr0" || a.Gateway != "10.1.0.1" {
		t.Errorf("answers = %+v", a)
	}
}
