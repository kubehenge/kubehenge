package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	reconciling "sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

const (
	LocationHAUse      = "ha"
	LocationRestoreUse = "restore"
	locationShare      = concurrentReconciles / 2
	locationBusyAgain  = 5 * time.Second
)

type Installation struct {
	Cluster     reconciling.Reconciler
	VMFirewall  reconciling.Reconciler
	HA          reconciling.Reconciler
	BootLogs    reconciling.Reconciler
	EtcdRestore reconciling.Reconciler
	Hooks       *Hooks
	Holds       *AddressHolds
	Loops       []manager.Runnable
}

//nolint:ireturn // Route takes any reconciler
func ofCluster(i *Installation) reconciling.Reconciler { return i.Cluster }

//nolint:ireturn // Route takes any reconciler
func ofVMFirewall(i *Installation) reconciling.Reconciler { return i.VMFirewall }

//nolint:ireturn // Route takes any reconciler
func ofHA(i *Installation) reconciling.Reconciler { return i.HA }

//nolint:ireturn // Route takes any reconciler
func ofBootLogs(i *Installation) reconciling.Reconciler { return i.BootLogs }

//nolint:ireturn // Route takes any reconciler
func ofEtcdRestore(i *Installation) reconciling.Reconciler { return i.EtcdRestore }

type LocationAccess struct {
	Location                     *Location
	Token, HAToken, RestoreToken string
}

func (a LocationAccess) Config(token string) pve.Config { return a.Location.config(token) }

type Installations struct {
	Reader    client.Reader
	Namespace string
	Build     func(LocationAccess) (*Installation, error)
	Interval  time.Duration

	mu    sync.Mutex
	built map[string]builtInstallation
}

type builtInstallation struct {
	key  string
	inst *Installation
}

func locationID(c *clusterv1.Cluster) (string, error) {
	id, err := LocationOf(c)
	if id == "" {
		id = FirstLocation
	}
	return id, err
}

func onFirst(c *clusterv1.Cluster) bool {
	id, err := locationID(c)
	return err == nil && id == FirstLocation
}

func sameLocation(a, b *clusterv1.Cluster) bool {
	at, _ := locationID(a)
	bt, _ := locationID(b)
	return at == bt
}

func (s *Installations) Of(ctx context.Context, id string) (*Installation, error) {
	u := NewLocationObject()
	if err := s.Reader.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: id}, u); err != nil {
		return nil, fmt.Errorf("reading location %s: %w", id, err)
	}
	l, err := locationFrom(u)
	if err != nil {
		return nil, err
	}
	access := LocationAccess{Location: l}
	spec, err := json.Marshal(l.Spec)
	if err != nil {
		return nil, fmt.Errorf("the spec of location %s: %w", id, err)
	}
	parts := []string{string(spec)}
	for _, t := range []struct {
		use  string
		into *string
	}{{"", &access.Token}, {LocationHAUse, &access.HAToken}, {LocationRestoreUse, &access.RestoreToken}} {
		secret := &corev1.Secret{}
		err = s.Reader.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: locationSecretName(id, t.use)}, secret)
		if client.IgnoreNotFound(err) != nil {
			return nil, fmt.Errorf("reading the Secrets of location %s: %w", id, err)
		}
		*t.into = string(secret.Data[LocationTokenKey])
		parts = append(parts, *t.into)
	}
	if access.Token == "" {
		return nil, unusableError{fmt.Errorf("location %s: the Secret %s holds no %s", id, locationSecretName(id, ""), LocationTokenKey)}
	}
	key := strings.Join(parts, "\x00")
	s.mu.Lock()
	defer s.mu.Unlock()
	if have, ok := s.built[id]; ok && have.key == key {
		return have.inst, nil
	}
	inst, err := s.Build(access)
	if err != nil {
		return nil, unusableError{fmt.Errorf("location %s: %w", id, err)}
	}
	if s.built == nil {
		s.built = map[string]builtInstallation{}
	}
	s.built[id] = builtInstallation{key: key, inst: inst}
	return inst, nil
}

func (*Installations) NeedLeaderElection() bool { return true }

func (s *Installations) Start(ctx context.Context) error {
	var wg sync.WaitGroup
	defer wg.Wait()
	running := map[string]runningLoops{}
	return every(ctx, s.Interval, func(ctx context.Context) {
		log := ctrl.LoggerFrom(ctx).WithName("locations")
		ids, err := s.ids(ctx)
		if err != nil {
			log.Error(err, "starting the loops of the locations")
			return
		}
		stopGone(running, ids)
		for _, id := range ids {
			inst, err := s.Of(ctx, id)
			if err != nil {
				// What was built before holds a token or settings the location no longer has.
				if _, unusable := errors.AsType[unusableError](err); unusable {
					stopLoops(running, id)
				}
				logFailure(log, err, "starting the loops of a location", "location", id)
				continue
			}
			if running[id].inst == inst {
				continue
			}
			if old, ok := running[id]; ok {
				old.stop()
			}
			loopCtx, stop := context.WithCancel(ctx)
			running[id] = runningLoops{inst: inst, stop: stop}
			for _, loop := range inst.Loops {
				wg.Go(func() {
					logFailure(log, loop.Start(loopCtx), "running the loops of a location", "location", id)
				})
			}
		}
	})
}

func stopGone(running map[string]runningLoops, ids []string) {
	for id := range running {
		if !slices.Contains(ids, id) {
			stopLoops(running, id)
		}
	}
}

func stopLoops(running map[string]runningLoops, id string) {
	if loops, ok := running[id]; ok {
		loops.stop()
		delete(running, id)
	}
}

type unusableError struct{ error }

func (e unusableError) Unwrap() error { return e.error }

type runningLoops struct {
	inst *Installation
	stop context.CancelFunc
}

type scopedClient struct {
	client.Client

	location string
}

func ScopedClient(c client.Client, location string) client.Client {
	return scopedClient{Client: c, location: location}
}

func (s scopedClient) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if err := s.Client.List(ctx, list, opts...); err != nil {
		return err //nolint:wrapcheck // the client's own error, as unscoped callers get it
	}
	if clusters, ok := list.(*clusterv1.ClusterList); ok {
		clusters.Items = slices.DeleteFunc(clusters.Items, func(c clusterv1.Cluster) bool {
			at, err := locationID(&c)
			return err != nil || at != s.location
		})
	}
	return nil
}

type RouteKey func(ctx context.Context, req reconciling.Request) (*clusterv1.Cluster, error)

func ClusterKey(r client.Reader) RouteKey {
	return func(ctx context.Context, req reconciling.Request) (*clusterv1.Cluster, error) {
		c := &clusterv1.Cluster{}
		if err := r.Get(ctx, req.NamespacedName, c); err != nil {
			return nil, fmt.Errorf("reading the cluster: %w", err)
		}
		return c, nil
	}
}

func MachineKey(r client.Reader) RouteKey {
	return func(ctx context.Context, req reconciling.Request) (*clusterv1.Cluster, error) {
		m := &unstructured.Unstructured{}
		m.SetGroupVersionKind(schema.GroupVersionKind{Group: infrastructureGroup, Version: proxmoxMachineVersion, Kind: kindProxmoxMachine})
		if err := r.Get(ctx, req.NamespacedName, m); err != nil {
			return nil, fmt.Errorf("reading the ProxmoxMachine: %w", err)
		}
		name := m.GetLabels()[clusterv1.ClusterNameLabel]
		if name == "" {
			return &clusterv1.Cluster{}, nil
		}
		return ClusterKey(r)(ctx, reconciling.Request{Namespace: req.Namespace, Name: name})
	}
}

type locationRoute struct {
	installations *Installations
	first         reconciling.Reconciler
	pick          func(*Installation) reconciling.Reconciler
	key           RouteKey

	mu   sync.Mutex
	busy map[string]int
	was  map[reconciling.Request]string
}

//nolint:ireturn // a controller takes any reconciler
func (s *Installations) Route(first reconciling.Reconciler, key RouteKey, pick func(*Installation) reconciling.Reconciler) reconciling.Reconciler {
	if s == nil {
		return first
	}
	return &locationRoute{installations: s, first: first, key: key, pick: pick, busy: map[string]int{}, was: map[reconciling.Request]string{}}
}

func (r *locationRoute) Reconcile(ctx context.Context, req reconciling.Request) (reconciling.Result, error) {
	cluster, err := r.key(ctx, req)
	if apierrors.IsNotFound(err) {
		return r.everywhere(ctx, req)
	}
	if err != nil {
		return reconciling.Result{}, err
	}
	id, err := locationID(cluster)
	if err != nil {
		return reconciling.Result{}, err
	}
	r.mu.Lock()
	r.was[req] = id
	r.mu.Unlock()
	share := locationShare
	if LocationAway(cluster) != "" {
		share = 1
	}
	leave, ok := r.enter(id, share)
	if !ok {
		return reconciling.Result{RequeueAfter: locationBusyAgain}, nil
	}
	defer leave()
	return r.at(ctx, id, req)
}

func (r *locationRoute) at(ctx context.Context, id string, req reconciling.Request) (reconciling.Result, error) {
	at := r.first
	if id != FirstLocation {
		inst, err := r.installations.Of(ctx, id)
		if err != nil {
			return reconciling.Result{}, err
		}
		at = r.pick(inst)
	}
	return at.Reconcile(ctx, req) //nolint:wrapcheck // the reconciler's own error
}

func (r *locationRoute) enter(id string, share int) (func(), bool) {
	r.installations.mu.Lock()
	further := len(r.installations.built)
	r.installations.mu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	if further > 0 && r.busy[id] >= share {
		return nil, false
	}
	r.busy[id]++
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.busy[id]--
	}, true
}

// A cluster that is gone names no location: what it may have left is its own name's, wherever it was.
func (r *locationRoute) everywhere(ctx context.Context, req reconciling.Request) (reconciling.Result, error) {
	r.mu.Lock()
	was, known := r.was[req]
	r.mu.Unlock()
	if known {
		return r.at(ctx, was, req)
	}
	ids, err := r.installations.ids(ctx)
	if err != nil {
		return reconciling.Result{}, err
	}
	result, err := r.first.Reconcile(ctx, req)
	errs := []error{err}
	for _, id := range ids {
		inst, err := r.installations.Of(ctx, id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		again, err := r.pick(inst).Reconcile(ctx, req)
		errs = append(errs, err)
		if again.RequeueAfter > 0 && (result.RequeueAfter == 0 || again.RequeueAfter < result.RequeueAfter) {
			result = again
		}
	}
	return result, errors.Join(errs...)
}

type TokenCalls struct {
	Serve func(ctx context.Context, request []byte) (string, error)
}

var _ TokenRunner = TokenCalls{}

func (t TokenCalls) Run(ctx context.Context, request any, timeout time.Duration) (string, error) {
	raw, err := json.Marshal(request)
	if err != nil {
		return "", fmt.Errorf("the request: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return t.Serve(ctx, raw)
}

func atLocation(name, location string) string {
	if location == "" {
		return name
	}
	return name + "-" + location
}

func (s *Installations) ids(ctx context.Context) ([]string, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(locationKind.GroupVersion().WithKind(locationKind.Kind + "List"))
	if err := s.Reader.List(ctx, list, client.InNamespace(s.Namespace)); err != nil && !meta.IsNoMatchError(err) {
		return nil, fmt.Errorf("listing the locations: %w", err)
	}
	ids := make([]string, len(list.Items))
	for i := range list.Items {
		ids[i] = list.Items[i].GetName()
	}
	return ids, nil
}
