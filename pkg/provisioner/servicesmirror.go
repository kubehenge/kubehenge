package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const (
	SharedServicesVariable     = "sharedServices"
	ServiceMirrorsVariable     = "serviceMirrors"
	ApplyServicesAnnotation    = "kubehenge.dev/apply-services"
	ServicesConnectedCondition = "ServicesConnected"

	ServicesConnectedReason       = "Connected"
	ServicesWaitingReason         = "WaitingForNodes"
	ServicesSwitchedOffReason     = "SwitchedOff"
	ServicesUnreachableReason     = "Unreachable"
	ServicesNoRegistryReason      = "NoRegistry"
	ServicesNodesNotReachedReason = "NodesNotReached"
	ServicesBuildingReason        = "Building"

	talosMirrorTimeout = 5 * time.Second
	reachEvery         = 10 * time.Minute
)

type reachTest struct {
	of  string
	at  time.Time
	err error
}

type SharedServices struct {
	Registry bool `json:"registry"`
	Metrics  bool `json:"metrics"`
	Logs     bool `json:"logs"`
}

func SharedServicesOf(c *clusterv1.Cluster) (SharedServices, bool, error) {
	shared, set, err := optionalVariable[SharedServices](c, SharedServicesVariable)
	if HostsServices(c) {
		return SharedServices{}, set, err
	}
	return shared, set, err
}

// readMirrorServices is ReadServices with a record whose services cluster is gone read as lost.
func readMirrorServices(ctx context.Context, reader client.Reader, namespace string) (ServicesRecord, bool, error) {
	record, found, err := ReadServices(ctx, reader, namespace)
	if err != nil || !found {
		return record, found, err
	}
	err = reader.Get(ctx, record.Cluster, &clusterv1.Cluster{})
	switch {
	case apierrors.IsNotFound(err):
		record.State = ServicesLost
	case err != nil:
		return record, found, fmt.Errorf("reading the services cluster: %w", err)
	}
	return record, found, nil
}

// AskForRegistry sets the cluster to use the shared registry.
func AskForRegistry(c *clusterv1.Cluster) error {
	shared, _, err := SharedServicesOf(c)
	if err != nil {
		return err
	}
	shared.Registry = true
	return putVariable(c, SharedServicesVariable, shared)
}

// HasOwnMirrors says whether the cluster names mirrors of its own.
func HasOwnMirrors(c *clusterv1.Cluster) bool {
	own, _, err := optionalVariable[[]RegistryMirror](c, registryMirrorsVariable)
	return err == nil && len(own) > 0
}

// ServiceMirrorsFor is what the cluster's nodes are to mirror, given the services as recorded.
func ServiceMirrorsFor(c *clusterv1.Cluster, record *ServicesRecord) ([]RegistryMirror, error) {
	shared, _, err := SharedServicesOf(c)
	if err != nil || !shared.Registry || !record.RegistryUsable() || HostsServices(c) || record.Cluster == client.ObjectKeyFromObject(c) {
		return nil, err
	}
	own, _, err := optionalVariable[[]RegistryMirror](c, registryMirrorsVariable)
	if err != nil {
		return nil, err
	}
	has := func(name string) bool {
		return slices.ContainsFunc(own, func(m RegistryMirror) bool { return m.Registry == name })
	}
	if has("*") {
		return nil, nil
	}
	var out []RegistryMirror
	for _, host := range slices.Sorted(maps.Keys(registryUpstreams)) {
		if !has(host) {
			out = append(out, RegistryMirror{
				Registry: host, Endpoints: []string{"https://" + record.Registry() + "/v2/" + host}, CABundle: strings.TrimSpace(record.CA),
			})
		}
	}
	return out, nil
}

func appliedServiceMirrors(c *clusterv1.Cluster) []RegistryMirror {
	applied, _, err := optionalVariable[[]RegistryMirror](c, ServiceMirrorsVariable)
	if err != nil {
		return nil
	}
	return applied
}

func sameMirrors(a, b []RegistryMirror) bool {
	return slices.EqualFunc(a, b, func(x, y RegistryMirror) bool {
		return x.Registry == y.Registry && x.CABundle == y.CABundle && slices.Equal(x.Endpoints, y.Endpoints)
	})
}

func isVariable(name string) func(clusterv1.ClusterVariable) bool {
	return func(v clusterv1.ClusterVariable) bool { return v.Name == name }
}

func putVariable(c *clusterv1.Cluster, name string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encoding %s: %w", name, err)
	}
	c.Spec.Topology.Variables = append(slices.DeleteFunc(c.Spec.Topology.Variables, isVariable(name)),
		clusterv1.ClusterVariable{Name: name, Value: apiextensionsv1.JSON{Raw: raw}})
	return nil
}

func putServiceMirrors(c *clusterv1.Cluster, mirrors []RegistryMirror) error {
	if len(mirrors) == 0 {
		c.Spec.Topology.Variables = slices.DeleteFunc(c.Spec.Topology.Variables, isVariable(ServiceMirrorsVariable))
		return nil
	}
	return putVariable(c, ServiceMirrorsVariable, mirrors)
}

// setServiceMirrors puts the mirrors due into a write that replaces the nodes anyway.
func setServiceMirrors(ctx context.Context, reader client.Reader, classNamespace string, c *clusterv1.Cluster) error {
	shared, asked, err := SharedServicesOf(c)
	if isTalos(c) || (!asked && len(appliedServiceMirrors(c)) == 0) {
		return nil
	}
	if err != nil {
		return err
	}
	record, _, err := readMirrorServices(ctx, reader, classNamespace)
	if err != nil {
		return err
	}
	if shared.Registry && !record.RegistryServes() {
		return nil
	}
	want, err := ServiceMirrorsFor(c, &record)
	if err != nil {
		return err
	}
	return putServiceMirrors(c, want)
}

// mirrorsWithReplacement is setServiceMirrors for a cluster that has no mirror until its registry test was good.
func mirrorsWithReplacement(ctx context.Context, reader client.Reader, classNamespace string, stored, c *clusterv1.Cluster) error {
	cond := meta.FindStatusCondition(stored.Status.Conditions, ServicesConnectedCondition)
	if len(appliedServiceMirrors(stored)) == 0 && (cond == nil || cond.Reason != ServicesWaitingReason) {
		return nil
	}
	return setServiceMirrors(ctx, reader, classNamespace, c)
}

func (d *ClusterDefaulter) holdServiceMirrors(ctx context.Context, c *clusterv1.Cluster) error {
	req, err := admission.RequestFromContext(ctx)
	if err != nil || req.Operation != admissionv1.Update {
		return d.connectNewCluster(ctx, c)
	}
	var old clusterv1.Cluster
	if err = json.Unmarshal(req.OldObject.Raw, &old); err != nil {
		return fmt.Errorf("reading the stored cluster: %w", err)
	}
	if !slices.ContainsFunc(c.Spec.Topology.Variables, isVariable(SharedServicesVariable)) {
		keepVariable(&old, c, SharedServicesVariable)
	}
	if req.UserInfo.Username != "system:serviceaccount:"+d.Hooks.ClassNamespace+":"+controllerAccount {
		keepVariable(&old, c, ServiceMirrorsVariable)
	}
	if old.Spec.Topology.Version == c.Spec.Topology.Version {
		return nil
	}
	if err := mirrorsWithReplacement(ctx, d.Hooks.Reader, d.Hooks.ClassNamespace, &old, c); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "the shared registry's mirror waits for the controller")
	}
	return nil
}

func (d *ClusterDefaulter) connectNewCluster(ctx context.Context, c *clusterv1.Cluster) error {
	c.Spec.Topology.Variables = slices.DeleteFunc(c.Spec.Topology.Variables, isVariable(ServiceMirrorsVariable))
	if d.Hooks.Reader == nil {
		return nil
	}
	record, found, err := readMirrorServices(ctx, d.Hooks.Reader, d.Hooks.ClassNamespace)
	if !HostsServices(c) && !slices.ContainsFunc(c.Spec.Topology.Variables, isVariable(SharedServicesVariable)) {
		shared := SharedServices{Registry: err != nil || (found && !record.RegistryOff()) || d.servicesOnTheWay(ctx)}
		if addons, addonsErr := addonsOf(c); addonsErr == nil && err == nil && found {
			shared.Metrics = record.Metrics != "" && addons.Monitoring.Enabled
			shared.Logs = record.Logs != "" && addons.logsOn()
		}
		if shared != (SharedServices{}) {
			if putErr := putVariable(c, SharedServicesVariable, shared); putErr != nil {
				return putErr
			}
		}
	}
	if err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "the shared registry's mirror waits for the controller")
		return nil
	}
	if !record.RegistryServes() {
		return nil
	}
	return setServiceMirrors(ctx, d.Hooks.Reader, d.Hooks.ClassNamespace, c)
}

// servicesOnTheWay says whether a services cluster with a registry exists that has no record yet.
func (d *ClusterDefaulter) servicesOnTheWay(ctx context.Context) bool {
	var all clusterv1.ClusterList
	if err := d.Hooks.Reader.List(ctx, &all); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "the new cluster is left without the shared services")
		return false
	}
	holder := ServicesHolder(all.Items, d.Hooks.ClassNamespace)
	if holder == nil {
		return false
	}
	host, _, err := ServicesOf(holder)
	return err == nil && host.Registry.Enabled
}

type serviceLink struct {
	cluster *clusterv1.Cluster
	want    []RegistryMirror
	record  ServicesRecord
	asked   bool
}

func (l *serviceLink) settledCondition() *metav1.Condition {
	switch {
	case len(l.want) > 0:
		return &metav1.Condition{Status: metav1.ConditionTrue, Reason: ServicesConnectedReason, Message: "images come through the registry at " + l.record.Registry()}
	case l.asked && !l.record.RegistryServes():
		return notConnected(ServicesNoRegistryReason, "no services cluster runs a registry")
	}
	return nil
}

func notConnected(reason, message string) *metav1.Condition {
	return &metav1.Condition{Status: metav1.ConditionFalse, Reason: reason, Message: message}
}

func (r *Reconciler) reconcileServiceMirrors(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	shared, set, err := SharedServicesOf(cluster)
	if err != nil || !set {
		return false, err
	}
	record, _, err := readMirrorServices(ctx, r.Reader, r.ClassNamespace)
	if err != nil {
		return false, err
	}
	want, err := ServiceMirrorsFor(cluster, &record)
	if err != nil {
		return false, err
	}
	link := &serviceLink{cluster: cluster, want: want, record: record, asked: shared.Registry && !HostsServices(cluster)}
	if !link.asked {
		r.reached.Delete(client.ObjectKeyFromObject(cluster))
	} else if !record.RegistryServes() {
		link.want = nil
		return false, r.keepServiceMirrors(ctx, link)
	}
	if isTalos(cluster) {
		return r.connectTalosNodes(ctx, link)
	}
	return r.connectBootedNodes(ctx, link)
}

// keepServiceMirrors leaves the nodes as they are while the registry asked for is away.
func (r *Reconciler) keepServiceMirrors(ctx context.Context, link *serviceLink) error {
	if _, applyNow := link.cluster.Annotations[ApplyServicesAnnotation]; applyNow {
		key := client.ObjectKeyFromObject(link.cluster)
		if err := r.writeServiceMirrors(ctx, key, appliedServiceMirrors(link.cluster), nil); err != nil {
			return err
		}
	}
	return r.markConnected(ctx, link.cluster, link.settledCondition())
}

// testReach asks the registry from the cluster when what is asked changed, and else seldom.
func (r *Reconciler) testReach(ctx context.Context, link *serviceLink) error {
	key := client.ObjectKeyFromObject(link.cluster)
	_, applyNow := link.cluster.Annotations[ApplyServicesAnnotation]
	of := fmt.Sprint(link.record.Address, link.record.CA, applyNow)
	if stored, ok := r.reached.Load(key); ok {
		if last, ok := stored.(reachTest); ok && last.of == of && r.now().Sub(last.at) < reachEvery {
			return last.err
		}
	}
	err := r.reach(ctx, link.cluster, link.record.Address)
	r.reached.Store(key, reachTest{of: of, at: r.now(), err: err})
	return err
}

func (r *Reconciler) connectBootedNodes(ctx context.Context, link *serviceLink) (bool, error) {
	cluster := link.cluster
	_, applyNow := cluster.Annotations[ApplyServicesAnnotation]
	applied := appliedServiceMirrors(cluster)
	if sameMirrors(applied, link.want) {
		if applyNow {
			if err := r.writeServiceMirrors(ctx, client.ObjectKeyFromObject(cluster), link.want, nil); err != nil {
				return false, err
			}
		}
		return false, r.markConnected(ctx, cluster, link.settledCondition())
	}
	if !clusterBuilt(cluster) {
		return true, r.markConnected(ctx, cluster, notConnected(ServicesBuildingReason, "the cluster is being built"))
	}
	if len(applied) == 0 {
		if err := r.testReach(ctx, link); err != nil {
			// Nothing else may change on the cluster, so the next test needs a look of its own.
			return true, r.markConnected(ctx, cluster, notConnected(ServicesUnreachableReason, err.Error()))
		}
	}
	if applyNow {
		return r.applyServicesNow(ctx, link)
	}
	cond := notConnected(ServicesWaitingReason, "the registry is used from the next node replacement, or now with the annotation "+ApplyServicesAnnotation)
	if len(link.want) == 0 {
		cond = notConnected(ServicesSwitchedOffReason, "the nodes keep the mirror until their next replacement, or now with the annotation "+ApplyServicesAnnotation)
	}
	return false, r.markConnected(ctx, cluster, cond)
}

// applyServicesNow replaces the nodes of the clusters asked for a few at a time, as a changed site CA does.
func (r *Reconciler) applyServicesNow(ctx context.Context, link *serviceLink) (bool, error) {
	key, now := client.ObjectKeyFromObject(link.cluster), r.now()
	var all clusterv1.ClusterList
	if err := r.Client.List(ctx, &all); err != nil {
		return false, fmt.Errorf("listing the clusters: %w", err)
	}
	asked := map[client.ObjectKey]bool{}
	for i := range all.Items {
		_, asked[client.ObjectKeyFromObject(&all.Items[i])] = all.Items[i].Annotations[ApplyServicesAnnotation]
	}
	clusters := SiteRollClusters(all.Items, r.ClassNamespace, SiteRollSettling(ctx, r.Client, all.Items, now))
	for i := range clusters {
		clusters[i].Inherits, clusters[i].Applied, clusters[i].NotGiven = asked[clusters[i].Key], "", ""
	}
	plan := PlanSiteRoll("asked", clusters, SiteRollLimit, now)
	if slices.Contains(plan.Now, key) {
		return false, r.writeServiceMirrors(ctx, key, link.want, r.noteSiteRoll)
	}
	if why, skipped := plan.Skipped[key]; skipped {
		return false, r.markConnected(ctx, link.cluster, notConnected(ServicesWaitingReason, why.Error()))
	}
	for _, w := range plan.Windows {
		if w.Key == key {
			message := "the nodes are replaced when the upgrade window opens at " + w.Opens.UTC().Format(time.RFC3339)
			return false, r.markConnected(ctx, link.cluster, notConnected(ServicesWaitingReason, message))
		}
	}
	return true, r.markConnected(ctx, link.cluster, notConnected(ServicesWaitingReason, "waiting for other clusters' node replacements"))
}

func (r *Reconciler) writeServiceMirrors(ctx context.Context, key client.ObjectKey, mirrors []RegistryMirror, note func(context.Context, *clusterv1.Cluster) error) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var live clusterv1.Cluster
		if err := r.Reader.Get(ctx, key, &live); err != nil {
			return client.IgnoreNotFound(err)
		}
		if err := putServiceMirrors(&live, mirrors); err != nil {
			return err
		}
		delete(live.Annotations, ApplyServicesAnnotation)
		if note != nil {
			if err := note(ctx, &live); err != nil {
				return err
			}
		}
		return r.Client.Update(ctx, &live)
	})
	if err != nil {
		return fmt.Errorf("writing the mirrors of cluster %s: %w", key, err)
	}
	return nil
}

// connectTalosNodes keeps the mirror on Talos nodes, which take it while they run.
func (r *Reconciler) connectTalosNodes(ctx context.Context, link *serviceLink) (bool, error) {
	cluster := link.cluster
	have := meta.FindStatusCondition(cluster.Status.Conditions, ServicesConnectedCondition)
	onNodes := have != nil && (have.Reason == ServicesConnectedReason || have.Reason == ServicesNodesNotReachedReason)
	// A cluster that lost its registry may still have the mirror on its nodes.
	kept := have != nil && have.Reason == ServicesNoRegistryReason
	if !onNodes && !kept && len(link.want) == 0 {
		return false, r.markConnected(ctx, cluster, link.settledCondition())
	}
	if !clusterBuilt(cluster) {
		return true, r.markConnected(ctx, cluster, notConnected(ServicesBuildingReason, "the cluster is being built"))
	}
	if !onNodes && len(link.want) > 0 {
		if err := r.testReach(ctx, link); err != nil {
			// Nothing else may change on the cluster, so the next test needs a look of its own.
			return true, r.markConnected(ctx, cluster, notConnected(ServicesUnreachableReason, err.Error()))
		}
	}
	waiting, err := r.setTalosMirrors(ctx, cluster, link.want)
	if err != nil {
		return true, r.markConnected(ctx, cluster, notConnected(ServicesNodesNotReachedReason, err.Error()))
	}
	return waiting, r.markConnected(ctx, cluster, link.settledCondition())
}

func (r *Reconciler) setTalosMirrors(ctx context.Context, cluster *clusterv1.Cluster, want []RegistryMirror) (bool, error) {
	var machines clusterv1.MachineList
	if err := r.Client.List(ctx, &machines, client.InNamespace(cluster.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: cluster.Name}); err != nil {
		return false, fmt.Errorf("listing the machines: %w", err)
	}
	talosconfig, err := readTalosconfig(ctx, liveOr(r.Reader, r.Client), cluster.Namespace, cluster.Name)
	if err != nil {
		return false, err
	}
	dial := r.TalosMirrors
	if dial == nil {
		dial = DialTalosMirrors
	}
	upgrade, _ := parseTalosProgress(cluster.Annotations[TalosUpgradingAnnotation])
	waiting := false
	var failed []error
	for i := range machines.Items {
		m := &machines.Items[i]
		address := machineAddress(m)
		switch {
		case !m.DeletionTimestamp.IsZero():
		case address == "" || !m.Status.NodeRef.IsDefined():
			waiting = true
		case m.Status.NodeRef.Name == upgrade.node:
			failed = append(failed, fmt.Errorf("%s: being upgraded", m.Name))
		case !meta.IsStatusConditionTrue(m.Status.Conditions, clusterv1.MachineNodeReadyCondition):
			failed = append(failed, fmt.Errorf("%s: not ready", m.Name))
		default:
			if err := setNodeMirrors(ctx, dial, talosconfig, address, want); err != nil {
				failed = append(failed, fmt.Errorf("%s: %w", m.Name, err))
			}
		}
	}
	return waiting, errors.Join(failed...)
}

func setNodeMirrors(ctx context.Context, dial TalosMirrorDialer, talosconfig []byte, address string, want []RegistryMirror) error {
	ctx, cancel := context.WithTimeout(ctx, talosMirrorTimeout)
	defer cancel()
	node, err := dial(ctx, talosconfig, address)
	if err != nil {
		return err
	}
	defer func() { _ = node.Close() }()
	if err := node.SetMirrors(ctx, want); err != nil {
		return fmt.Errorf("writing the mirror: %w", err)
	}
	return nil
}

func (r *Reconciler) markConnected(ctx context.Context, cluster *clusterv1.Cluster, cond *metav1.Condition) error {
	return r.markSharing(ctx, cluster, ServicesConnectedCondition, cond)
}

func (r *Reconciler) markSharing(ctx context.Context, cluster *clusterv1.Cluster, kind string, cond *metav1.Condition) error {
	have := meta.FindStatusCondition(cluster.Status.Conditions, kind)
	if cond == nil && have == nil {
		return nil
	}
	if cond != nil && have != nil && have.Status == cond.Status && have.Reason == cond.Reason && have.Message == shorten(cond.Message, watchMessageMax) {
		return nil
	}
	before, err := markCluster(ctx, r.Client, r.Reader, client.ObjectKeyFromObject(cluster), kind, cond)
	if err != nil {
		return fmt.Errorf("marking the shared services: %w", err)
	}
	if r.Events != nil && newlyMarked(before, cond) {
		r.Events.Eventf(cluster, nil, corev1.EventTypeNormal, cond.Reason, "ConnectServices", "%s", cond.Message)
	}
	return nil
}
