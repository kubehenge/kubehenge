package provisioner

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestAChangedObjectIsReadAgainWithoutAnError(t *testing.T) {
	t.Parallel()
	conflict := apierrors.NewConflict(schema.GroupResource{Resource: "clusters"}, "web", errors.New("modified"))
	other := errors.New("forbidden")
	got, err := quietWait(t.Context(), ctrl.Result{}, fmt.Errorf("adding the finalizer: %w", conflict))
	if err != nil || got.RequeueAfter != conflictWait {
		t.Errorf("a conflict gave %v, %v; want a later look", got, err)
	}
	if _, err := quietWait(t.Context(), ctrl.Result{}, errors.Join(conflict, other)); !errors.Is(err, other) {
		t.Errorf("a conflict beside another failure gave %v; want the failure", err)
	}
	var lines []string
	log := funcr.New(func(_, args string) { lines = append(lines, args) }, funcr.Options{})
	logFailure(log, conflict, "a round")
	logFailure(log, errors.New("Get \"https://10.0.0.20:6443/api\": EOF"), "a round")
	logFailure(log, other, "a round")
	if len(lines) != 3 || strings.Contains(lines[0], `"error"=`) || strings.Contains(lines[1], `"error"=`) || !strings.Contains(lines[2], `"error"="forbidden"`) {
		t.Errorf("logged %q; want only the last as an error", lines)
	}
}

func TestNotThereYet(t *testing.T) {
	t.Parallel()
	dial := &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"refused", fmt.Errorf("listing nodes: %w", dial), true},
		{"no route", fmt.Errorf("reading: %w", &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.EHOSTUNREACH)}), true},
		{"timeout", fmt.Errorf("reading: %w", &net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}), true},
		{"discovery text", errors.New("failed to get server groups: Get \"https://10.0.0.20:6443/api\": dial tcp 10.0.0.20:6443: connect: connection refused"), true},
		{"no route text", errors.New("failed to get server groups: dial tcp 10.0.0.20:6443: connect: no route to host"), true},
		{"i/o timeout text", errors.New("Get \"https://10.0.0.20:6443/api\": dial tcp 10.0.0.20:6443: i/o timeout"), true},
		{"connection cut", errors.New("Get \"https://10.0.0.20:6443/api\": read tcp 10.0.0.9:51000->10.0.0.20:6443: read: connection reset by peer"), true},
		{"closed", errors.New("Get \"https://10.0.0.20:6443/api\": EOF"), true},
		{"connection dropped", errors.New("failed to get server groups: Get \"https://10.0.0.20:6443/api?timeout=30s\": http2: client connection force closed via ClientConn.Close"), true},
		{"connection lost", errors.New("Get \"https://10.0.0.20:6443/api\": http2: client connection lost"), true},
		{"etcd elects", errors.New("etcdserver: leader changed"), true},
		{"webhook without endpoints", apierrors.NewInternalError(errors.New("failed calling webhook \"x.example.com\": no endpoints available for service \"webhook\"")), true},
		{"webhook refuses", apierrors.NewInternalError(errors.New("failed calling webhook \"x.example.com\": Post \"https://webhook:443/\": dial tcp 10.1.0.1:443: connect: connection refused")), true},
		{"joined waits", errors.Join(dial, errors.New("dial tcp: i/o timeout")), true},
		{"forbidden", apierrors.NewForbidden(schema.GroupResource{Resource: "nodes"}, "n", errors.New("no")), false},
		{"invalid", apierrors.NewBadRequest("a bad object"), false},
		{"joined with a real error", errors.Join(dial, apierrors.NewBadRequest("a bad object")), false},
	} {
		if got := notThereYet(tc.err); got != tc.want {
			t.Errorf("%s: notThereYet = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func taintFixture(t *testing.T, listErr error) (*TaintReconciler, ctrl.Request) {
	t.Helper()
	initialised := true
	cluster := &clusterv1.Cluster{
		Name: "web", Namespace: "default", UID: "uid",
		Spec:   clusterv1.ClusterSpec{Topology: clusterv1.Topology{ClassRef: clusterv1.ClusterClassRef{Name: ClassPrefix + "talos", Namespace: "default"}}},
		Status: clusterv1.ClusterStatus{Initialization: clusterv1.ClusterInitializationStatus{ControlPlaneInitialized: &initialised}},
	}
	kube := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(cluster).Build()
	inside := fake.NewClientBuilder().WithScheme(remoteScheme).Build()
	workload := interceptor.NewClient(inside, interceptor.Funcs{List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error { return listErr }})
	r := &TaintReconciler{
		Client: kube, ClassNamespace: "default",
		Remotes: &Remotes{byCluster: map[string]remote{remoteKey(cluster): {client: workload, until: time.Now().Add(time.Hour)}}},
	}
	return r, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cluster)}
}

func TestReconcileWaitsQuietlyForARefusingWorkloadAPI(t *testing.T) {
	t.Parallel()
	r, req := taintFixture(t, &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)})
	result, err := r.Reconcile(t.Context(), req)
	if err != nil {
		t.Fatalf("Reconcile returned %v, want no error", err)
	}
	if result.RequeueAfter != peerWait {
		t.Errorf("RequeueAfter = %v, want %v", result.RequeueAfter, peerWait)
	}
}

func TestReconcileReturnsARealError(t *testing.T) {
	t.Parallel()
	r, req := taintFixture(t, apierrors.NewForbidden(schema.GroupResource{Resource: "nodes"}, "", errors.New("no")))
	if _, err := r.Reconcile(t.Context(), req); !apierrors.IsForbidden(err) {
		t.Fatalf("Reconcile returned %v, want the forbidden error", err)
	}
}
