package provisioner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

const (
	ClassLabel          = "kubehenge.dev/class"
	TemplatesAnnotation = "kubehenge.dev/templates"
	providerLabel       = "cluster.x-k8s.io/provider"
	templatesKey        = "templates.yaml"
	operatorRecheck     = 15 * time.Second
	pausedUnused        = "unused"
)

var distributionProviderKinds = []string{"BootstrapProvider", controlPlaneProviderKind}

type Distributions struct {
	Client         client.Client
	ClassNamespace string
	Providers      map[string][]string
}

func ParseClassProviders(pairs []string) (map[string][]string, error) {
	out := map[string][]string{}
	for _, p := range pairs {
		class, list, ok := strings.Cut(p, "=")
		namespaces := strings.Split(list, ",")
		if !ok || class == "" || slices.Contains(namespaces, "") {
			return nil, fmt.Errorf("%q: want <class>=<namespace>[,<namespace>...]", p)
		}
		if _, twice := out[class]; twice {
			return nil, fmt.Errorf("%s is given twice", class)
		}
		out[class] = namespaces
	}
	return out, nil
}

func (d *Distributions) Namespaces() []string {
	var all []string
	for _, ns := range d.Providers {
		all = append(all, ns...)
	}
	slices.Sort(all)
	return slices.Compact(all)
}

func (d *Distributions) SetupWithManager(mgr ctrl.Manager) error {
	err := ctrl.NewControllerManagedBy(mgr).
		Named("distributions").
		Watches(&clusterv1.Cluster{}, handler.EnqueueRequestsFromMapFunc(d.every), builder.WithPredicates(usageChanged)).
		Watches(&corev1.ConfigMap{}, handler.EnqueueRequestsFromMapFunc(d.byName)).
		Watches(&clusterv1.ClusterClass{}, handler.EnqueueRequestsFromMapFunc(d.byName)).
		Watches(&appsv1.Deployment{}, handler.EnqueueRequestsFromMapFunc(d.ofDeployment)).
		Complete(d)
	if err != nil {
		return fmt.Errorf("setting up the distributions controller: %w", err)
	}
	return nil
}

var usageChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		was, ok := e.ObjectOld.(*clusterv1.Cluster)
		is, ok2 := e.ObjectNew.(*clusterv1.Cluster)
		return !ok || !ok2 || was.Spec.Topology.ClassRef != is.Spec.Topology.ClassRef || was.Spec.ControlPlaneRef != is.Spec.ControlPlaneRef
	},
	GenericFunc: func(event.GenericEvent) bool { return false },
}

func (d *Distributions) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	result, err := d.reconcileOnce(ctx, req)
	return quietWait(ctx, result, err)
}

func (d *Distributions) reconcileOnce(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	namespaces, ok := d.Providers[req.Name]
	if !ok || req.Namespace != d.ClassNamespace {
		return ctrl.Result{}, nil
	}
	templates, hash, err := d.templates(ctx, req.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	used, err := d.used(ctx, req.Name, templates)
	if err != nil {
		return ctrl.Result{}, err
	}
	deployments, err := d.deployments(ctx, namespaces)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !used {
		return ctrl.Result{}, d.stop(ctx, req.Name, templates, deployments)
	}
	held, err := d.heldByOperator(ctx, namespaces, deployments)
	if err != nil {
		return ctrl.Result{}, err
	}
	if held {
		return ctrl.Result{RequeueAfter: operatorRecheck}, nil
	}
	if err := d.scale(ctx, deployments, 1); err != nil {
		return ctrl.Result{}, err
	}
	for i := range deployments {
		if !serving(&deployments[i]) {
			return ctrl.Result{}, nil
		}
	}
	for _, t := range templates {
		if err := d.Client.Apply(ctx, client.ApplyConfigurationFromUnstructured(t), client.FieldOwner(fieldOwner), client.ForceOwnership); err != nil {
			return ctrl.Result{}, fmt.Errorf("applying %s %s: %w", t.GetKind(), t.GetName(), err)
		}
	}
	if err := d.removeTemplates(ctx, req.Name, templates, hash); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, d.markClass(ctx, req.Name, hash, false)
}

func (d *Distributions) deployments(ctx context.Context, namespaces []string) ([]appsv1.Deployment, error) {
	var out []appsv1.Deployment
	for _, ns := range namespaces {
		list := &appsv1.DeploymentList{}
		if err := d.Client.List(ctx, list, client.InNamespace(ns), client.HasLabels{providerLabel}); err != nil {
			return nil, fmt.Errorf("listing the provider Deployments in %s: %w", ns, err)
		}
		out = append(out, list.Items...)
	}
	return out, nil
}

func (d *Distributions) stop(ctx context.Context, class string, templates []*unstructured.Unstructured, deployments []appsv1.Deployment) error {
	if err := d.removeTemplates(ctx, class, templates, ""); err != nil {
		return err
	}
	if err := d.markClass(ctx, class, "", true); err != nil {
		return err
	}
	return d.scale(ctx, deployments, 0)
}

func (d *Distributions) every(context.Context, client.Object) []ctrl.Request {
	out := make([]ctrl.Request, 0, len(d.Providers))
	for class := range d.Providers {
		out = append(out, ctrl.Request{Namespace: d.ClassNamespace, Name: class})
	}
	return out
}

func (d *Distributions) byName(_ context.Context, o client.Object) []ctrl.Request {
	if _, ok := d.Providers[o.GetName()]; !ok || o.GetNamespace() != d.ClassNamespace {
		return nil
	}
	return []ctrl.Request{{Namespace: d.ClassNamespace, Name: o.GetName()}}
}

func (d *Distributions) ofDeployment(_ context.Context, o client.Object) []ctrl.Request {
	var out []ctrl.Request
	for class, namespaces := range d.Providers {
		if slices.Contains(namespaces, o.GetNamespace()) {
			out = append(out, ctrl.Request{Namespace: d.ClassNamespace, Name: class})
		}
	}
	return out
}

const (
	templatesHashBytes = 8
	decoderLookahead   = 4096
)

func (d *Distributions) templates(ctx context.Context, class string) ([]*unstructured.Unstructured, string, error) {
	cm := &corev1.ConfigMap{}
	if err := d.Client.Get(ctx, client.ObjectKey{Namespace: d.ClassNamespace, Name: class}, cm); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, "", nil
		}
		return nil, "", fmt.Errorf("reading the templates of %s: %w", class, err)
	}
	raw := cm.Data[templatesKey]
	sum := sha256.Sum256([]byte(raw))
	hash := hex.EncodeToString(sum[:templatesHashBytes])
	var out []*unstructured.Unstructured
	decoder := utilyaml.NewYAMLOrJSONDecoder(strings.NewReader(raw), decoderLookahead)
	for {
		u := &unstructured.Unstructured{}
		if err := decoder.Decode(&u.Object); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, "", fmt.Errorf("ConfigMap %s/%s: %w", d.ClassNamespace, class, err)
		}
		if len(u.Object) == 0 {
			continue
		}
		if u.GetKind() == "" || u.GetName() == "" {
			return nil, "", fmt.Errorf("ConfigMap %s/%s: a template without kind or name", d.ClassNamespace, class)
		}
		u.SetNamespace(d.ClassNamespace)
		l := u.GetLabels()
		if l == nil {
			l = map[string]string{}
		}
		l[ClassLabel], l[TemplatesAnnotation] = class, hash
		u.SetLabels(l)
		out = append(out, u)
	}
	return out, hash, nil
}

func (d *Distributions) used(ctx context.Context, class string, templates []*unstructured.Unstructured) (bool, error) {
	var controlPlanes []string
	for _, t := range templates {
		gvk := t.GroupVersionKind()
		if kind, ok := strings.CutSuffix(gvk.Kind, "Template"); ok && gvk.Group == clusterv1.GroupVersionControlPlane.Group {
			controlPlanes = append(controlPlanes, kind)
		}
	}
	clusters := &clusterv1.ClusterList{}
	if err := d.Client.List(ctx, clusters, client.UnsafeDisableDeepCopy); err != nil {
		return false, fmt.Errorf("listing clusters: %w", err)
	}
	for i := range clusters.Items {
		c := &clusters.Items[i]
		ref := c.Spec.Topology.ClassRef
		ns := ref.Namespace
		if ns == "" {
			ns = c.Namespace
		}
		cp := c.Spec.ControlPlaneRef
		if ref.Name == class && ns == d.ClassNamespace ||
			cp.APIGroup == clusterv1.GroupVersionControlPlane.Group && slices.Contains(controlPlanes, cp.Kind) {
			return true, nil
		}
	}
	return false, nil
}

func (d *Distributions) removeTemplates(ctx context.Context, class string, templates []*unstructured.Unstructured, keep string) error {
	selector := labels.Set{ClassLabel: class}.AsSelector()
	if keep != "" {
		other, err := labels.NewRequirement(TemplatesAnnotation, selection.NotEquals, []string{keep})
		if err != nil {
			return fmt.Errorf("selecting the templates of other versions than %s: %w", keep, err)
		}
		selector = selector.Add(*other)
	}
	done := map[schema.GroupVersionKind]bool{}
	for _, t := range templates {
		gvk := t.GroupVersionKind()
		if done[gvk] {
			continue
		}
		done[gvk] = true
		u := &unstructured.Unstructured{}
		u.SetGroupVersionKind(gvk)
		err := d.Client.DeleteAllOf(ctx, u, client.InNamespace(d.ClassNamespace), client.MatchingLabelsSelector{Selector: selector})
		if err != nil && !meta.IsNoMatchError(err) && !apierrors.IsNotFound(err) {
			return fmt.Errorf("removing %s templates of %s: %w", gvk.Kind, class, err)
		}
	}
	return nil
}

func (d *Distributions) markClass(ctx context.Context, class, hash string, unused bool) error {
	cc := &clusterv1.ClusterClass{}
	if err := d.Client.Get(ctx, client.ObjectKey{Namespace: d.ClassNamespace, Name: class}, cc); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("reading ClusterClass %s: %w", class, err)
	}
	changed := map[string]any{}
	if cc.Annotations[TemplatesAnnotation] != hash {
		changed[TemplatesAnnotation] = nil
		if hash != "" {
			changed[TemplatesAnnotation] = hash
		}
	}
	// Cluster API logs an error for every missing template of a ClusterClass it reconciles.
	// It is paused only once status.variables, which validates new clusters, is current.
	variables := meta.FindStatusCondition(cc.Status.Conditions, clusterv1.ClusterClassVariablesReadyCondition)
	pause := unused && variables != nil && variables.Status == metav1.ConditionTrue && variables.ObservedGeneration == cc.Generation
	switch value, paused := cc.Annotations[clusterv1.PausedAnnotation]; {
	case pause && !paused:
		changed[clusterv1.PausedAnnotation] = pausedUnused
	case !pause && value == pausedUnused:
		changed[clusterv1.PausedAnnotation] = nil
	}
	if len(changed) == 0 {
		return nil
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": changed}})
	if err != nil {
		return fmt.Errorf("marking ClusterClass %s: %w", class, err)
	}
	if err := d.Client.Patch(ctx, cc, client.RawPatch(types.MergePatchType, patch)); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("marking ClusterClass %s: %w", class, err)
	}
	return nil
}

func (d *Distributions) scale(ctx context.Context, deployments []appsv1.Deployment, replicas int32) error {
	for i := range deployments {
		dep := &deployments[i]
		current := int32(1)
		if dep.Spec.Replicas != nil {
			current = *dep.Spec.Replicas
		}
		if (replicas == 0) == (current == 0) {
			continue
		}
		scale := &autoscalingv1.Scale{}
		if err := d.Client.SubResource("scale").Get(ctx, dep, scale); err != nil {
			return fmt.Errorf("reading the scale of %s/%s: %w", dep.Namespace, dep.Name, err)
		}
		if (replicas == 0) == (scale.Spec.Replicas == 0) {
			continue
		}
		scale.Spec.Replicas = replicas
		if err := d.Client.SubResource("scale").Update(ctx, dep, client.WithSubResourceBody(scale)); err != nil {
			return fmt.Errorf("scaling %s/%s to %d: %w", dep.Namespace, dep.Name, replicas, err)
		}
		ctrl.LoggerFrom(ctx).Info("scaled a distribution's provider", "deployment", dep.Namespace+"/"+dep.Name, "replicas", replicas)
	}
	return nil
}

func (d *Distributions) heldByOperator(ctx context.Context, namespaces []string, deployments []appsv1.Deployment) (bool, error) {
	if !slices.ContainsFunc(deployments, func(dep appsv1.Deployment) bool { return wantedReplicas(&dep) == 0 }) {
		return false, nil
	}
	for _, ns := range namespaces {
		for _, kind := range distributionProviderKinds {
			list := &unstructured.UnstructuredList{}
			list.SetGroupVersionKind(operatorAPI.WithKind(kind + "List"))
			err := d.Client.List(ctx, list, client.InNamespace(ns))
			if meta.IsNoMatchError(err) {
				continue
			}
			if err != nil {
				return false, fmt.Errorf("listing the %ss in %s: %w", kind, ns, err)
			}
			for i := range list.Items {
				if why := notApplied(&list.Items[i]); why != "" {
					ctrl.LoggerFrom(ctx).Info("holding a distribution's providers while the operator applies them", "provider", kind+" "+ns+"/"+list.Items[i].GetName(), "reason", why)
					return true, nil
				}
			}
		}
	}
	return false, nil
}

func serving(dep *appsv1.Deployment) bool {
	return wantedReplicas(dep) > 0 && rolledOut(dep)
}

func rolledOut(dep *appsv1.Deployment) bool {
	want := wantedReplicas(dep)
	s := dep.Status
	return s.ObservedGeneration >= dep.Generation && s.UpdatedReplicas >= want && s.AvailableReplicas >= want && s.Replicas == s.UpdatedReplicas
}

func wantedReplicas(dep *appsv1.Deployment) int32 {
	if dep.Spec.Replicas != nil {
		return *dep.Spec.Replicas
	}
	return 1
}
