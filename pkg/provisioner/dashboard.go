package provisioner

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/plugin"
)

const IdentityDashboard Identity = "dashboard"

const dashboardSlot = "dashboard"

// DashboardTargetAnnotation says which Service the dashboard identity reaches, as namespace/name.
const DashboardTargetAnnotation = "kubehenge.dev/dashboard-target"

// Dashboard is the outside dashboard a cluster has chosen.
type Dashboard struct {
	Plugin    string
	Namespace string
	Service   string
	Port      int
}

func (d *Dashboard) Target() string { return d.Namespace + "/" + d.Service }

// DashboardOf is where a plugin's file says its dashboard is, nil for one that is none. The Service
// is in the first chart's namespace.
func DashboardOf(name string, f *plugin.File) *Dashboard {
	if f == nil || f.Addon == nil || f.Addon.Slot != dashboardSlot || f.Addon.Open == nil || len(f.Addon.Charts) == 0 {
		return nil
	}
	return &Dashboard{Plugin: name, Namespace: f.Addon.Charts[0].Namespace, Service: f.Addon.Open.Service, Port: f.Addon.Open.Port}
}

// ClusterDashboard is the cluster's outside dashboard, nil when it has none.
func ClusterDashboard(ctx context.Context, reader client.Reader, namespace string, c *clusterv1.Cluster) (*Dashboard, error) {
	choices, err := PluginChoices(c)
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(choices)) {
		obj, err := ReadPlugin(ctx, reader, namespace, name)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		f, err := readPluginFile(ctx, reader, namespace, obj)
		if err != nil {
			return nil, err
		}
		if d := DashboardOf(name, f); d != nil {
			return d, nil
		}
	}
	return nil, nil //nolint:nilnil // no dashboard is an answer
}

// dashboardIdentity reaches the pods behind one Service and nothing outside its namespace.
func dashboardIdentity(target string) *workloadIdentity {
	namespace, service, _ := strings.Cut(target, "/")
	return &workloadIdentity{
		id: IdentityDashboard, namespace: namespace, target: target, deleteInside: true,
		rules: []rbacv1.PolicyRule{
			{APIGroups: []string{""}, Resources: []string{"services"}, ResourceNames: []string{service}, Verbs: []string{"get"}},
			{APIGroups: []string{discoveryv1.GroupName}, Resources: []string{"endpointslices"}, Verbs: []string{"list"}},
			{APIGroups: []string{""}, Resources: []string{"pods/portforward"}, Verbs: []string{"get", "create"}},
		},
	}
}

func (w *WorkloadIdentities) dashboardWanted(ctx context.Context, cluster *clusterv1.Cluster) ([]*workloadIdentity, bool, error) {
	d, err := ClusterDashboard(ctx, cmp.Or[client.Reader](w.Reader, w.Client), w.ClassNamespace, cluster)
	if err != nil {
		return nil, false, err
	}
	if d != nil {
		return []*workloadIdentity{dashboardIdentity(d.Target())}, true, nil
	}
	removed, err := w.removeIdentity(ctx, cluster, dashboardIdentity(""))
	return nil, removed, err
}

// oneDashboard refuses a second dashboard, Headlamp included, unless the cluster had both before.
func oneDashboard(old, c *clusterv1.Cluster, chosen, added []string) field.ErrorList {
	fresh := len(added) > 0
	if wantsHeadlamp(c) {
		fresh = fresh || old == nil || !wantsHeadlamp(old)
		chosen = append(chosen, "Headlamp")
	}
	if len(chosen) < 2 || !fresh {
		return nil
	}
	at := field.NewPath("spec", "topology", "variables").Key(PluginsVariable)
	return field.ErrorList{field.Forbidden(at, "a cluster has one dashboard: switch off all but one of "+strings.Join(chosen, ", "))}
}

func wantsHeadlamp(c *clusterv1.Cluster) bool {
	h, _, err := optionalVariable[Headlamp](c, headlampAddon)
	return err == nil && h.Enabled
}

// retargeted removes what the dashboard identity has in the cluster for another Service.
func (w *WorkloadIdentities) retargeted(ctx context.Context, cluster *clusterv1.Cluster, workload remote, id *workloadIdentity) error {
	if id.target == "" {
		return nil
	}
	s := &corev1.Secret{}
	if err := w.Client.Get(ctx, w.secretKey(client.ObjectKeyFromObject(cluster), id), s); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("reading the dashboard identity: %w", err)
	}
	was := s.Annotations[DashboardTargetAnnotation]
	if was == "" || was == id.target {
		return nil
	}
	if err := dashboardIdentity(was).remove(ctx, workload.client); err != nil {
		return fmt.Errorf("the dashboard identity of %s: %w", was, err)
	}
	return nil
}
