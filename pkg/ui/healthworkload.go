package ui

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// notSetUp is why a cluster whose health identity is not there yet shows nothing from inside.
const notSetUp = "Read access to this cluster is not set up yet. " + setsUpAccess

// setsUpAccess says how a cluster's access comes to be, for the refusals that lack it.
const setsUpAccess = "Kubehenge sets it up by itself once the control plane is up, and the cluster's health shows when that is."

// healthWorkload reaches a cluster as one of its health identities, or says why it cannot.
func (s *Server) healthWorkload(ctx context.Context, kube client.Client, c *clusterv1.Cluster, id provisioner.Identity) (*Workload, string, error) {
	w, ranOut, err := s.reach(ctx, kube, c, id)
	switch {
	case err != nil || w != nil:
		return w, "", err
	case ranOut.IsZero():
		return nil, notSetUp, nil
	}
	return nil, fmt.Sprintf("Access to the cluster expired at %s UTC.", ranOut.UTC().Format(time.DateTime)), nil
}

// workloadRead is what the health identity read inside a cluster.
type workloadRead struct {
	// skipped says why nothing was read.
	skipped    string
	connectErr error
	nodes      []corev1.Node
	nodesErr   error
	// leases are how far each node's clock is from the API server's, by node name. A cluster whose
	// leases cannot be read shows no clock skew.
	leases map[string]time.Duration
	// unsynced are the Talos nodes whose time sync has not succeeded, by node name.
	unsynced      map[string]bool
	pods          []corev1.Pod
	podsTruncated bool
	podsErr       error
	claims        []corev1.PersistentVolumeClaim
	claimsErr     error
	events        []corev1.Event
	eventsErr     error
	readyz        string
	// velero is set once the cluster's backups were read. A cluster whose Velero cannot be read has
	// its backups view say why.
	velero         bool
	veleroSchedule *unstructured.Unstructured
	veleroBackups  []backupView
	// monitored is set for a cluster with the monitoring add-on, whose alerts are read.
	monitored bool
	alerts    []alertmanagerAlert
	alertsErr error
	// memoryUsed is each node's memory in use by metrics-server, by node name. None where it is missing.
	memoryUsed map[string]int64
}

// unreachable tells whether the cluster was to be read and did not answer.
func (wl *workloadRead) unreachable() bool {
	return wl.skipped == "" && (wl.connectErr != nil || wl.nodesErr != nil)
}

// why says why nothing shows from inside the cluster, when nothing does.
func (wl *workloadRead) why() string {
	switch {
	case wl.skipped != "":
		return wl.skipped
	case wl.connectErr != nil:
		return "The cluster could not be reached: " + problem(wl.connectErr)
	case wl.nodesErr != nil:
		return "The cluster's API server did not answer: " + problem(wl.nodesErr)
	default:
		return ""
	}
}

// readWorkload reads the nodes, pods, volume claims, warnings and readiness of a cluster in a
// namespace the interface manages, as its health identity, each within healthDeadline. Elsewhere
// the interface reads no Secret, so it has no way in.
func (s *Server) readWorkload(ctx context.Context, kube client.Client, c *clusterv1.Cluster, managed managedNamespaces) workloadRead {
	if !managed.has(c.Namespace) {
		return workloadRead{skipped: "Nodes and pods show only for clusters in " + namespacesPhrase(managed) + "."}
	}
	if !meta.IsStatusConditionTrue(c.Status.Conditions, clusterv1.ClusterControlPlaneInitializedCondition) {
		return workloadRead{skipped: "The cluster's API server is not up yet."}
	}
	tctx, cancel := context.WithTimeout(ctx, healthDeadline)
	w, why, err := s.healthWorkload(tctx, kube, c, provisioner.IdentityHealth)
	cancel()
	if why != "" || err != nil {
		return workloadRead{skipped: why, connectErr: err}
	}
	var wl workloadRead
	var wg sync.WaitGroup
	read := func(into *error, f func(context.Context) error) {
		wg.Go(func() {
			rctx, cancel := context.WithTimeout(ctx, healthDeadline)
			defer cancel()
			*into = f(rctx)
		})
	}
	// From the API server's cache, which is what a page read at human pace needs.
	list := metav1.ListOptions{ResourceVersion: "0", Limit: healthListLimit}
	core := w.Kube.CoreV1()
	read(&wl.nodesErr, func(ctx context.Context) error {
		l, err := core.Nodes().List(ctx, list)
		if err == nil {
			wl.nodes = l.Items
		}
		return err //nolint:wrapcheck // problem() reads it, and says it as the API server did
	})
	var leasesErr error
	read(&leasesErr, func(ctx context.Context) error {
		l, err := w.Kube.CoordinationV1().Leases(corev1.NamespaceNodeLease).List(ctx, list)
		if err == nil {
			wl.leases = leaseSkews(l.Items)
		}
		return err //nolint:wrapcheck // the lease is an extra: a failure shows no skew and nothing else
	})
	read(&wl.podsErr, func(ctx context.Context) error {
		l, err := core.Pods(metav1.NamespaceAll).List(ctx, list)
		if err == nil {
			wl.pods, wl.podsTruncated = l.Items, l.Continue != ""
		}
		return err //nolint:wrapcheck // as above
	})
	var metricsErr error
	read(&metricsErr, func(ctx context.Context) error {
		if w.NodeMetrics == nil {
			return nil
		}
		body, err := w.NodeMetrics(ctx)
		if err == nil {
			wl.memoryUsed = nodeMemoryUsed(body)
		}
		return err
	})
	read(&wl.claimsErr, func(ctx context.Context) error {
		l, err := core.PersistentVolumeClaims(metav1.NamespaceAll).List(ctx, list)
		if err == nil {
			wl.claims = l.Items
		}
		return err //nolint:wrapcheck // as above
	})
	read(&wl.eventsErr, func(ctx context.Context) error {
		warnings := list
		warnings.FieldSelector = "type=" + corev1.EventTypeWarning
		l, err := core.Events(metav1.NamespaceAll).List(ctx, warnings)
		if err == nil {
			wl.events = l.Items
		}
		return err //nolint:wrapcheck // as above
	})
	s.readExtras(read, kube, c, w, &wl)
	wg.Wait()
	s.readTalosClocks(ctx, kube, c, &wl)
	return wl
}

type nodeMetricsList struct {
	Items []nodeMetrics `json:"items"`
}

type nodeMetrics struct {
	Metadata nodeMetricsName  `json:"metadata"`
	Usage    nodeMetricsUsage `json:"usage"`
}

type nodeMetricsName struct {
	Name string `json:"name"`
}

type nodeMetricsUsage struct {
	Memory string `json:"memory"`
}

// nodeMemoryUsed reads metrics.k8s.io's node list, by node name. What does not parse is left out.
func nodeMemoryUsed(body []byte) map[string]int64 {
	var list nodeMetricsList
	used := map[string]int64{}
	if json.Unmarshal(body, &list) != nil {
		return used
	}
	for _, item := range list.Items {
		if q, err := resource.ParseQuantity(item.Usage.Memory); err == nil {
			used[item.Metadata.Name] = q.Value()
		}
	}
	return used
}

// readExtras starts the reads that depend on what the cluster has switched on: backups, alerts and
// the API server's own readiness checks.
func (s *Server) readExtras(read func(*error, func(context.Context) error), kube client.Client, c *clusterv1.Cluster, w *Workload, wl *workloadRead) {
	if backupsOf(c).Enabled {
		var veleroErr error
		read(&veleroErr, func(ctx context.Context) error {
			bw, _, err := s.reach(ctx, kube, c, provisioner.IdentityBackups)
			if err != nil || bw == nil {
				return err
			}
			wl.veleroSchedule, wl.veleroBackups, err = readBackupRuns(ctx, bw.Dynamic)
			wl.velero = err == nil
			return err
		})
	}
	if monitored(c) {
		wl.monitored = true
		read(&wl.alertsErr, func(ctx context.Context) error {
			var err error
			wl.alerts, err = s.workloadAlerts(ctx, kube, c)
			return err
		})
	}
	if w.Readyz != nil {
		var readyzErr error
		read(&readyzErr, func(ctx context.Context) error {
			var err error
			wl.readyz, err = w.Readyz(ctx)
			return err
		})
	}
}

// changeChecks are the readiness checks that fail for a moment while etcd's members or the API servers change.
var changeChecks = map[string]bool{"etcd": true, "etcd-readiness": true, "shutdown": true}

// etcdWasWell reports whether etcd is healthy by the control plane's own condition, or was until a moment ago.
func etcdWasWell(conds []conditionView, now time.Time) bool {
	for i := range conds {
		if strings.HasPrefix(conds[i].Type, "EtcdCluster") {
			return conds[i].Status == string(metav1.ConditionTrue) || now.Sub(conds[i].Since) < settling
		}
	}
	return false
}

// readinessAttention lists the API server's failing readiness checks, such as etcd's.
func readinessAttention(wl *workloadRead, controlPlane []conditionView, now time.Time, a *attention) {
	_, changing := controlPlaneChange(controlPlane)
	passing := changing || etcdWasWell(controlPlane, now)
	for line := range strings.Lines(wl.readyz) {
		check, ok := strings.CutPrefix(strings.TrimSpace(line), "[-]")
		if !ok {
			continue
		}
		name, _, _ := strings.Cut(check, " ")
		severity := severityError
		if passing && changeChecks[name] {
			severity = severityProgress
		}
		a.add(severity, sectionControlPlane, "API server check "+name+" failing", strings.TrimSpace(check), time.Time{})
	}
}

const crashLoop = "CrashLoopBackOff"

// failingWaits are why a container waits that keep it from ever running as it is.
var failingWaits = map[string]bool{
	crashLoop: true, "ImagePullBackOff": true, "ErrImagePull": true, "InvalidImageName": true,
	"CreateContainerConfigError": true, "CreateContainerError": true, "RunContainerError": true,
}

// kubeletStarting is the wait a kubelet reports until its first read of the API server's services.
const kubeletStarting = "services have not yet been read at least once"

// startupGrace is how long a pod may take to pull its images and start before it is a problem.
const startupGrace = 5 * time.Minute

// oomKilled is the reason a container stopped for running out of memory.
const oomKilled = "OOMKilled"

// podsSection lists the pods that are not well, worst first.
func podsSection(wl *workloadRead, now time.Time, a *attention) section[podView] {
	s := section[podView]{Items: []podView{}, Truncated: wl.podsTruncated}
	if wl.podsErr != nil && !wl.unreachable() {
		s.Error = problem(wl.podsErr)
	}
	for i := range wl.pods {
		if v, ok := podProblem(&wl.pods[i], now); ok {
			s.Items = append(s.Items, v)
		}
	}
	slices.SortFunc(s.Items, func(x, y podView) int {
		return cmp.Or(cmp.Compare(severityRank(x.Severity), severityRank(y.Severity)), strings.Compare(x.Namespace, y.Namespace), strings.Compare(x.Name, y.Name))
	})
	listed := 0
	for i := range s.Items {
		v := &s.Items[i]
		// A pod that failed long ago and stayed is a leftover, listed below but no news.
		if !v.Since.IsZero() && now.Sub(v.Since) > eventWindow && v.Severity != severityError {
			continue
		}
		if listed == podsNeedingAttention {
			a.add(v.Severity, sectionPods, "More pods with problems", "", time.Time{})
			break
		}
		what := "Pod " + v.Namespace + "/" + v.Name + ": " + v.Reason
		if v.Reason == "Starting" {
			what = "Pod " + v.Namespace + "/" + v.Name + " starting"
		}
		if v.Restarts > 0 {
			what += fmt.Sprintf(", %d restarts", v.Restarts)
		}
		*a = append(*a, attentionView{
			Severity: v.Severity, Section: sectionPods, What: what, Message: v.Message, Since: v.Since,
			Pod: &podRef{Namespace: v.Namespace, Name: v.Name, Node: v.Node},
		})
		listed++
	}
	return s
}

// podProblem says what is wrong with a pod, if anything.
func podProblem(p *corev1.Pod, now time.Time) (podView, bool) {
	v := podView{Namespace: p.Namespace, Name: p.Name, Node: p.Spec.NodeName, Since: p.CreationTimestamp.Time}
	statuses := slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses)
	unwell := ""
	for i := range statuses {
		cs := &statuses[i]
		v.Restarts += cs.RestartCount
		if unwell == "" && containerProblem(cs, &v, now) {
			unwell = cs.Name
		}
	}
	// A pod that was well until a moment ago often comes back by itself, such as after the API server was away.
	if ready := podCondition(p, corev1.PodReady); v.Reason == crashLoop && ready != nil &&
		ready.Status != corev1.ConditionTrue && now.Sub(ready.LastTransitionTime.Time) < settling {
		v.Severity = severityProgress
	}
	if unwell == "" && !phaseProblem(p, statuses, &v, now) {
		if !starting(p, now) {
			return podView{}, false
		}
		// phaseProblem may have filled in a warning it then withheld.
		v.Severity, v.Reason, v.Message = severityProgress, "Starting", ""
	}
	// Only a container that has run has a log, so one still waiting for its image or a node offers none.
	ran := map[string]bool{}
	for i := range statuses {
		cs := &statuses[i]
		ran[cs.Name] = cs.State.Running != nil || cs.State.Terminated != nil || cs.LastTerminationState.Terminated != nil
	}
	v.Containers = []string{}
	if ran[unwell] {
		v.Containers = append(v.Containers, unwell)
	}
	for _, containers := range [][]corev1.Container{p.Spec.InitContainers, p.Spec.Containers} {
		for i := range containers {
			if name := containers[i].Name; name != unwell && ran[name] {
				v.Containers = append(v.Containers, name)
			}
		}
	}
	return v, true
}

// starting tells a pod that is not ready yet and still has its startup grace. A Job's pod runs to
// completion and often has no readiness, so it never counts.
func starting(p *corev1.Pod, now time.Time) bool {
	if !p.DeletionTimestamp.IsZero() || now.Sub(p.CreationTimestamp.Time) >= startupGrace {
		return false
	}
	if owner := metav1.GetControllerOf(p); owner != nil && owner.Kind == "Job" {
		return false
	}
	switch p.Status.Phase {
	case corev1.PodPending:
		return true
	case corev1.PodRunning:
		ready := podCondition(p, corev1.PodReady)
		return ready != nil && ready.Status != corev1.ConditionTrue
	case corev1.PodSucceeded, corev1.PodFailed, corev1.PodUnknown:
		return false
	}
	return false
}

// containerProblem fills in what keeps a container from running, or what stopped it lately.
func containerProblem(cs *corev1.ContainerStatus, v *podView, now time.Time) bool {
	last := cs.LastTerminationState.Terminated
	if w := cs.State.Waiting; w != nil && failingWaits[w.Reason] && !strings.Contains(w.Message, kubeletStarting) {
		v.Severity, v.Reason, v.Message = severityError, w.Reason, w.Message
		if last != nil {
			v.Since = last.FinishedAt.Time
			stopped := fmt.Sprintf("It last stopped with exit code %d (%s).", last.ExitCode, last.Reason)
			if last.Reason == oomKilled {
				stopped = "It last ran out of memory (OOMKilled)."
			}
			v.Message = strings.TrimSpace(stopped + " " + w.Message)
		}
		return true
	}
	for _, t := range []*corev1.ContainerStateTerminated{cs.State.Terminated, last} {
		if t != nil && t.Reason == oomKilled && now.Sub(t.FinishedAt.Time) < eventWindow {
			v.Severity, v.Reason, v.Since = severityWarning, oomKilled, t.FinishedAt.Time
			v.Message = "Container " + cs.Name + " ran out of memory."
			return true
		}
	}
	return false
}

// phaseProblem fills in what is wrong with a pod by its phase, once it has had time to start.
func phaseProblem(p *corev1.Pod, statuses []corev1.ContainerStatus, v *podView, now time.Time) bool {
	switch p.Status.Phase {
	case corev1.PodPending:
		if sched := podCondition(p, corev1.PodScheduled); sched != nil && sched.Status == corev1.ConditionFalse {
			v.Severity, v.Reason, v.Message, v.Since = severityWarning, cmp.Or(sched.Reason, "Unschedulable"), sched.Message, sched.LastTransitionTime.Time
			return now.Sub(v.Since) >= settling
		}
		v.Severity, v.Reason = severityWarning, "Pending"
		for i := range statuses {
			if w := statuses[i].State.Waiting; w != nil {
				v.Reason, v.Message = w.Reason, w.Message
				break
			}
		}
		return now.Sub(v.Since) >= startupGrace
	case corev1.PodFailed:
		return failedProblem(p, statuses, v)
	case corev1.PodRunning:
		ready := podCondition(p, corev1.PodReady)
		// A pod inside its startup grace is still starting, however long its readiness has been false.
		young := now.Sub(p.CreationTimestamp.Time) < startupGrace
		if ready == nil || ready.Status == corev1.ConditionTrue || young || now.Sub(ready.LastTransitionTime.Time) < settling {
			return false
		}
		v.Severity, v.Reason, v.Since = severityWarning, "NotReady", ready.LastTransitionTime.Time
		v.Message = cmp.Or(ready.Message, "Its containers are not ready.")
		return true
	case corev1.PodUnknown:
		v.Severity, v.Reason, v.Message = severityWarning, "Unknown", "Its node does not report."
		return true
	case corev1.PodSucceeded:
		return false
	}
	return false
}

// failedProblem fills in a failed pod. A pod the kubelet turned away to admit a critical one, a
// critical pod it turned away when it found nothing to preempt, or a pod deleted that exited with an
// error on its way out is replaced by its controller, so it is no news.
func failedProblem(p *corev1.Pod, statuses []corev1.ContainerStatus, v *podView) bool {
	replaced := p.Status.Reason == "Preempting" || p.Status.Reason == "UnexpectedAdmissionError" || !p.DeletionTimestamp.IsZero()
	if replaced && metav1.GetControllerOf(p) != nil {
		return false
	}
	v.Severity, v.Reason, v.Message = severityWarning, cmp.Or(p.Status.Reason, stateFailed), p.Status.Message
	for i := range statuses {
		if t := statuses[i].State.Terminated; t != nil && t.FinishedAt.After(v.Since) {
			v.Since = t.FinishedAt.Time
		}
	}
	return true
}

func podCondition(p *corev1.Pod, kind corev1.PodConditionType) *corev1.PodCondition {
	for i := range p.Status.Conditions {
		if p.Status.Conditions[i].Type == kind {
			return &p.Status.Conditions[i]
		}
	}
	return nil
}

// volumesSection lists the volume claims still waiting for a volume.
func volumesSection(wl *workloadRead, now time.Time, a *attention) section[volumeView] {
	s := section[volumeView]{Items: []volumeView{}}
	if wl.claimsErr != nil && !wl.unreachable() {
		s.Error = problem(wl.claimsErr)
	}
	for i := range wl.claims {
		pvc := &wl.claims[i]
		for _, c := range pvc.Status.Conditions {
			if (c.Type == corev1.PersistentVolumeClaimControllerResizeError || c.Type == corev1.PersistentVolumeClaimNodeResizeError) && c.Status == corev1.ConditionTrue {
				a.add(severityWarning, sectionVolumes, "Volume claim "+pvc.Namespace+"/"+pvc.Name+" resize failed", c.Message, c.LastTransitionTime.Time)
			}
		}
		since := pvc.CreationTimestamp.Time
		if pvc.Status.Phase != corev1.ClaimPending || now.Sub(since) < settling {
			continue
		}
		v := volumeView{Namespace: pvc.Namespace, Name: pvc.Name, Since: since}
		if pvc.Spec.StorageClassName != nil {
			v.StorageClass = *pvc.Spec.StorageClassName
		}
		failed := &corev1.EventList{}
		for j := range wl.events {
			if wl.events[j].Namespace == pvc.Namespace {
				failed.Items = append(failed.Items, wl.events[j])
			}
		}
		a.add(severityWarning, sectionVolumes, "Volume claim "+v.Namespace+"/"+v.Name+" waiting for a volume", provisioner.ProvisioningFailure(failed, pvc), since)
		s.Items = append(s.Items, v)
	}
	return s
}

// The last lines of a container's log shown, and the most of it read.
const (
	podLogLines = 60
	podLogBytes = 256 << 10
	// podLogsDeadline covers the two reads behind a log: the pod, then its container's log.
	podLogsDeadline = 2 * healthDeadline
)

type podLogView struct {
	Container string `json:"container"`
	// Previous tells the lines are from the container's last run, which has stopped, as a
	// crash-looping one has no running one of its own.
	Previous bool     `json:"previous"`
	Lines    []string `json:"lines"`
	// More tells that a search found lines before these.
	More bool `json:"more,omitempty"`
	// Searched is how many lines a search that found none read.
	Searched *int `json:"searched,omitempty"`
}

// podLogs hands out the last lines of a pod's container's log. Logs carry secrets often enough,
// so this needs what the admin kubeconfig does, Sys.Modify on the cluster's pool, and is read with
// an identity that reads logs and nothing else. Every read is logged with who made it.
func (s *Server) podLogs(w http.ResponseWriter, r *http.Request, u user) {
	c, _, ok := s.cluster(w, r, u, privKubeconfig)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), podLogsDeadline)
	defer cancel()
	health, why, err := s.healthWorkload(ctx, u.kube, c, provisioner.IdentityHealth)
	if why == "" && err == nil {
		var logs *Workload
		if logs, why, err = s.healthWorkload(ctx, u.kube, c, provisioner.IdentityLogs); why == "" && err == nil {
			s.servePodLogs(ctx, w, r, u, c, health, logs)
			return
		}
	}
	if why != "" {
		writeError(w, http.StatusConflict, why)
		return
	}
	s.Log.ErrorContext(r.Context(), "reaching a cluster for pod logs", "cluster", c.Namespace+"/"+c.Name, "error", err)
	writeError(w, http.StatusBadGateway, "the cluster did not answer")
}

func (s *Server) servePodLogs(ctx context.Context, w http.ResponseWriter, r *http.Request, u user, c *clusterv1.Cluster, health, logs *Workload) {
	ns, name, container := r.PathValue("podNamespace"), r.PathValue("pod"), r.URL.Query().Get("container")
	q, err := logSearchOf(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	pod, err := health.Kube.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		writeError(w, http.StatusNotFound, "no such pod")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "the cluster did not answer: "+problem(err))
		return
	}
	if container == "" {
		var names []string
		containers := slices.Concat(pod.Spec.InitContainers, pod.Spec.Containers)
		for i := range containers {
			names = append(names, containers[i].Name)
		}
		if len(names) != 1 {
			writeError(w, http.StatusBadRequest, "name a container: "+strings.Join(names, ", "))
			return
		}
		container = names[0]
	}
	statuses := slices.Concat(pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses)
	i := slices.IndexFunc(statuses, func(cs corev1.ContainerStatus) bool { return cs.Name == container })
	if i < 0 {
		writeError(w, http.StatusNotFound, fmt.Sprintf("container %q of pod %s/%s has not run yet", container, ns, name))
		return
	}
	cs := statuses[i]
	previous := cs.State.Running == nil && (cs.State.Terminated != nil || cs.LastTerminationState.Terminated != nil)
	// First without Previous: the kubelet hands out the newest run, the running one or else the
	// last to stop, and keeps that run. Previous names the run before by the status the kubelet last
	// wrote, which lags behind its removal of all but the newest exited container, so a crash-looping
	// container's read would fail with "unable to retrieve container logs" now and then.
	found, err := readPodLog(ctx, logs, ns, name, container, false, q)
	if err != nil {
		writeError(w, http.StatusBadGateway, "the log could not be read: "+problem(err))
		return
	}
	// A restart the kubelet has just begun makes the newest run one that has written nothing yet,
	// so the run before it, the one that stopped, tells why.
	if len(found.Lines) == 0 && cs.RestartCount > 0 {
		if before, err := readPodLog(ctx, logs, ns, name, container, true, q); err == nil && len(before.Lines) > 0 {
			found, previous = before, true
		}
	}
	s.Log.InfoContext(ctx, "read pod logs", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name, "pod", ns+"/"+name, "container", container)
	writeJSON(w, http.StatusOK, podLogView{Container: container, Previous: previous, Lines: found.Lines, More: found.More, Searched: found.Searched})
}

// readPodLog reads the last lines of one run of a container's log: the newest, or the one before it.
// A search reads the whole run for them.
func readPodLog(ctx context.Context, logs *Workload, ns, name, container string, previous bool, q logSearch) (veleroLogView, error) {
	if lines, ok := logs.planted[ns+"/"+name]; ok {
		if q.asked() {
			return q.lines(strings.NewReader(strings.Join(lines, "\n")), podLogLines)
		}
		return veleroLogView{Lines: lines}, nil
	}
	options := &corev1.PodLogOptions{Container: container, Previous: previous}
	switch {
	case !q.asked():
		options.TailLines, options.LimitBytes = new(int64(podLogLines)), new(int64(podLogBytes))
	case !q.since.IsZero():
		options.SinceTime = &metav1.Time{Time: q.since}
	}
	stream, err := logs.Kube.CoreV1().Pods(ns).GetLogs(name, options).Stream(ctx)
	if err != nil {
		return veleroLogView{}, fmt.Errorf("the log: %w", err)
	}
	defer func() { _ = stream.Close() }()
	var found veleroLogView
	if q.asked() {
		found, err = q.lines(stream, podLogLines)
	} else {
		found.Lines, err = readLines(io.LimitReader(stream, podLogBytes))
	}
	if errors.Is(err, context.Canceled) {
		err = nil
	}
	return found, err
}

// readLines reads a log's lines, the last podLogLines of them, however long each is.
func readLines(r io.Reader) ([]string, error) {
	lines := []string{}
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 0, bufio.MaxScanTokenSize), podLogBytes)
	for scan.Scan() {
		lines = append(lines, scan.Text())
	}
	if len(lines) > podLogLines {
		lines = lines[len(lines)-podLogLines:]
	}
	if err := scan.Err(); err != nil {
		return lines, fmt.Errorf("the log: %w", err)
	}
	return lines, nil
}
