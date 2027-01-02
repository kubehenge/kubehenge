package ui

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const (
	addonsGroup    = "addons.cluster.x-k8s.io"
	addonsVersion  = "v1alpha1"
	chartProxyKind = "HelmChartProxy"
)

var helmReleaseProxyList = schema.GroupVersionKind{Group: addonsGroup, Version: addonsVersion, Kind: "HelmReleaseProxyList"}

var clusterResourceSetKind = schema.GroupVersionKind{Group: addonsGroup, Version: "v1beta2", Kind: "ClusterResourceSet"}

const (
	addonStuckAfter     = 15 * time.Minute
	resourcesStuckAfter = 5 * time.Minute
)

type managementRead struct {
	machines        []clusterv1.Machine
	machinesErr     error
	deployments     []clusterv1.MachineDeployment
	deploymentsErr  error
	checks          []clusterv1.MachineHealthCheck
	checksErr       error
	controlPlane    *unstructured.Unstructured
	controlPlaneErr error
	releases        []unstructured.Unstructured
	releasesErr     error
	resourceSet     *unstructured.Unstructured
	resourceSetErr  error
	events          []corev1.Event
	eventsErr       error
	autoscalerDown  string
	plugins         []*provisioner.Plugin
}

func (m *managementRead) failures() map[string]error {
	out := map[string]error{}
	for what, err := range map[string]error{
		"machines": m.machinesErr, "machine deployments": m.deploymentsErr, "machine health checks": m.checksErr,
		"control plane": m.controlPlaneErr, "add-on releases": m.releasesErr, "cluster resource set": m.resourceSetErr, "events": m.eventsErr,
	} {
		if err != nil {
			out[what] = err
		}
	}
	return out
}

func readManagement(ctx context.Context, kube client.Client, c *clusterv1.Cluster) managementRead {
	var m managementRead
	in := client.InNamespace(c.Namespace)
	ofCluster := client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name}
	var machines clusterv1.MachineList
	var deployments clusterv1.MachineDeploymentList
	var checks clusterv1.MachineHealthCheckList
	var events corev1.EventList
	releases := &unstructured.UnstructuredList{}
	releases.SetGroupVersionKind(helmReleaseProxyList)
	var wg sync.WaitGroup
	read := func(into *error, f func(context.Context) error) {
		wg.Go(func() {
			rctx, cancel := context.WithTimeout(ctx, healthDeadline)
			defer cancel()
			*into = f(rctx)
		})
	}
	read(&m.machinesErr, func(ctx context.Context) error { return kube.List(ctx, &machines, in, ofCluster) })
	read(&m.deploymentsErr, func(ctx context.Context) error { return kube.List(ctx, &deployments, in, ofCluster) })
	read(&m.checksErr, func(ctx context.Context) error { return kube.List(ctx, &checks, in, ofCluster) })
	read(&m.releasesErr, func(ctx context.Context) error { return kube.List(ctx, releases, in, ofCluster) })
	read(&m.eventsErr, func(ctx context.Context) error { return kube.List(ctx, &events, in, client.Limit(healthListLimit)) })
	read(&m.resourceSetErr, func(ctx context.Context) error {
		set := &unstructured.Unstructured{}
		set.SetGroupVersionKind(clusterResourceSetKind)
		err := kube.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: provisioner.ResourceSetName(c)}, set)
		if err == nil {
			m.resourceSet = set
		}
		return client.IgnoreNotFound(err)
	})
	read(&m.controlPlaneErr, func(ctx context.Context) error {
		if c.Spec.ControlPlaneRef.Name == "" {
			return nil
		}
		var err error
		m.controlPlane, err = readControlPlane(ctx, kube, c)
		return err
	})
	wg.Wait()
	m.machines, m.deployments, m.checks, m.releases, m.events = machines.Items, deployments.Items, checks.Items, releases.Items, events.Items
	return m
}

func readControlPlane(ctx context.Context, kube client.Client, c *clusterv1.Cluster) (*unstructured.Unstructured, error) {
	ref := c.Spec.ControlPlaneRef
	mapping, err := kube.RESTMapper().RESTMapping(schema.GroupKind{Group: ref.APIGroup, Kind: ref.Kind})
	if meta.IsNoMatchError(err) {
		return nil, nil //nolint:nilnil // no object is an answer, not a failure
	}
	if err != nil {
		return nil, fmt.Errorf("the API of %s: %w", ref.Kind, err)
	}
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(mapping.GroupVersionKind)
	if err := kube.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: ref.Name}, u); err != nil {
		return nil, fmt.Errorf("reading %s %s: %w", ref.Kind, ref.Name, err)
	}
	return u, nil
}

const rollingOutType = "RollingOut"

func rolloutReason(message string) string {
	if !strings.HasPrefix(message, "Rolling out ") {
		return message
	}
	_, reasons, _ := strings.Cut(message, "\n")
	return strings.TrimPrefix(reasons, "* ")
}

var negativePolarity = map[string]string{
	"Paused": "paused", machineDeleting: "being deleted", rollingOutType: "rolling out", "Remediating": "replacing a machine",
	"ScalingUp": "scaling up", "ScalingDown": "scaling down",
}

func abnormal(cond *conditionView) bool {
	if _, negative := negativePolarity[cond.Type]; negative {
		return cond.Status == string(metav1.ConditionTrue)
	}
	return cond.Status != string(metav1.ConditionTrue)
}

func unstructuredConditions(u *unstructured.Unstructured) []conditionView {
	raw, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	out := []conditionView{}
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		text := func(k string) string {
			if s, ok := m[k].(string); ok {
				return s
			}
			return ""
		}
		cv := conditionView{Type: text("type"), Status: text("status"), Reason: text("reason"), Message: text("message")}
		if t, err := time.Parse(time.RFC3339, text("lastTransitionTime")); err == nil {
			cv.Since = t
		}
		out = append(out, cv)
	}
	return out
}

func findCondition(conds []conditionView, kind string) *conditionView {
	for i := range conds {
		if conds[i].Type == kind {
			return &conds[i]
		}
	}
	return nil
}

func isFalse(conds []metav1.Condition, kind string) (*metav1.Condition, bool) {
	c := meta.FindStatusCondition(conds, kind)
	return c, c != nil && c.Status == metav1.ConditionFalse
}

func deref(p *int32) int32 {
	if p == nil {
		return 0
	}
	return *p
}

func roleWord(role string) string {
	if role == controlPlaneRole {
		return "Control plane"
	}
	return "Worker"
}

func machineRole(m *clusterv1.Machine) string {
	if _, cp := m.Labels[clusterv1.MachineControlPlaneLabel]; cp {
		return controlPlaneRole
	}
	return workerRole
}

func nodesSection(c *clusterv1.Cluster, m *managementRead, wl *workloadRead, now time.Time, a *attention) section[nodeView] {
	s := section[nodeView]{Items: []nodeView{}}
	if m.machinesErr != nil {
		s.Error = problem(m.machinesErr)
	}
	nodes := make(map[string]*corev1.Node, len(wl.nodes))
	for i := range wl.nodes {
		nodes[wl.nodes[i].Name] = &wl.nodes[i]
	}
	sums := podRequests(wl.pods)
	leaving := map[string]bool{}
	folded := map[string]bool{}
	seen := map[string]bool{}
	cpRolling, _ := controlPlaneChange(unstructuredConditionsOf(m.controlPlane))
	rollingPools := map[string]bool{}
	for i := range m.deployments {
		rollingPools[m.deployments[i].Name] = poolRollingOut(&m.deployments[i])
	}
	for i := range m.machines {
		mc := &m.machines[i]
		v := nodeView{
			Name: cmp.Or(mc.Status.NodeRef.Name, mc.Name), Machine: mc.Name, Role: machineRole(mc),
			Pool:   cmp.Or(mc.Labels[clusterv1.ClusterTopologyMachineDeploymentNameLabel], mc.Labels[clusterv1.MachineDeploymentNameLabel]),
			vmName: mc.Spec.InfrastructureRef.Name,
		}
		n := nodes[mc.Status.NodeRef.Name]
		if n != nil {
			fillNode(&v, n, sums[n.Name], wl.memoryUsed)
			seen[n.Name] = true
			leaving[n.Name] = !mc.DeletionTimestamp.IsZero()
		}
		fold := cpRolling
		if machineRole(mc) == workerRole {
			fold = rollingPools[mc.Labels[clusterv1.MachineDeploymentNameLabel]]
		}
		folded[mc.Name] = fold
		young := wl.unreachable() && now.Sub(mc.CreationTimestamp.Time) < provisioner.DefaultStallAfter
		machineAttention(a, mc, n != nil, fold, young, now)
		s.Items = append(s.Items, v)
	}
	for i := range wl.nodes {
		n := &wl.nodes[i]
		if seen[n.Name] {
			continue
		}
		v := nodeView{Name: n.Name, Role: workerRole}
		if _, cp := n.Labels["node-role.kubernetes.io/control-plane"]; cp {
			v.Role = controlPlaneRole
		}
		fillNode(&v, n, sums[n.Name], wl.memoryUsed)
		s.Items = append(s.Items, v)
	}
	upgrading, _, _ := strings.Cut(c.Annotations[provisioner.TalosUpgradingAnnotation], " ")
	for i := range s.Items {
		v := &s.Items[i]
		if !v.Joined {
			continue
		}
		v.upgrading = v.Name == upgrading
		v.Leaving = leaving[v.Name]
		v.folded = folded[v.Machine]
		joinedNodeAttention(a, c, v, nodes[v.Name], wl, now)
	}
	slices.SortFunc(s.Items, func(x, y nodeView) int {
		return cmp.Or(cmp.Compare(roleOrder(x.Role), roleOrder(y.Role)), strings.Compare(x.Name, y.Name))
	})
	return s
}

func joinedNodeAttention(a *attention, c *clusterv1.Cluster, v *nodeView, n *corev1.Node, wl *workloadRead, now time.Time) {
	nodeAttention(a, v, now)
	if n == nil || v.Leaving {
		return
	}
	taintDriftAttention(a, c, v, n)
	clockSkewAttention(a, v, wl.leases[n.Name])
	clockSyncAttention(a, v, wl.unsynced)
}

func roleOrder(role string) int {
	if role == controlPlaneRole {
		return 0
	}
	return 1
}

func machineAttention(a *attention, m *clusterv1.Machine, nodeRead, fold, young bool, now time.Time) {
	ready := meta.FindStatusCondition(m.Status.Conditions, clusterv1.MachineReadyCondition)
	if ready != nil && ready.Status == metav1.ConditionTrue {
		return
	}
	who := roleWord(machineRole(m)) + " " + cmp.Or(m.Status.NodeRef.Name, m.Name)
	message, since := "", m.CreationTimestamp.Time
	if ready != nil {
		message, since = ready.Message, ready.LastTransitionTime.Time
	}
	if check, failed := isFalse(m.Status.Conditions, clusterv1.MachineHealthCheckSucceededCondition); failed &&
		(m.DeletionTimestamp.IsZero() || check.Reason != clusterv1.MachineHealthCheckNodeDeletedReason) {
		a.addMachine(m.Name, severityError, who+" failed health check", check.Message, check.LastTransitionTime.Time)
		return
	}
	joining := young || now.Sub(since) < settling
	switch {
	case fold && (!m.DeletionTimestamp.IsZero() || m.Status.NodeRef.Name == "" || !nodeRead && joining):
	case !m.DeletionTimestamp.IsZero() || m.Status.NodeRef.Name == "":
		a.addMachine(m.Name, severityProgress, who+" "+stateWord(m), message, since)
	case m.Status.Phase == string(clusterv1.MachinePhaseDeleting):
		a.addMachine(m.Name, severityProgress, who+" deleting", message, since)
	case !nodeRead && joining:
		a.addMachine(m.Name, severityProgress, who+" joining", message, since)
	case !nodeRead:
		a.addMachine(m.Name, severityWarning, who+" not ready", message, since)
	}
}

type pressure struct {
	condition corev1.NodeConditionType
	word      string
}

var pressures = []pressure{
	{corev1.NodeMemoryPressure, "memory pressure"},
	{corev1.NodeDiskPressure, "disk pressure"},
	{corev1.NodePIDPressure, "PID pressure"},
	{corev1.NodeNetworkUnavailable, "no network"},
}

func pressureWord(condition corev1.NodeConditionType) (string, bool) {
	i := slices.IndexFunc(pressures, func(p pressure) bool { return p.condition == condition })
	if i < 0 {
		return "", false
	}
	return pressures[i].word, true
}

const controlPlaneTaint = "node-role.kubernetes.io/control-plane"

func fillNode(v *nodeView, n *corev1.Node, sums podSums, memoryUsed map[string]int64) {
	v.Joined = true
	v.Kubelet = n.Status.NodeInfo.KubeletVersion
	v.Unschedulable = n.Spec.Unschedulable
	for _, cond := range n.Status.Conditions {
		if cond.Type == corev1.NodeReady {
			v.Ready, v.Since = cond.Status == corev1.ConditionTrue, cond.LastTransitionTime.Time
			v.Silent = cond.Status == corev1.ConditionUnknown
			if !v.Ready {
				v.Message = cmp.Or(cond.Message, cond.Reason)
			}
			continue
		}
		if _, shortage := pressureWord(cond.Type); shortage && cond.Status == corev1.ConditionTrue {
			v.Pressure = append(v.Pressure, string(cond.Type))
		}
	}
	for _, t := range n.Spec.Taints {
		if t.Key == controlPlaneTaint || strings.HasPrefix(t.Key, "node.kubernetes.io/") {
			continue
		}
		v.Taints = append(v.Taints, taintText(t))
	}
	v.CPU = &resourceUse{Requested: sums.cpu, Allocatable: n.Status.Allocatable.Cpu().MilliValue()}
	v.Memory = &resourceUse{Requested: sums.memory, Allocatable: n.Status.Allocatable.Memory().Value()}
	v.Pods = sums.pods
	if used, ok := memoryUsed[n.Name]; ok {
		if total := cmp.Or(n.Status.Capacity.Memory().Value(), n.Status.Allocatable.Memory().Value()); total > 0 {
			v.MemoryUse = &memoryUse{Used: used, Max: total, Source: memoryFromCluster}
		}
	}
}

func nodeAttention(a *attention, v *nodeView, now time.Time) {
	who := roleWord(v.Role) + " " + v.Name
	if !v.Ready {
		severity := severityError
		if v.Leaving || now.Sub(v.Since) < settling || v.upgrading && now.Sub(v.Since) < provisioner.DefaultStallAfter {
			severity = severityProgress
		}
		v.Down = severity == severityError
		if !v.folded || !v.Leaving {
			a.addMachine(v.Machine, severity, who+" not ready", v.Message, v.Since)
		}
	}
	if len(v.Pressure) > 0 {
		words := make([]string, 0, len(v.Pressure))
		for _, p := range v.Pressure {
			word, _ := pressureWord(corev1.NodeConditionType(p))
			words = append(words, word)
		}
		a.addMachine(v.Machine, severityWarning, who+": "+strings.Join(words, ", "), "", time.Time{})
	}
	if v.Unschedulable && !v.Leaving && !v.upgrading {
		a.addMachine(v.Machine, severityWarning, who+" cordoned", "", time.Time{})
	}
}

type podSums struct {
	cpu, memory int64
	pods        int
}

func podRequests(pods []corev1.Pod) map[string]podSums {
	sums := map[string]podSums{}
	for i := range pods {
		p := &pods[i]
		if p.Spec.NodeName == "" || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		s := sums[p.Spec.NodeName]
		s.pods++
		for j := range p.Spec.Containers {
			requests := p.Spec.Containers[j].Resources.Requests
			s.cpu += requests.Cpu().MilliValue()
			s.memory += requests.Memory().Value()
		}
		sums[p.Spec.NodeName] = s
	}
	return sums
}

func addonsSection(c *clusterv1.Cluster, m *managementRead, now time.Time, a *attention) section[addonView] {
	resourcesAttention(m.resourceSet, now, a)
	s := section[addonView]{Items: []addonView{}}
	if m.releasesErr != nil {
		s.Error = problem(m.releasesErr)
		return s
	}
	for i := range m.releases {
		u := &m.releases[i]
		text := func(path ...string) string { v, _, _ := unstructured.NestedString(u.Object, path...); return v }
		revision, _, _ := unstructured.NestedInt64(u.Object, "status", "revision")
		version, _, _ := strings.Cut(text("spec", "version"), "@")
		v := addonView{
			Name: addonName(c, u), Release: text("spec", "releaseName"), Namespace: text("spec", "releaseNamespace"),
			Chart: text("spec", "chartName"), Version: version, Status: text("status", "status"), Revision: revision,
		}
		conds := unstructuredConditions(u)
		if ready := findCondition(conds, "Ready"); ready != nil {
			v.Ready, v.Since = ready.Status == string(metav1.ConditionTrue), ready.Since
		}
		if !v.Ready {
			for _, cond := range conds {
				if cond.Status != string(metav1.ConditionTrue) && cond.Message != "" {
					v.Message = withCertManagerCause(cond.Message)
					break
				}
			}
		}
		releaseAttention(u, &v, now, a)
		s.Items = append(s.Items, v)
	}
	slices.SortFunc(s.Items, func(x, y addonView) int {
		return cmp.Or(strings.Compare(x.Release, y.Release), strings.Compare(x.Name, y.Name))
	})
	return s
}

func releaseAttention(u *unstructured.Unstructured, v *addonView, now time.Time, a *attention) {
	removing := u.GetDeletionTimestamp()
	hint := "Retries by itself. Run kubectl describe helmreleaseproxy " + u.GetName() + "."
	switch {
	case removing != nil:
		severity, message := severityProgress, v.Message
		if now.Sub(removing.Time) >= addonStuckAfter {
			severity, message = severityWarning, strings.TrimSpace(v.Message+" "+hint)
		}
		a.add(severity, sectionAddons, "Add-on "+v.Name+" being removed", message, removing.Time)
	case v.Status == "failed":
		a.add(severityError, sectionAddons, "Add-on "+v.Name+" failed", strings.TrimSpace(v.Message+" "+hint), v.Since)
	case v.Ready:
	case v.Status == "" || strings.HasPrefix(v.Status, "pending"):
		if !v.Since.IsZero() && now.Sub(v.Since) >= addonStuckAfter {
			a.add(severityWarning, sectionAddons, "Add-on "+v.Name+" not ready", strings.TrimSpace(v.Message+" "+hint), v.Since)
			return
		}
		a.add(severityProgress, sectionAddons, "Add-on "+v.Name+" being installed", v.Message, v.Since)
	default:
		severity := severityWarning
		if now.Sub(v.Since) < resourcesStuckAfter {
			severity = severityProgress
		}
		a.add(severity, sectionAddons, "Add-on "+v.Name+" not ready", v.Message, v.Since)
	}
}

func resourcesAttention(set *unstructured.Unstructured, now time.Time, a *attention) {
	if set == nil {
		return
	}
	applied := findCondition(unstructuredConditions(set), "ResourcesApplied")
	if applied == nil || applied.Status != string(metav1.ConditionFalse) || now.Sub(applied.Since) < resourcesStuckAfter {
		return
	}
	a.add(severityWarning, sectionAddons, "Cluster resources not applied", applied.Message, applied.Since)
}

func withCertManagerCause(message string) string {
	if strings.Contains(message, "no matches for kind") && strings.Contains(message, "cert-manager.io") {
		return "The cluster lacks cert-manager's custom resource definitions. Helm: " + message
	}
	return message
}

func addonName(c *clusterv1.Cluster, u *unstructured.Unstructured) string {
	for _, o := range u.GetOwnerReferences() {
		if o.Kind == chartProxyKind {
			return strings.TrimPrefix(o.Name, c.Name+"-")
		}
	}
	release, _, _ := unstructured.NestedString(u.Object, "spec", "releaseName")
	return cmp.Or(release, u.GetName())
}

func poolRollingOut(md *clusterv1.MachineDeployment) bool {
	rolling := meta.FindStatusCondition(md.Status.Conditions, clusterv1.MachineDeploymentRollingOutCondition)
	return rolling != nil && rolling.Status == metav1.ConditionTrue || deref(md.Status.UpToDateReplicas) < deref(md.Spec.Replicas)
}

func poolsSection(m *managementRead, now time.Time, a *attention) section[poolView] {
	s := section[poolView]{Items: []poolView{}}
	if m.deploymentsErr != nil {
		s.Error = problem(m.deploymentsErr)
		return s
	}
	pools := make([]string, len(m.deployments))
	for i := range m.deployments {
		pools[i] = cmp.Or(m.deployments[i].Labels[clusterv1.ClusterTopologyMachineDeploymentNameLabel], m.deployments[i].Name)
	}
	for i := range m.deployments {
		md := &m.deployments[i]
		v := poolView{
			Name:    cmp.Or(md.Labels[clusterv1.ClusterTopologyMachineDeploymentNameLabel], md.Name),
			Desired: deref(md.Spec.Replicas), Ready: deref(md.Status.ReadyReplicas),
			Available: deref(md.Status.AvailableReplicas),
			UpToDate: replacedCount(deref(md.Status.UpToDateReplicas), deref(md.Spec.Replicas), m.machines, func(mc *clusterv1.Machine) bool {
				return mc.Labels[clusterv1.MachineDeploymentNameLabel] == md.Name
			}),
			Autoscaling: autoscalingOf(md.Annotations),
		}
		if v.Autoscaling != nil {
			v.AutoscalerDown = m.autoscalerDown
		}
		conds := md.Status.Conditions
		rolling := meta.FindStatusCondition(conds, clusterv1.MachineDeploymentRollingOutCondition)
		v.RollingOut = poolRollingOut(md)
		scaling := meta.FindStatusCondition(conds, clusterv1.MachineDeploymentScalingUpCondition)
		if scaling == nil || scaling.Status != metav1.ConditionTrue {
			scaling = meta.FindStatusCondition(conds, clusterv1.MachineDeploymentScalingDownCondition)
		}
		who := "Pool " + provisioner.PoolLabel(v.Name, pools)
		switch available, notAvailable := isFalse(conds, clusterv1.MachineDeploymentAvailableCondition); {
		case v.RollingOut:
			if rolling != nil {
				v.Message = rolloutReason(rolling.Message)
			}
			a.add(severityProgress, sectionClusterAPI, fmt.Sprintf("%s rolling out: %d of %d replaced", who, v.UpToDate, v.Desired), v.Message, time.Time{})
		case scaling != nil && scaling.Status == metav1.ConditionTrue:
			v.Message = scaling.Message
			a.add(severityProgress, sectionClusterAPI, fmt.Sprintf("%s scaling to %d", who, v.Desired), v.Message, scaling.LastTransitionTime.Time)
		case !md.DeletionTimestamp.IsZero():
			a.add(severityProgress, sectionClusterAPI, who+" being removed", "", md.DeletionTimestamp.Time)
		case notAvailable && poolGrowing(m, md, now) && now.Sub(available.LastTransitionTime.Time) < provisioner.DefaultStallAfter:
			v.Message = available.Message
			a.add(severityProgress, sectionClusterAPI, fmt.Sprintf("%s scaling to %d", who, v.Desired), v.Message, available.LastTransitionTime.Time)
		case notAvailable:
			v.Message = available.Message
			a.add(severityWarning, sectionClusterAPI, who+" not available", v.Message, available.LastTransitionTime.Time)
		}
		s.Items = append(s.Items, v)
	}
	slices.SortFunc(s.Items, func(x, y poolView) int { return strings.Compare(x.Name, y.Name) })
	return s
}

func poolGrowing(m *managementRead, md *clusterv1.MachineDeployment, now time.Time) bool {
	c := comingAndGoingOf(m, now, func(mc *clusterv1.Machine) bool { return mc.Labels[clusterv1.MachineDeploymentNameLabel] == md.Name })
	return c.othersReady && (c.joined || len(c.joining)+len(c.draining) > 0)
}

var machineSummaries = map[string]bool{"Ready": true, "MachinesReady": true, "MachinesUpToDate": true, "Paused": true, "Deleting": true}

func unstructuredConditionsOf(u *unstructured.Unstructured) []conditionView {
	if u == nil {
		return nil
	}
	return unstructuredConditions(u)
}

func controlPlaneChange(conds []conditionView) (bool, bool) {
	rolling, changing := false, false
	for i := range conds {
		rolling = rolling || rollingOut(&conds[i])
		changing = changing || rolling || resizing(&conds[i]) ||
			conds[i].Status == string(metav1.ConditionTrue) && changeConditions[conds[i].Type]
	}
	return rolling, changing
}

func rollingOut(cond *conditionView) bool {
	switch cond.Type {
	case rollingOutType:
		return cond.Status == string(metav1.ConditionTrue)
	case "MachinesSpecUpToDate":
		return cond.Status == string(metav1.ConditionFalse) && cond.Reason == "RollingUpdateInProgress"
	}
	return false
}

func resizing(cond *conditionView) bool {
	return cond.Type == "Resized" && cond.Status == string(metav1.ConditionFalse) && changeConditions[cond.Reason]
}

func underWay(cond *conditionView) (string, bool, bool) {
	if rollingOut(cond) {
		return negativePolarity[rollingOutType], true, true
	}
	if resizing(cond) {
		return negativePolarity[cond.Reason], true, true
	}
	doing, ok := negativePolarity[cond.Type]
	return doing, changeConditions[cond.Type], ok
}

func blamesOnlyGoneMachines(message string, m *managementRead) bool {
	names := blamedMachines(message)
	if len(names) == 0 || m.machinesErr != nil {
		return false
	}
	return !slices.ContainsFunc(names, func(name string) bool {
		return slices.ContainsFunc(m.machines, func(mc clusterv1.Machine) bool { return mc.Name == name })
	})
}

func blamedMachines(message string) []string {
	if _, blamed, ok := strings.Cut(message, "Following machines are reporting "); ok {
		_, names, named := strings.Cut(blamed, ": ")
		if !named || strings.Contains(message, ";") {
			return nil
		}
		return strings.Split(names, ", ")
	}
	var out []string
	for line := range strings.Lines(message) {
		if strings.HasPrefix(line, " ") || strings.TrimSpace(line) == "" {
			continue
		}
		line = strings.Replace(line, "* Machines ", "* Machine ", 1)
		names, ok := strings.CutPrefix(line, "* Machine ")
		names, _, named := strings.Cut(names, ":")
		if !ok || !named || strings.Contains(names, "...") {
			return nil
		}
		out = append(out, strings.Split(names, ", ")...)
	}
	return out
}

var changeConditions = map[string]bool{rollingOutType: true, "ScalingUp": true, "ScalingDown": true, "Remediating": true}

type comingAndGoing struct {
	draining, joining []string
	joined            bool
	othersReady       bool
}

func machinesComingAndGoing(m *managementRead, now time.Time) comingAndGoing {
	return comingAndGoingOf(m, now, func(mc *clusterv1.Machine) bool { return machineRole(mc) == controlPlaneRole })
}

func comingAndGoingOf(m *managementRead, now time.Time, counts func(*clusterv1.Machine) bool) comingAndGoing {
	out := comingAndGoing{othersReady: true}
	for i := range m.machines {
		mc := &m.machines[i]
		if !counts(mc) {
			continue
		}
		_, unwell := isFalse(mc.Status.Conditions, clusterv1.MachineHealthCheckSucceededCondition)
		ready := meta.FindStatusCondition(mc.Status.Conditions, clusterv1.MachineReadyCondition)
		since := mc.CreationTimestamp.Time
		if ready != nil {
			since = ready.LastTransitionTime.Time
		}
		switch {
		case !mc.DeletionTimestamp.IsZero() || mc.Status.Phase == string(clusterv1.MachinePhaseDeleting):
			out.draining = append(out.draining, mc.Name)
		case ready != nil && ready.Status == metav1.ConditionTrue:
			out.joined = out.joined || now.Sub(since) < settling
		case !unwell && (mc.Status.NodeRef.Name == "" || now.Sub(since) < settling):
			out.joining = append(out.joining, mc.Name)
		default:
			out.othersReady = false
		}
	}
	return out
}

func explainedByChange(status string, changing bool, c comingAndGoing) bool {
	moving := len(c.draining)+len(c.joining) > 0
	switch status {
	case string(metav1.ConditionUnknown):
		return changing || moving
	case string(metav1.ConditionFalse):
		return (moving || changing && c.joined) && c.othersReady
	}
	return false
}

var rolloutMachines = map[string]bool{
	"ControlPlaneMachinesReady": true, "WorkerMachinesReady": true,
	"ControlPlaneMachinesUpToDate": true, "WorkerMachinesUpToDate": true,
}

func clusterConditions(c *clusterv1.Cluster, m *managementRead, now time.Time) []conditionView {
	out := make([]conditionView, 0, len(c.Status.Conditions))
	for _, cond := range c.Status.Conditions {
		out = append(out, conditionView{
			Type: cond.Type, Status: string(cond.Status), Reason: cond.Reason, Message: cond.Message, Since: cond.LastTransitionTime.Time,
		})
	}
	_, changing := controlPlaneChange(out)
	coming := machinesComingAndGoing(m, now)
	for i := range out {
		cond := &out[i]
		switch {
		case !abnormal(cond):
		case changeConditions[cond.Type]:
			cond.Expected = true
		case rolloutMachines[cond.Type]:
			outdated := changing && cond.Status == string(metav1.ConditionFalse) && strings.HasSuffix(cond.Type, "UpToDate")
			cond.Expected = outdated || explainedByChange(cond.Status, changing, coming)
		}
	}
	return out
}

func controlPlaneSection(c *clusterv1.Cluster, m *managementRead, now time.Time, a *attention) controlPlaneView {
	v := controlPlaneView{Kind: c.Spec.ControlPlaneRef.Kind, Conditions: []conditionView{}}
	if m.controlPlaneErr != nil {
		v.Error = problem(m.controlPlaneErr)
		return v
	}
	if m.controlPlane == nil {
		return v
	}
	v.Conditions = unstructuredConditions(m.controlPlane)
	rolling, changing := controlPlaneChange(v.Conditions)
	coming := machinesComingAndGoing(m, now)
	for i := range v.Conditions {
		cond := &v.Conditions[i]
		if machineSummaries[cond.Type] || !abnormal(cond) {
			continue
		}
		if doing, expected, ok := underWay(cond); ok {
			cond.Expected = expected
			if rolling && !rollingOut(cond) && cond.Expected {
				continue
			}
			message := cond.Message
			if rollingOut(cond) {
				message = rolloutMessage(c, m.machines, coming, message)
			}
			a.add(severityProgress, sectionControlPlane, "Control plane "+doing, message, cond.Since)
			continue
		}
		cond.Expected = explainedByChange(cond.Status, changing, coming) || blamesOnlyGoneMachines(cond.Message, m)
		if cond.Expected {
			continue
		}
		severity := severityWarning
		if now.Sub(cond.Since) < settling {
			severity = severityProgress
		}
		a.add(severity, sectionControlPlane, "Control plane: "+camelWords(cond.Type)+" is "+strings.ToLower(cond.Status), cond.Message, cond.Since)
	}
	return v
}

func rolloutMessage(c *clusterv1.Cluster, machines []clusterv1.Machine, coming comingAndGoing, fallback string) string {
	cp := c.Status.ControlPlane
	if cp == nil || cp.DesiredReplicas == nil {
		return fallback
	}
	done := replacedCount(deref(cp.UpToDateReplicas), deref(cp.DesiredReplicas), machines, isControlPlane)
	parts := []string{fmt.Sprintf("%d of %d replaced", done, deref(cp.DesiredReplicas))}
	for _, name := range slices.Concat(coming.draining, coming.joining) {
		if i := slices.IndexFunc(machines, func(m clusterv1.Machine) bool { return m.Name == name }); i >= 0 {
			parts = append(parts, name+" "+stateWord(&machines[i]))
		}
	}
	return strings.Join(parts, ", ")
}

func healthChecksSection(c *clusterv1.Cluster, m *managementRead, a *attention) section[healthCheckView] {
	s := section[healthCheckView]{Items: []healthCheckView{}}
	if m.checksErr != nil {
		s.Error = problem(m.checksErr)
		return s
	}
	remediating := map[string]bool{}
	for i := range m.machines {
		mc := &m.machines[i]
		_, failed := isFalse(mc.Status.Conditions, clusterv1.MachineHealthCheckSucceededCondition)
		_, replacing := isFalse(mc.Status.Conditions, clusterv1.MachineOwnerRemediatedCondition)
		remediating[mc.Name] = failed || replacing
	}
	if len(m.checks) == 0 {
		a.add(severityWarning, sectionClusterAPI, "No machine health checks", "Failed machines stay until someone replaces them.", time.Time{})
	}
	for i := range m.checks {
		mhc := &m.checks[i]
		v := healthCheckView{
			Name: strings.TrimPrefix(mhc.Name, c.Name+"-"), Expected: deref(mhc.Status.ExpectedMachines),
			Healthy: deref(mhc.Status.CurrentHealthy), Allowed: true,
		}
		if allowed, refused := isFalse(mhc.Status.Conditions, clusterv1.MachineHealthCheckRemediationAllowedCondition); refused {
			v.Allowed, v.Message = false, allowed.Message
			a.add(severityError, sectionClusterAPI, "Health check "+v.Name+" stopped replacing machines", v.Message, allowed.LastTransitionTime.Time)
		}
		for _, t := range mhc.Status.Targets {
			if remediating[t] {
				v.Remediating = append(v.Remediating, t)
			}
		}
		s.Items = append(s.Items, v)
	}
	slices.SortFunc(s.Items, func(x, y healthCheckView) int { return strings.Compare(x.Name, y.Name) })
	return s
}

func clusterObjects(c *clusterv1.Cluster, m *managementRead) (map[string]bool, []string) {
	prefixes := make([]string, 0, len(m.deployments))
	names := map[string]bool{c.Name: true, c.Spec.ControlPlaneRef.Name: true, c.Spec.InfrastructureRef.Name: true}
	for i := range m.machines {
		mc := &m.machines[i]
		names[mc.Name], names[mc.Spec.InfrastructureRef.Name], names[mc.Spec.Bootstrap.ConfigRef.Name] = true, true, true
	}
	for i := range m.deployments {
		names[m.deployments[i].Name] = true
		prefixes = append(prefixes, m.deployments[i].Name+"-")
	}
	for i := range m.checks {
		names[m.checks[i].Name] = true
	}
	for i := range m.releases {
		names[m.releases[i].GetName()] = true
		for _, o := range m.releases[i].GetOwnerReferences() {
			names[o.Name] = true
		}
	}
	delete(names, "")
	return names, prefixes
}

func clusterObject(c *clusterv1.Cluster, m *managementRead) func(corev1.ObjectReference) bool {
	names, prefixes := clusterObjects(c, m)
	return func(o corev1.ObjectReference) bool {
		return names[o.Name] || slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(o.Name, p) })
	}
}

type eventMerge map[string]*eventView

func (em eventMerge) add(source string, e *corev1.Event, from time.Time) {
	last := eventTime(e)
	if last.Before(from) {
		return
	}
	first := eventFirst(e, last)
	o := e.InvolvedObject
	object := o.Kind + " " + o.Name
	if o.Namespace != "" && source == sourceWorkload {
		object = o.Kind + " " + o.Namespace + "/" + o.Name
	}
	count := max(e.Count, 1)
	if e.Series != nil {
		count = max(e.Series.Count, count)
	}
	key := strings.Join([]string{source, e.Type, object, e.Reason, e.Message}, "\x00")
	if kept, ok := em[key]; ok {
		kept.Count += count
		if last.After(kept.Last) {
			kept.Last = last
		}
		if first.Before(kept.First) {
			kept.First = first
		}
		return
	}
	em[key] = &eventView{Source: source, Type: e.Type, Reason: e.Reason, Message: e.Message, Object: object, Count: count, First: first, Last: last, Action: e.Action}
}

func eventsSection(c *clusterv1.Cluster, m *managementRead, wl *workloadRead, now time.Time) section[eventView] {
	s := section[eventView]{Items: []eventView{}}
	var problems []string
	if m.eventsErr != nil {
		problems = append(problems, "management cluster: "+problem(m.eventsErr))
	}
	if wl.eventsErr != nil && !wl.unreachable() {
		problems = append(problems, "cluster: "+problem(wl.eventsErr))
	}
	s.Error = strings.Join(problems, ", ")
	ours := clusterObject(c, m)
	from := now.Add(-eventWindow)
	settle := newSettlingNodes(c, m, wl, now)
	merged, groups := eventMerge{}, map[string]*settledGroup{}
	add := func(source string, e *corev1.Event) {
		last := eventTime(e)
		if last.Before(from) {
			return
		}
		e = settle.plain(source, e)
		node, folded := settle.fold(source, e, last)
		if !folded {
			merged.add(source, e, from)
			return
		}
		if groups[node.name] == nil {
			groups[node.name] = &settledGroup{node: node, events: eventMerge{}}
		}
		groups[node.name].events.add(source, e, from)
	}
	for i := range m.events {
		if ours(m.events[i].InvolvedObject) {
			add(sourceManagement, &m.events[i])
		}
	}
	for i := range wl.events {
		if wl.events[i].Type == corev1.EventTypeWarning {
			add(sourceWorkload, &wl.events[i])
		}
	}
	for _, e := range merged {
		s.Items = append(s.Items, *e)
	}
	for _, g := range groups {
		s.Items = append(s.Items, g.view(now))
	}
	slices.SortFunc(s.Items, func(x, y eventView) int { return cmp.Or(y.Last.Compare(x.Last), strings.Compare(x.Object, y.Object)) })
	if len(s.Items) > eventsShown {
		s.Items, s.Truncated = s.Items[:eventsShown], true
	}
	return s
}

func eventFirst(e *corev1.Event, last time.Time) time.Time {
	switch {
	case !e.FirstTimestamp.IsZero():
		return e.FirstTimestamp.Time
	case !e.EventTime.IsZero():
		return e.EventTime.Time
	}
	return last
}

func eventTime(e *corev1.Event) time.Time {
	switch {
	case e.Series != nil && !e.Series.LastObservedTime.IsZero():
		return e.Series.LastObservedTime.Time
	case !e.LastTimestamp.IsZero():
		return e.LastTimestamp.Time
	case !e.EventTime.IsZero():
		return e.EventTime.Time
	default:
		return e.CreationTimestamp.Time
	}
}
