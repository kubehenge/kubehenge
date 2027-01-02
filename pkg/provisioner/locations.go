package provisioner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

const (
	LocationVariable = "location"
	LocationLabel    = "kubehenge.dev/location"
	FirstLocation    = "local"

	LocationReady          = "Ready"
	LocationReachable      = "Reachable"
	LocationTokenAccepted  = "TokenAccepted"
	LocationRightsComplete = "RightsComplete"

	LocationTokenKey       = "token"
	LocationCapmoxTokenKey = "capmoxToken"

	locationsSecretName = "kubehenge-locations" //nolint:gosec // the name of a Secret, not a credential

	locationReadTimeout  = 10 * time.Second
	locationWriteTimeout = 30 * time.Second
	locationProbeBudget  = 25 * time.Second
)

var locationKind = schema.GroupVersionKind{Group: "kubehenge.dev", Version: "v1beta1", Kind: "Location"}

type LocationSpec struct {
	DisplayName       string   `json:"displayName,omitempty"`
	URL               string   `json:"url"`
	FallbackURLs      []string `json:"fallbackURLs,omitempty"`
	ClusterURL        string   `json:"clusterURL,omitempty"`
	CACertificate     string   `json:"caCertificate,omitempty"`
	Insecure          bool     `json:"insecure,omitempty"`
	Region            string   `json:"region,omitempty"`
	WorkloadPool      string   `json:"workloadPool,omitempty"`
	TemplatePool      string   `json:"templatePool,omitempty"`
	Storages          []string `json:"storages,omitempty"`
	BootstrapStorage  string   `json:"bootstrapStorage,omitempty"`
	Bridges           []string `json:"bridges,omitempty"`
	ManagementSources []string `json:"managementSources,omitempty"`
	HA                bool     `json:"ha,omitempty"`
	EtcdRestore       bool     `json:"etcdRestore,omitempty"`

	TemplateBuilder *LocationTemplateBuilder `json:"templateBuilder,omitempty"`
}

type LocationTemplateBuilder struct {
	Node          string `json:"node,omitempty"`
	Storage       string `json:"storage,omitempty"`
	ImportStorage string `json:"importStorage,omitempty"`
	ISOStorage    string `json:"isoStorage,omitempty"`
}

type LocationStatus struct {
	Conditions    []metav1.Condition `json:"conditions,omitempty"`
	LastReachable *metav1.Time       `json:"lastReachable,omitempty"`
	Version       string             `json:"version,omitempty"`
}

type Location struct {
	ID       string
	Spec     LocationSpec
	Status   LocationStatus
	Deleting bool
}

func NewLocationObject() *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(locationKind)
	return u
}

func locationFrom(u *unstructured.Unstructured) (*Location, error) {
	var body struct {
		Spec   LocationSpec   `json:"spec"`
		Status LocationStatus `json:"status"`
	}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &body); err != nil {
		return nil, fmt.Errorf("reading location %s: %w", u.GetName(), err)
	}
	l := &Location{ID: u.GetName(), Spec: body.Spec, Status: body.Status, Deleting: !u.GetDeletionTimestamp().IsZero()}
	if l.Spec.Region == "" {
		l.Spec.Region = l.ID
	}
	if l.Spec.WorkloadPool == "" {
		l.Spec.WorkloadPool = "kubehenge"
	}
	return l, nil
}

func ReadLocation(ctx context.Context, r client.Reader, namespace, id string) (*Location, error) {
	u := NewLocationObject()
	if err := r.Get(ctx, client.ObjectKey{Namespace: namespace, Name: id}, u); err != nil {
		return nil, fmt.Errorf("reading location %s: %w", id, err)
	}
	return locationFrom(u)
}

func LocationOf(c *clusterv1.Cluster) (string, error) {
	id, _, err := optionalVariable[string](c, LocationVariable)
	return id, err
}

func (r *Reconciler) labelLocation(ctx context.Context, cluster *clusterv1.Cluster) error {
	id, err := LocationOf(cluster)
	if err != nil || id == "" || cluster.Labels[LocationLabel] == id {
		return err
	}
	patch := client.MergeFrom(cluster.DeepCopy())
	metav1.SetMetaDataLabel(&cluster.ObjectMeta, LocationLabel, id)
	if err := r.Client.Patch(ctx, cluster, patch); err != nil {
		return fmt.Errorf("labelling the cluster's location: %w", err)
	}
	return nil
}

func (l *Location) NotReady() string {
	if l.Deleting {
		return "it is being removed"
	}
	ready := meta.FindStatusCondition(l.Status.Conditions, LocationReady)
	switch {
	case ready == nil:
		return "it has not been checked yet"
	case ready.Status != metav1.ConditionTrue:
		return ready.Message
	}
	return ""
}

// LocationAccountsAnnotation marks a Location whose accounts Kubehenge made on its Proxmox VE.
const LocationAccountsAnnotation = "kubehenge.dev/accounts"

// LocationFinalizer holds a Location until its clusters and accounts are gone.
const LocationFinalizer = "kubehenge.dev/location"

// SecretOfLocation names a location's Secret for one use, "" for the main one.
func SecretOfLocation(id, use string) string { return locationSecretName(id, use) }

// A dot, which a location's name cannot hold, so no location's Secret is another's.
func locationSecretName(id, use string) string {
	if use == "" {
		return "location-" + id
	}
	return "location-" + id + "." + use
}

func (a LocationAccess) Unusable(use string, cause error) error {
	return fmt.Errorf("location %s: the Secret %s holds no usable %s: %w",
		a.Location.ID, locationSecretName(a.Location.ID, use), LocationTokenKey, cause)
}

func (l *Location) config(token string) pve.Config {
	return pve.Config{
		URL: strings.TrimSuffix(l.Spec.URL, "/"), Token: token, Insecure: l.Spec.Insecure,
		Remote: &pve.Remote{CA: []byte(l.Spec.CACertificate), ReadTimeout: locationReadTimeout, WriteTimeout: locationWriteTimeout},
	}
}

type LocationKeeper struct {
	Client          client.Client
	Reader          client.Reader
	Namespace       string
	ClassNamespace  string
	CapmoxNamespace string
	ClusterGroup    string
	Interval        time.Duration
	Now             func() time.Time

	Pools *LocationPools

	relay sync.Mutex
}

func (k *LocationKeeper) Start(ctx context.Context) error {
	return every(ctx, k.Interval, func(ctx context.Context) {
		logFailure(ctrl.LoggerFrom(ctx).WithName("locations"), k.RunOnce(ctx), "keeping the locations")
	})
}

func (k *LocationKeeper) RunOnce(ctx context.Context) error {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(locationKind.GroupVersion().WithKind(locationKind.Kind + "List"))
	if err := k.Reader.List(ctx, list, client.InNamespace(k.Namespace)); err != nil {
		if meta.IsNoMatchError(err) {
			return nil
		}
		return fmt.Errorf("listing the locations: %w", err)
	}
	errs := make([]error, len(list.Items))
	var wg sync.WaitGroup
	for i := range list.Items {
		wg.Go(func() { errs[i] = k.keep(ctx, &list.Items[i]) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (k *LocationKeeper) keep(ctx context.Context, u *unstructured.Unstructured) error {
	l, err := locationFrom(u)
	if err != nil {
		return err
	}
	if l.Deleting {
		return k.remove(ctx, u, l)
	}
	if !controllerutil.ContainsFinalizer(u, LocationFinalizer) {
		patch := client.MergeFrom(u.DeepCopy())
		controllerutil.AddFinalizer(u, LocationFinalizer)
		if err = k.Client.Patch(ctx, u, patch); err != nil {
			return fmt.Errorf("adding the finalizer of location %s: %w", l.ID, err)
		}
	}
	secret := &corev1.Secret{}
	err = k.Reader.Get(ctx, client.ObjectKey{Namespace: k.Namespace, Name: locationSecretName(l.ID, "")}, secret)
	if client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("reading the Secret of location %s: %w", l.ID, err)
	}
	relayErr := k.giveRelay(ctx, l, secret)
	probe, cancel := context.WithTimeout(ctx, locationProbeBudget)
	defer cancel()
	found := k.probe(probe, l, string(secret.Data[LocationTokenKey]))
	var poolErr error
	if k.Pools != nil {
		poolErr = k.Pools.ensure(ctx, k.Pools.location(l.ID))
	}
	return errors.Join(relayErr, poolErr, k.writeStatus(ctx, u, l, &found))
}

func (k *LocationKeeper) remove(ctx context.Context, u *unstructured.Unstructured, l *Location) error {
	if !controllerutil.ContainsFinalizer(u, LocationFinalizer) {
		return nil
	}
	using, err := ClustersOn(ctx, k.Reader, k.ClassNamespace, l.ID)
	if err != nil {
		return err
	}
	if len(using) > 0 {
		return k.holdDeletion(ctx, u, l, "InUse", "waiting for its clusters to be deleted: "+strings.Join(using, ", "))
	}
	kept, err := k.keepsAccounts(ctx, u, l.ID)
	if err != nil {
		return err
	}
	if kept {
		return k.holdDeletion(ctx, u, l, "AccountsLeft", "its accounts are still on that Proxmox VE: run kubehenge location remove "+
			l.ID+", or kubehenge location forget "+l.ID+" if it is gone")
	}
	if err := k.writeRelay(ctx, l.ID, nil); err != nil {
		return err
	}
	if k.Pools != nil {
		logFailure(ctrl.LoggerFrom(ctx), k.Pools.drop(ctx, k.Pools.location(l.ID)), "removing the pool of location "+l.ID)
	}
	patch := client.MergeFrom(u.DeepCopy())
	controllerutil.RemoveFinalizer(u, LocationFinalizer)
	if err := client.IgnoreNotFound(k.Client.Patch(ctx, u, patch)); err != nil {
		return fmt.Errorf("letting location %s go: %w", l.ID, err)
	}
	return nil
}

func (k *LocationKeeper) holdDeletion(ctx context.Context, u *unstructured.Unstructured, l *Location, reason, message string) error {
	status := l.Status
	status.Conditions = slices.Clone(status.Conditions)
	meta.SetStatusCondition(&status.Conditions, metav1.Condition{Type: LocationReady, Status: metav1.ConditionFalse, Reason: reason, Message: message})
	return k.patchStatus(ctx, u, l.ID, &status)
}

// keepsAccounts holds while the token of accounts that were made is still kept.
func (k *LocationKeeper) keepsAccounts(ctx context.Context, u *unstructured.Unstructured, id string) (bool, error) {
	if _, made := u.GetAnnotations()[LocationAccountsAnnotation]; !made {
		return false, nil
	}
	secret := &corev1.Secret{}
	err := k.Reader.Get(ctx, client.ObjectKey{Namespace: k.Namespace, Name: locationSecretName(id, "")}, secret)
	if client.IgnoreNotFound(err) != nil {
		return false, fmt.Errorf("reading the Secret of location %s: %w", id, err)
	}
	return len(secret.Data[LocationTokenKey]) > 0, nil
}

// ClustersOn names the clusters on a location, as namespace/name.
func ClustersOn(ctx context.Context, r client.Reader, classNamespace, id string) ([]string, error) {
	return (&LocationKeeper{Reader: r, ClassNamespace: classNamespace}).clustersOn(ctx, id)
}

func (k *LocationKeeper) clustersOn(ctx context.Context, id string) ([]string, error) {
	clusters, err := k.clustersAt(ctx, id)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range clusters {
		out = append(out, c.Namespace+"/"+c.Name)
	}
	slices.Sort(out)
	return out, nil
}

func (k *LocationKeeper) clustersAt(ctx context.Context, id string) ([]*clusterv1.Cluster, error) {
	clusters := &clusterv1.ClusterList{}
	if err := k.Reader.List(ctx, clusters); err != nil {
		return nil, fmt.Errorf("listing the clusters: %w", err)
	}
	var out []*clusterv1.Cluster
	for i := range clusters.Items {
		c := &clusters.Items[i]
		if at, err := LocationOf(c); err == nil && at == id && Owns(c, k.ClassNamespace) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (k *LocationKeeper) giveRelay(ctx context.Context, l *Location, secret *corev1.Secret) error {
	id, token, ok := strings.Cut(string(secret.Data[LocationCapmoxTokenKey]), "=")
	if !ok {
		return nil
	}
	return k.writeRelay(ctx, l.ID, map[string]string{
		"url": strings.TrimSuffix(l.Spec.URL, "/"), "fallbacks": strings.Join(l.Spec.FallbackURLs, ","),
		"ca": l.Spec.CACertificate, "insecure": strconv.FormatBool(l.Spec.Insecure), "token": id, "secret": token,
	})
}

func (k *LocationKeeper) writeRelay(ctx context.Context, id string, values map[string]string) error {
	if k.CapmoxNamespace == "" {
		return nil
	}
	k.relay.Lock()
	defer k.relay.Unlock()
	secret := &corev1.Secret{}
	if err := k.Reader.Get(ctx, client.ObjectKey{Namespace: k.CapmoxNamespace, Name: locationsSecretName}, secret); err != nil {
		if apierrors.IsNotFound(err) && values == nil {
			return nil
		}
		return fmt.Errorf("reading the relay's Secret: %w", err)
	}
	data := maps.Clone(secret.Data)
	if data == nil {
		data = map[string][]byte{}
	}
	maps.DeleteFunc(data, func(key string, _ []byte) bool { return strings.HasPrefix(key, id+".") })
	for key, value := range values {
		data[id+"."+key] = []byte(value)
	}
	if maps.EqualFunc(data, secret.Data, slices.Equal[[]byte]) {
		return nil
	}
	secret.Data = data
	if err := k.Client.Update(ctx, secret); err != nil {
		return fmt.Errorf("writing the relay's Secret: %w", err)
	}
	return nil
}

type locationProbe struct {
	version              string
	reach, token, rights error
}

func (k *LocationKeeper) probe(ctx context.Context, l *Location, token string) locationProbe {
	if token == "" {
		missing := fmt.Errorf("the Secret %s holds no %s", locationSecretName(l.ID, ""), LocationTokenKey)
		return locationProbe{reach: answers(ctx, new(l.config(""))), token: missing, rights: missing}
	}
	c, err := pve.Connect(l.config(token))
	if err != nil {
		return locationProbe{reach: err, token: err, rights: err}
	}
	var version struct {
		Version string `json:"version"`
	}
	if err := c.Get(ctx, "/version", &version); err != nil {
		if pve.Unauthenticated(err) {
			return locationProbe{token: err, rights: err}
		}
		return locationProbe{reach: err, token: err, rights: err}
	}
	needs := ControllerNeeds(&Places{WorkloadPool: l.Spec.WorkloadPool, TemplatePool: l.Spec.TemplatePool, ClusterGroup: k.ClusterGroup, Storages: l.Spec.Storages})
	return locationProbe{version: version.Version, rights: missingRights(ctx, AskPermissions(c), needs)}
}

// answers says whether anything answers at a location's address, without signing in.
func answers(ctx context.Context, cfg *pve.Config) error {
	u, transport, err := cfg.Upstream()
	if err != nil {
		return err //nolint:wrapcheck // names the address
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String()+"/api2/json/version", http.NoBody)
	if err != nil {
		return fmt.Errorf("asking %s: %w", cfg.URL, err)
	}
	res, err := transport.RoundTrip(req)
	if err != nil {
		return fmt.Errorf("asking %s: %w", cfg.URL, err)
	}
	_ = res.Body.Close()
	return nil
}

func missingRights(ctx context.Context, ask func(context.Context, []string) (Permissions, error), needs []Need) error {
	paths := make([]string, len(needs))
	for i, n := range needs {
		paths[i] = n.Path
	}
	slices.Sort(paths)
	has, err := ask(ctx, slices.Compact(paths))
	if err != nil {
		return err
	}
	var missing []string
	for _, n := range needs {
		if _, held := has[n.Path][n.Privilege]; !held {
			missing = append(missing, n.Privilege+" on "+n.Path)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the token lacks %s", strings.Join(missing, ", "))
	}
	return nil
}

func (k *LocationKeeper) writeStatus(ctx context.Context, u *unstructured.Unstructured, l *Location, found *locationProbe) error {
	status := l.Status
	status.Conditions = slices.Clone(status.Conditions)
	var why string
	for _, c := range []struct {
		kind, failed string
		err          error
	}{{LocationReachable, "Unreachable", found.reach}, {LocationTokenAccepted, "TokenRefused", found.token}, {LocationRightsComplete, "RightsMissing", found.rights}} {
		set := metav1.Condition{Type: c.kind, Status: metav1.ConditionTrue, Reason: c.kind, ObservedGeneration: u.GetGeneration(), LastTransitionTime: metav1.NewTime(k.now())}
		if c.err != nil {
			set.Status, set.Reason, set.Message = metav1.ConditionFalse, c.failed, pve.Reason(c.err)
			if why == "" {
				why = set.Message
			}
		}
		meta.SetStatusCondition(&status.Conditions, set)
	}
	ready := metav1.Condition{Type: LocationReady, Status: metav1.ConditionTrue, Reason: LocationReady, ObservedGeneration: u.GetGeneration()}
	if why != "" {
		ready.Status, ready.Reason, ready.Message = metav1.ConditionFalse, "NotReady", why
	}
	meta.SetStatusCondition(&status.Conditions, ready)
	if found.reach == nil {
		// Before the status says it is back, so a failed touch is tried again.
		if _, back := l.UnreachableSince(k.now()); back {
			if err := k.touchReturned(ctx, l.ID); err != nil {
				return err
			}
		}
		at := metav1.NewTime(k.now().Truncate(time.Minute))
		status.LastReachable = &at
	}
	if found.version != "" {
		status.Version = found.version
	}
	var held error
	if since, away := unreachableSince(status.Conditions, k.now()); away {
		held = k.holdClusters(ctx, l, since)
	}
	return errors.Join(held, k.patchStatus(ctx, u, l.ID, &status))
}

func (k *LocationKeeper) patchStatus(ctx context.Context, u *unstructured.Unstructured, id string, status *LocationStatus) error {
	body, err := runtime.DefaultUnstructuredConverter.ToUnstructured(status)
	if err != nil {
		return fmt.Errorf("the status of location %s: %w", id, err)
	}
	patch := client.MergeFrom(u.DeepCopy())
	u.Object["status"] = body
	if err := client.IgnoreNotFound(k.Client.Status().Patch(ctx, u, patch)); err != nil {
		return fmt.Errorf("writing the status of location %s: %w", id, err)
	}
	return nil
}
