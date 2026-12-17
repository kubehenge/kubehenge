package provisioner

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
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
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/version"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/yaml"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

//go:embed all:gatewayapi
var gatewayAPIFiles embed.FS

const (
	GatewayAPIReadyCondition = "GatewayAPIReady"
	GatewayAPIRecordedReason = "Recorded"
	GatewayAPIWaitingReason  = "Waiting"
	GatewayAPIFailedReason   = "Failed"

	bundleVersionAnnotation = "gateway.networking.k8s.io/bundle-version"
	gatewayAPIAnnotation    = "kubehenge.dev/gateway-api"
	gatewayAPIInterval      = time.Minute
	helmReleaseName         = "meta.helm.sh/release-name"
	helmReleaseNamespace    = "meta.helm.sh/release-namespace"
	// A Secret holds at most 1 MiB and gzip shrinks a CRD manifest about tenfold.
	maxHelmRelease = 64 << 20
)

var (
	crdGVK          = schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"}
	helmChartGVK    = schema.GroupVersionKind{Group: "helm.cattle.io", Version: "v1", Kind: "HelmChart"}
	gatewayAPIKinds = []schema.GroupVersionKind{
		crdGVK,
		{Group: "admissionregistration.k8s.io", Version: "v1", Kind: "ValidatingAdmissionPolicy"},
		{Group: "admissionregistration.k8s.io", Version: "v1", Kind: "ValidatingAdmissionPolicyBinding"},
	}
)

type GatewayAPI struct {
	Version string
	release *version.Version
	objects []gatewayAPIObject
}

type gatewayAPIObject struct {
	gvk  schema.GroupVersionKind
	name string
	doc  []byte
}

func LoadGatewayAPI() (*GatewayAPI, error) {
	found, err := fs.Glob(gatewayAPIFiles, "gatewayapi/standard-install-*.yaml")
	if err != nil {
		return nil, fmt.Errorf("finding the Gateway API's install file: %w", err)
	}
	if len(found) != 1 {
		return nil, fmt.Errorf("the controller carries %d Gateway API install files, not one: build it with make", len(found))
	}
	raw, err := gatewayAPIFiles.ReadFile(found[0])
	if err != nil {
		return nil, fmt.Errorf("reading the Gateway API's install file: %w", err)
	}
	tag := strings.TrimSuffix(strings.TrimPrefix(path.Base(found[0]), "standard-install-"), ".yaml")
	return parseGatewayAPI(tag, raw)
}

type manifestMetadata struct {
	Name        string            `json:"name"`
	Annotations map[string]string `json:"annotations"`
}

type manifestHead struct {
	APIVersion string           `json:"apiVersion"`
	Kind       string           `json:"kind"`
	Metadata   manifestMetadata `json:"metadata"`
}

func manifestObjects(manifest []byte) ([]manifestHead, [][]byte, error) {
	reader := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(manifest)))
	var (
		heads []manifestHead
		docs  [][]byte
	)
	for {
		doc, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return heads, docs, nil
		}
		if err != nil {
			return nil, nil, fmt.Errorf("splitting the manifest: %w", err)
		}
		var head manifestHead
		if err := yaml.Unmarshal(doc, &head); err != nil {
			return nil, nil, fmt.Errorf("reading a document of the manifest: %w", err)
		}
		if head.Kind == "" {
			continue
		}
		heads, docs = append(heads, head), append(docs, doc)
	}
}

func parseGatewayAPI(tag string, raw []byte) (*GatewayAPI, error) {
	v, err := version.ParseSemantic(tag)
	if err != nil {
		return nil, fmt.Errorf("the Gateway API's release %q: %w", tag, err)
	}
	heads, docs, err := manifestObjects(raw)
	if err != nil {
		return nil, fmt.Errorf("the Gateway API's install file: %w", err)
	}
	g := &GatewayAPI{Version: tag, release: v}
	crds := 0
	for i, h := range heads {
		gvk := schema.FromAPIVersionAndKind(h.APIVersion, h.Kind)
		if !slices.Contains(gatewayAPIKinds, gvk) {
			return nil, fmt.Errorf("the Gateway API's install file holds a %s, which Kubehenge does not apply", gvk)
		}
		if got := h.Metadata.Annotations[bundleVersionAnnotation]; got != tag {
			return nil, fmt.Errorf("the Gateway API's %s %s is of release %q, not %s", h.Kind, h.Metadata.Name, got, tag)
		}
		if gvk == crdGVK {
			crds++
		}
		g.objects = append(g.objects, gatewayAPIObject{gvk: gvk, name: h.Metadata.Name, doc: docs[i]})
	}
	if crds == 0 {
		return nil, errors.New("the Gateway API's install file holds no CRD")
	}
	return g, nil
}

func older(named string, v *version.Version) bool {
	got, err := version.ParseSemantic(named)
	return err != nil || got.LessThan(v)
}

type GatewayAPIReconciler struct {
	Client         client.Client
	ClassNamespace string
	Remotes        *Remotes
	Bundle         *GatewayAPI

	mu      sync.Mutex
	shipped map[types.NamespacedName]map[string]helmShipment
	holders map[types.NamespacedName]string
}

type helmShipment struct {
	secret  types.UID
	objects []string
}

type distributionCharts struct {
	traefikCRD, gatewayAPI string
}

func chartsOf(d templates.Distribution) (distributionCharts, bool) {
	switch d {
	case templates.RKE2:
		return distributionCharts{traefikCRD: "rke2-traefik-crd", gatewayAPI: "rke2-gateway-api-crd"}, true
	case templates.K3s:
		return distributionCharts{traefikCRD: "traefik-crd", gatewayAPI: "gateway-api-crd"}, true
	case templates.Kubeadm, templates.Talos:
	}
	return distributionCharts{}, false
}

func (r *GatewayAPIReconciler) SetupWithManager(mgr ctrl.Manager) error {
	err := ctrl.NewControllerManagedBy(mgr).
		For(&clusterv1.Cluster{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Named("gateway-api").
		Complete(r)
	if err != nil {
		return fmt.Errorf("setting up the Gateway API reconciler: %w", err)
	}
	return nil
}

func (r *GatewayAPIReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	result, err := r.reconcileOnce(ctx, req)
	return quietWait(ctx, result, err)
}

func (r *GatewayAPIReconciler) reconcileOnce(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	cluster := &clusterv1.Cluster{}
	if err := r.Client.Get(ctx, req.NamespacedName, cluster); err != nil {
		if apierrors.IsNotFound(err) {
			r.forgetCluster(req.NamespacedName)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("reading cluster %s: %w", req.NamespacedName, err)
	}
	if !Owns(cluster, r.ClassNamespace) || !cluster.DeletionTimestamp.IsZero() {
		r.forgetCluster(req.NamespacedName)
		return ctrl.Result{}, nil
	}
	result, waits, err := r.reconcileCluster(ctx, cluster)
	cond := &metav1.Condition{Status: metav1.ConditionTrue, Reason: GatewayAPIRecordedReason, Message: "release " + cluster.Annotations[gatewayAPIAnnotation]}
	switch _, recorded := cluster.Annotations[gatewayAPIAnnotation]; {
	case err != nil:
		cond = &metav1.Condition{Status: metav1.ConditionFalse, Reason: GatewayAPIFailedReason, Message: err.Error()}
	case waits != "":
		cond = &metav1.Condition{Status: metav1.ConditionFalse, Reason: GatewayAPIWaitingReason, Message: waits}
	case !recorded:
		cond = &metav1.Condition{Status: metav1.ConditionFalse, Reason: GatewayAPIWaitingReason, Message: "finds no release of the Gateway API's CRDs to record"}
	}
	_, markErr := keepCondition(ctx, r.Client, nil, cluster, GatewayAPIReadyCondition, cond)
	return result, errors.Join(err, markErr)
}

func (r *GatewayAPIReconciler) reconcileCluster(ctx context.Context, cluster *clusterv1.Cluster) (ctrl.Result, string, error) {
	if initialised := cluster.Status.Initialization.ControlPlaneInitialized; initialised == nil || !*initialised {
		return ctrl.Result{RequeueAfter: waitInterval}, "waits for the control plane to be initialised", nil
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil {
		return ctrl.Result{}, "", fmt.Errorf("reaching the cluster: %w", err)
	}
	if !found {
		return ctrl.Result{RequeueAfter: waitInterval}, "waits for the cluster's kubeconfig", nil
	}
	key := client.ObjectKeyFromObject(cluster)
	distribution := distributionOf(cluster)
	names, charts := chartsOf(distribution)
	if charts {
		if err = r.withdrawPolicy(ctx, key, workload.client, "the distribution's charts hold the CRDs"); err != nil {
			r.Remotes.forget(cluster)
			return ctrl.Result{}, "", fmt.Errorf("withdrawing Kubehenge's Gateway API admission policy: %w", err)
		}
	}
	ready, owner, err := distributionGatewayAPI(ctx, workload.client, distribution)
	if err != nil {
		r.Remotes.forget(cluster)
		return ctrl.Result{}, "", fmt.Errorf("reading the distribution's Gateway API charts: %w", err)
	}
	if !ready {
		chart := names.traefikCRD
		if owner != "" {
			chart = names.gatewayAPI
		}
		return ctrl.Result{RequeueAfter: waitInterval}, fmt.Sprintf("waits for %s's %s chart, which has not deployed", distribution.Title(), chart), nil
	}
	installed, applied, err := r.ensure(ctx, key, workload.client, owner, !charts)
	if err != nil {
		r.Remotes.forget(cluster)
		return ctrl.Result{}, "", fmt.Errorf("applying the Gateway API: %w", err)
	}
	if applied {
		return ctrl.Result{RequeueAfter: waitInterval}, "waits to see the CRDs it applied", nil
	}
	if err := r.record(ctx, cluster, installed); err != nil {
		return ctrl.Result{}, "", err
	}
	return ctrl.Result{RequeueAfter: gatewayAPIInterval}, "", nil
}

func (r *GatewayAPIReconciler) ensure(ctx context.Context, key types.NamespacedName, workload client.Client, owner string, policy bool) (string, bool, error) {
	oldest, applied, crdsHeld := "", false, false
	var (
		held   []string
		guards []gatewayAPIFound
	)
	for i := range r.Bundle.objects {
		o := &r.Bundle.objects[i]
		has, restored, err := r.hasOrRestore(ctx, key, workload, owner, o)
		if err != nil {
			return "", false, err
		}
		applied = applied || restored
		if has.holder != "" {
			held = append(held, o.gvk.Kind+" "+o.name+": "+has.holder)
		}
		if o.gvk != crdGVK {
			guards = append(guards, gatewayAPIFound{object: o, has: has})
			continue
		}
		crdsHeld = crdsHeld || has.holder != ""
		did, err := r.keep(ctx, key, workload, o, has, owner)
		if err != nil {
			return "", false, err
		}
		applied = applied || did
		if has.present && !did {
			oldest = oldestOf(oldest, has.release, o)
		}
	}
	guarded, err := r.guard(ctx, key, workload, guards, policy && owner == "", crdsHeld)
	if err != nil {
		return "", false, err
	}
	r.logHolders(ctx, key, owner, held)
	return oldest, applied || guarded, nil
}

func (r *GatewayAPIReconciler) guard(ctx context.Context, key types.NamespacedName, workload client.Client, guards []gatewayAPIFound, may, crdsHeld bool) (bool, error) {
	switch {
	case !may:
		return false, nil
	case crdsHeld:
		return false, r.withdrawPolicy(ctx, key, workload, "a Helm release ships the CRDs")
	}
	applied := false
	for _, g := range guards {
		did, err := r.keep(ctx, key, workload, g.object, g.has, "")
		if err != nil {
			return false, err
		}
		applied = applied || did
	}
	return applied, nil
}

type gatewayAPIFound struct {
	object *gatewayAPIObject
	has    gatewayAPIHas
}

func (r *GatewayAPIReconciler) keep(ctx context.Context, key types.NamespacedName, workload client.Client, o *gatewayAPIObject, has gatewayAPIHas, owner string) (bool, error) {
	if owner != "" || (has.present && (has.holder != "" || !older(has.release, r.Bundle.release))) {
		return false, nil
	}
	if err := applyGatewayAPIObject(ctx, workload, o); err != nil {
		return false, err
	}
	had := "nothing"
	if has.present {
		had = cmp.Or(has.release, "no release")
	}
	ctrl.LoggerFrom(ctx).WithValues("cluster", key).Info("applied an object of the Gateway API", "kind", o.gvk.Kind, "name", o.name, "release", r.Bundle.Version, "had", had)
	return true, nil
}

func (r *GatewayAPIReconciler) hasOrRestore(ctx context.Context, key types.NamespacedName, workload client.Client, owner string, o *gatewayAPIObject) (gatewayAPIHas, bool, error) {
	has, err := r.has(ctx, key, workload, o)
	if err != nil || owner == "" || has.present {
		return has, false, err
	}
	restored, err := r.restore(ctx, key, workload, owner, o)
	if err != nil || !restored {
		return has, false, err
	}
	has, err = r.has(ctx, key, workload, o)
	return has, true, err
}

func (r *GatewayAPIReconciler) restore(ctx context.Context, key types.NamespacedName, workload client.Client, owner string, o *gatewayAPIObject) (bool, error) {
	namespace, release, _ := strings.Cut(owner, "/")
	latest, err := latestHelmRevision(ctx, workload, namespace, release)
	if err != nil || latest == nil || latest.Labels["status"] != "deployed" {
		return false, err
	}
	ref := objectRef(o.gvk.GroupKind(), o.name)
	objects, err := r.revisionObjects(ctx, key, workload, owner, latest)
	if err != nil || !slices.Contains(objects, ref) {
		return false, err
	}
	secret := &corev1.Secret{}
	if err = workload.Get(ctx, client.ObjectKey{Namespace: latest.Namespace, Name: latest.Name}, secret); err != nil {
		return false, fmt.Errorf("reading the Helm release %s: %w", owner, err)
	}
	manifest, err := helmReleaseManifest(secret.Data["release"])
	if err != nil {
		return false, fmt.Errorf("the Helm release %s: %w", owner, err)
	}
	heads, docs, err := manifestObjects([]byte(manifest))
	if err != nil {
		return false, fmt.Errorf("the Helm release %s: %w", owner, err)
	}
	i := slices.IndexFunc(heads, func(h manifestHead) bool {
		return objectRef(schema.FromAPIVersionAndKind(h.APIVersion, h.Kind).GroupKind(), h.Metadata.Name) == ref
	})
	if i < 0 {
		return false, nil
	}
	u := &unstructured.Unstructured{}
	if err := yaml.Unmarshal(docs[i], &u.Object); err != nil {
		return false, fmt.Errorf("reading the Helm release %s's %s %s: %w", owner, o.gvk.Kind, o.name, err)
	}
	u.SetAnnotations(withEntries(u.GetAnnotations(), helmReleaseName, release, helmReleaseNamespace, namespace))
	u.SetLabels(withEntries(u.GetLabels(), managedByLabel, "Helm"))
	if err := workload.Create(ctx, u, client.FieldOwner(fieldOwner)); err != nil {
		if apierrors.IsAlreadyExists(err) {
			return false, nil
		}
		return false, fmt.Errorf("putting back the Gateway API's %s %s: %w", o.gvk.Kind, o.name, err)
	}
	ctrl.LoggerFrom(ctx).WithValues("cluster", key).Info("put back an object of the Gateway API that its Helm release ships", "kind", o.gvk.Kind, "name", o.name, "release", owner)
	return true, nil
}

func withEntries(m map[string]string, kv ...string) map[string]string {
	if m == nil {
		m = map[string]string{}
	}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

func (r *GatewayAPIReconciler) withdrawPolicy(ctx context.Context, key types.NamespacedName, workload client.Client, because string) error {
	for i := len(r.Bundle.objects) - 1; i >= 0; i-- {
		o := &r.Bundle.objects[i]
		if o.gvk == crdGVK {
			continue
		}
		got := &metav1.PartialObjectMetadata{}
		got.SetGroupVersionKind(o.gvk)
		if err := workload.Get(ctx, client.ObjectKey{Name: o.name}, got); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return fmt.Errorf("reading the Gateway API's %s %s: %w", o.gvk.Kind, o.name, err)
		}
		if !appliedBy(got, fieldOwner) {
			continue
		}
		holder, err := r.shippedBy(ctx, key, workload, o.gvk.GroupKind(), got)
		if err != nil {
			return err
		}
		if holder != "" {
			continue
		}
		uid, resourceVersion := got.UID, got.ResourceVersion
		err = workload.Delete(ctx, got, client.Preconditions{UID: &uid, ResourceVersion: &resourceVersion})
		if client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("withdrawing the Gateway API's %s %s: %w", o.gvk.Kind, o.name, err)
		}
		ctrl.LoggerFrom(ctx).WithValues("cluster", key).Info("withdrew Kubehenge's copy of the Gateway API's admission policy", "kind", o.gvk.Kind, "name", o.name, "because", because)
	}
	return nil
}

func appliedBy(o metav1.Object, manager string) bool {
	return slices.ContainsFunc(o.GetManagedFields(), func(f metav1.ManagedFieldsEntry) bool { return f.Manager == manager })
}

type gatewayAPIHas struct {
	present bool
	release string
	holder  string
}

func (r *GatewayAPIReconciler) has(ctx context.Context, key types.NamespacedName, workload client.Client, o *gatewayAPIObject) (gatewayAPIHas, error) {
	got := &metav1.PartialObjectMetadata{}
	got.SetGroupVersionKind(o.gvk)
	if err := workload.Get(ctx, client.ObjectKey{Name: o.name}, got); err != nil {
		if apierrors.IsNotFound(err) {
			return gatewayAPIHas{}, nil
		}
		return gatewayAPIHas{}, fmt.Errorf("reading the Gateway API's %s %s: %w", o.gvk.Kind, o.name, err)
	}
	has := gatewayAPIHas{present: true, release: got.Annotations[bundleVersionAnnotation]}
	holder, err := r.shippedBy(ctx, key, workload, o.gvk.GroupKind(), got)
	has.holder = holder
	return has, err
}

func (r *GatewayAPIReconciler) logHolders(ctx context.Context, key types.NamespacedName, owner string, held []string) {
	seen := owner + "\n" + strings.Join(held, "\n")
	r.mu.Lock()
	previous, known := r.holders[key]
	if r.holders == nil {
		r.holders = map[types.NamespacedName]string{}
	}
	r.holders[key] = seen
	r.mu.Unlock()
	if previous == seen || (!known && owner == "" && len(held) == 0) {
		return
	}
	log := ctrl.LoggerFrom(ctx).WithValues("cluster", key)
	if owner != "" {
		log.Info("the distribution's own chart holds the Gateway API, so Kubehenge applies none of it", "release", owner, "heldBy", held)
		return
	}
	log.Info("leaving the objects of the Gateway API that Helm releases ship to those releases", "heldBy", held)
}

func oldestOf(oldest, named string, o *gatewayAPIObject) string {
	if o.gvk != crdGVK {
		return oldest
	}
	if named == "" {
		named = "unknown"
	}
	if oldest == "" {
		return named
	}
	if v, err := version.ParseSemantic(oldest); err == nil && older(named, v) {
		return named
	}
	return oldest
}

func applyGatewayAPIObject(ctx context.Context, workload client.Client, o *gatewayAPIObject) error {
	u := &unstructured.Unstructured{}
	if err := yaml.Unmarshal(o.doc, &u.Object); err != nil {
		return fmt.Errorf("reading the Gateway API's %s %s: %w", o.gvk.Kind, o.name, err)
	}
	if err := workload.Apply(ctx, client.ApplyConfigurationFromUnstructured(u), client.FieldOwner(fieldOwner), client.ForceOwnership); err != nil {
		return fmt.Errorf("applying the Gateway API's %s %s: %w", o.gvk.Kind, o.name, err)
	}
	return nil
}

// Helm keeps an object a chart no longer ships when the chart asks it to.
func (r *GatewayAPIReconciler) shippedBy(ctx context.Context, key types.NamespacedName, workload client.Client, gk schema.GroupKind, o *metav1.PartialObjectMetadata) (string, error) {
	release, namespace := o.Annotations[helmReleaseName], o.Annotations[helmReleaseNamespace]
	if release == "" || namespace == "" {
		return "", nil
	}
	latest, err := latestHelmRevision(ctx, workload, namespace, release)
	if err != nil || latest == nil || strings.HasPrefix(latest.Labels["status"], "uninstall") {
		return "", err
	}
	holder := namespace + "/" + release
	objects, err := r.revisionObjects(ctx, key, workload, holder, latest)
	if err != nil || !slices.Contains(objects, objectRef(gk, o.Name)) {
		return "", err
	}
	return holder, nil
}

func objectRef(gk schema.GroupKind, name string) string {
	return gk.String() + "/" + name
}

// Helm refuses to install a chart over objects it does not own, and Traefik's chart refuses to
// install without its CRD chart.
func distributionGatewayAPI(ctx context.Context, workload client.Client, d templates.Distribution) (bool, string, error) {
	charts, has := chartsOf(d)
	if !has {
		return true, "", nil
	}
	deployed, err := helmReleaseDeployed(ctx, workload, metav1.NamespaceSystem, charts.traefikCRD)
	if err != nil || !deployed {
		return false, "", err
	}
	chart := &metav1.PartialObjectMetadata{}
	chart.SetGroupVersionKind(helmChartGVK)
	err = workload.Get(ctx, client.ObjectKey{Namespace: metav1.NamespaceSystem, Name: charts.gatewayAPI}, chart)
	if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return true, "", nil
	}
	if err != nil {
		return false, "", fmt.Errorf("reading the distribution's HelmChart %s: %w", charts.gatewayAPI, err)
	}
	deployed, err = helmReleaseDeployed(ctx, workload, metav1.NamespaceSystem, charts.gatewayAPI)
	return deployed, metav1.NamespaceSystem + "/" + charts.gatewayAPI, err
}

func helmReleaseDeployed(ctx context.Context, workload client.Client, namespace, release string) (bool, error) {
	latest, err := latestHelmRevision(ctx, workload, namespace, release)
	return latest != nil && latest.Labels["status"] == "deployed", err
}

func latestHelmRevision(ctx context.Context, workload client.Client, namespace, release string) (*metav1.PartialObjectMetadata, error) {
	revisions := &metav1.PartialObjectMetadataList{}
	revisions.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("SecretList"))
	err := workload.List(ctx, revisions, client.InNamespace(namespace), client.MatchingLabels{"owner": "helm", "name": release})
	if err != nil {
		return nil, fmt.Errorf("listing the revisions of Helm release %s/%s: %w", namespace, release, err)
	}
	return latestRevision(revisions.Items), nil
}

func latestRevision(secrets []metav1.PartialObjectMetadata) *metav1.PartialObjectMetadata {
	var (
		latest *metav1.PartialObjectMetadata
		newest int
	)
	for i := range secrets {
		v, err := strconv.Atoi(secrets[i].Labels["version"])
		if err == nil && (latest == nil || v > newest) {
			latest, newest = &secrets[i], v
		}
	}
	return latest
}

func (r *GatewayAPIReconciler) revisionObjects(ctx context.Context, key types.NamespacedName, workload client.Client, release string, revision *metav1.PartialObjectMetadata) ([]string, error) {
	r.mu.Lock()
	known, ok := r.shipped[key][release]
	r.mu.Unlock()
	if ok && known.secret == revision.UID {
		return known.objects, nil
	}
	secret := &corev1.Secret{}
	if err := workload.Get(ctx, client.ObjectKey{Namespace: revision.Namespace, Name: revision.Name}, secret); err != nil {
		return nil, fmt.Errorf("reading the Helm release %s: %w", release, err)
	}
	objects, err := helmReleaseObjects(secret.Data["release"])
	if err != nil {
		return nil, fmt.Errorf("the Helm release %s: %w", release, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.shipped == nil {
		r.shipped = map[types.NamespacedName]map[string]helmShipment{}
	}
	if r.shipped[key] == nil {
		r.shipped[key] = map[string]helmShipment{}
	}
	r.shipped[key][release] = helmShipment{secret: revision.UID, objects: objects}
	return objects, nil
}

func (r *GatewayAPIReconciler) forgetCluster(key types.NamespacedName) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.shipped, key)
	delete(r.holders, key)
}

func helmReleaseObjects(stored []byte) ([]string, error) {
	manifest, err := helmReleaseManifest(stored)
	if err != nil {
		return nil, err
	}
	heads, _, err := manifestObjects([]byte(manifest))
	if err != nil {
		return nil, err
	}
	objects := make([]string, 0, len(heads))
	for _, h := range heads {
		gk := schema.FromAPIVersionAndKind(h.APIVersion, h.Kind).GroupKind()
		objects = append(objects, objectRef(gk, h.Metadata.Name))
	}
	return objects, nil
}

func helmReleaseManifest(stored []byte) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(string(stored))
	if err != nil {
		return "", fmt.Errorf("decoding the release: %w", err)
	}
	if bytes.HasPrefix(raw, []byte{0x1f, 0x8b}) {
		zr, zerr := gzip.NewReader(bytes.NewReader(raw))
		if zerr != nil {
			return "", fmt.Errorf("decompressing the release: %w", zerr)
		}
		raw, err = io.ReadAll(io.LimitReader(zr, maxHelmRelease))
		if closeErr := zr.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return "", fmt.Errorf("decompressing the release: %w", err)
		}
	}
	var release struct {
		Manifest string `json:"manifest"`
	}
	if err := json.Unmarshal(raw, &release); err != nil {
		return "", fmt.Errorf("reading the release: %w", err)
	}
	return release.Manifest, nil
}

func (r *GatewayAPIReconciler) record(ctx context.Context, cluster *clusterv1.Cluster, installed string) error {
	if installed == "" || cluster.Annotations[gatewayAPIAnnotation] == installed {
		return nil
	}
	patch := client.MergeFrom(cluster.DeepCopy())
	if cluster.Annotations == nil {
		cluster.Annotations = map[string]string{}
	}
	cluster.Annotations[gatewayAPIAnnotation] = installed
	if err := r.Client.Patch(ctx, cluster, patch); err != nil {
		return fmt.Errorf("recording the cluster's Gateway API release: %w", err)
	}
	return nil
}

// Traefik's chart creates a Gateway, which an API server without the CRDs refuses.
func gatewayAPIWaits(_ context.Context, cluster *clusterv1.Cluster) (string, error) {
	if _, has := cluster.Annotations[gatewayAPIAnnotation]; has {
		return "", nil
	}
	return gatewayAPIWait, nil
}
