package provisioner

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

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
)

func (r *Reconciler) reconcileGitOps(ctx context.Context, cluster *clusterv1.Cluster, addons *Addons) (bool, error) {
	g := &addons.GitOps
	if HostsServices(cluster) {
		r.sweepShared(ctx, cluster)
	}
	waiting, kept, err := r.removeOtherEngines(ctx, cluster, g)
	if err != nil || kept {
		return false, err
	}
	if !g.Enabled {
		return waiting, r.setGitOpsSync(ctx, cluster, nil)
	}
	if waiting {
		return true, nil
	}
	if g.on(sharedEngine) {
		return r.reconcileShared(ctx, cluster, g, &addons.gitOpsFound)
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return true, err
	}
	waiting, err = r.bootstrapGitOps(ctx, cluster, workload.client, g, &addons.gitOpsFound)
	if err != nil {
		r.Remotes.forget(cluster)
	}
	if err != nil || waiting {
		return waiting, err
	}
	name := bootstrapApplication
	if g.engine() == flux {
		name = fluxSyncName
	}
	young, err := r.keepGitOpsSync(ctx, cluster, workload.client, name, g, addons.gitOpsFound.knownHosts)
	if err == nil && g.engine() == argoCD {
		err = r.noteOwnWhenOffered(ctx, cluster, workload.client)
	}
	if err != nil {
		r.Remotes.forget(cluster)
	}
	return young, err
}

func (r *Reconciler) removeOtherEngines(ctx context.Context, cluster *clusterv1.Cluster, g *GitOps) (bool, bool, error) {
	waiting := false
	for _, engine := range []string{argoCD, flux} {
		if g.on(engine) {
			continue
		}
		if g.on(sharedEngine) {
			kept, stays, err := r.heldForShared(ctx, cluster, engine)
			if err != nil || kept {
				return false, kept, err
			}
			if stays {
				continue
			}
		}
		w, err := r.removeGitOps(ctx, cluster, engine)
		if err != nil {
			return false, false, err
		}
		waiting = waiting || w
	}
	if !g.on(sharedEngine) {
		if err := r.leaveShared(ctx, cluster); err != nil {
			return false, false, err
		}
	}
	return waiting, false, nil
}

func (r *Reconciler) heldForShared(ctx context.Context, cluster *clusterv1.Cluster, engine string) (bool, bool, error) {
	if engine == argoCD {
		if kept, err := r.keepsOwnArgoCD(ctx, cluster); err != nil || kept {
			return kept, true, err
		}
	}
	return false, !meta.IsStatusConditionTrue(cluster.Status.Conditions, SharedArgoCDCondition), nil
}

func (r *Reconciler) removeGitOps(ctx context.Context, cluster *clusterv1.Cluster, engine string) (bool, error) {
	proxy := gitOpsProxy(cluster, engine)
	there, err := r.anyProxy(ctx, cluster, proxy)
	if err != nil || !there {
		return false, err
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return true, err
	}
	release := releaseArgoCD
	if engine == flux {
		release = releaseFlux
	}
	done, err := release(ctx, workload.client)
	if err != nil {
		r.Remotes.forget(cluster)
		return false, fmt.Errorf("removing %s: %w", addonNames[engine], err)
	}
	if !done {
		ctrl.LoggerFrom(ctx).Info("waiting for the GitOps engine to let go of what it deployed before removing it", "engine", engine)
		return true, nil
	}
	return false, r.removeProxies(ctx, cluster, proxy)
}

func releaseArgoCD(ctx context.Context, c client.Client) (bool, error) {
	left := false
	for _, kind := range []struct {
		gvk    schema.GroupVersionKind
		delete []client.DeleteOption
	}{
		{applicationSetGVK, []client.DeleteOption{client.PropagationPolicy(metav1.DeletePropagationOrphan)}},
		{applicationGVK, nil},
		{appProjectGVK, nil},
	} {
		found, err := releaseArgoCDKind(ctx, c, kind.gvk, kind.delete...)
		if err != nil {
			return false, err
		}
		left = left || found
	}
	if left {
		return false, nil
	}
	return true, deleteSecrets(ctx, c, argoCDNamespace, argoCDRepositorySecret, argoCDClientSecret)
}

func releaseArgoCDKind(ctx context.Context, c client.Client, gvk schema.GroupVersionKind, opts ...client.DeleteOption) (bool, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(gvk.GroupVersion().WithKind(gvk.Kind + "List"))
	err := c.List(ctx, list)
	if meta.IsNoMatchError(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("listing %ss: %w", gvk.Kind, err)
	}
	found := false
	for i := range list.Items {
		o := &list.Items[i]
		if len(o.GetFinalizers()) > 0 {
			patch := client.MergeFrom(o.DeepCopy())
			o.SetFinalizers(nil)
			if err := client.IgnoreNotFound(c.Patch(ctx, o, patch)); err != nil {
				return false, fmt.Errorf("lifting the finalizers of %s %s/%s: %w", gvk.Kind, o.GetNamespace(), o.GetName(), err)
			}
		}
		if gvk == appProjectGVK {
			continue
		}
		found = true
		if err := client.IgnoreNotFound(c.Delete(ctx, o, opts...)); err != nil {
			return false, fmt.Errorf("deleting %s %s/%s: %w", gvk.Kind, o.GetNamespace(), o.GetName(), err)
		}
	}
	return found, nil
}

func releaseFlux(ctx context.Context, c client.Client) (bool, error) {
	instance := &unstructured.Unstructured{}
	instance.SetGroupVersionKind(fluxInstanceGVK)
	err := c.Get(ctx, client.ObjectKey{Namespace: fluxNamespace, Name: fluxInstanceName}, instance)
	switch {
	case meta.IsNoMatchError(err) || apierrors.IsNotFound(err):
		if err = client.IgnoreNotFound(c.Delete(ctx, solverPolicy())); err != nil {
			return false, fmt.Errorf("deleting NetworkPolicy %s/%s: %w", fluxNamespace, fluxSolverPolicy, err)
		}
		return true, deleteSecrets(ctx, c, fluxNamespace, fluxPullSecret, fluxWebSecret)
	case err != nil:
		return false, fmt.Errorf("reading the FluxInstance: %w", err)
	case instance.GetDeletionTimestamp() == nil:
		if err := client.IgnoreNotFound(c.Delete(ctx, instance)); err != nil {
			return false, fmt.Errorf("deleting the FluxInstance: %w", err)
		}
	}
	return false, nil
}

func deleteSecrets(ctx context.Context, c client.Client, namespace string, names ...string) error {
	for _, name := range names {
		s := &corev1.Secret{Namespace: namespace, Name: name}
		if err := client.IgnoreNotFound(c.Delete(ctx, s)); err != nil {
			return fmt.Errorf("deleting Secret %s/%s: %w", namespace, name, err)
		}
	}
	return nil
}

func (r *Reconciler) bootstrapGitOps(ctx context.Context, cluster *clusterv1.Cluster, c client.Client, g *GitOps, state *gitOpsState) (bool, error) {
	creds, missing, err := r.repositoryCredentials(ctx, cluster, g, state)
	if err != nil {
		return false, err
	}
	if missing != "" {
		r.gitOpsWaits(ctx, cluster, missing)
		return true, nil
	}
	clientSecret, missing, err := r.clientSecret(ctx, cluster, c, g, state)
	if err != nil {
		return false, err
	}
	if missing != "" {
		r.gitOpsWaits(ctx, cluster, missing)
	}
	keep, err := gitOpsSecrets(g, state, creds, clientSecret)
	if err != nil {
		return false, err
	}
	if waits, err := writeGitOpsSecrets(ctx, c, g, keep); err != nil || waits {
		return waits, err
	}
	if g.engine() == argoCD && state.knownHosts != "" {
		if waits, err := trustInArgoCD(ctx, c, state.knownHosts); err != nil || waits {
			return waits, err
		}
	}
	if g.engine() == flux {
		if waits, err := applyInWorkload(ctx, c, solverPolicy()); err != nil || waits {
			return waits, err
		}
	}
	bootstrap := bootstrapObject(g, r.Charts.FluxVersion)
	if g.engine() == flux {
		if err := state.egress.patchFlux(bootstrap); err != nil {
			return false, err
		}
	}
	return applyInWorkload(ctx, c, bootstrap)
}

func gitOpsSecrets(g *GitOps, state *gitOpsState, creds map[string][]byte, clientSecret []byte) (map[string]*corev1.Secret, error) {
	keep := map[string]*corev1.Secret{}
	if creds != nil {
		s := repositorySecret(g, creds)
		keep[s.Name] = s
	}
	switch {
	case clientSecret == nil:
	case g.engine() == argoCD && g.clientSecret() == clientSecretStored:
		s := argoCDClientSecretObject(clientSecret)
		keep[s.Name] = s
	case g.fluxWebOn(state):
		config, err := fluxWebConfig(g, state.provider, string(clientSecret))
		if err != nil {
			return nil, err
		}
		s := fluxWebSecretObject(config, state.provider.CertificateAuthority)
		keep[s.Name] = s
	}
	return keep, nil
}

func writeGitOpsSecrets(ctx context.Context, c client.Client, g *GitOps, keep map[string]*corev1.Secret) (bool, error) {
	ours := []string{argoCDRepositorySecret, argoCDClientSecret}
	if g.engine() == flux {
		ours = []string{fluxPullSecret, fluxWebSecret}
	}
	for _, name := range ours {
		s, ok := keep[name]
		if !ok {
			if err := deleteSecrets(ctx, c, g.namespace(), name); err != nil {
				return false, err
			}
			continue
		}
		o, err := runtime.DefaultUnstructuredConverter.ToUnstructured(s)
		if err != nil {
			return false, fmt.Errorf("writing Secret %s: %w", name, err)
		}
		if waits, err := applyInWorkload(ctx, c, &unstructured.Unstructured{Object: o}); err != nil || waits {
			return waits, err
		}
	}
	return false, nil
}

func trustInArgoCD(ctx context.Context, c client.Client, knownHosts string) (bool, error) {
	const name, key = argoCDKnownHostsName, knownHostsData
	cm := &corev1.ConfigMap{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: argoCDNamespace, Name: name}, cm); err != nil {
		if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			return false, nil
		}
		return false, fmt.Errorf("reading Argo CD's known hosts: %w", err)
	}
	have := strings.Split(strings.TrimRight(cm.Data[key], "\n"), "\n")
	want := strings.Split(strings.TrimRight(knownHosts, "\n"), "\n")
	if !slices.ContainsFunc(want, func(line string) bool { return !slices.Contains(have, line) }) {
		return false, nil
	}
	host := func(line string) string {
		h, _, _ := strings.Cut(line, " ")
		return h
	}
	have = slices.DeleteFunc(have, func(line string) bool {
		return slices.ContainsFunc(want, func(w string) bool { return host(w) == host(line) })
	})
	return applyInWorkload(ctx, c, &unstructured.Unstructured{Object: map[string]any{
		apiVersionKey: "v1", "kind": configMapKind,
		"metadata": map[string]any{"name": name, "namespace": argoCDNamespace},
		"data":     map[string]any{key: strings.Join(append(have, want...), "\n") + "\n"},
	}})
}

func applyInWorkload(ctx context.Context, c client.Client, o *unstructured.Unstructured) (bool, error) {
	err := c.Apply(ctx, client.ApplyConfigurationFromUnstructured(o), client.FieldOwner(fieldOwner), client.ForceOwnership)
	if meta.IsNoMatchError(err) || apierrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("applying %s %s/%s: %w", o.GetKind(), o.GetNamespace(), o.GetName(), err)
	}
	return false, nil
}

func (r *Reconciler) repositoryCredentials(ctx context.Context, cluster *clusterv1.Cluster, g *GitOps, state *gitOpsState) (map[string][]byte, string, error) {
	creds, missing, err := r.repositoryAuth(ctx, cluster, g, state)
	if err != nil || missing != "" || g.engine() != flux || g.pullSecret() != fluxPullSecret || g.Repository.CABundle == "" {
		return creds, missing, err
	}
	with := maps.Clone(creds)
	if with == nil {
		with = map[string][]byte{}
	}
	with[gitCAKey] = []byte(g.Repository.CABundle)
	return with, "", nil
}

func (r *Reconciler) repositoryAuth(ctx context.Context, cluster *clusterv1.Cluster, g *GitOps, state *gitOpsState) (map[string][]byte, string, error) {
	switch g.auth() {
	case gitAuthKey:
		if len(state.keys[identityKey]) == 0 {
			return nil, "the deploy key", nil
		}
		creds := map[string][]byte{identityKey: state.keys[identityKey]}
		if g.engine() == flux {
			if state.knownHosts == "" {
				return nil, "the repository host's SSH keys", nil
			}
			creds[identityPubKey], creds[knownHostsKey] = state.keys[identityPubKey], []byte(state.knownHosts)
		}
		return creds, "", nil
	case gitAuthToken:
		stored, ok, err := r.credential(ctx, cluster, gitOpsPurpose)
		if err != nil || !ok {
			return nil, "the repository's token, Secret " + CredentialName(cluster.Name, gitOpsPurpose), err
		}
		creds := map[string][]byte{usernameKey: stored[usernameKey], passwordKey: stored[passwordKey]}
		return creds, "", nil
	}
	return nil, "", nil
}

func (r *Reconciler) clientSecret(ctx context.Context, cluster *clusterv1.Cluster, c client.Client, g *GitOps, state *gitOpsState) ([]byte, string, error) {
	needed := g.engine() == argoCD || (g.UI && g.Hostname != "" && state.provider != nil)
	if !needed {
		return nil, "", nil
	}
	switch g.clientSecret() {
	case clientSecretStored:
		stored, ok, err := r.credential(ctx, cluster, clientPurpose)
		if err != nil || !ok {
			return nil, "the sign-in client's secret, stored as the cluster's " + clientPurpose + " credential", err
		}
		return stored[clientSecretKey], "", nil
	case clientSecretExisting:
		if g.engine() == argoCD {
			return nil, "", nil
		}
		s := &corev1.Secret{}
		err := c.Get(ctx, client.ObjectKey{Namespace: fluxNamespace, Name: g.SignIn.ExistingSecret}, s)
		if apierrors.IsNotFound(err) || (err == nil && len(s.Data[clientSecretKey]) == 0) {
			return nil, fmt.Sprintf("Secret %s/%s with the sign-in client's %s", fluxNamespace, g.SignIn.ExistingSecret, clientSecretKey), nil
		}
		if err != nil {
			return nil, "", fmt.Errorf("reading the sign-in client's secret: %w", err)
		}
		return s.Data[clientSecretKey], "", nil
	}
	if g.engine() == flux {
		return nil, "a client secret, which Flux's web interface signs in with", nil
	}
	return nil, "", nil
}

func (r *Reconciler) gitOpsWaits(ctx context.Context, cluster *clusterv1.Cluster, missing string) {
	ctrl.LoggerFrom(ctx).V(1).Info("GitOps waits for " + missing)
	if r.Events != nil {
		r.Events.Eventf(cluster, nil, corev1.EventTypeWarning, "GitOpsWaiting", "SyncRepository", "GitOps waits for %s", missing)
	}
}
