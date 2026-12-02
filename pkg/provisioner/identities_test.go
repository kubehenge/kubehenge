package provisioner

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// tokenIssuer stands in for a workload cluster's TokenRequest API: each token is new, and lasts as
// long as asked from the test's clock.
type tokenIssuer struct {
	mu     sync.Mutex
	now    func() time.Time
	issued []string
}

func (ti *tokenIssuer) create(_ context.Context, _ client.Client, sub string, obj, body client.Object, _ ...client.SubResourceCreateOption) error {
	req, ok := body.(*authenticationv1.TokenRequest)
	if sub != "token" || !ok {
		return fmt.Errorf("unexpected %s of %T", sub, body)
	}
	ti.mu.Lock()
	defer ti.mu.Unlock()
	ti.issued = append(ti.issued, obj.GetName())
	req.Status.Token = fmt.Sprintf("token-%d-%s", len(ti.issued), obj.GetName())
	req.Status.ExpirationTimestamp = metav1.NewTime(ti.now().Add(time.Duration(*req.Spec.ExpirationSeconds) * time.Second))
	return nil
}

func (ti *tokenIssuer) count() int {
	ti.mu.Lock()
	defer ti.mu.Unlock()
	return len(ti.issued)
}

// tokensOf counts the tokens made of an account.
func (ti *tokenIssuer) tokensOf(account string) int {
	ti.mu.Lock()
	defer ti.mu.Unlock()
	n := 0
	for _, a := range ti.issued {
		if a == account {
			n++
		}
	}
	return n
}

func initialised(c *clusterv1.Cluster) *clusterv1.Cluster {
	c.Status.Conditions = append(c.Status.Conditions, metav1.Condition{
		Type: clusterv1.ClusterControlPlaneInitializedCondition, Status: metav1.ConditionTrue, Reason: "Up",
	})
	return c
}

// identitiesFixture is a WorkloadIdentities with the management and workload clusters it acts on,
// and what issues the workload cluster's tokens.
type identitiesFixture struct {
	w        *WorkloadIdentities
	kube     client.Client
	workload client.Client
	issuer   *tokenIssuer
}

func newIdentities(t *testing.T, c *clusterv1.Cluster, clock *time.Time) identitiesFixture {
	t.Helper()
	r, kube := newReconciler(t, &fakeCloud{}, c)
	issuer := &tokenIssuer{now: func() time.Time { return *clock }}
	inside := fake.NewClientBuilder().WithScheme(remoteScheme).WithObjects(&corev1.Namespace{Name: metav1.NamespaceSystem}).Build()
	workload := interceptor.NewClient(inside, interceptor.Funcs{SubResourceCreate: issuer.create})
	config := &rest.Config{Host: "https://10.0.0.20:6443", CAData: []byte("the cluster CA")}
	w := &WorkloadIdentities{
		Client: r.Client, ClassNamespace: r.ClassNamespace, MountNamespace: autoscalerNamespace,
		Remotes: &Remotes{byCluster: map[string]remote{remoteKey(c): {config: config, client: workload, until: time.Now().Add(time.Hour)}}},
		now:     func() time.Time { return *clock },
	}
	return identitiesFixture{w: w, kube: kube, workload: workload, issuer: issuer}
}

func reconcileIdentities(t *testing.T, w *WorkloadIdentities, c *clusterv1.Cluster) ctrl.Result {
	t.Helper()
	result, err := w.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(c)})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// secretsBeside says which of the identities' Secrets are beside the cluster.
func secretsBeside(t *testing.T, kube client.Client, c *clusterv1.Cluster, ids ...Identity) []Identity {
	t.Helper()
	var found []Identity
	for _, id := range ids {
		err := kube.Get(context.Background(), client.ObjectKey{Namespace: c.Namespace, Name: IdentitySecretName(c.Name, id)}, &corev1.Secret{})
		switch {
		case err == nil:
			found = append(found, id)
		case !apierrors.IsNotFound(err):
			t.Fatal(err)
		}
	}
	return found
}

func TestIdentityTokensBesideTheCluster(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	c := initialised(storageCluster())
	f := newIdentities(t, c, &clock)
	w, kube, issuer := f.w, f.kube, f.issuer

	if got := reconcileIdentities(t, w, c); got.RequeueAfter != tokenRenewal {
		t.Errorf("requeued after %v, want %v", got.RequeueAfter, tokenRenewal)
	}
	for _, name := range []string{"web-health", "web-health-logs", "web-nodes"} {
		s := &corev1.Secret{}
		if err := kube.Get(context.Background(), client.ObjectKey{Namespace: c.Namespace, Name: name}, s); err != nil {
			t.Fatal(err)
		}
		if string(s.Data[IdentityServerKey]) != "https://10.0.0.20:6443" || string(s.Data[IdentityCAKey]) != "the cluster CA" || len(s.Data[IdentityTokenKey]) == 0 {
			t.Errorf("%s holds %q", name, s.Data)
		}
		if s.Annotations[IdentityExpiresAnnotation] != "2026-10-22T10:00:00Z" {
			t.Errorf("%s runs out at %q, want an hour from now", name, s.Annotations[IdentityExpiresAnnotation])
		}
		if len(s.OwnerReferences) != 1 || s.OwnerReferences[0].Name != c.Name {
			t.Errorf("%s is owned by %v, want the Cluster, so it goes with it", name, s.OwnerReferences)
		}
	}
	if issuer.count() != 3 {
		t.Fatalf("%d tokens made, want one per identity", issuer.count())
	}
	if got := secretsBeside(t, kube, c, IdentityBackups, IdentityRestores); len(got) != 0 {
		t.Errorf("%v beside a cluster that does not back up", got)
	}

	// Looked at again before the renewal is due, nothing is asked of the cluster.
	clock = clock.Add(5 * time.Minute)
	if got := reconcileIdentities(t, w, c); got.RequeueAfter != 15*time.Minute || issuer.count() != 3 {
		t.Errorf("after 5 minutes: requeued after %v with %d tokens, want 15m and no new ones", got.RequeueAfter, issuer.count())
	}
	clock = clock.Add(16 * time.Minute)
	reconcileIdentities(t, w, c)
	if issuer.count() != 6 {
		t.Errorf("after 21 minutes, %d tokens, want every one renewed", issuer.count())
	}
}

func TestIdentitiesWaitForTheControlPlane(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	c := storageCluster()
	f := newIdentities(t, c, &clock)
	w, kube, issuer := f.w, f.kube, f.issuer
	if got := reconcileIdentities(t, w, c); got.RequeueAfter != waitInterval || issuer.count() != 0 {
		t.Errorf("requeued after %v with %d tokens, want %v and none", got.RequeueAfter, issuer.count(), waitInterval)
	}
	if got := secretsBeside(t, kube, c, IdentityHealth, IdentityLogs); len(got) != 0 {
		t.Errorf("%v before the control plane is up", got)
	}
}

// clusterRights reads the rules an identity in kube-system is granted cluster-wide.
func clusterRights(t *testing.T, workload client.Client, name string) []rbacv1.PolicyRule {
	t.Helper()
	role, binding := &rbacv1.ClusterRole{}, &rbacv1.ClusterRoleBinding{}
	for _, o := range []client.Object{role, binding} {
		if err := workload.Get(context.Background(), client.ObjectKey{Name: name}, o); err != nil {
			t.Fatal(err)
		}
	}
	checkBinding(t, workload, metav1.NamespaceSystem, name, binding.RoleRef, binding.Subjects)
	return role.Rules
}

// namespacedRights reads the rules an identity is granted in its own namespace.
func namespacedRights(t *testing.T, workload client.Client, namespace, name string) []rbacv1.PolicyRule {
	t.Helper()
	role, binding := &rbacv1.Role{}, &rbacv1.RoleBinding{}
	for _, o := range []client.Object{role, binding} {
		if err := workload.Get(context.Background(), client.ObjectKey{Namespace: namespace, Name: name}, o); err != nil {
			t.Fatal(err)
		}
	}
	checkBinding(t, workload, namespace, name, binding.RoleRef, binding.Subjects)
	return role.Rules
}

// checkBinding checks that an identity's role is bound to its ServiceAccount alone, whose token is
// mounted into no pod.
func checkBinding(t *testing.T, workload client.Client, namespace, name string, ref rbacv1.RoleRef, subjects []rbacv1.Subject) {
	t.Helper()
	want := []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: name, Namespace: namespace}}
	if ref.Name != name || !slices.Equal(subjects, want) {
		t.Errorf("%s binds %v to %v", name, ref, subjects)
	}
	sa := &corev1.ServiceAccount{}
	if err := workload.Get(context.Background(), client.ObjectKey{Namespace: namespace, Name: name}, sa); err != nil {
		t.Fatal(err)
	}
	if sa.AutomountServiceAccountToken == nil || *sa.AutomountServiceAccountToken {
		t.Errorf("%s has its token mounted into pods", name)
	}
}

// The health identity reads states and nothing they hold. The logs identity reads logs and nothing
// else. Neither writes.
func TestHealthIdentitiesReadOnly(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	c := initialised(storageCluster())
	f := newIdentities(t, c, &clock)
	reconcileIdentities(t, f.w, c)

	for _, r := range clusterRights(t, f.workload, "kubehenge-health") {
		if slices.ContainsFunc(r.Verbs, func(v string) bool { return v != "get" && v != "list" }) {
			t.Errorf("the health identity may %v %v", r.Verbs, r.Resources)
		}
		if slices.Contains(r.Resources, "secrets") || slices.Contains(r.Resources, "pods/log") || slices.Contains(r.Resources, "pods/exec") || slices.Contains(r.Resources, "*") {
			t.Errorf("the health identity may read %v", r.Resources)
		}
	}
	if got := clusterRights(t, f.workload, "kubehenge-health-logs"); len(got) != 1 || !slices.Equal(got[0].Resources, []string{"pods/log"}) || !slices.Equal(got[0].Verbs, []string{"get"}) {
		t.Errorf("the logs identity may do %+v, want get pods/log alone", got)
	}
}

// The health identity reads leases in kube-node-lease alone, never cluster-wide.
func TestHealthIdentityReadsLeasesOnlyInTheNodeLeaseNamespace(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	c := initialised(storageCluster())
	f := newIdentities(t, c, &clock)
	reconcileIdentities(t, f.w, c)

	for _, r := range clusterRights(t, f.workload, "kubehenge-health") {
		if slices.Contains(r.Resources, "leases") {
			t.Errorf("the health identity reads leases cluster-wide: %+v", r)
		}
	}
	role, binding := &rbacv1.Role{}, &rbacv1.RoleBinding{}
	key := client.ObjectKey{Namespace: corev1.NamespaceNodeLease, Name: "kubehenge-health"}
	for _, o := range []client.Object{role, binding} {
		if err := f.workload.Get(context.Background(), key, o); err != nil {
			t.Fatal(err)
		}
	}
	want := []rbacv1.PolicyRule{{APIGroups: []string{"coordination.k8s.io"}, Resources: []string{"leases"}, Verbs: []string{"get", "list"}}}
	if !reflect.DeepEqual(role.Rules, want) {
		t.Errorf("rules in %s: %+v, want %+v", key.Namespace, role.Rules, want)
	}
	subjects := []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: "kubehenge-health", Namespace: metav1.NamespaceSystem}}
	if binding.RoleRef.Kind != "Role" || binding.RoleRef.Name != "kubehenge-health" || !slices.Equal(binding.Subjects, subjects) {
		t.Errorf("binding %+v to %+v", binding.RoleRef, binding.Subjects)
	}
}

// The nodes identity may get and patch nodes and nothing else, and its admission policy acts on its
// own requests alone.
func TestNodesIdentityPatchesNodesAlone(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	c := initialised(storageCluster())
	f := newIdentities(t, c, &clock)
	reconcileIdentities(t, f.w, c)

	got := clusterRights(t, f.workload, "kubehenge-nodes")
	if len(got) != 1 || !slices.Equal(got[0].Resources, []string{"nodes"}) || !slices.Equal(got[0].Verbs, []string{"get", "patch"}) {
		t.Errorf("the nodes identity may do %+v, want get and patch nodes alone", got)
	}
	policy := &admissionregistrationv1.ValidatingAdmissionPolicy{}
	binding := &admissionregistrationv1.ValidatingAdmissionPolicyBinding{}
	for _, o := range []client.Object{policy, binding} {
		if err := f.workload.Get(context.Background(), client.ObjectKey{Name: "kubehenge-nodes"}, o); err != nil {
			t.Fatal(err)
		}
	}
	conditions := policy.Spec.MatchConditions
	if len(conditions) != 1 || conditions[0].Expression != "request.userInfo.username == 'system:serviceaccount:kube-system:kubehenge-nodes'" {
		t.Errorf("the policy acts on %+v", conditions)
	}
	if binding.Spec.PolicyName != policy.Name || !slices.Equal(binding.Spec.ValidationActions, []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny}) {
		t.Errorf("the policy is bound as %+v", binding.Spec)
	}
}

// The backup identities come once the velero namespace is there, may do nothing outside Velero's
// resources, and go when backups are switched off.
func TestBackupIdentitiesGoWithBackups(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	c := initialised(backupsCluster(`{"enabled":true,"target":"store"}`))
	f := newIdentities(t, c, &clock)
	ctx := context.Background()

	if got := reconcileIdentities(t, f.w, c); got.RequeueAfter != waitInterval || f.issuer.count() != 3 {
		t.Errorf("before Velero's namespace: requeued after %v with %d tokens, want %v and those of every cluster", got.RequeueAfter, f.issuer.count(), waitInterval)
	}
	if got := secretsBeside(t, f.kube, c, IdentityBackups, IdentityRestores); len(got) != 0 {
		t.Errorf("%v before Velero's namespace", got)
	}
	if err := f.workload.Create(ctx, &corev1.Namespace{Name: VeleroNamespace}); err != nil {
		t.Fatal(err)
	}
	if got := reconcileIdentities(t, f.w, c); got.RequeueAfter != tokenRenewal || f.issuer.count() != 5 {
		t.Errorf("requeued after %v with %d tokens, want %v and the backup identities' besides", got.RequeueAfter, f.issuer.count(), tokenRenewal)
	}
	if got := secretsBeside(t, f.kube, c, IdentityBackups, IdentityRestores); len(got) != 2 {
		t.Fatalf("only %v beside the cluster", got)
	}

	creates := func(name string) []string {
		t.Helper()
		var made []string
		for _, r := range namespacedRights(t, f.workload, VeleroNamespace, name) {
			if !slices.Equal(r.APIGroups, []string{veleroAPIGroup}) || len(r.NonResourceURLs) > 0 || len(r.ResourceNames) > 0 {
				t.Errorf("%s may reach beyond Velero's resources: %+v", name, r)
			}
			for _, v := range r.Verbs {
				switch v {
				case "get", "list":
				case "create":
					made = append(made, r.Resources...)
				default:
					t.Errorf("%s may %s %v", name, v, r.Resources)
				}
			}
		}
		return made
	}
	if got := creates("kubehenge-backups"); !slices.Equal(got, []string{"backups", "deletebackuprequests", "downloadrequests"}) {
		t.Errorf("the backups identity may create %v, want backups and Velero's requests to delete one or download a file alone", got)
	}
	if got := creates("kubehenge-restores"); !slices.Equal(got, []string{"restores"}) {
		t.Errorf("the restores identity may create %v, want restores alone", got)
	}

	current := &clusterv1.Cluster{}
	if err := f.kube.Get(ctx, client.ObjectKeyFromObject(c), current); err != nil {
		t.Fatal(err)
	}
	for i := range current.Spec.Topology.Variables {
		if current.Spec.Topology.Variables[i].Name == backupsVariable {
			current.Spec.Topology.Variables[i].Value.Raw = []byte(`{"enabled":false}`)
		}
	}
	if err := f.kube.Update(ctx, current); err != nil {
		t.Fatal(err)
	}
	reconcileIdentities(t, f.w, current)
	if got := secretsBeside(t, f.kube, c, IdentityBackups, IdentityRestores); len(got) != 0 {
		t.Errorf("%v kept with backups off", got)
	}
	if got := secretsBeside(t, f.kube, c, IdentityHealth, IdentityLogs); len(got) != 2 {
		t.Errorf("only %v kept with backups off, want the health identities'", got)
	}
}

// The alerts identity comes with monitoring, once its namespace is there, and may only GET through
// the proxy to Alertmanager's port.
func TestAlertsIdentityReadsAlertmanagerAlone(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	c := initialised(withAddons(storageCluster(), map[string]string{monitoringAddon: `{"enabled":true}`}))
	f := newIdentities(t, c, &clock)
	ctx := context.Background()

	reconcileIdentities(t, f.w, c)
	if got := secretsBeside(t, f.kube, c, IdentityAlerts); len(got) != 0 {
		t.Errorf("%v before the monitoring namespace", got)
	}
	if err := f.workload.Create(ctx, &corev1.Namespace{Name: MonitoringNamespace}); err != nil {
		t.Fatal(err)
	}
	reconcileIdentities(t, f.w, c)
	if got := secretsBeside(t, f.kube, c, IdentityAlerts); len(got) != 1 {
		t.Fatalf("only %v beside the cluster", got)
	}
	want := rbacv1.PolicyRule{
		APIGroups: []string{""}, Resources: []string{"services/proxy"},
		ResourceNames: []string{"kube-prometheus-stack-alertmanager:http-web"}, Verbs: []string{"get"},
	}
	if got := namespacedRights(t, f.workload, MonitoringNamespace, "kubehenge-alerts"); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("the alerts identity may do %+v, want %+v alone", got, want)
	}

	current := &clusterv1.Cluster{}
	if err := f.kube.Get(ctx, client.ObjectKeyFromObject(c), current); err != nil {
		t.Fatal(err)
	}
	for i := range current.Spec.Topology.Variables {
		if current.Spec.Topology.Variables[i].Name == monitoringAddon {
			current.Spec.Topology.Variables[i].Value.Raw = []byte(`{"enabled":false}`)
		}
	}
	if err := f.kube.Update(ctx, current); err != nil {
		t.Fatal(err)
	}
	reconcileIdentities(t, f.w, current)
	if got := secretsBeside(t, f.kube, c, IdentityAlerts); len(got) != 0 {
		t.Errorf("%v kept with monitoring off", got)
	}
	if err := f.workload.Get(ctx, client.ObjectKey{Namespace: MonitoringNamespace, Name: "kubehenge-alerts"}, &rbacv1.Role{}); !apierrors.IsNotFound(err) {
		t.Errorf("the alerts identity's role kept with monitoring off: %v", err)
	}
}

// The Headlamp issuer comes with the sign-in, for the interface's clusters alone, with the admin
// account whose tokens it makes. Its own token goes beside the cluster, the admin account's never
// does, and switched off both go, the admin account first, once the cluster can be reached.
func TestHeadlampIdentities(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	c := initialised(storageCluster())
	f := newIdentities(t, c, &clock)
	w, kube, workload, issuer := f.w, f.kube, f.workload, f.issuer
	ctx := context.Background()
	admin := client.ObjectKey{Namespace: metav1.NamespaceSystem, Name: HeadlampAccount}

	w.HeadlampNamespaces = []string{c.Namespace + "-elsewhere"}
	reconcileIdentities(t, w, c)
	if got := secretsBeside(t, kube, c, IdentityHeadlampIssuer); len(got) != 0 {
		t.Fatal("the issuer's token beside a cluster outside the interface's namespace")
	}
	if err := workload.Get(ctx, admin, &corev1.ServiceAccount{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the admin account in a cluster outside the interface's namespace: %v", err)
	}

	w.HeadlampNamespaces = []string{"elsewhere", c.Namespace}
	reconcileIdentities(t, w, c)
	s := &corev1.Secret{}
	if err := kube.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: IdentitySecretName(c.Name, IdentityHeadlampIssuer)}, s); err != nil {
		t.Fatal(err)
	}
	if string(s.Data[IdentityServerKey]) != "https://10.0.0.20:6443" || len(s.Data[IdentityTokenKey]) == 0 || len(s.OwnerReferences) != 1 {
		t.Errorf("the issuer's Secret holds %q, owned by %v", s.Data, s.OwnerReferences)
	}
	issuer.mu.Lock()
	issued := slices.Clone(issuer.issued)
	issuer.mu.Unlock()
	if !slices.Contains(issued, "kubehenge-headlamp-issuer") || slices.Contains(issued, HeadlampAccount) {
		t.Errorf("tokens made for %v: want the issuer's, never the admin account's", issued)
	}
	checkHeadlampAccess(t, workload)

	// Switched off while the cluster cannot be reached, the token stays to tell what is to go.
	w.HeadlampNamespaces = nil
	reachable := w.Remotes
	w.Remotes = nil
	if got := reconcileIdentities(t, w, c); got.RequeueAfter != waitInterval {
		t.Errorf("with the cluster out of reach: requeued after %v, want %v", got.RequeueAfter, waitInterval)
	}
	if got := secretsBeside(t, kube, c, IdentityHeadlampIssuer); len(got) != 1 {
		t.Fatal("the issuer's token went before the identities in the cluster")
	}
	w.Remotes = reachable
	reconcileIdentities(t, w, c)
	if got := secretsBeside(t, kube, c, IdentityHeadlampIssuer); len(got) != 0 {
		t.Error("the issuer's token is still beside the cluster")
	}
	for _, o := range []client.Object{
		&corev1.ServiceAccount{Namespace: metav1.NamespaceSystem, Name: HeadlampAccount},
		&rbacv1.ClusterRoleBinding{Name: HeadlampAccount},
		&corev1.ServiceAccount{Namespace: metav1.NamespaceSystem, Name: "kubehenge-headlamp-issuer"},
		&rbacv1.Role{Namespace: metav1.NamespaceSystem, Name: "kubehenge-headlamp-issuer"},
		&rbacv1.RoleBinding{Namespace: metav1.NamespaceSystem, Name: "kubehenge-headlamp-issuer"},
	} {
		if err := workload.Get(ctx, client.ObjectKeyFromObject(o), o); !apierrors.IsNotFound(err) {
			t.Errorf("%T %s is still in the cluster: %v", o, o.GetName(), err)
		}
	}
	if got := secretsBeside(t, kube, c, IdentityHealth, IdentityLogs); len(got) != 2 {
		t.Errorf("only %v kept with the sign-in off, want the health identities'", got)
	}
}

// checkHeadlampAccess checks the Headlamp identities in the workload cluster: the admin account
// bound to cluster-admin, the issuer to making its tokens alone, neither token mounted into pods.
// A namespace the controller made counts as one of the interface's for the sign-in, and one it did
// not make does not.
func TestHeadlampIdentitiesInMadeNamespace(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	c := initialised(storageCluster())
	f := newIdentities(t, c, &clock)
	w := f.w
	w.Reader = f.kube
	w.HeadlampNamespaces = []string{"elsewhere"}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: c.Namespace}}
	if err := f.kube.Create(context.Background(), ns); err != nil {
		t.Fatal(err)
	}
	reconcileIdentities(t, w, c)
	if got := secretsBeside(t, f.kube, c, IdentityHeadlampIssuer); len(got) != 0 {
		t.Fatal("the issuer's token in a namespace the controller did not make")
	}
	ns.Labels = map[string]string{InterfaceNamespaceLabel: trueText}
	if err := f.kube.Update(context.Background(), ns); err != nil {
		t.Fatal(err)
	}
	reconcileIdentities(t, w, c)
	if got := secretsBeside(t, f.kube, c, IdentityHeadlampIssuer); len(got) != 1 {
		t.Fatal("no issuer's token in a namespace the controller made")
	}
	checkHeadlampAccess(t, f.workload)
}

func checkHeadlampAccess(t *testing.T, workload client.Client) {
	t.Helper()
	ctx := context.Background()
	admin := &rbacv1.ClusterRoleBinding{}
	if err := workload.Get(ctx, client.ObjectKey{Name: HeadlampAccount}, admin); err != nil {
		t.Fatal(err)
	}
	wantAdmin := []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: HeadlampAccount, Namespace: metav1.NamespaceSystem}}
	if admin.RoleRef.Kind != "ClusterRole" || admin.RoleRef.Name != "cluster-admin" || !slices.Equal(admin.Subjects, wantAdmin) {
		t.Errorf("the admin account is bound to %v as %v", admin.RoleRef, admin.Subjects)
	}
	sa := &corev1.ServiceAccount{}
	if err := workload.Get(ctx, client.ObjectKey{Namespace: metav1.NamespaceSystem, Name: HeadlampAccount}, sa); err != nil {
		t.Fatal(err)
	}
	if sa.AutomountServiceAccountToken == nil || *sa.AutomountServiceAccountToken {
		t.Error("the admin account has its token mounted into pods")
	}
	rules := namespacedRights(t, workload, metav1.NamespaceSystem, "kubehenge-headlamp-issuer")
	if len(rules) != 1 || !slices.Equal(rules[0].Verbs, []string{"create"}) ||
		!slices.Equal(rules[0].Resources, []string{"serviceaccounts/token"}) || !slices.Equal(rules[0].ResourceNames, []string{HeadlampAccount}) {
		t.Errorf("the issuer may do %+v, want make the admin account's tokens alone", rules)
	}
}

// The admin account goes before anything else of the issuer's, so that no token made of it outlives
// the sign-in being switched off.
func TestHeadlampAdminAccountGoesFirst(t *testing.T) {
	t.Parallel()
	var deleted []string
	inside := fake.NewClientBuilder().WithScheme(remoteScheme).WithObjects(&corev1.Namespace{Name: metav1.NamespaceSystem}).Build()
	workload := interceptor.NewClient(inside, interceptor.Funcs{
		Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
			deleted = append(deleted, fmt.Sprintf("%T %s", obj, obj.GetName()))
			return c.Delete(ctx, obj, opts...)
		},
	})
	id := identityOf(IdentityHeadlampIssuer)
	if _, err := id.ensure(context.Background(), workload); err != nil {
		t.Fatal(err)
	}
	if err := id.remove(context.Background(), workload); err != nil {
		t.Fatal(err)
	}
	if len(deleted) != 5 || deleted[0] != "*v1.ServiceAccount "+HeadlampAccount {
		t.Errorf("deleted %v, want the admin account first and all five", deleted)
	}
	// Deleting again, with nothing left, is no error.
	if err := id.remove(context.Background(), workload); err != nil {
		t.Error(err)
	}
}

// Each token is renewed on its own once it is due, so that one identity that waits leaves the
// others' alone.
func TestIdentityRenewal(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	c := backupsCluster(`{"enabled":true,"target":"store"}`)
	token := func(id Identity, expires time.Time) client.Object {
		return &corev1.Secret{
			Namespace: c.Namespace, Name: IdentitySecretName(c.Name, id),
			Annotations: map[string]string{IdentityExpiresAnnotation: expires.UTC().Format(time.RFC3339)},
			Data:        map[string][]byte{IdentityTokenKey: []byte("token")},
		}
	}
	var ids []*workloadIdentity
	for i := range workloadIdentities {
		if id := &workloadIdentities[i]; id.id == IdentityBackups || id.id == IdentityRestores {
			ids = append(ids, id)
		}
	}
	for _, tc := range []struct {
		name    string
		secrets []client.Object
		due     []Identity
		next    time.Duration
	}{
		{"none yet", nil, []Identity{IdentityBackups, IdentityRestores}, tokenRenewal},
		{"one missing", []client.Object{token(IdentityBackups, now.Add(time.Hour))}, []Identity{IdentityRestores}, tokenRenewal},
		{"fresh", []client.Object{token(IdentityBackups, now.Add(time.Hour)), token(IdentityRestores, now.Add(time.Hour))}, nil, tokenRenewal},
		{"one older", []client.Object{token(IdentityBackups, now.Add(50*time.Minute)), token(IdentityRestores, now.Add(time.Hour))}, nil, 10 * time.Minute},
		{"one due", []client.Object{token(IdentityBackups, now.Add(30*time.Minute)), token(IdentityRestores, now.Add(time.Hour))}, []Identity{IdentityBackups}, tokenRenewal},
	} {
		_, kube := newReconciler(t, &fakeCloud{}, tc.secrets...)
		w := &WorkloadIdentities{Client: kube}
		due, next, err := w.renewalDue(context.Background(), c, ids, now)
		var got []Identity
		for _, id := range due {
			got = append(got, id.id)
		}
		if err != nil || !slices.Equal(got, tc.due) || next != tc.next {
			t.Errorf("%s: %v due, the rest in %v, %v; want %v and %v", tc.name, got, next, err, tc.due, tc.next)
		}
	}
}
