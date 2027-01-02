package provisioner

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

type Identity string

const (
	IdentityHealth         Identity = "health"
	IdentityLogs           Identity = "health-logs"
	IdentityAlerts         Identity = "alerts"
	IdentityBackups        Identity = "backups"
	IdentityRestores       Identity = "restores"
	IdentityAutoscaler     Identity = "autoscaler"
	IdentityNodes          Identity = "nodes"
	IdentityHeadlampIssuer Identity = "headlamp-issuer"
)

const HeadlampAccount = "kubehenge-headlamp"

const roleKind = "Role"

func IdentitySecretName(cluster string, id Identity) string { return cluster + "-" + string(id) }

func mountedSecretName(cluster client.ObjectKey, id Identity) string {
	return qualifiedName(cluster.Namespace, cluster.Name) + "-" + string(id)
}

const (
	IdentityServerKey         = "server"
	IdentityCAKey             = "ca.crt"
	IdentityTokenKey          = "token"
	IdentityKubeconfigKey     = "kubeconfig"
	IdentityExpiresAnnotation = "kubehenge.dev/token-expires"
)

const (
	tokenLifetime = time.Hour
	tokenRenewal  = 20 * time.Minute
)

type workloadIdentity struct {
	id           Identity
	namespace    string
	clusterRules []rbacv1.PolicyRule
	rules        []rbacv1.PolicyRule
	rulesIn      map[string][]rbacv1.PolicyRule
	issues       *issuedAccount
	wanted       func(*WorkloadIdentities, *clusterv1.Cluster) (bool, error)
	deleteInside bool
	policy       *identityPolicy
	mounted      bool
	target       string
}

const verbPatch = "patch"

type identityPolicy struct {
	match       []admissionregistrationv1.NamedRuleWithOperations
	validations []admissionregistrationv1.Validation
}

type issuedAccount struct {
	name        string
	clusterRole string
}

func (w *workloadIdentity) account() string { return "kubehenge-" + string(w.id) }

var workloadIdentities = []workloadIdentity{
	{
		id: IdentityHealth, namespace: metav1.NamespaceSystem, wanted: always,
		clusterRules: []rbacv1.PolicyRule{
			{APIGroups: []string{""}, Resources: []string{"nodes", "pods", "events", "persistentvolumeclaims", "namespaces"}, Verbs: []string{"get", "list"}},
			{APIGroups: []string{"events.k8s.io"}, Resources: []string{"events"}, Verbs: []string{"get", "list"}},
			{NonResourceURLs: []string{"/readyz", "/readyz/*"}, Verbs: []string{"get"}},
			{APIGroups: []string{"metrics.k8s.io"}, Resources: []string{"nodes"}, Verbs: []string{"list"}},
			{NonResourceURLs: []string{"/metrics"}, Verbs: []string{"get"}},
			{APIGroups: []string{admissionregistrationv1.GroupName}, Resources: []string{"validatingwebhookconfigurations", "mutatingwebhookconfigurations"}, Verbs: []string{"get", "list"}},
			{APIGroups: []string{"discovery.k8s.io"}, Resources: []string{"endpointslices"}, Verbs: []string{"get", "list"}},
		},
		rulesIn: map[string][]rbacv1.PolicyRule{
			corev1.NamespaceNodeLease: {{APIGroups: []string{"coordination.k8s.io"}, Resources: []string{"leases"}, Verbs: []string{"get", "list"}}},
		},
	},
	{
		id: IdentityLogs, namespace: metav1.NamespaceSystem, wanted: always,
		clusterRules: []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"pods/log"}, Verbs: []string{"get"}}},
	},
	{
		id: IdentityAlerts, namespace: MonitoringNamespace, wanted: monitors, deleteInside: true,
		rules: []rbacv1.PolicyRule{{
			APIGroups: []string{""}, Resources: []string{"services/proxy"}, ResourceNames: []string{AlertmanagerProxyName}, Verbs: []string{"get"},
		}},
	},
	{
		id: IdentityBackups, namespace: VeleroNamespace, wanted: backsUp,
		rules: []rbacv1.PolicyRule{
			{APIGroups: []string{veleroAPIGroup}, Resources: []string{
				"backups", "restores", "schedules", "backupstoragelocations", "podvolumebackups", "podvolumerestores",
				veleroDeleteRequests, "downloadrequests",
			}, Verbs: []string{"get", "list"}},
			{APIGroups: []string{veleroAPIGroup}, Resources: []string{"backups", veleroDeleteRequests, "downloadrequests"}, Verbs: []string{"create"}},
		},
	},
	{
		id: IdentityRestores, namespace: VeleroNamespace, wanted: backsUp,
		rules: []rbacv1.PolicyRule{
			{APIGroups: []string{veleroAPIGroup}, Resources: []string{"backups", "restores", "backupstoragelocations"}, Verbs: []string{"get", "list"}},
			{APIGroups: []string{veleroAPIGroup}, Resources: []string{"restores"}, Verbs: []string{"create"}},
			{APIGroups: []string{veleroAPIGroup}, Resources: []string{veleroDeleteRequests}, Verbs: []string{"list"}},
		},
	},
	{
		id: IdentityAutoscaler, namespace: metav1.NamespaceSystem, wanted: autoscalesBeside, mounted: true,
		clusterRules: autoscalerWorkloadRules, rules: autoscalerStatusRules,
	},
	{
		id: IdentityNodes, namespace: metav1.NamespaceSystem, wanted: always,
		clusterRules: []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"nodes"}, Verbs: []string{"get", verbPatch}}},
		policy: &identityPolicy{
			match: []admissionregistrationv1.NamedRuleWithOperations{{
				Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Update},
				APIGroups:  []string{""}, APIVersions: []string{"v1"}, Resources: []string{"nodes"},
			}},
			validations: []admissionregistrationv1.Validation{{
				Expression: "object.metadata.?labels.orValue({}) == oldObject.metadata.?labels.orValue({}) && " +
					"object.metadata.?annotations.orValue({}) == oldObject.metadata.?annotations.orValue({}) && " +
					"object.metadata.?finalizers.orValue([]) == oldObject.metadata.?finalizers.orValue([]) && " +
					"object.metadata.?ownerReferences.orValue([]) == oldObject.metadata.?ownerReferences.orValue([]) && " +
					"object.spec.?taints.orValue([]) == oldObject.spec.?taints.orValue([]) && " +
					"object.spec.?providerID.orValue('') == oldObject.spec.?providerID.orValue('') && " +
					"object.spec.?podCIDRs.orValue([]) == oldObject.spec.?podCIDRs.orValue([]) && " +
					"object.spec.?configSource == oldObject.spec.?configSource",
				Message: "Kubehenge's nodes identity cordons and uncordons nodes and changes nothing else of them",
			}},
		},
	},
	{
		id: IdentityHeadlampIssuer, namespace: metav1.NamespaceSystem, wanted: signsInToHeadlamp, deleteInside: true,
		issues: &issuedAccount{name: HeadlampAccount, clusterRole: "cluster-admin"},
		rules: []rbacv1.PolicyRule{{
			APIGroups: []string{""}, Resources: []string{"serviceaccounts/token"}, ResourceNames: []string{HeadlampAccount}, Verbs: []string{"create"},
		}},
	},
}

func identityOf(id Identity) *workloadIdentity {
	for i := range workloadIdentities {
		if workloadIdentities[i].id == id {
			return &workloadIdentities[i]
		}
	}
	panic("no identity " + string(id))
}

func always(*WorkloadIdentities, *clusterv1.Cluster) (bool, error) { return true, nil }

func monitors(_ *WorkloadIdentities, cluster *clusterv1.Cluster) (bool, error) {
	m, _, err := optionalVariable[Monitoring](cluster, monitoringAddon)
	return m.Enabled, err
}

func backsUp(_ *WorkloadIdentities, cluster *clusterv1.Cluster) (bool, error) {
	b, _, err := optionalVariable[Backups](cluster, backupsVariable)
	return b.Enabled, err
}

func autoscalesBeside(_ *WorkloadIdentities, cluster *clusterv1.Cluster) (bool, error) {
	if !autoscaled(cluster) {
		return false, nil
	}
	s, err := autoscalerSettingsOf(cluster)
	return s.Placement == PlacementManagement, err
}

func signsInToHeadlamp(w *WorkloadIdentities, cluster *clusterv1.Cluster) (bool, error) {
	if slices.Contains(w.HeadlampNamespaces, cluster.Namespace) {
		return true, nil
	}
	if len(w.HeadlampNamespaces) == 0 || w.Reader == nil {
		return false, nil
	}
	ns := &corev1.Namespace{}
	if err := client.IgnoreNotFound(w.Reader.Get(context.Background(), client.ObjectKey{Name: cluster.Namespace}, ns)); err != nil {
		return false, fmt.Errorf("reading namespace %s: %w", cluster.Namespace, err)
	}
	return ns.Labels[InterfaceNamespaceLabel] == trueText, nil
}

type WorkloadIdentities struct {
	Client             client.Client
	Reader             client.Reader
	ClassNamespace     string
	MountNamespace     string
	Remotes            *Remotes
	HeadlampNamespaces []string

	now func() time.Time
}

func (w *WorkloadIdentities) SetupWithManager(mgr ctrl.Manager) error {
	err := ctrl.NewControllerManagedBy(mgr).
		For(&clusterv1.Cluster{}, builder.WithPredicates(predicate.Or(
			predicate.GenerationChangedPredicate{},
			predicate.AnnotationChangedPredicate{},
		))).
		// A plugin's file says which Service its dashboard's identity reaches.
		Watches(PluginObject(), handler.EnqueueRequestsFromMapFunc((&Reconciler{Client: w.Client, ClassNamespace: w.ClassNamespace}).allClusters)).
		Named("workload-identities").
		Complete(w)
	if err != nil {
		return fmt.Errorf("setting up the workload identities: %w", err)
	}
	return nil
}

func (w *WorkloadIdentities) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	result, err := w.reconcileOnce(ctx, req)
	return quietWait(ctx, result, err)
}

func (w *WorkloadIdentities) reconcileOnce(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	cluster := &clusterv1.Cluster{}
	if err := w.Client.Get(ctx, req.NamespacedName, cluster); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, w.removeMounted(ctx, req.NamespacedName)
		}
		return ctrl.Result{}, fmt.Errorf("reading cluster %s: %w", req.NamespacedName, err)
	}
	if !Owns(cluster, w.ClassNamespace) {
		return ctrl.Result{}, nil
	}
	if !cluster.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, w.removeMounted(ctx, req.NamespacedName)
	}
	wanted, removed, err := w.removeUnwanted(ctx, cluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !removed {
		return ctrl.Result{RequeueAfter: waitInterval}, nil
	}
	if len(wanted) == 0 {
		return ctrl.Result{}, nil
	}
	if !meta.IsStatusConditionTrue(cluster.Status.Conditions, clusterv1.ClusterControlPlaneInitializedCondition) {
		return ctrl.Result{RequeueAfter: waitInterval}, nil
	}
	return w.renewDue(ctx, cluster, wanted)
}

func (w *WorkloadIdentities) renewDue(ctx context.Context, cluster *clusterv1.Cluster, wanted []*workloadIdentity) (ctrl.Result, error) {
	due, next, err := w.renewalDue(ctx, cluster, wanted, w.clock())
	if err != nil || len(due) == 0 {
		return ctrl.Result{RequeueAfter: next}, err
	}
	workload, found, err := w.Remotes.get(ctx, cluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !found {
		return ctrl.Result{RequeueAfter: waitInterval}, nil
	}
	for _, id := range due {
		renewed, err := w.renew(ctx, cluster, workload, id)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !renewed {
			next = min(next, waitInterval)
		}
	}
	return ctrl.Result{RequeueAfter: next}, nil
}

func (w *WorkloadIdentities) renew(ctx context.Context, cluster *clusterv1.Cluster, workload remote, id *workloadIdentity) (bool, error) {
	if err := w.retargeted(ctx, cluster, workload, id); err != nil {
		w.Remotes.forget(cluster)
		return false, err
	}
	ready, err := id.ensure(ctx, workload.client)
	if err != nil {
		w.Remotes.forget(cluster)
		return false, err
	}
	if !ready {
		return false, nil
	}
	token, expires, err := requestToken(ctx, workload.client, id.namespace, id.account())
	if err != nil {
		w.Remotes.forget(cluster)
		return false, err
	}
	return true, w.writeToken(ctx, cluster, workload, id, token, expires)
}

func (w *WorkloadIdentities) secretKey(cluster client.ObjectKey, id *workloadIdentity) client.ObjectKey {
	if id.mounted {
		return client.ObjectKey{Namespace: w.MountNamespace, Name: mountedSecretName(cluster, id.id)}
	}
	return client.ObjectKey{Namespace: cluster.Namespace, Name: IdentitySecretName(cluster.Name, id.id)}
}

func (w *WorkloadIdentities) removeUnwanted(ctx context.Context, cluster *clusterv1.Cluster) ([]*workloadIdentity, bool, error) {
	wanted, removed, err := w.dashboardWanted(ctx, cluster)
	if err != nil {
		return nil, false, err
	}
	for i := range workloadIdentities {
		id := &workloadIdentities[i]
		on, err := id.wanted(w, cluster)
		if err != nil {
			return nil, false, err
		}
		if on {
			wanted = append(wanted, id)
			continue
		}
		gone, err := w.removeIdentity(ctx, cluster, id)
		if err != nil {
			return nil, false, err
		}
		removed = removed && gone
	}
	return wanted, removed, nil
}

func (w *WorkloadIdentities) removeIdentity(ctx context.Context, cluster *clusterv1.Cluster, id *workloadIdentity) (bool, error) {
	key := w.secretKey(client.ObjectKeyFromObject(cluster), id)
	s := &corev1.Secret{}
	err := w.Client.Get(ctx, key, s)
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading Secret %s: %w", key, err)
	}
	if target := s.Annotations[DashboardTargetAnnotation]; target != "" {
		id = dashboardIdentity(target)
	}
	if id.deleteInside {
		workload, found, err := w.Remotes.get(ctx, cluster)
		if err != nil || !found {
			return false, err
		}
		if err := id.remove(ctx, workload.client); err != nil {
			w.Remotes.forget(cluster)
			return false, err
		}
	}
	return true, w.deleteSecret(ctx, key, s)
}

func (w *WorkloadIdentities) removeMounted(ctx context.Context, cluster client.ObjectKey) error {
	for i := range workloadIdentities {
		if id := &workloadIdentities[i]; id.mounted {
			if err := w.removeSecret(ctx, w.secretKey(cluster, id)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *WorkloadIdentities) removeSecret(ctx context.Context, key client.ObjectKey) error {
	s := &corev1.Secret{}
	err := w.Client.Get(ctx, key, s)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading Secret %s: %w", key, err)
	}
	return w.deleteSecret(ctx, key, s)
}

func (w *WorkloadIdentities) deleteSecret(ctx context.Context, key client.ObjectKey, s *corev1.Secret) error {
	if err := client.IgnoreNotFound(w.Client.Delete(ctx, s, client.Preconditions{UID: &s.UID})); err != nil {
		return fmt.Errorf("deleting Secret %s: %w", key, err)
	}
	return nil
}

func (w *WorkloadIdentities) clock() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}

func (w *WorkloadIdentities) renewalDue(ctx context.Context, cluster *clusterv1.Cluster, ids []*workloadIdentity, now time.Time) ([]*workloadIdentity, time.Duration, error) {
	var due []*workloadIdentity
	next := tokenRenewal
	for _, id := range ids {
		key := w.secretKey(client.ObjectKeyFromObject(cluster), id)
		s := &corev1.Secret{}
		if err := w.Client.Get(ctx, key, s); err != nil && !apierrors.IsNotFound(err) {
			return nil, 0, fmt.Errorf("reading Secret %s: %w", key, err)
		}
		left := tokenLeft(s, now)
		if left == 0 || s.Annotations[DashboardTargetAnnotation] != id.target {
			due = append(due, id)
			continue
		}
		next = min(next, left)
	}
	return due, next, nil
}

func tokenLeft(s *corev1.Secret, now time.Time) time.Duration {
	expires, err := time.Parse(time.RFC3339, s.Annotations[IdentityExpiresAnnotation])
	if err != nil || len(s.Data[IdentityTokenKey]) == 0 {
		return 0
	}
	return max(expires.Add(tokenRenewal-tokenLifetime).Sub(now), 0)
}

func (w *WorkloadIdentities) writeToken(ctx context.Context, cluster *clusterv1.Cluster, workload remote, id *workloadIdentity, token string, expires time.Time) error {
	key := client.ObjectKeyFromObject(cluster)
	at := w.secretKey(key, id)
	data := tokenData(workload.config.Host, workload.config.CAData, token)
	s := &corev1.Secret{Namespace: at.Namespace, Name: at.Name}
	if !id.mounted {
		return applyOwned(ctx, w.Client, cluster, s, func(got *corev1.Secret) {
			setToken(got, data, expires)
			if id.target != "" {
				metav1.SetMetaDataAnnotation(&got.ObjectMeta, DashboardTargetAnnotation, id.target)
			}
		})
	}
	if err := withKubeconfig(data); err != nil {
		return err
	}
	_, err := controllerutil.CreateOrUpdate(ctx, w.Client, s, func() error {
		if s.Labels == nil {
			s.Labels = map[string]string{}
		}
		maps.Copy(s.Labels, map[string]string{ClusterNamespaceLabel: key.Namespace, ClusterNameLabel: key.Name})
		setToken(s, data, expires)
		return nil
	})
	if err != nil {
		return fmt.Errorf("applying Secret %s: %w", at, err)
	}
	return nil
}

func tokenData(server string, ca []byte, token string) map[string][]byte {
	return map[string][]byte{IdentityServerKey: []byte(server), IdentityCAKey: ca, IdentityTokenKey: []byte(token)}
}

func withKubeconfig(data map[string][]byte) error {
	server := string(data[IdentityServerKey])
	config := clientcmdapi.NewConfig()
	config.Clusters["cluster"] = &clientcmdapi.Cluster{Server: server, CertificateAuthority: IdentityCAKey}
	config.AuthInfos["identity"] = &clientcmdapi.AuthInfo{TokenFile: IdentityTokenKey}
	config.Contexts["cluster"] = &clientcmdapi.Context{Cluster: "cluster", AuthInfo: "identity"}
	config.CurrentContext = "cluster"
	written, err := clientcmd.Write(*config)
	if err != nil {
		return fmt.Errorf("writing a kubeconfig for %s: %w", server, err)
	}
	data[IdentityKubeconfigKey] = written
	return nil
}

func setToken(s *corev1.Secret, data map[string][]byte, expires time.Time) {
	s.Type = corev1.SecretTypeOpaque
	s.Data = data
	metav1.SetMetaDataAnnotation(&s.ObjectMeta, IdentityExpiresAnnotation, expires.UTC().Format(time.RFC3339))
}

type identityObject struct {
	kind   string
	obj    client.Object
	mutate func()
}

func (w *workloadIdentity) issuedObjects() []identityObject {
	a := w.issues
	if a == nil {
		return nil
	}
	sa := &corev1.ServiceAccount{Namespace: w.namespace, Name: a.name}
	binding := &rbacv1.ClusterRoleBinding{Name: a.name}
	ref := rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: a.clusterRole}
	subjects := []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: a.name, Namespace: w.namespace}}
	return []identityObject{
		{rbacv1.ServiceAccountKind, sa, func() { sa.AutomountServiceAccountToken = new(false) }},
		{"ClusterRoleBinding", binding, func() { binding.RoleRef, binding.Subjects = ref, subjects }},
	}
}

func (w *workloadIdentity) ownObjects() []identityObject {
	account := w.account()
	subjects := []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: account, Namespace: w.namespace}}
	sa := &corev1.ServiceAccount{Namespace: w.namespace, Name: account}
	objects := []identityObject{{rbacv1.ServiceAccountKind, sa, func() { sa.AutomountServiceAccountToken = new(false) }}}
	if p := w.policy; p != nil {
		objects = append(objects, w.policyObjects(p)...)
	}
	if len(w.clusterRules) > 0 {
		role := &rbacv1.ClusterRole{Name: account}
		binding := &rbacv1.ClusterRoleBinding{Name: account}
		ref := rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: account}
		objects = append(objects,
			identityObject{"ClusterRole", role, func() { role.Rules = w.clusterRules }},
			identityObject{"ClusterRoleBinding", binding, func() { binding.RoleRef, binding.Subjects = ref, subjects }})
	}
	if len(w.rules) > 0 {
		role := &rbacv1.Role{Namespace: w.namespace, Name: account}
		binding := &rbacv1.RoleBinding{Namespace: w.namespace, Name: account}
		ref := rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: roleKind, Name: account}
		objects = append(objects,
			identityObject{roleKind, role, func() { role.Rules = w.rules }},
			identityObject{"RoleBinding", binding, func() { binding.RoleRef, binding.Subjects = ref, subjects }})
	}
	for _, namespace := range slices.Sorted(maps.Keys(w.rulesIn)) {
		role := &rbacv1.Role{Namespace: namespace, Name: account}
		binding := &rbacv1.RoleBinding{Namespace: namespace, Name: account}
		ref := rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: roleKind, Name: account}
		rules := w.rulesIn[namespace]
		objects = append(objects,
			identityObject{roleKind, role, func() { role.Rules = rules }},
			identityObject{"RoleBinding", binding, func() { binding.RoleRef, binding.Subjects = ref, subjects }})
	}
	return objects
}

func (w *workloadIdentity) policyObjects(p *identityPolicy) []identityObject {
	account := w.account()
	username := "system:serviceaccount:" + w.namespace + ":" + account
	policy := &admissionregistrationv1.ValidatingAdmissionPolicy{Name: account}
	binding := &admissionregistrationv1.ValidatingAdmissionPolicyBinding{Name: account}
	return []identityObject{
		{"ValidatingAdmissionPolicy", policy, func() {
			policy.Spec = admissionregistrationv1.ValidatingAdmissionPolicySpec{
				FailurePolicy:    new(admissionregistrationv1.Fail),
				MatchConstraints: &admissionregistrationv1.MatchResources{ResourceRules: p.match},
				MatchConditions: []admissionregistrationv1.MatchCondition{{
					Name: "identity", Expression: "request.userInfo.username == '" + username + "'",
				}},
				Validations: p.validations,
			}
		}},
		{"ValidatingAdmissionPolicyBinding", binding, func() {
			binding.Spec = admissionregistrationv1.ValidatingAdmissionPolicyBindingSpec{
				PolicyName: account, ValidationActions: []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny},
			}
		}},
	}
}

func (w *workloadIdentity) ensure(ctx context.Context, workload client.Client) (bool, error) {
	if err := workload.Get(ctx, client.ObjectKey{Name: w.namespace}, &corev1.Namespace{}); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("reading namespace %s: %w", w.namespace, err)
	}
	for _, o := range slices.Concat(w.issuedObjects(), w.ownObjects()) {
		if _, err := controllerutil.CreateOrUpdate(ctx, workload, o.obj, func() error { o.mutate(); return nil }); err != nil {
			return false, fmt.Errorf("applying %s %s: %w", o.kind, o.obj.GetName(), err)
		}
	}
	return true, nil
}

func (w *workloadIdentity) remove(ctx context.Context, workload client.Client) error {
	own := w.ownObjects()
	slices.Reverse(own)
	for _, o := range slices.Concat(w.issuedObjects(), own) {
		if err := client.IgnoreNotFound(workload.Delete(ctx, o.obj)); err != nil {
			return fmt.Errorf("deleting %s %s: %w", o.kind, o.obj.GetName(), err)
		}
	}
	return nil
}

func requestToken(ctx context.Context, c client.Client, namespace, account string) (string, time.Time, error) {
	req := &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{
		ExpirationSeconds: new(int64(tokenLifetime / time.Second)),
	}}
	sa := &corev1.ServiceAccount{Namespace: namespace, Name: account}
	if err := c.SubResource("token").Create(ctx, sa, req); err != nil {
		return "", time.Time{}, fmt.Errorf("requesting a token for %s: %w", account, err)
	}
	if req.Status.Token == "" {
		return "", time.Time{}, fmt.Errorf("the cluster made no token for %s", account)
	}
	return req.Status.Token, req.Status.ExpirationTimestamp.Time, nil
}
