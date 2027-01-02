package provisioner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	capmoxSignInSuffix = ".capmox"
	capmoxSignInLabel  = "kubehenge.dev/capmox-sign-in"
	// The finalizer capmox puts on the Secret a ProxmoxCluster refers to.
	capmoxSecretFinalizer = "proxmoxcluster.infrastructure.cluster.x-k8s.io/secret" //nolint:gosec // a finalizer's name, not a credential

	capmoxDeployment  = "capmox-controller-manager"
	capmoxOwnSignIn   = "capmox-manager-credentials"
	capmoxVariables   = "capmox-variables"
	locationRelayName = "kubehenge-location-relay"

	// The management-cluster module sets it with the relay, and an earlier release's apply takes it off
	// in the same write that gives capmox its sign-in back.
	relaySignInAnnotation    = "kubehenge.dev/capmox-sign-in"
	removingSignInAnnotation = "kubehenge.dev/removing-own-sign-in"
	signInRestartAnnotation  = "kubehenge.dev/own-sign-in-removed"
)

const relayURL = "http://127.0.0.1:8006/location/"

var signInClusterGVK = schema.GroupVersionKind{Group: "infrastructure.cluster.x-k8s.io", Version: "v1alpha2", Kind: kindProxmoxCluster}

type CapmoxSignIn struct {
	Client client.Client
	Reader client.Reader
	// Namespace is capmox's. Empty, capmox's own sign-in is left alone.
	Namespace string
	Interval  time.Duration
}

func (*CapmoxSignIn) NeedLeaderElection() bool { return true }

func (s *CapmoxSignIn) Start(ctx context.Context) error {
	tick := time.NewTicker(s.Interval)
	defer tick.Stop()
	for {
		run, cancel := context.WithTimeout(ctx, time.Minute)
		err := s.RunOnce(run)
		cancel()
		if err != nil && ctx.Err() == nil {
			ctrl.LoggerFrom(ctx).WithName("capmox-sign-in").Error(err, "giving ProxmoxClusters their sign-in")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

func (s *CapmoxSignIn) RunOnce(ctx context.Context) error {
	clusters, err := s.proxmoxClusters(ctx)
	if meta.IsNoMatchError(err) {
		return nil
	} else if err != nil {
		return err
	}
	var errs []error
	for i := range clusters {
		errs = append(errs, s.give(ctx, &clusters[i]))
	}
	errs = append(errs, s.releaseOrphans(ctx))
	if s.Namespace != "" {
		errs = append(errs, s.removeOwnSignIn(ctx))
	}
	return errors.Join(errs...)
}

func (s *CapmoxSignIn) proxmoxClusters(ctx context.Context) ([]unstructured.Unstructured, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(signInClusterGVK.GroupVersion().WithKind(kindProxmoxCluster + "List"))
	if err := s.Reader.List(ctx, list); err != nil {
		return nil, fmt.Errorf("listing the ProxmoxClusters: %w", err)
	}
	return list.Items, nil
}

func signInName(pc *unstructured.Unstructured) string {
	name := pc.GetLabels()[clusterv1.ClusterNameLabel]
	for _, o := range pc.GetOwnerReferences() {
		if o.Kind == clusterv1.ClusterKind && strings.HasPrefix(o.APIVersion, clusterv1.GroupVersion.Group+"/") {
			name = o.Name
		}
	}
	if name == "" {
		name = pc.GetName()
	}
	return name + capmoxSignInSuffix
}

func signInRef(pc *unstructured.Unstructured) (client.ObjectKey, bool) {
	ref, set, _ := unstructured.NestedStringMap(pc.Object, "spec", "credentialsRef")
	key := client.ObjectKey{Namespace: ref["namespace"], Name: ref["name"]}
	if key.Namespace == "" {
		key.Namespace = pc.GetNamespace()
	}
	return key, set
}

// The Secret comes first, so a reference never points at nothing. The controller is not its owner:
// capmox keeps its finalizer on a Secret with a second one.
func (s *CapmoxSignIn) give(ctx context.Context, pc *unstructured.Unstructured) error {
	key, set := signInRef(pc)
	if !set {
		key = client.ObjectKey{Namespace: pc.GetNamespace(), Name: signInName(pc)}
	} else if key.Namespace != pc.GetNamespace() || !strings.HasSuffix(key.Name, capmoxSignInSuffix) {
		return nil
	}
	url, err := s.signInURL(ctx, pc)
	if err != nil {
		return err
	}
	if err := s.ensureSecret(ctx, key, url); err != nil {
		return err
	}
	if set {
		return nil
	}
	patch := client.MergeFromWithOptions(pc.DeepCopy(), client.MergeFromWithOptimisticLock{})
	if err := unstructured.SetNestedStringMap(pc.Object, map[string]string{"name": key.Name}, "spec", "credentialsRef"); err != nil {
		return fmt.Errorf("referring to %s: %w", key.Name, err)
	}
	if err := s.Client.Patch(ctx, pc, patch); err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
		return fmt.Errorf("giving ProxmoxCluster %s/%s its sign-in: %w", pc.GetNamespace(), pc.GetName(), err)
	}
	return nil
}

func (s *CapmoxSignIn) signInURL(ctx context.Context, pc *unstructured.Unstructured) (string, error) {
	cluster := &clusterv1.Cluster{}
	key := client.ObjectKey{Namespace: pc.GetNamespace(), Name: strings.TrimSuffix(signInName(pc), capmoxSignInSuffix)}
	if err := s.Reader.Get(ctx, key, cluster); client.IgnoreNotFound(err) != nil {
		return "", fmt.Errorf("reading cluster %s: %w", key, err)
	}
	id, err := LocationOf(cluster)
	if err != nil {
		return "", fmt.Errorf("the location of cluster %s: %w", key, err)
	}
	return relayURL + cmp.Or(id, FirstLocation), nil
}

func (s *CapmoxSignIn) ensureSecret(ctx context.Context, key client.ObjectKey, url string) error {
	existing := &corev1.Secret{}
	switch err := s.Reader.Get(ctx, key, existing); {
	case err == nil:
		if existing.Labels[capmoxSignInLabel] == "" || string(existing.Data["url"]) == url || url == relayURL+FirstLocation {
			return nil
		}
		existing.Data["url"] = []byte(url)
		if err := s.Client.Update(ctx, existing); err != nil {
			return fmt.Errorf("writing Secret %s: %w", key, err)
		}
		return nil
	case !apierrors.IsNotFound(err):
		return fmt.Errorf("reading Secret %s: %w", key, err)
	}
	secret := &corev1.Secret{
		Namespace: key.Namespace, Name: key.Name, Labels: map[string]string{capmoxSignInLabel: "true"},
		StringData: map[string]string{ //nolint:gosec // G101: placeholders, which the relay replaces with its own sign-in
			urlKey:     url,
			tokenKey:   "relay@pve!unused",
			"secret":   "unused",
			"insecure": falseText,
		},
	}
	if err := s.Client.Create(ctx, secret); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("writing Secret %s: %w", key, err)
	}
	return nil
}

// A ProxmoxCluster removed by force leaves its Secret held by capmox's finalizer for good.
func (s *CapmoxSignIn) releaseOrphans(ctx context.Context) error {
	secrets := &corev1.SecretList{}
	if err := s.Reader.List(ctx, secrets, client.HasLabels{capmoxSignInLabel}); err != nil {
		return fmt.Errorf("listing the sign-in Secrets: %w", err)
	}
	if len(secrets.Items) == 0 {
		return nil
	}
	// Read after the Secrets, so the owner of every one of them is in it.
	clusters, err := s.proxmoxClusters(ctx)
	if err != nil {
		return err
	}
	used := map[client.ObjectKey]bool{}
	for i := range clusters {
		key, set := signInRef(&clusters[i])
		if !set {
			key = client.ObjectKey{Namespace: clusters[i].GetNamespace(), Name: signInName(&clusters[i])}
		}
		used[key] = true
	}
	var errs []error
	for i := range secrets.Items {
		secret := &secrets.Items[i]
		if used[client.ObjectKeyFromObject(secret)] {
			continue
		}
		patch := client.MergeFromWithOptions(secret.DeepCopy(), client.MergeFromWithOptimisticLock{})
		if controllerutil.RemoveFinalizer(secret, capmoxSecretFinalizer) {
			if err := s.Client.Patch(ctx, secret, patch); err != nil {
				errs = append(errs, client.IgnoreNotFound(err))
				continue
			}
		}
		if secret.DeletionTimestamp.IsZero() {
			// A Secret that changed since the list, as one capmox has just taken up, stays.
			err := s.Client.Delete(ctx, secret, client.Preconditions{UID: &secret.UID, ResourceVersion: &secret.ResourceVersion})
			if !apierrors.IsConflict(err) {
				errs = append(errs, client.IgnoreNotFound(err))
			}
		}
	}
	return errors.Join(errs...)
}

// removeOwnSignIn takes capmox's sign-in away once every ProxmoxCluster has one. Each write is
// repeated until the last one is made, and a conflict starts over.
func (s *CapmoxSignIn) removeOwnSignIn(ctx context.Context) error {
	vars := &corev1.Secret{}
	key := client.ObjectKey{Namespace: s.Namespace, Name: capmoxVariables}
	if err := s.Reader.Get(ctx, key, vars); err != nil {
		return ignoreNotFound(err)
	}
	keys := []string{"PROXMOX_URL", "PROXMOX_TOKEN", "PROXMOX_SECRET"}
	holds := slices.ContainsFunc(keys, func(k string) bool { _, ok := vars.Data[k]; return ok })
	pending := vars.Annotations[removingSignInAnnotation]
	if vars.Annotations[relaySignInAnnotation] == "" {
		if pending == "" {
			return nil
		}
		delete(vars.Annotations, removingSignInAnnotation)
		return s.update(ctx, vars)
	}
	if holds {
		ready, err := s.readyForRelay(ctx)
		if err != nil || !ready {
			return err
		}
		for _, k := range keys {
			delete(vars.Data, k)
		}
		pending = time.Now().UTC().Format(time.RFC3339Nano)
		vars.Annotations[removingSignInAnnotation] = pending
		if err = s.Client.Update(ctx, vars); err != nil {
			return ignoreConflict(err)
		}
	}
	if pending == "" {
		return nil
	}
	if back, err := s.emptyRendered(ctx, key); err != nil || back {
		return err
	}
	if err := s.restartCapmox(ctx, pending); err != nil {
		return err
	}
	if err := s.Reader.Get(ctx, key, vars); err != nil {
		return ignoreNotFound(err)
	}
	delete(vars.Annotations, removingSignInAnnotation)
	return s.update(ctx, vars)
}

func (s *CapmoxSignIn) update(ctx context.Context, o client.Object) error {
	return ignoreConflict(s.Client.Update(ctx, o))
}

func ignoreNotFound(err error) error {
	if err == nil || apierrors.IsNotFound(err) {
		return nil
	}
	return fmt.Errorf("signing capmox in through the relay: %w", err)
}

func ignoreConflict(err error) error {
	if err == nil || apierrors.IsConflict(err) {
		return nil
	}
	return fmt.Errorf("removing capmox's own sign-in: %w", err)
}

// The rendered Secret is read before the variables: a roll-back's sign-in, rendered in between, makes
// the update conflict. It reports whether a roll-back has given the sign-in back.
func (s *CapmoxSignIn) emptyRendered(ctx context.Context, variables client.ObjectKey) (bool, error) {
	rendered := &corev1.Secret{}
	err := s.Reader.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: capmoxOwnSignIn}, rendered)
	if err != nil && !apierrors.IsNotFound(err) {
		return false, fmt.Errorf("reading capmox's sign-in: %w", err)
	}
	vars := &corev1.Secret{}
	if verr := s.Reader.Get(ctx, variables, vars); verr != nil {
		return false, fmt.Errorf("reading capmox's variables: %w", verr)
	}
	if vars.Annotations[relaySignInAnnotation] == "" {
		return true, nil
	}
	if len(rendered.Data["url"])+len(rendered.Data["token"])+len(rendered.Data["secret"]) == 0 {
		return false, nil
	}
	rendered.Data["url"], rendered.Data["token"], rendered.Data["secret"] = []byte{}, []byte{}, []byte{}
	if err := s.Client.Update(ctx, rendered); err != nil {
		return false, fmt.Errorf("removing capmox's own sign-in: %w", err)
	}
	return false, nil
}

// capmox reads its sign-in only when it starts.
func (s *CapmoxSignIn) restartCapmox(ctx context.Context, stamp string) error {
	d := &appsv1.Deployment{}
	if err := s.Reader.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: capmoxDeployment}, d); err != nil {
		return fmt.Errorf("reading capmox: %w", err)
	}
	if d.Spec.Template.Annotations[signInRestartAnnotation] == stamp {
		return nil
	}
	patch := client.MergeFrom(d.DeepCopy())
	if d.Spec.Template.Annotations == nil {
		d.Spec.Template.Annotations = map[string]string{}
	}
	d.Spec.Template.Annotations[signInRestartAnnotation] = stamp
	if err := s.Client.Patch(ctx, d, patch); err != nil {
		return fmt.Errorf("restarting capmox: %w", err)
	}
	return nil
}

func (s *CapmoxSignIn) readyForRelay(ctx context.Context) (bool, error) {
	clusters, err := s.proxmoxClusters(ctx)
	if err != nil {
		return false, err
	}
	for i := range clusters {
		key, set := signInRef(&clusters[i])
		if !set {
			return false, nil
		}
		if err = s.Reader.Get(ctx, key, &corev1.Secret{}); err != nil {
			return false, ignoreNotFound(err)
		}
	}
	d := &appsv1.Deployment{}
	if err = s.Reader.Get(ctx, client.ObjectKey{Namespace: s.Namespace, Name: capmoxDeployment}, d); err != nil {
		return false, ignoreNotFound(err)
	}
	relay := slices.ContainsFunc(d.Spec.Template.Spec.InitContainers, func(c corev1.Container) bool { return c.Name == locationRelayName })
	want := int32(1)
	if d.Spec.Replicas != nil {
		want = *d.Spec.Replicas
	}
	st := d.Status
	return relay && want > 0 && st.ObservedGeneration >= d.Generation &&
		st.Replicas == want && st.UpdatedReplicas == want && st.AvailableReplicas == want, nil
}
