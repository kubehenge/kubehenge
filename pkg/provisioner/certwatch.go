package provisioner

import (
	"cmp"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	talosconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

const CertificatesCondition = "CertificatesExpiring"

const (
	CertificatesRenewing      = "Renewing"
	CertificatesRestartNeeded = "RestartNeeded"
	CertificatesNotRenewed    = "NotRenewed"
	CertificatesPaused        = "Paused"
)

const (
	certDay = 24 * time.Hour
	// CertificateRenewWithin matches kubeadm's control plane, which renews them itself, rollout.before in the kubeadm ClusterClass, which
	// must say the same.
	CertificateRenewWithin = 60 * certDay
	certificateWarnWithin  = 30 * certDay
	QuorumSafeReplicas     = 3
	certificateEventFresh  = 2 * time.Hour
	certificatesRest       = " To renew"
)

const (
	nodeCertificatesEvent = "CertificateExpirationWarning"
	caCertificatesEvent   = "CACertificateExpirationWarning"
)

var certificateDate = regexp.MustCompile(`(?:expire within \d+ days at|expired at) (\d{4}-\d\d-\d\dT[0-9:]+(?:Z|[+-]\d\d:\d\d))`)

const restartWhy = " A control plane of fewer than three machines"

func CertificatesHead(message string) string {
	head, _, _ := strings.Cut(message, certificatesRest)
	return head
}

func CertificatesSummary(message string) string {
	summary, _, _ := strings.Cut(message, restartWhy)
	return summary
}

type expiry struct {
	what    string
	at      time.Time
	machine *clusterv1.Machine
}

type CertificateWatch struct {
	Client client.Client
	// Reader reads past the cache, which lags behind the watch's own writes.
	Reader           client.Reader
	ClassNamespace   string
	Workload         func(ctx context.Context, c *clusterv1.Cluster) (r client.Reader, found bool, err error)
	Events           events.EventRecorder
	Interval         time.Duration
	RenewingInterval time.Duration
	Now              func() time.Time
}

func (*CertificateWatch) NeedLeaderElection() bool { return true }

func (w *CertificateWatch) Start(ctx context.Context) error {
	for {
		t := time.NewTimer(w.pass(ctx))
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-t.C:
		}
	}
}

func (w *CertificateWatch) pass(ctx context.Context) time.Duration {
	renewing := false
	eachCluster(ctx, w.Client, w.ClassNamespace, "certificate-watch", func(ctx context.Context, c *clusterv1.Cluster) error {
		r, err := w.watch(ctx, c)
		renewing = renewing || r
		return err
	})
	if renewing && w.RenewingInterval > 0 && w.RenewingInterval < w.Interval {
		return w.RenewingInterval
	}
	return w.Interval
}

func (w *CertificateWatch) watch(ctx context.Context, c *clusterv1.Cluster) (bool, error) {
	if !c.DeletionTimestamp.IsZero() || RestoreInProgress(c) {
		return false, nil
	}
	machines, err := clusterMachines(ctx, w.Client, c)
	if err != nil {
		return false, err
	}
	found, readErr := w.expiries(ctx, c, machines)
	now := w.now()
	var due []expiry
	for _, e := range found {
		if e.at.Before(now.Add(CertificateRenewWithin)) {
			due = append(due, e)
		}
	}
	if len(due) == 0 {
		return false, errors.Join(readErr, w.mark(ctx, c, nil))
	}
	if ptr.Deref(c.Spec.Paused, false) {
		// Cluster API replaces no machine of a paused cluster.
		return false, errors.Join(readErr, w.mark(ctx, c, pausedCondition(due)))
	}
	cond, renewErr := w.renew(ctx, c, due)
	return cond != nil && cond.Reason == CertificatesRenewing, errors.Join(readErr, renewErr, w.mark(ctx, c, cond))
}

func (w *CertificateWatch) mark(ctx context.Context, c *clusterv1.Cluster, cond *metav1.Condition) error {
	if cond == nil && meta.FindStatusCondition(c.Status.Conditions, CertificatesCondition) == nil {
		return nil
	}
	before, err := markCluster(ctx, w.Client, w.Reader, client.ObjectKeyFromObject(c), CertificatesCondition, cond)
	if err != nil || w.Events == nil {
		return err
	}
	switch {
	case newlyMarked(before, cond) && cond.Reason != CertificatesRenewing:
		w.Events.Eventf(c, nil, corev1.EventTypeWarning, CertificatesCondition, "WatchCertificates", "%s", shorten(cond.Message, watchEventMax))
	case before != nil && cond == nil:
		w.Events.Eventf(c, nil, corev1.EventTypeNormal, "CertificatesRenewed", "WatchCertificates", "no certificate runs out within %d days", int(CertificateRenewWithin/certDay))
	}
	return nil
}

func clusterMachines(ctx context.Context, c client.Reader, cluster *clusterv1.Cluster) ([]clusterv1.Machine, error) {
	var list clusterv1.MachineList
	if err := c.List(ctx, &list, client.InNamespace(cluster.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: cluster.Name}); err != nil {
		return nil, fmt.Errorf("listing the cluster's machines: %w", err)
	}
	return slices.DeleteFunc(list.Items, func(m clusterv1.Machine) bool { return !m.DeletionTimestamp.IsZero() }), nil
}

func (w *CertificateWatch) expiries(ctx context.Context, c *clusterv1.Cluster, machines []clusterv1.Machine) ([]expiry, error) {
	var out []expiry
	for i := range machines {
		if at := machines[i].Status.CertificatesExpiryDate; !at.IsZero() {
			out = append(out, expiry{what: "machine " + machines[i].Name, at: at.Time, machine: &machines[i]})
		}
	}
	var errs []error
	if d := distributionOf(c); d == templates.RKE2 || d == templates.K3s {
		reported, err := w.reported(ctx, c, machines)
		out = append(out, reported...)
		errs = append(errs, err)
	}
	clientCerts := []func(context.Context, client.Reader, *clusterv1.Cluster) (expiry, bool, error){kubeconfigExpiry}
	if distributionOf(c) == templates.Talos {
		clientCerts = append(clientCerts, talosconfigExpiry)
	}
	for _, read := range clientCerts {
		e, ok, err := read(ctx, w.Client, c)
		if ok {
			out = append(out, e)
		}
		errs = append(errs, err)
	}
	return earliest(out), errors.Join(errs...)
}

func earliest(all []expiry) []expiry {
	slices.SortStableFunc(all, func(a, b expiry) int { return a.at.Compare(b.at) })
	var out []expiry
	for _, e := range all {
		if !slices.ContainsFunc(out, func(o expiry) bool { return o.what == e.what }) {
			out = append(out, e)
		}
	}
	return out
}

func (w *CertificateWatch) reported(ctx context.Context, c *clusterv1.Cluster, machines []clusterv1.Machine) ([]expiry, error) {
	if w.Workload == nil {
		return nil, nil
	}
	rctx, cancel := context.WithTimeout(ctx, watchReadTimeout)
	defer cancel()
	workload, found, err := w.Workload(rctx, c)
	if err != nil || !found {
		return nil, err
	}
	var list corev1.EventList
	if err := workload.List(rctx, &list, client.InNamespace(metav1.NamespaceDefault)); err != nil {
		return nil, fmt.Errorf("reading the nodes' certificate reports: %w", err)
	}
	var out []expiry
	for i := range list.Items {
		e := &list.Items[i]
		if e.InvolvedObject.Kind != "Node" || eventSeen(e).Before(w.now().Add(-certificateEventFresh)) {
			continue
		}
		at, ok := firstDate(e.Message)
		if !ok {
			continue
		}
		switch e.Reason {
		case caCertificatesEvent:
			out = append(out, expiry{what: "the cluster's certificate authorities", at: at})
		case nodeCertificatesEvent:
			if m := machineOfNode(machines, e.InvolvedObject.Name); m != nil {
				out = append(out, expiry{what: "machine " + m.Name, at: at, machine: m})
			}
		}
	}
	return out, nil
}

func eventSeen(e *corev1.Event) time.Time {
	switch {
	case e.Series != nil:
		return e.Series.LastObservedTime.Time
	case !e.LastTimestamp.IsZero():
		return e.LastTimestamp.Time
	default:
		return e.EventTime.Time
	}
}

func firstDate(message string) (time.Time, bool) {
	var first time.Time
	for _, m := range certificateDate.FindAllStringSubmatch(message, -1) {
		at, err := time.Parse(time.RFC3339, m[1])
		if err == nil && (first.IsZero() || at.Before(first)) {
			first = at
		}
	}
	return first, !first.IsZero()
}

func machineOfNode(machines []clusterv1.Machine, node string) *clusterv1.Machine {
	for i := range machines {
		if machines[i].Status.NodeRef.Name == node {
			return &machines[i]
		}
	}
	return nil
}

func kubeconfigExpiry(ctx context.Context, r client.Reader, c *clusterv1.Cluster) (expiry, bool, error) {
	config, found, err := remoteConfig(ctx, r, client.ObjectKeyFromObject(c))
	if err != nil || !found {
		return expiry{}, false, err
	}
	at, ok := notAfter(config.CertData)
	return expiry{what: "the kubeconfig " + c.Name + "-kubeconfig", at: at}, ok, nil
}

func talosconfigExpiry(ctx context.Context, r client.Reader, c *clusterv1.Cluster) (expiry, bool, error) {
	raw, err := readTalosconfig(ctx, r, c.Namespace, c.Name)
	if apierrors.IsNotFound(err) {
		return expiry{}, false, nil
	}
	if err != nil {
		return expiry{}, false, err
	}
	cfg, err := talosconfig.FromBytes(raw)
	if err != nil {
		return expiry{}, false, fmt.Errorf("reading the talosconfig: %w", err)
	}
	var first time.Time
	for _, tc := range cfg.Contexts {
		crt, err := base64.StdEncoding.DecodeString(tc.Crt)
		if at, ok := notAfter(crt); err == nil && ok && (first.IsZero() || at.Before(first)) {
			first = at
		}
	}
	return expiry{what: "the talosconfig " + TalosconfigSecret(c.Name), at: first}, !first.IsZero(), nil
}

func notAfter(data []byte) (time.Time, bool) {
	block, _ := pem.Decode(data)
	if block == nil {
		return time.Time{}, false
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return time.Time{}, false
	}
	return cert.NotAfter, true
}

type renewal struct {
	renewing, restart, late []expiry
	started                 []string
}

func (w *CertificateWatch) renew(ctx context.Context, c *clusterv1.Cluster, due []expiry) (*metav1.Condition, error) {
	var r renewal
	var errs []error
	for _, e := range due {
		if e.machine == nil || !e.at.After(w.now().Add(certificateWarnWithin)) {
			r.late = append(r.late, e)
			continue
		}
		how, err := w.replace(ctx, c, e.machine)
		errs = append(errs, err)
		switch how {
		case replaceRestart:
			r.restart = append(r.restart, e)
		case replaceStarted:
			r.started = append(r.started, e.machine.Name)
			r.renewing = append(r.renewing, e)
		default:
			r.renewing = append(r.renewing, e)
		}
	}
	if len(r.started) > 0 && w.Events != nil {
		w.Events.Eventf(c, nil, corev1.EventTypeNormal, "RenewingCertificates", "WatchCertificates",
			"replacing %s, whose certificates run out within %d days", strings.Join(r.started, ", "), int(CertificateRenewWithin/certDay))
	}
	return r.condition(c), errors.Join(errs...)
}

const (
	replaceUnderWay = iota
	replaceStarted
	replaceRestart
)

func (w *CertificateWatch) replace(ctx context.Context, c *clusterv1.Cluster, m *clusterv1.Machine) (int, error) {
	_, controlPlane := m.Labels[clusterv1.MachineControlPlaneLabel]
	switch {
	case !controlPlane:
		return w.rollWorkers(ctx, c, m)
	case distributionOf(c) == templates.K3s:
		return w.rollK3s(ctx, c, m)
	case distributionOf(c) == templates.RKE2:
		return w.remediate(ctx, c, m)
	default:
		return replaceUnderWay, nil
	}
}

func (w *CertificateWatch) rollWorkers(ctx context.Context, c *clusterv1.Cluster, m *clusterv1.Machine) (int, error) {
	name := m.Labels[clusterv1.ClusterTopologyMachineDeploymentNameLabel]
	how := replaceUnderWay
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		how = replaceUnderWay
		cluster := &clusterv1.Cluster{}
		if err := liveOr(w.Reader, w.Client).Get(ctx, client.ObjectKeyFromObject(c), cluster); err != nil {
			return fmt.Errorf("reading the cluster: %w", err)
		}
		before := cluster.DeepCopy()
		i := slices.IndexFunc(cluster.Spec.Topology.Workers.MachineDeployments, func(md clusterv1.MachineDeploymentTopology) bool { return md.Name == name })
		if i < 0 {
			return nil
		}
		rollout := &cluster.Spec.Topology.Workers.MachineDeployments[i].Rollout
		if rollout.After.After(m.CreationTimestamp.Time) {
			return nil
		}
		rollout.After = metav1.NewTime(w.now().Truncate(time.Second))
		how = replaceStarted
		return w.Client.Patch(ctx, cluster, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
	})
	if err != nil {
		return replaceUnderWay, fmt.Errorf("rolling the workers of %s: %w", name, err)
	}
	return how, nil
}

// rollK3s sets the k3s control plane's rolloutAfter: k3s does not take the contract's
// spec.rollout.after.
func (w *CertificateWatch) rollK3s(ctx context.Context, c *clusterv1.Cluster, m *clusterv1.Machine) (int, error) {
	ref := c.Spec.ControlPlaneRef
	mapping, err := w.Client.RESTMapper().RESTMapping(schema.GroupKind{Group: ref.APIGroup, Kind: ref.Kind})
	if err != nil {
		return replaceUnderWay, fmt.Errorf("finding the control plane's kind: %w", err)
	}
	cp := &unstructured.Unstructured{}
	cp.SetGroupVersionKind(mapping.GroupVersionKind)
	if err := w.Client.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: ref.Name}, cp); err != nil {
		return replaceUnderWay, fmt.Errorf("reading the control plane: %w", err)
	}
	raw, _, _ := unstructured.NestedString(cp.Object, "spec", "rolloutAfter")
	if after, err := time.Parse(time.RFC3339, raw); err == nil && after.After(m.CreationTimestamp.Time) {
		return replaceUnderWay, nil
	}
	patch := fmt.Appendf(nil, `{"spec":{"rolloutAfter":%q}}`, w.now().UTC().Truncate(time.Second).Format(time.RFC3339))
	if err := w.Client.Patch(ctx, cp, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return replaceUnderWay, fmt.Errorf("rolling the control plane: %w", err)
	}
	return replaceStarted, nil
}

func (w *CertificateWatch) remediate(ctx context.Context, c *clusterv1.Cluster, m *clusterv1.Machine) (int, error) {
	if ptr.Deref(c.Spec.Topology.ControlPlane.Replicas, 1) < QuorumSafeReplicas {
		return replaceRestart, nil
	}
	var all clusterv1.MachineList
	err := w.Client.List(ctx, &all, client.InNamespace(c.Namespace),
		client.MatchingLabels{clusterv1.ClusterNameLabel: c.Name}, client.HasLabels{clusterv1.MachineControlPlaneLabel})
	if err != nil {
		return replaceUnderWay, fmt.Errorf("listing the control-plane machines: %w", err)
	}
	busy := slices.ContainsFunc(all.Items, func(o clusterv1.Machine) bool {
		_, asked := o.Annotations[clusterv1.RemediateMachineAnnotation]
		return asked || !o.DeletionTimestamp.IsZero() || !machineReady(&o)
	})
	if busy {
		return replaceUnderWay, nil
	}
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:""}}}`, clusterv1.RemediateMachineAnnotation)
	if err := w.Client.Patch(ctx, m, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return replaceUnderWay, fmt.Errorf("asking for machine %s to be replaced: %w", m.Name, err)
	}
	return replaceStarted, nil
}

func pausedCondition(due []expiry) *metav1.Condition {
	return &metav1.Condition{
		Status: metav1.ConditionTrue, Reason: CertificatesPaused,
		Message: certificatesRunOut(due) + certificatesRest + " them, resume the cluster. The machines holding them are not replaced while it is paused.",
	}
}

func certificatesRunOut(all []expiry) string {
	all = slices.Clone(all)
	slices.SortStableFunc(all, func(a, b expiry) int { return a.at.Compare(b.at) })
	items := make([]string, len(all))
	for i, e := range all {
		items[i] = e.what + " on " + e.at.UTC().Format(time.DateOnly)
	}
	return "Certificates run out: " + strings.Join(items, ", ") + "."
}

func (r *renewal) condition(c *clusterv1.Cluster) *metav1.Condition {
	all := slices.Concat(r.late, r.restart, r.renewing)
	msg := certificatesRunOut(all)
	switch {
	case len(r.restart) > 0:
		nodes := make([]string, len(r.restart))
		for i, e := range r.restart {
			nodes[i] = cmp.Or(e.machine.Status.NodeRef.Name, e.machine.Name)
		}
		return &metav1.Condition{Status: metav1.ConditionTrue, Reason: CertificatesRestartNeeded, Message: msg + certificatesRest +
			" them, restart rke2-server on " + strings.Join(nodes, ", ") + "." + restartWhy + " cannot be replaced one at a time without stopping the cluster."}
	case len(r.late) > 0:
		return &metav1.Condition{Status: metav1.ConditionTrue, Reason: CertificatesNotRenewed, Message: msg + certificatesRest + " " + lateAdvice(c, r.late)}
	default:
		return &metav1.Condition{Status: metav1.ConditionTrue, Reason: CertificatesRenewing, Message: msg + certificatesRest +
			" them, Kubehenge has the machines holding them replaced."}
	}
}

func lateAdvice(c *clusterv1.Cluster, late []expiry) string {
	var advice []string
	for _, e := range late {
		switch {
		case e.machine != nil && soleControlPlane(c, e.machine):
			advice = append(advice, singleControlPlaneAdvice(c, e))
		case e.machine != nil:
			advice = append(advice, fmt.Sprintf("replace %s: kubectl --namespace %s delete machine %s", e.what, c.Namespace, e.machine.Name))
		case strings.HasPrefix(e.what, "the kubeconfig"), strings.HasPrefix(e.what, "the talosconfig"):
			advice = append(advice, "check the control-plane provider's log for why it did not renew "+e.what)
		default:
			advice = append(advice, "rotate "+e.what+" as "+string(distributionOf(c))+" documents (docs/troubleshooting.md, \"A cluster's admin kubeconfig leaked\")")
		}
	}
	return "them, " + strings.Join(advice, "; ") + "."
}

func soleControlPlane(c *clusterv1.Cluster, m *clusterv1.Machine) bool {
	_, controlPlane := m.Labels[clusterv1.MachineControlPlaneLabel]
	return controlPlane && ptr.Deref(c.Spec.Topology.ControlPlane.Replicas, 1) < QuorumSafeReplicas
}

// singleControlPlaneAdvice renews in place, since deleting the machine would lose etcd's only copy.
func singleControlPlaneAdvice(c *clusterv1.Cluster, e expiry) string {
	node := cmp.Or(e.machine.Status.NodeRef.Name, e.machine.Name)
	switch distributionOf(c) {
	case templates.RKE2:
		return "restart rke2-server on " + node
	case templates.K3s:
		return "restart k3s on " + node
	case templates.Talos:
		return "check the Talos control plane provider's log for why it did not renew " + e.what
	case templates.Kubeadm:
		return "run kubeadm certs renew all on " + node + ", then restart its control plane pods"
	}
	return "replace " + e.what
}

func (w *CertificateWatch) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}
