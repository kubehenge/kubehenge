package provisioner

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	sharedEngine = "shared"

	SharedArgoCDCondition    = "SharedArgoCDConnected"
	OwnApplicationsCondition = "ArgoCDHasOwnApplications"
	OwnApplications          = "its Argo CD has Applications Kubehenge did not make"

	sharedLabel             = "kubehenge.dev/shared-cluster"
	sharedTokenIssued       = "kubehenge.dev/token-issued" //nolint:gosec // an annotation key, no credential
	sharedTokenFor          = "kubehenge.dev/token-for"    //nolint:gosec // an annotation key, no credential
	sharedAccount           = "kubehenge-argocd"
	sharedAccountNamespace  = "kube-system"
	sharedTokenLife         = 30 * 24 * time.Hour
	sharedTokenAge          = 24 * time.Hour
	sharedIDLimit           = 63
	sharedIDHash            = 8
	defaultAPIServerPort    = 6443
	argoCDSecretTypeLabel   = "argocd.argoproj.io/secret-type" //nolint:gosec // a label key, no credential
	argoCDCertificatesNames = "argocd-tls-certs-cm"
	argoCDKnownHostsName    = "argocd-ssh-known-hosts-cm"
	knownHostsData          = "ssh_known_hosts"
	sharedTrustAnnotation   = "kubehenge.dev/shared-trust"
	configMapKind           = "ConfigMap"
	serviceAccountKind      = "ServiceAccount"
	projectKey              = "project"
)

func sharedID(cluster *clusterv1.Cluster) string {
	id := cluster.Namespace + "." + cluster.Name
	if len(id) <= sharedIDLimit {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return strings.TrimRight(id[:sharedIDLimit-sharedIDHash-1], "-.") + "-" + hex.EncodeToString(sum[:])[:sharedIDHash]
}

func sharedServer(cluster *clusterv1.Cluster) string {
	e := cluster.Spec.ControlPlaneEndpoint
	port := int(e.Port)
	if port == 0 {
		port = defaultAPIServerPort
	}
	return "https://" + net.JoinHostPort(e.Host, strconv.Itoa(port))
}

func ChoosesShared(c *clusterv1.Cluster) bool {
	g, _, err := optionalVariable[GitOps](c, gitopsVariable)
	return err == nil && g.on(sharedEngine)
}

func OffersSharedArgoCD(c *clusterv1.Cluster) bool {
	if c == nil {
		return false
	}
	host, set, err := ServicesOf(c)
	if err != nil || !set || !host.GitOps {
		return false
	}
	g, _, err := optionalVariable[GitOps](c, gitopsVariable)
	return err == nil && g.on(argoCD)
}

func (r *Reconciler) servicesHolder(ctx context.Context) (*clusterv1.Cluster, []clusterv1.Cluster, error) {
	clusters := &clusterv1.ClusterList{}
	if err := r.Client.List(ctx, clusters); err != nil {
		return nil, nil, fmt.Errorf("listing the clusters: %w", err)
	}
	return ServicesHolder(clusters.Items, r.ClassNamespace), clusters.Items, nil
}

func (r *Reconciler) reconcileShared(ctx context.Context, cluster *clusterv1.Cluster, g *GitOps, state *gitOpsState) (bool, error) {
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return true, err
	}
	holder, _, err := r.servicesHolder(ctx)
	if err != nil {
		return false, err
	}
	if !OffersSharedArgoCD(holder) {
		if err = errors.Join(removeSharedAccount(ctx, workload.client), r.setGitOpsSync(ctx, cluster, nil)); err != nil {
			return false, err
		}
		return true, r.markShared(ctx, cluster, "Waiting", "waits for a services cluster that offers the shared Argo CD")
	}
	if meta.FindStatusCondition(cluster.Status.Conditions, SharedArgoCDCondition) == nil {
		if err = r.markShared(ctx, cluster, "Waiting", "connecting to the shared Argo CD"); err != nil {
			return false, err
		}
	}
	young, missing, err := r.connectShared(ctx, cluster, holder, &workload, g, state)
	switch {
	case err != nil:
		ctrl.LoggerFrom(ctx).Info("connecting to the shared Argo CD failed, trying again", "error", err.Error())
		r.Remotes.forget(cluster)
		r.Remotes.forget(holder)
		return true, r.markShared(ctx, cluster, "Waiting", err.Error())
	case missing != "":
		return true, r.markShared(ctx, cluster, "Waiting", "waits for "+missing)
	}
	return young, r.markShared(ctx, cluster, "Connected", "the shared Argo CD deploys to this cluster")
}

func (r *Reconciler) markShared(ctx context.Context, cluster *clusterv1.Cluster, reason, message string) error {
	cond := &metav1.Condition{Status: metav1.ConditionFalse, Reason: reason, Message: message}
	if reason == "Connected" {
		cond.Status = metav1.ConditionTrue
	}
	changed, err := keepCondition(ctx, r.Client, r.Reader, cluster, SharedArgoCDCondition, cond)
	if err != nil {
		return fmt.Errorf("marking the shared Argo CD: %w", err)
	}
	if changed && r.Events != nil {
		r.Events.Eventf(cluster, nil, corev1.EventTypeNormal, reason, "SyncRepository", "%s", message)
	}
	return nil
}

func (r *Reconciler) connectShared(ctx context.Context, cluster, holder *clusterv1.Cluster, workload *remote, g *GitOps, state *gitOpsState) (bool, string, error) {
	services, found, err := r.Remotes.get(ctx, holder)
	if err != nil || !found {
		return false, "the services cluster to answer", err
	}
	creds, missing, err := r.sharedCredentials(ctx, cluster, workload.client, g, state)
	if err != nil || missing != "" {
		return false, missing, err
	}
	if err = applySharedAccount(ctx, workload.client); err != nil {
		return false, "", err
	}
	id, server := sharedID(cluster), sharedServer(cluster)
	for _, o := range []*unstructured.Unstructured{sharedProject(id, server, g), sharedRepository(id, g, creds)} {
		if waits, applyErr := applyInWorkload(ctx, services.client, o); applyErr != nil || waits {
			return false, "the services cluster's Argo CD", applyErr
		}
	}
	if err = r.keepSharedToken(ctx, id, server, workload, services.client); err != nil {
		return false, "", err
	}
	if err = r.keepSharedTrust(ctx, services.client); err != nil {
		return false, "", err
	}
	if waits, applyErr := applyInWorkload(ctx, services.client, sharedApplication(id, server, g)); applyErr != nil || waits {
		return false, "the services cluster's Argo CD", applyErr
	}
	young, err := r.keepGitOpsSync(ctx, cluster, services.client, id, g, state.knownHosts)
	return young, "", err
}

func (r *Reconciler) sharedCredentials(ctx context.Context, cluster *clusterv1.Cluster, workload client.Client, g *GitOps, state *gitOpsState) (map[string][]byte, string, error) {
	if g.auth() != gitAuthExisting {
		return r.repositoryAuth(ctx, cluster, g, state)
	}
	s := &corev1.Secret{}
	err := workload.Get(ctx, client.ObjectKey{Namespace: argoCDNamespace, Name: g.ExistingSecret}, s)
	if apierrors.IsNotFound(err) {
		return nil, "Secret " + argoCDNamespace + "/" + g.ExistingSecret + " in the cluster", nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("reading the repository's Secret: %w", err)
	}
	return s.Data, "", nil
}

func sharedRepository(id string, g *GitOps, creds map[string][]byte) *unstructured.Unstructured {
	s := repositorySecret(g, creds)
	if g.auth() == gitAuthExisting {
		data := maps.Clone(creds)
		if data == nil {
			data = map[string][]byte{}
		}
		data["type"], data[urlKey] = []byte("git"), []byte(g.Repository.URL)
		s.Data = data
	}
	s.Data[projectKey] = []byte(id)
	s.Name, s.Labels[sharedLabel] = id+"-repo", id
	return unstructuredSecret(s)
}

func unstructuredSecret(s *corev1.Secret) *unstructured.Unstructured {
	data := map[string]any{}
	for key, value := range s.Data {
		data[key] = base64.StdEncoding.EncodeToString(value)
	}
	o := &unstructured.Unstructured{Object: map[string]any{
		apiVersionKey: "v1", "kind": secretKind, "type": string(corev1.SecretTypeOpaque), "data": data,
	}}
	o.SetNamespace(s.Namespace)
	o.SetName(s.Name)
	o.SetLabels(s.Labels)
	o.SetAnnotations(s.Annotations)
	return o
}

func sharedProject(id, server string, g *GitOps) *unstructured.Unstructured {
	o := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{
		"sourceRepos":              []any{g.Repository.URL},
		"destinations":             []any{map[string]any{"server": server, "namespace": "*"}},
		"clusterResourceWhitelist": []any{map[string]any{"group": "*", "kind": "*"}},
	}}}
	o.SetGroupVersionKind(appProjectGVK)
	o.SetNamespace(argoCDNamespace)
	o.SetName(id)
	o.SetLabels(map[string]string{sharedLabel: id})
	return o
}

func sharedApplication(id, server string, g *GitOps) *unstructured.Unstructured {
	o := bootstrapObject(g, "")
	o.SetName(id)
	o.SetLabels(map[string]string{sharedLabel: id})
	spec, ok := o.Object["spec"].(map[string]any)
	if ok {
		spec[projectKey], spec["destination"] = id, map[string]any{"server": server}
	}
	return o
}

func applySharedAccount(ctx context.Context, workload client.Client) error {
	account := map[string]any{"kind": serviceAccountKind, "name": sharedAccount, "namespace": sharedAccountNamespace}
	for _, o := range []*unstructured.Unstructured{
		{Object: map[string]any{
			apiVersionKey: "v1", "kind": serviceAccountKind,
			"metadata": map[string]any{"name": sharedAccount, "namespace": sharedAccountNamespace},
		}},
		{Object: map[string]any{
			apiVersionKey: rbacv1.SchemeGroupVersion.String(), "kind": "ClusterRoleBinding",
			"metadata": map[string]any{"name": sharedAccount},
			"roleRef":  map[string]any{"apiGroup": rbacv1.GroupName, "kind": "ClusterRole", "name": "cluster-admin"},
			"subjects": []any{account},
		}},
	} {
		if _, err := applyInWorkload(ctx, workload, o); err != nil {
			return err
		}
	}
	return nil
}

func removeSharedAccount(ctx context.Context, workload client.Client) error {
	for _, o := range []client.Object{
		&rbacv1.ClusterRoleBinding{Name: sharedAccount},
		&corev1.ServiceAccount{Namespace: sharedAccountNamespace, Name: sharedAccount},
	} {
		if err := client.IgnoreNotFound(workload.Delete(ctx, o)); err != nil {
			return fmt.Errorf("removing the shared Argo CD's account: %w", err)
		}
	}
	return nil
}

func (r *Reconciler) keepSharedToken(ctx context.Context, id, server string, workload *remote, services client.Client) error {
	sa := &corev1.ServiceAccount{}
	if err := workload.client.Get(ctx, client.ObjectKey{Namespace: sharedAccountNamespace, Name: sharedAccount}, sa); err != nil {
		return fmt.Errorf("reading the shared Argo CD's account: %w", err)
	}
	var ca []byte
	if workload.config != nil {
		ca = workload.config.CAData
	}
	sum := sha256.Sum256(slices.Concat([]byte(server), ca, []byte(sa.UID)))
	issuedFor := hex.EncodeToString(sum[:])
	name := id + "-cluster"
	have := &corev1.Secret{}
	err := services.Get(ctx, client.ObjectKey{Namespace: argoCDNamespace, Name: name}, have)
	if client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("reading the cluster's entry in the shared Argo CD: %w", err)
	}
	issued, parseErr := time.Parse(time.RFC3339, have.Annotations[sharedTokenIssued])
	if err == nil && parseErr == nil && have.Annotations[sharedTokenFor] == issuedFor && r.now().Sub(issued) < sharedTokenAge {
		return nil
	}
	request := &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{
		ExpirationSeconds: new(int64(sharedTokenLife / time.Second)),
	}}
	if err = workload.client.SubResource("token").Create(ctx, sa, request); err != nil {
		return fmt.Errorf("requesting a token for the shared Argo CD: %w", err)
	}
	config, err := json.Marshal(map[string]any{
		"bearerToken":     request.Status.Token,
		"tlsClientConfig": map[string]any{"caData": ca},
	})
	if err != nil {
		return fmt.Errorf("writing the cluster's entry in the shared Argo CD: %w", err)
	}
	entry := opaqueSecret(argoCDNamespace, name, map[string]string{argoCDSecretTypeLabel: "cluster", sharedLabel: id},
		map[string][]byte{"name": []byte(id), "server": []byte(server), "config": config, projectKey: []byte(id)})
	entry.Annotations = map[string]string{sharedTokenIssued: r.now().UTC().Format(time.RFC3339), sharedTokenFor: issuedFor}
	_, err = applyInWorkload(ctx, services, unstructuredSecret(entry))
	return err
}

func (r *Reconciler) keepSharedTrust(ctx context.Context, services client.Client) error {
	holder, clusters, err := r.servicesHolder(ctx)
	if err != nil {
		return err
	}
	hosts, authorities := map[string][]string{}, map[string][]string{}
	for i := range clusters {
		c := &clusters[i]
		if !OffersSharedArgoCD(holder) || !ownedAndLive(c, r.ClassNamespace) || !ChoosesShared(c) {
			continue
		}
		g, _, err := optionalVariable[GitOps](c, gitopsVariable)
		if err != nil {
			return err
		}
		if !g.sshURL() {
			if host := g.Repository.host(); g.Repository.CABundle != "" {
				authorities[host] = unique(append(authorities[host], pemEntries(g.Repository.CABundle)...))
			}
			continue
		}
		keys := &corev1.Secret{}
		err = r.Client.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: GitOpsSecretName(c.Name)}, keys)
		if client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("reading the cluster's GitOps keys: %w", err)
		}
		lines := lineEntries(cmp.Or(g.KnownHosts, string(keys.Data[knownHostsKey])))
		hosts[knownHostsData] = unique(append(hosts[knownHostsData], lines...))
	}
	if err := keepTrusted(ctx, services, argoCDKnownHostsName, hosts, lineEntries); err != nil {
		return err
	}
	return keepTrusted(ctx, services, argoCDCertificatesNames, authorities, pemEntries)
}

func lineEntries(text string) []string {
	var entries []string
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" {
			entries = append(entries, line+"\n")
		}
	}
	return entries
}

func pemEntries(text string) []string {
	var entries []string
	for block, rest := pem.Decode([]byte(text)); block != nil; block, rest = pem.Decode(rest) {
		entries = append(entries, string(pem.EncodeToMemory(block)))
	}
	return entries
}

func entryID(entry string) string {
	sum := sha256.Sum256([]byte(entry))
	return hex.EncodeToString(sum[:])
}

func keepTrusted(ctx context.Context, c client.Client, name string, want map[string][]string, split func(string) []string) error {
	cm := &corev1.ConfigMap{}
	err := c.Get(ctx, client.ObjectKey{Namespace: argoCDNamespace, Name: name}, cm)
	if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading Argo CD's %s: %w", name, err)
	}
	added := map[string][]string{}
	if raw := cm.Annotations[sharedTrustAnnotation]; raw != "" {
		if err = json.Unmarshal([]byte(raw), &added); err != nil {
			return fmt.Errorf("reading what Kubehenge added to Argo CD's %s: %w", name, err)
		}
	}
	data, changed := map[string]any{}, false
	for key, value := range cm.Data {
		data[key] = value
	}
	for _, key := range unique(slices.Concat(slices.Collect(maps.Keys(want)), slices.Collect(maps.Keys(added)))) {
		entries, ours := mergeTrusted(split(cm.Data[key]), want[key], added[key])
		changed = changed || !slices.Equal(entries, split(cm.Data[key]))
		data[key], added[key] = strings.Join(entries, ""), ours
		if len(ours) == 0 {
			delete(added, key)
		}
	}
	if !changed {
		return nil
	}
	record, err := json.Marshal(added)
	if err != nil {
		return fmt.Errorf("recording what Kubehenge added to Argo CD's %s: %w", name, err)
	}
	_, err = applyInWorkload(ctx, c, &unstructured.Unstructured{Object: map[string]any{
		apiVersionKey: "v1", "kind": configMapKind,
		"metadata": map[string]any{"name": name, "namespace": argoCDNamespace, annotationsKey: map[string]any{sharedTrustAnnotation: string(record)}},
		"data":     data,
	}})
	return err
}

func mergeTrusted(have, want, added []string) ([]string, []string) {
	var entries, ours []string
	for _, entry := range have {
		id := entryID(entry)
		mine := slices.Contains(added, id)
		if mine && !slices.Contains(want, entry) {
			continue
		}
		entries = append(entries, entry)
		if mine {
			ours = append(ours, id)
		}
	}
	for _, entry := range slices.Sorted(slices.Values(want)) {
		if !slices.Contains(entries, entry) {
			entries, ours = append(entries, entry), append(ours, entryID(entry))
		}
	}
	return entries, ours
}

func (r *Reconciler) dropSharedAccount(ctx context.Context, cluster *clusterv1.Cluster) {
	if meta.FindStatusCondition(cluster.Status.Conditions, SharedArgoCDCondition) == nil {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, abandonRemoveTimeout)
	defer cancel()
	workload, found, err := r.Remotes.get(rctx, cluster)
	if err == nil && found {
		err = removeSharedAccount(rctx, workload.client)
	}
	if err != nil {
		ctrl.LoggerFrom(ctx).Info("removing the shared Argo CD's account from the abandoned cluster", "error", err.Error())
	}
}

func (r *Reconciler) leaveShared(ctx context.Context, cluster *clusterv1.Cluster) error {
	if meta.FindStatusCondition(cluster.Status.Conditions, SharedArgoCDCondition) == nil {
		return nil
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return err
	}
	if err = removeSharedAccount(ctx, workload.client); err != nil {
		r.Remotes.forget(cluster)
		return err
	}
	holder, _, err := r.servicesHolder(ctx)
	if err != nil {
		return err
	}
	if holder != nil {
		r.removeFromShared(ctx, holder, func(id string) bool { return id == sharedID(cluster) })
	}
	_, err = keepCondition(ctx, r.Client, r.Reader, cluster, SharedArgoCDCondition, nil)
	return err
}

func (r *Reconciler) sweepShared(ctx context.Context, cluster *clusterv1.Cluster) {
	holder, clusters, err := r.servicesHolder(ctx)
	if err != nil || holder == nil || client.ObjectKeyFromObject(holder) != client.ObjectKeyFromObject(cluster) {
		return
	}
	wanted := map[string]bool{}
	if OffersSharedArgoCD(holder) {
		for i := range clusters {
			if ownedAndLive(&clusters[i], r.ClassNamespace) && ChoosesShared(&clusters[i]) {
				wanted[sharedID(&clusters[i])] = true
			}
		}
	}
	r.removeFromShared(ctx, holder, func(id string) bool { return !wanted[id] })
}

func (r *Reconciler) removeFromShared(ctx context.Context, holder *clusterv1.Cluster, gone func(string) bool) {
	services, found, err := r.Remotes.get(ctx, holder)
	if err == nil && found {
		err = errors.Join(removeSharedEntries(ctx, services.client, gone), r.keepSharedTrust(ctx, services.client))
	}
	if err != nil {
		r.Remotes.forget(holder)
		ctrl.LoggerFrom(ctx).Info("removing clusters from the shared Argo CD failed, trying again", "error", err.Error())
	}
}

// Applications go first and without a finalizer, so that what they deployed stays.
func removeSharedEntries(ctx context.Context, services client.Client, gone func(string) bool) error {
	leaving, err := leavingProjects(ctx, services, gone)
	if err != nil {
		return err
	}
	for _, gvk := range []schema.GroupVersionKind{applicationGVK, appProjectGVK, corev1.SchemeGroupVersion.WithKind(secretKind)} {
		items, err := argoCDObjects(ctx, services, gvk)
		if err != nil {
			return err
		}
		for i := range items {
			o := &items[i]
			id := o.GetLabels()[sharedLabel]
			project, _, err := unstructured.NestedString(o.Object, "spec", projectKey)
			inLeaving := err == nil && gvk == applicationGVK && leaving[project]
			if !inLeaving && (id == "" || !gone(id)) {
				continue
			}
			if err := deleteWithoutCascade(ctx, services, o); err != nil {
				return err
			}
		}
	}
	return nil
}

func leavingProjects(ctx context.Context, services client.Client, gone func(string) bool) (map[string]bool, error) {
	projects, err := argoCDObjects(ctx, services, appProjectGVK)
	if err != nil {
		return nil, err
	}
	leaving := map[string]bool{}
	for i := range projects {
		if id := projects[i].GetLabels()[sharedLabel]; id != "" && gone(id) {
			leaving[projects[i].GetName()] = true
		}
	}
	return leaving, nil
}

func deleteWithoutCascade(ctx context.Context, c client.Client, o *unstructured.Unstructured) error {
	if len(o.GetFinalizers()) > 0 {
		patch := client.MergeFrom(o.DeepCopy())
		o.SetFinalizers(nil)
		if err := client.IgnoreNotFound(c.Patch(ctx, o, patch)); err != nil {
			return fmt.Errorf("lifting the finalizers of %s %s: %w", o.GetKind(), o.GetName(), err)
		}
	}
	if err := client.IgnoreNotFound(c.Delete(ctx, o)); err != nil {
		return fmt.Errorf("deleting %s %s: %w", o.GetKind(), o.GetName(), err)
	}
	return nil
}

func argoCDObjects(ctx context.Context, c client.Client, gvk schema.GroupVersionKind) ([]unstructured.Unstructured, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(gvk.GroupVersion().WithKind(gvk.Kind + "List"))
	var in []client.ListOption
	if gvk.Kind == secretKind {
		in = append(in, client.InNamespace(argoCDNamespace), client.HasLabels{sharedLabel})
	}
	err := c.List(ctx, list, in...)
	if meta.IsNoMatchError(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing %ss: %w", gvk.Kind, err)
	}
	return list.Items, nil
}

func hasOwnApplications(ctx context.Context, c client.Client) (bool, error) {
	for _, gvk := range []schema.GroupVersionKind{applicationGVK, applicationSetGVK} {
		items, err := argoCDObjects(ctx, c, gvk)
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(items, func(o unstructured.Unstructured) bool {
			return gvk != applicationGVK || o.GetNamespace() != argoCDNamespace || o.GetName() != bootstrapApplication
		}) {
			return true, nil
		}
	}
	return false, nil
}

func (r *Reconciler) noteOwnApplications(ctx context.Context, cluster *clusterv1.Cluster, workload client.Client) (bool, error) {
	own, err := hasOwnApplications(ctx, workload)
	if err != nil {
		return false, err
	}
	var cond *metav1.Condition
	if own {
		cond = &metav1.Condition{Status: metav1.ConditionTrue, Reason: "OwnApplications", Message: OwnApplications + ", so it keeps its own Argo CD"}
	}
	_, err = keepCondition(ctx, r.Client, r.Reader, cluster, OwnApplicationsCondition, cond)
	return own, err
}

func (r *Reconciler) noteOwnWhenOffered(ctx context.Context, cluster *clusterv1.Cluster, workload client.Client) error {
	holder, _, err := r.servicesHolder(ctx)
	if err != nil {
		return err
	}
	if OffersSharedArgoCD(holder) && client.ObjectKeyFromObject(holder) != client.ObjectKeyFromObject(cluster) {
		_, err = r.noteOwnApplications(ctx, cluster, workload)
		return err
	}
	_, err = keepCondition(ctx, r.Client, r.Reader, cluster, OwnApplicationsCondition, nil)
	return err
}

func (r *Reconciler) keepsOwnArgoCD(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	there, err := r.anyProxy(ctx, cluster, gitOpsProxy(cluster, argoCD))
	if err != nil {
		return false, err
	}
	if !there {
		_, err = keepCondition(ctx, r.Client, r.Reader, cluster, OwnApplicationsCondition, nil)
		return false, err
	}
	workload, found, err := r.Remotes.get(ctx, cluster)
	if err != nil || !found {
		return true, err
	}
	return r.noteOwnApplications(ctx, cluster, workload.client)
}

func (r *Reconciler) sharedClients(ctx context.Context, cluster *clusterv1.Cluster) ([]string, error) {
	if !OffersSharedArgoCD(cluster) {
		return nil, nil
	}
	_, clusters, err := r.servicesHolder(ctx)
	if err != nil {
		return nil, err
	}
	var hosts []string
	for i := range clusters {
		if host := clusters[i].Spec.ControlPlaneEndpoint.Host; host != "" && ChoosesShared(&clusters[i]) {
			hosts = append(hosts, host)
		}
	}
	slices.Sort(hosts)
	return slices.Compact(hosts), nil
}
