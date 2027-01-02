package provisioner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/events"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

const (
	AutoscalerVariable         = "autoscaler"
	AutoscalerRole             = "kubehenge-autoscaler"
	AutoscalerPolicy           = "kubehenge-autoscaler"
	ClusterNamespaceLabel      = "kubehenge.dev/cluster-namespace"
	ClusterNameLabel           = "kubehenge.dev/cluster-name"
	PlacementManagement        = "management"
	PlacementWorkload          = "workload"
	DefaultAutoscalerNamespace = "kubehenge-autoscaler"
	AutoscalerFinalizer        = "kubehenge.dev/autoscaler"
)

const (
	autoscalerAccount             = "kubehenge-" + string(IdentityAutoscaler)
	autoscalerStatus              = "cluster-autoscaler-status"
	autoscalerManagementSecret    = "kubehenge-autoscaler-management" //nolint:gosec // a Secret's name, not a credential
	autoscalerApp                 = "cluster-autoscaler"
	managedByLabel                = "app.kubernetes.io/managed-by"
	autoscalerFieldOwner          = "kubehenge-autoscaler"
	autoscalerPlacementAnnotation = "kubehenge.dev/autoscaler-placement"
	scalingLook                   = time.Minute
	maxNodeProvisionTime          = "30m"
	defaultExpander               = "least-waste"
	defaultScaleDownMinutes       = 10
	autoscalerHealthPort          = 8085
	workloadConfigDirectory       = "/etc/kubehenge/workload"
	managementConfigDirectory     = "/etc/kubehenge/management"
	autoscalerUser                = 65532
	autoscalerLivenessSeconds     = 30
	noRoomMessage                 = "cannot reserve "
)

type AutoscalerSettings struct {
	Placement                     string `json:"placement,omitempty"`
	Expander                      string `json:"expander,omitempty"`
	ScaleDownDelayAfterAddMinutes *int   `json:"scaleDownDelayAfterAddMinutes,omitempty"`
	ScaleDownUnneededMinutes      *int   `json:"scaleDownUnneededMinutes,omitempty"`
}

func autoscalerSettingsOf(c *clusterv1.Cluster) (AutoscalerSettings, error) {
	s, _, err := optionalVariable[AutoscalerSettings](c, AutoscalerVariable)
	if err != nil {
		return s, err
	}
	s.Placement = cmp.Or(s.Placement, PlacementManagement)
	s.Expander = cmp.Or(s.Expander, defaultExpander)
	if s.ScaleDownDelayAfterAddMinutes == nil {
		s.ScaleDownDelayAfterAddMinutes = new(defaultScaleDownMinutes)
	}
	if s.ScaleDownUnneededMinutes == nil {
		s.ScaleDownUnneededMinutes = new(defaultScaleDownMinutes)
	}
	return s, nil
}

type AutoscalerImages []autoscalerImage

type autoscalerImage struct {
	minor int
	ref   string
}

var autoscalerTag = regexp.MustCompile(`:v1\.(\d+)\.\d+@sha256:[0-9a-f]{64}$`)

func ParseAutoscalerImages(refs []string) (AutoscalerImages, error) {
	images := make(AutoscalerImages, 0, len(refs))
	for _, ref := range refs {
		m := autoscalerTag.FindStringSubmatch(ref)
		if m == nil {
			return nil, fmt.Errorf("%q is not an image as <registry>/<repository>:v1.<minor>.<patch>@sha256:<digest>", ref)
		}
		minor, err := strconv.Atoi(m[1])
		if err != nil {
			return nil, fmt.Errorf("%q: %w", ref, err)
		}
		if slices.ContainsFunc(images, func(i autoscalerImage) bool { return i.minor == minor }) {
			return nil, fmt.Errorf("two images for Kubernetes 1.%d", minor)
		}
		images = append(images, autoscalerImage{minor, ref})
	}
	if len(images) == 0 {
		return nil, errors.New("no images")
	}
	slices.SortFunc(images, func(a, b autoscalerImage) int { return a.minor - b.minor })
	return images, nil
}

func (images AutoscalerImages) For(version string) string {
	if len(images) == 0 {
		return ""
	}
	minor, ok := kubernetesMinor(version)
	if !ok {
		return images[len(images)-1].ref
	}
	chosen := images[0].ref
	for _, i := range images {
		if i.minor <= minor {
			chosen = i.ref
		}
	}
	return chosen
}

type ManagementAPI struct {
	Server string
	CA     []byte
}

type AutoscalerReconciler struct {
	Client         client.Client
	ClassNamespace string
	Namespace      string
	Remotes        *Remotes
	Images         AutoscalerImages
	Management     ManagementAPI
	Events         events.EventRecorder

	now func() time.Time
}

func (a *AutoscalerReconciler) SetupWithManager(mgr ctrl.Manager) error {
	changed := predicate.Or(predicate.GenerationChangedPredicate{}, predicate.AnnotationChangedPredicate{})
	away := predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		old, was := e.ObjectOld.(*clusterv1.Cluster)
		now, is := e.ObjectNew.(*clusterv1.Cluster)
		return was && is && (LocationAway(old) == "") != (LocationAway(now) == "")
	}}
	err := ctrl.NewControllerManagedBy(mgr).
		For(&clusterv1.Cluster{}, builder.WithPredicates(predicate.Or(changed, predicate.Predicate(away)))).
		Watches(&clusterv1.MachineDeployment{}, handler.EnqueueRequestsFromMapFunc(clusterOfLabelled(clusterv1.ClusterNameLabel, "")), builder.WithPredicates(changed)).
		Watches(&appsv1.Deployment{}, handler.EnqueueRequestsFromMapFunc(clusterOfLabelled(ClusterNameLabel, ClusterNamespaceLabel)),
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&corev1.ConfigMap{}, handler.EnqueueRequestsFromMapFunc(a.policyGone), builder.WithPredicates(a.policyDeleted())).
		Named("cluster-autoscaler").
		WithOptions(controller.Options{MaxConcurrentReconciles: concurrentReconciles}).
		Complete(a)
	if err != nil {
		return fmt.Errorf("setting up the cluster autoscalers: %w", err)
	}
	if err = mgr.Add(manager.RunnableFunc(a.ensurePolicy)); err != nil {
		return fmt.Errorf("making the admission policy's ConfigMap at the start: %w", err)
	}
	return nil
}

func clusterOfLabelled(nameLabel, namespaceLabel string) handler.MapFunc {
	return func(_ context.Context, o client.Object) []ctrl.Request {
		name := o.GetLabels()[nameLabel]
		if name == "" {
			return nil
		}
		namespace := o.GetNamespace()
		if namespaceLabel != "" {
			namespace = o.GetLabels()[namespaceLabel]
		}
		return []ctrl.Request{{Namespace: namespace, Name: name}}
	}
}

func AutoscalerName(key client.ObjectKey) string { return qualifiedName(key.Namespace, key.Name) }

func WorkloadAutoscalerPod(p *corev1.Pod) bool {
	return p.Namespace == metav1.NamespaceSystem && p.Labels[appName] == autoscalerApp
}

func (a *AutoscalerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	cluster := &clusterv1.Cluster{}
	if err := a.Client.Get(ctx, req.NamespacedName, cluster); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, a.removeFromManagement(ctx, req.NamespacedName)
		}
		return ctrl.Result{}, fmt.Errorf("reading cluster %s: %w", req.NamespacedName, err)
	}
	if !Owns(cluster, a.ClassNamespace) {
		return ctrl.Result{}, nil
	}
	if !cluster.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, a.removeDeleted(ctx, cluster)
	}
	deployments := &clusterv1.MachineDeploymentList{}
	if err := a.Client.List(ctx, deployments, client.InNamespace(cluster.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: cluster.Name}); err != nil {
		return ctrl.Result{}, fmt.Errorf("listing the MachineDeployments of cluster %s: %w", req.NamespacedName, err)
	}
	if err := a.applyCapacity(ctx, cluster, deployments.Items); err != nil {
		return ctrl.Result{}, err
	}
	if !autoscaled(cluster) {
		return ctrl.Result{}, a.switchOff(ctx, cluster)
	}
	settings, err := autoscalerSettingsOf(cluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	if settings.Placement == PlacementWorkload && a.Management.Server == "" {
		a.event(cluster, corev1.EventTypeWarning, "AutoscalerNotPlaced", "PlaceAutoscaler",
			"the autoscaler cannot run inside the cluster: Kubehenge was installed without the management cluster's address (managementEndpoint)")
		return ctrl.Result{}, nil
	}
	if !meta.IsStatusConditionTrue(cluster.Status.Conditions, clusterv1.ClusterControlPlaneInitializedCondition) {
		return ctrl.Result{RequeueAfter: waitInterval}, nil
	}
	next, err := a.switchOn(ctx, cluster, settings, deployments.Items)
	if err != nil {
		return ctrl.Result{}, err
	}
	if growing(cluster, deployments.Items) {
		if err := a.reportNoRoom(ctx, cluster); err != nil {
			return ctrl.Result{}, err
		}
		if next == 0 || next > scalingLook {
			next = scalingLook
		}
	}
	return ctrl.Result{RequeueAfter: next}, nil
}

func (a *AutoscalerReconciler) ensurePolicy(ctx context.Context) error {
	cm := &corev1.ConfigMap{Namespace: a.Namespace, Name: AutoscalerPolicy}
	if err := a.Client.Create(ctx, cm); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("making the admission policy's ConfigMap: %w", err)
	}
	return nil
}

func (a *AutoscalerReconciler) policyDeleted() predicate.Funcs {
	return predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return false },
		UpdateFunc:  func(event.UpdateEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
		DeleteFunc: func(e event.DeleteEvent) bool {
			return e.Object.GetNamespace() == a.Namespace && e.Object.GetName() == AutoscalerPolicy
		},
	}
}

func (a *AutoscalerReconciler) policyGone(ctx context.Context, _ client.Object) []ctrl.Request {
	log := ctrl.LoggerFrom(ctx)
	if err := a.ensurePolicy(ctx); err != nil {
		log.Error(err, "the admission policy's ConfigMap is gone")
	}
	clusters := &clusterv1.ClusterList{}
	if err := a.Client.List(ctx, clusters); err != nil {
		log.Error(err, "listing the clusters to write the admission policy's entries again")
		return nil
	}
	var requests []ctrl.Request
	for i := range clusters.Items {
		if c := &clusters.Items[i]; Owns(c, a.ClassNamespace) && autoscaled(c) && c.DeletionTimestamp.IsZero() {
			requests = append(requests, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(c)})
		}
	}
	return requests
}

func (a *AutoscalerReconciler) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

func (a *AutoscalerReconciler) event(cluster *clusterv1.Cluster, kind, reason, action, note string) {
	if a.Events != nil {
		a.Events.Eventf(cluster, nil, kind, reason, action, "%s", note)
	}
}

func poolOf(cluster *clusterv1.Cluster, md *clusterv1.MachineDeployment) *clusterv1.MachineDeploymentTopology {
	name := md.Labels[clusterv1.ClusterTopologyMachineDeploymentNameLabel]
	for i := range cluster.Spec.Topology.Workers.MachineDeployments {
		if p := &cluster.Spec.Topology.Workers.MachineDeployments[i]; p.Name == name {
			return p
		}
	}
	return nil
}

func autoscaledPool(p *clusterv1.MachineDeploymentTopology) bool {
	if p == nil {
		return false
	}
	_, ok, err := poolScale(p)
	return ok && err == nil
}

func growing(cluster *clusterv1.Cluster, deployments []clusterv1.MachineDeployment) bool {
	return slices.ContainsFunc(deployments, func(md clusterv1.MachineDeployment) bool {
		return autoscaledPool(poolOf(cluster, &md)) && md.Spec.Replicas != nil &&
			*md.Spec.Replicas > ptrValue(md.Status.ReadyReplicas)
	})
}

func ptrValue[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func (a *AutoscalerReconciler) applyCapacity(ctx context.Context, cluster *clusterv1.Cluster, deployments []clusterv1.MachineDeployment) error {
	var class *clusterv1.ClusterClass
	for i := range deployments {
		md := &deployments[i]
		want := map[string]string{}
		if pool := poolOf(cluster, md); autoscaledPool(pool) {
			if class == nil {
				class = &clusterv1.ClusterClass{}
				if err := a.Client.Get(ctx, client.ObjectKey{Namespace: a.ClassNamespace, Name: cluster.Spec.Topology.ClassRef.Name}, class); err != nil {
					return fmt.Errorf("reading the ClusterClass of cluster %s/%s: %w", cluster.Namespace, cluster.Name, err)
				}
			}
			var err error
			if want, err = poolCapacity(cluster, class, pool, md.Spec.Template.Labels); err != nil {
				return err
			}
		}
		if capacityCurrent(md.Annotations, want) {
			continue
		}
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(clusterv1.GroupVersion.WithKind("MachineDeployment"))
		u.SetNamespace(md.Namespace)
		u.SetName(md.Name)
		if len(want) > 0 {
			u.SetAnnotations(want)
		}
		if err := a.Client.Apply(ctx, client.ApplyConfigurationFromUnstructured(u), client.FieldOwner(autoscalerFieldOwner), client.ForceOwnership); err != nil {
			return fmt.Errorf("telling the autoscaler what a node of MachineDeployment %s holds: %w", md.Name, err)
		}
	}
	return nil
}

func poolCapacity(cluster *clusterv1.Cluster, class *clusterv1.ClusterClass, pool *clusterv1.MachineDeploymentTopology, machineLabels map[string]string) (map[string]string, error) {
	size, err := nodeShape(cluster, class, "workerMachine", pool.Variables.Overrides)
	if err != nil {
		return nil, err
	}
	nodes, err := PoolNodeSettings(cluster, pool.Variables.Overrides)
	if err != nil {
		return nil, err
	}
	return capacityAnnotations(size, machineLabels, nodes), nil
}

func capacityCurrent(have, want map[string]string) bool {
	for k, v := range have {
		if strings.HasPrefix(k, capacityPrefix) && want[k] != v {
			return false
		}
	}
	for k, v := range want {
		if have[k] != v {
			return false
		}
	}
	return true
}

func (a *AutoscalerReconciler) switchOn(ctx context.Context, cluster *clusterv1.Cluster, s AutoscalerSettings, deployments []clusterv1.MachineDeployment) (time.Duration, error) {
	key := client.ObjectKeyFromObject(cluster)
	if err := a.hold(ctx, cluster); err != nil {
		return 0, err
	}
	sa, err := a.ensureAccount(ctx, key)
	if err != nil {
		return 0, err
	}
	if err = a.recordPools(ctx, cluster, deployments); err != nil {
		return 0, err
	}
	if err = a.bindRole(ctx, cluster); err != nil {
		return 0, err
	}
	was := sa.Annotations[autoscalerPlacementAnnotation]
	var workload remote
	if s.Placement == PlacementWorkload || was == PlacementWorkload {
		var found bool
		if workload, found, err = a.Remotes.get(ctx, cluster); err != nil || !found {
			return waitInterval, err
		}
	}
	if was != "" && was != s.Placement {
		if err = a.removePlaced(ctx, key, was, workload.client); err != nil {
			a.Remotes.forget(cluster)
			return 0, err
		}
	}
	image := a.Images.For(cluster.Spec.Topology.Version)
	var next time.Duration
	if s.Placement == PlacementWorkload {
		if next, err = a.placeInside(ctx, cluster, s, image, workload.client); err != nil {
			a.Remotes.forget(cluster)
			return 0, err
		}
	} else if err = applyServerSide(ctx, a.Client, a.managementAutoscaler(cluster, s, image), appsv1.SchemeGroupVersion.WithKind("Deployment")); err != nil {
		return 0, fmt.Errorf("applying the autoscaler of cluster %s: %w", key, err)
	}
	if was != s.Placement {
		if err = a.recordPlacement(ctx, sa, s.Placement); err != nil {
			return 0, err
		}
	}
	return next, nil
}

func (a *AutoscalerReconciler) placeInside(ctx context.Context, cluster *clusterv1.Cluster, s AutoscalerSettings, image string, workload client.Client) (time.Duration, error) {
	if _, err := identityOf(IdentityAutoscaler).ensure(ctx, workload); err != nil {
		return 0, err
	}
	next, err := a.managementToken(ctx, client.ObjectKeyFromObject(cluster), workload)
	if err != nil {
		return 0, err
	}
	if err = applyServerSide(ctx, workload, workloadAutoscaler(cluster, s, image), appsv1.SchemeGroupVersion.WithKind("Deployment")); err != nil {
		return 0, fmt.Errorf("applying the autoscaler inside cluster %s/%s: %w", cluster.Namespace, cluster.Name, err)
	}
	return next, nil
}

func (a *AutoscalerReconciler) managementToken(ctx context.Context, key client.ObjectKey, workload client.Client) (time.Duration, error) {
	s := &corev1.Secret{Namespace: metav1.NamespaceSystem, Name: autoscalerManagementSecret}
	if err := workload.Get(ctx, client.ObjectKeyFromObject(s), s); err != nil && !apierrors.IsNotFound(err) {
		return 0, fmt.Errorf("reading the autoscaler's Secret %s: %w", s.Name, err)
	}
	if left := tokenLeft(s, a.clock()); left > 0 {
		return left, nil
	}
	token, expires, err := requestToken(ctx, a.Client, a.Namespace, AutoscalerName(key))
	if err != nil {
		return 0, err
	}
	data := tokenData(a.Management.Server, a.Management.CA, token)
	if err = withKubeconfig(data); err != nil {
		return 0, err
	}
	s = &corev1.Secret{Namespace: metav1.NamespaceSystem, Name: autoscalerManagementSecret}
	if _, err = controllerutil.CreateOrUpdate(ctx, workload, s, func() error { setToken(s, data, expires); return nil }); err != nil {
		return 0, fmt.Errorf("applying the autoscaler's Secret %s: %w", s.Name, err)
	}
	return tokenRenewal, nil
}

func (a *AutoscalerReconciler) recordPlacement(ctx context.Context, sa *corev1.ServiceAccount, placement string) error {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{annotationsKey: map[string]string{autoscalerPlacementAnnotation: placement}}})
	if err != nil {
		return fmt.Errorf("recording where the autoscaler runs: %w", err)
	}
	if err = a.Client.Patch(ctx, sa, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return fmt.Errorf("recording where the autoscaler runs on ServiceAccount %s: %w", sa.Name, err)
	}
	return nil
}

func clusterLabels(key client.ObjectKey) map[string]string {
	return map[string]string{
		appName:               autoscalerApp,
		managedByLabel:        servedByKubehenge,
		ClusterNamespaceLabel: key.Namespace,
		ClusterNameLabel:      key.Name,
	}
}

func (a *AutoscalerReconciler) ensureAccount(ctx context.Context, key client.ObjectKey) (*corev1.ServiceAccount, error) {
	sa := &corev1.ServiceAccount{Namespace: a.Namespace, Name: AutoscalerName(key)}
	_, err := controllerutil.CreateOrUpdate(ctx, a.Client, sa, func() error {
		if sa.Labels == nil {
			sa.Labels = map[string]string{}
		}
		maps.Copy(sa.Labels, clusterLabels(key))
		sa.AutomountServiceAccountToken = new(false)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("applying the autoscaler's ServiceAccount of cluster %s: %w", key, err)
	}
	return sa, nil
}

func (a *AutoscalerReconciler) recordPools(ctx context.Context, cluster *clusterv1.Cluster, deployments []clusterv1.MachineDeployment) error {
	var names []string
	for i := range deployments {
		if md := &deployments[i]; autoscaledPool(poolOf(cluster, md)) && md.DeletionTimestamp.IsZero() {
			names = append(names, md.Name)
		}
	}
	slices.Sort(names)
	value := cluster.Namespace + "/" + cluster.Name + "/" + strings.Join(names, ",")
	return a.setPolicyEntry(ctx, AutoscalerName(client.ObjectKeyFromObject(cluster)), &value)
}

func (a *AutoscalerReconciler) setPolicyEntry(ctx context.Context, account string, value *string) error {
	patch, err := json.Marshal(map[string]any{"data": map[string]*string{account: value}})
	if err != nil {
		return fmt.Errorf("the admission policy's entry for %s: %w", account, err)
	}
	cm := &corev1.ConfigMap{Namespace: a.Namespace, Name: AutoscalerPolicy}
	for range 2 {
		err = a.Client.Patch(ctx, cm, client.RawPatch(types.MergePatchType, patch))
		if !apierrors.IsNotFound(err) || value == nil {
			break
		}
		created := &corev1.ConfigMap{Namespace: a.Namespace, Name: AutoscalerPolicy, Data: map[string]string{account: *value}}
		if err = a.Client.Create(ctx, created); !apierrors.IsAlreadyExists(err) {
			break
		}
	}
	if err != nil && (value != nil || !apierrors.IsNotFound(err)) {
		return fmt.Errorf("recording what the autoscaler %s may scale: %w", account, err)
	}
	return nil
}

func (a *AutoscalerReconciler) bindRole(ctx context.Context, cluster *clusterv1.Cluster) error {
	b := &rbacv1.RoleBinding{Namespace: cluster.Namespace, Name: autoscalerBinding(cluster.Name)}
	return applyOwned(ctx, a.Client, cluster, b, func(got *rbacv1.RoleBinding) {
		got.RoleRef = rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: AutoscalerRole}
		got.Subjects = []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: AutoscalerName(client.ObjectKeyFromObject(cluster)), Namespace: a.Namespace}}
	})
}

func autoscalerBinding(cluster string) string { return AutoscalerRole + "-" + cluster }

func applyServerSide(ctx context.Context, c client.Client, obj client.Object, gvk schema.GroupVersionKind) error {
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		return fmt.Errorf("%s %s: %w", gvk.Kind, obj.GetName(), err)
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(gvk)
	unstructured.RemoveNestedField(u.Object, "metadata", "creationTimestamp")
	unstructured.RemoveNestedField(u.Object, "spec", "template", "metadata", "creationTimestamp")
	unstructured.RemoveNestedField(u.Object, "status")
	if err := c.Apply(ctx, client.ApplyConfigurationFromUnstructured(u), client.FieldOwner(autoscalerFieldOwner), client.ForceOwnership); err != nil {
		return fmt.Errorf("applying %s %s: %w", gvk.Kind, obj.GetName(), err)
	}
	return nil
}

func autoscalerArgs(cluster *clusterv1.Cluster, s AutoscalerSettings) []string {
	return []string{
		"--cloud-provider=clusterapi",
		fmt.Sprintf("--node-group-auto-discovery=clusterapi:namespace=%s,clusterName=%s", cluster.Namespace, cluster.Name),
		"--leader-elect=false",
		"--expander=" + s.Expander,
		"--balance-similar-node-groups",
		"--balancing-ignore-label=topology.kubernetes.io/zone",
		"--balancing-ignore-label=topology.kubernetes.io/region",
		"--skip-nodes-with-local-storage=false",
		"--enforce-node-group-min-size",
		"--max-node-provision-time=" + maxNodeProvisionTime,
		fmt.Sprintf("--scale-down-delay-after-add=%dm", *s.ScaleDownDelayAfterAddMinutes),
		fmt.Sprintf("--scale-down-unneeded-time=%dm", *s.ScaleDownUnneededMinutes),
	}
}

func autoscalerContainer(image string, args []string, directory string) corev1.Container {
	return corev1.Container{
		Name:    autoscalerApp,
		Image:   image,
		Command: []string{"/cluster-autoscaler"},
		Args:    args,
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("64Mi")},
			Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("512Mi")},
		},
		LivenessProbe: &corev1.Probe{
			HTTPGet:             &corev1.HTTPGetAction{Path: "/health-check", Port: intstr.FromInt32(autoscalerHealthPort)},
			InitialDelaySeconds: autoscalerLivenessSeconds,
			PeriodSeconds:       autoscalerLivenessSeconds,
		},
		SecurityContext: restrictedSecurity(),
		VolumeMounts:    []corev1.VolumeMount{{Name: "config", MountPath: directory, ReadOnly: true}},
	}
}

func (a *AutoscalerReconciler) managementAutoscaler(cluster *clusterv1.Cluster, s AutoscalerSettings, image string) *appsv1.Deployment {
	key := client.ObjectKeyFromObject(cluster)
	name := AutoscalerName(key)
	labels := clusterLabels(key)
	args := append(autoscalerArgs(cluster, s), "--kubeconfig="+workloadConfigDirectory+"/"+IdentityKubeconfigKey, "--clusterapi-cloud-config-authoritative")
	return &appsv1.Deployment{
		Namespace: a.Namespace, Name: name, Labels: labels,
		Spec: appsv1.DeploymentSpec{
			Replicas: new(autoscalerReplicas(cluster)),
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{
				ClusterNamespaceLabel: key.Namespace, ClusterNameLabel: key.Name,
			}},
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					ServiceAccountName:           name,
					AutomountServiceAccountToken: new(true),
					EnableServiceLinks:           new(false),
					SecurityContext:              restrictedPod(autoscalerUser),
					Containers:                   []corev1.Container{autoscalerContainer(image, args, workloadConfigDirectory)},
					Volumes: []corev1.Volume{{Name: "config", Secret: &corev1.SecretVolumeSource{
						SecretName: mountedSecretName(key, IdentityAutoscaler),
					}}},
				},
			},
		},
	}
}

// Away from its location it would scale on what cannot be carried out there.
func autoscalerReplicas(cluster *clusterv1.Cluster) int32 {
	if LocationAway(cluster) != "" {
		return 0
	}
	return 1
}

func workloadAutoscaler(cluster *clusterv1.Cluster, s AutoscalerSettings, image string) *appsv1.Deployment {
	labels := map[string]string{appName: autoscalerApp, managedByLabel: "kubehenge"}
	args := append(autoscalerArgs(cluster, s), "--cloud-config="+managementConfigDirectory+"/"+IdentityKubeconfigKey)
	return &appsv1.Deployment{
		Namespace: metav1.NamespaceSystem, Name: autoscalerAccount, Labels: labels,
		Spec: appsv1.DeploymentSpec{
			Replicas: new(autoscalerReplicas(cluster)),
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					ServiceAccountName:           autoscalerAccount,
					AutomountServiceAccountToken: new(true),
					EnableServiceLinks:           new(false),
					PriorityClassName:            "system-cluster-critical",
					SecurityContext:              restrictedPod(autoscalerUser),
					Tolerations:                  []corev1.Toleration{{Key: controlPlaneRole, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}},
					Affinity:                     &controlPlaneAffinity,
					Containers:                   []corev1.Container{autoscalerContainer(image, args, managementConfigDirectory)},
					Volumes:                      []corev1.Volume{{Name: "config", Secret: &corev1.SecretVolumeSource{SecretName: autoscalerManagementSecret}}},
				},
			},
		},
	}
}

var autoscalerWorkloadRules = []rbacv1.PolicyRule{
	{APIGroups: []string{""}, Resources: []string{"namespaces", "persistentvolumeclaims", "persistentvolumes", "pods", "replicationcontrollers", "services"}, Verbs: []string{"get", "list", "watch"}},
	{APIGroups: []string{""}, Resources: []string{"nodes"}, Verbs: []string{"get", "list", "watch", verbUpdate}},
	{APIGroups: []string{""}, Resources: []string{"pods/eviction"}, Verbs: []string{"create"}},
	{APIGroups: []string{""}, Resources: []string{"events"}, Verbs: []string{"create", verbPatch}},
	{APIGroups: []string{"policy"}, Resources: []string{"poddisruptionbudgets"}, Verbs: []string{"list", "watch"}},
	{APIGroups: []string{"storage.k8s.io"}, Resources: []string{"csinodes", "storageclasses", "csidrivers", "csistoragecapacities", "volumeattachments"}, Verbs: []string{"get", "list", "watch"}},
	{APIGroups: []string{"batch"}, Resources: []string{"jobs"}, Verbs: []string{"list", "watch"}},
	{APIGroups: []string{"apps"}, Resources: []string{"daemonsets", "replicasets", "statefulsets"}, Verbs: []string{"list", "watch"}},
	{APIGroups: []string{"resource.k8s.io"}, Resources: []string{"resourceslices", "deviceclasses", "resourceclaims"}, Verbs: []string{"get", "list", "watch"}},
}

var autoscalerStatusRules = []rbacv1.PolicyRule{
	{APIGroups: []string{""}, Resources: []string{"configmaps"}, Verbs: []string{"create"}},
	{APIGroups: []string{""}, Resources: []string{"configmaps"}, ResourceNames: []string{autoscalerStatus}, Verbs: []string{"get", verbUpdate, "delete"}},
}

func (a *AutoscalerReconciler) removePlaced(ctx context.Context, key client.ObjectKey, placement string, workload client.Client) error {
	if placement == PlacementWorkload {
		return deleteAll(ctx, workload,
			&appsv1.Deployment{Namespace: metav1.NamespaceSystem, Name: autoscalerAccount},
			&corev1.Secret{Namespace: metav1.NamespaceSystem, Name: autoscalerManagementSecret})
	}
	return deleteAll(ctx, a.Client, &appsv1.Deployment{Namespace: a.Namespace, Name: AutoscalerName(key)})
}

func deleteAll(ctx context.Context, c client.Client, objects ...client.Object) error {
	for _, o := range objects {
		if err := c.Delete(ctx, o); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting %T %s: %w", o, o.GetName(), err)
		}
	}
	return nil
}

func (a *AutoscalerReconciler) switchOff(ctx context.Context, cluster *clusterv1.Cluster) error {
	key := client.ObjectKeyFromObject(cluster)
	err := a.Client.Get(ctx, client.ObjectKey{Namespace: a.Namespace, Name: AutoscalerName(key)}, &corev1.ServiceAccount{})
	if apierrors.IsNotFound(err) {
		return a.release(ctx, cluster)
	}
	if err != nil {
		return fmt.Errorf("reading the autoscaler's ServiceAccount of cluster %s: %w", key, err)
	}
	name := AutoscalerName(key)
	err = deleteAll(ctx, a.Client,
		&appsv1.Deployment{Namespace: a.Namespace, Name: name},
		&rbacv1.RoleBinding{Namespace: cluster.Namespace, Name: autoscalerBinding(cluster.Name)},
	)
	if err != nil {
		return err
	}
	if err = a.setPolicyEntry(ctx, name, nil); err != nil {
		return err
	}
	workload, found, err := a.Remotes.get(ctx, cluster)
	if err != nil {
		return err
	}
	if found {
		err = deleteAll(ctx, workload.client,
			&appsv1.Deployment{Namespace: metav1.NamespaceSystem, Name: autoscalerAccount},
			&corev1.Secret{Namespace: metav1.NamespaceSystem, Name: autoscalerManagementSecret},
			&corev1.ConfigMap{Namespace: metav1.NamespaceSystem, Name: autoscalerStatus},
		)
		if err == nil {
			err = identityOf(IdentityAutoscaler).remove(ctx, workload.client)
		}
		if err != nil {
			a.Remotes.forget(cluster)
			return err
		}
	}
	if err = deleteAll(ctx, a.Client, &corev1.ServiceAccount{Namespace: a.Namespace, Name: name}); err != nil {
		return err
	}
	return a.release(ctx, cluster)
}

func (a *AutoscalerReconciler) removeFromManagement(ctx context.Context, key client.ObjectKey) error {
	name := AutoscalerName(key)
	err := deleteAll(ctx, a.Client,
		&appsv1.Deployment{Namespace: a.Namespace, Name: name},
		&rbacv1.RoleBinding{Namespace: key.Namespace, Name: autoscalerBinding(key.Name)},
		&corev1.Secret{Namespace: a.Namespace, Name: mountedSecretName(key, IdentityAutoscaler)},
	)
	if err != nil {
		return err
	}
	if err = a.setPolicyEntry(ctx, name, nil); err != nil {
		return err
	}
	return deleteAll(ctx, a.Client, &corev1.ServiceAccount{Namespace: a.Namespace, Name: name})
}

func (a *AutoscalerReconciler) removeDeleted(ctx context.Context, cluster *clusterv1.Cluster) error {
	if err := a.removeFromManagement(ctx, client.ObjectKeyFromObject(cluster)); err != nil {
		return err
	}
	return a.release(ctx, cluster)
}

func (a *AutoscalerReconciler) hold(ctx context.Context, cluster *clusterv1.Cluster) error {
	if controllerutil.ContainsFinalizer(cluster, AutoscalerFinalizer) {
		return nil
	}
	patch := client.MergeFromWithOptions(cluster.DeepCopy(), client.MergeFromWithOptimisticLock{})
	controllerutil.AddFinalizer(cluster, AutoscalerFinalizer)
	if err := a.Client.Patch(ctx, cluster, patch); err != nil {
		return fmt.Errorf("adding the autoscaler's finalizer to cluster %s/%s: %w", cluster.Namespace, cluster.Name, err)
	}
	return nil
}

func (a *AutoscalerReconciler) release(ctx context.Context, cluster *clusterv1.Cluster) error {
	if !controllerutil.ContainsFinalizer(cluster, AutoscalerFinalizer) {
		return nil
	}
	if err := removeClusterFinalizer(ctx, a.Client, nil, cluster, AutoscalerFinalizer); err != nil {
		return fmt.Errorf("removing the autoscaler's finalizer from cluster %s/%s: %w", cluster.Namespace, cluster.Name, err)
	}
	return nil
}

func (a *AutoscalerReconciler) reportNoRoom(ctx context.Context, cluster *clusterv1.Cluster) error {
	machines := proxmoxMachineList()
	if err := a.Client.List(ctx, machines, client.InNamespace(cluster.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: cluster.Name}); err != nil {
		return fmt.Errorf("listing the ProxmoxMachines of cluster %s/%s: %w", cluster.Namespace, cluster.Name, err)
	}
	for i := range machines.Items {
		pm := &machines.Items[i]
		pool := pm.GetLabels()[clusterv1.ClusterTopologyMachineDeploymentNameLabel]
		if pool == "" || !slices.ContainsFunc(cluster.Spec.Topology.Workers.MachineDeployments, func(p clusterv1.MachineDeploymentTopology) bool {
			return p.Name == pool && autoscaledPool(&p)
		}) {
			continue
		}
		if message, ok := noRoom(pm); ok {
			a.event(cluster, corev1.EventTypeWarning, "AutoscalerNoRoom", "AddWorker",
				fmt.Sprintf("Proxmox VE has no node with the memory for a new worker of pool %s: %s", PoolLabel(pool, TopologyPools(cluster)), message))
		}
	}
	return nil
}

func noRoom(pm *unstructured.Unstructured) (string, bool) {
	conditions, _, _ := unstructured.NestedSlice(pm.Object, "status", "conditions")
	for _, c := range conditions {
		cond, ok := c.(map[string]any)
		if !ok || cond["type"] != "VirtualMachineProvisioned" || cond["status"] != string(metav1.ConditionFalse) || cond["reason"] != "VMProvisionFailed" {
			continue
		}
		if message, isText := cond["message"].(string); isText && strings.HasPrefix(message, noRoomMessage) {
			return message, true
		}
	}
	return "", false
}
