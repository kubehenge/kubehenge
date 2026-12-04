package appliance

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// waitsTimeout bounds the look at the management cluster after a failed run, which may find its
// API server down.
const waitsTimeout = 30 * time.Second

// explainTimeout bounds the whole look after a failed run, and requestTimeout each request of it, so
// that an API server that is down costs seconds.
const (
	explainTimeout = 20 * time.Second
	requestTimeout = 5 * time.Second
)

// maxWaits is how many pods a failed run's log names, so that a cluster that does not start at all
// does not bury the run's own lines.
const maxWaits = 10

// maxWaitMessage is the most of a pod's message a line carries. Image pull errors run long.
const maxWaitMessage = 300

// logTail is how many of a failed container's last log lines the run's log carries, and logBytes
// the most read to find them.
const (
	logTail  = 50
	logBytes = 64 << 10
)

// explainWaits adds to the job's log why a run failed, after it did: what keeps the management
// cluster's pods from running, the logs of its hook Jobs, the Cluster API providers that are not
// ready, and the latest warnings. Helm, waiting for a release, says only that its time ran out. The
// admin kubeconfig is in the state once the cluster exists, also after a failed run, and stays in
// memory. It returns the reason a hook gave for failing, which names what it still waited for, or ""
// where there is none. It reads and changes nothing.
func (a *Appliance) explainWaits(ctx context.Context, j *Job, env []string) string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), explainTimeout)
	defer cancel()
	const unanswered = "The management cluster's API does not answer, so the log has no more detail."
	admin, err := a.output(ctx, env, "kubeconfig")
	if err != nil {
		j.Add(unanswered)
		return ""
	}
	cfg, err := clientcmd.RESTConfigFromKubeConfig([]byte(admin))
	if err != nil {
		j.Add(unanswered)
		return ""
	}
	cfg.Timeout = requestTimeout
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		j.Add(unanswered)
		return ""
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		j.Add(unanswered)
		return ""
	}
	if _, err = kube.Discovery().ServerVersion(); err != nil {
		j.Add(unanswered)
		return ""
	}
	lines, reason := whyFailed(ctx, kube, dynamicProviders(dyn))
	for _, l := range lines {
		j.Add(l)
	}
	return reason
}

// ExplainFailure is the lines explainWaits adds to a failed run's log, read from the management
// cluster now. A management bundle carries them.
func ExplainFailure(ctx context.Context, kube kubernetes.Interface, c client.Client) []string {
	ctx, cancel := context.WithTimeout(ctx, explainTimeout)
	defer cancel()
	lines, _ := whyFailed(ctx, kube, func(ctx context.Context, kind, _ string) ([]unstructured.Unstructured, error) {
		list := &unstructured.UnstructuredList{}
		list.SetGroupVersionKind(schema.GroupVersionKind{Group: operatorGroup, Version: operatorVersion, Kind: kind + "List"})
		if err := c.List(ctx, list); err != nil {
			return nil, err //nolint:wrapcheck // the caller skips a kind it cannot list
		}
		return list.Items, nil
	})
	return lines
}

// providerLister lists the provider objects of one kind in every namespace.
type providerLister func(ctx context.Context, kind, resource string) ([]unstructured.Unstructured, error)

func dynamicProviders(dyn dynamic.Interface) providerLister {
	return func(ctx context.Context, _, resource string) ([]unstructured.Unstructured, error) {
		gvr := schema.GroupVersionResource{Group: operatorGroup, Version: operatorVersion, Resource: resource}
		list, err := dyn.Resource(gvr).Namespace("").List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err //nolint:wrapcheck // the caller skips a kind it cannot list
		}
		return list.Items, nil
	}
}

// whyFailed is the lines of the why section, and the reason: the last log line of the first
// hook Job that failed, and the first provider that is not ready.
func whyFailed(ctx context.Context, kube kubernetes.Interface, providerList providerLister) ([]string, string) {
	var out []string
	waits, _ := waitingPods(ctx, kube)
	if len(waits) > 0 {
		out = append(out, "What the management cluster's pods wait for:")
		out = append(out, waits...)
	}
	jobs, jobReason, jobSpaces := hookJobs(ctx, kube)
	if len(jobs) > 0 {
		out = append(out, "The hook Jobs:")
		out = append(out, jobs...)
	}
	providers, providerReason, providerSpaces := providersNotReady(ctx, providerList)
	if len(providers) > 0 {
		out = append(out, "The providers that are not ready:")
		out = append(out, providers...)
	}
	if events := latestWarnings(ctx, kube, slices.Concat(jobSpaces, providerSpaces)); len(events) > 0 {
		out = append(out, "The latest warnings:")
		out = append(out, events...)
	}
	return out, strings.TrimSpace(jobReason + " " + providerReason)
}

// hookJobs says, for each Job that failed or still runs, the end of the log of its latest pod. The
// reason is the last line of the first failed Job's log. The namespaces are those of the Jobs.
func hookJobs(ctx context.Context, kube kubernetes.Interface) ([]string, string, []string) {
	jobs, err := kube.BatchV1().Jobs("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, "", nil
	}
	var out, spaces []string
	var reason string
	for i := range jobs.Items {
		job := &jobs.Items[i]
		state := jobState(job)
		if state == "" {
			continue
		}
		if len(spaces) == maxWaits {
			out = append(out, "and more")
			break
		}
		spaces = append(spaces, job.Namespace)
		out = append(out, "Job "+job.Namespace+"/"+job.Name+" "+state)
		pods, err := kube.CoreV1().Pods(job.Namespace).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + job.Name})
		if err != nil || len(pods.Items) == 0 {
			continue
		}
		latest := slices.MaxFunc(pods.Items, func(x, y corev1.Pod) int { return x.CreationTimestamp.Compare(y.CreationTimestamp.Time) })
		containers := slices.Concat(latest.Spec.InitContainers, latest.Spec.Containers)
		for k := range containers {
			name := containers[k].Name
			lines := containerLog(ctx, kube, &latest, name)
			for _, l := range lines {
				out = append(out, "  "+name+": "+l)
			}
			if reason == "" && state == "failed" && len(lines) > 0 {
				reason = strings.TrimPrefix(lines[len(lines)-1], "Error: ")
			}
		}
	}
	return out, reason, spaces
}

// jobState is "failed" or "runs" for a Job that has, and "" for one that is done or not started.
func jobState(job *batchv1.Job) string {
	for _, c := range job.Status.Conditions {
		if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
			return "failed"
		}
	}
	if job.Status.Active > 0 {
		return "runs"
	}
	return ""
}

// The Cluster API operator's group and version.
const (
	operatorGroup   = "operator.cluster.x-k8s.io"
	operatorVersion = "v1alpha2"
)

// providerKinds are the Cluster API operator's provider objects.
var providerKinds = []struct{ kind, resource string }{
	{"CoreProvider", "coreproviders"},
	{"BootstrapProvider", "bootstrapproviders"},
	{"ControlPlaneProvider", "controlplaneproviders"},
	{"InfrastructureProvider", "infrastructureproviders"},
	{"IPAMProvider", "ipamproviders"},
	{"AddonProvider", "addonproviders"},
}

// providersNotReady says, for each provider object that is not Ready, its name, version and the
// messages of its conditions that are not true. The reason is the first provider's line.
func providersNotReady(ctx context.Context, list providerLister) ([]string, string, []string) {
	var out, spaces []string
	var reason string
	for _, k := range providerKinds {
		items, err := list(ctx, k.kind, k.resource)
		if err != nil {
			continue
		}
		for i := range items {
			p := &items[i]
			say, ready := providerSay(p)
			if ready {
				continue
			}
			if len(out) == maxWaits {
				return append(out, "and more"), reason, spaces
			}
			line := k.kind + " " + p.GetNamespace() + "/" + p.GetName() + say
			out = append(out, line)
			spaces = append(spaces, p.GetNamespace())
			if reason == "" {
				reason = line
			}
		}
	}
	return out, reason, spaces
}

// providerSay is the version and the conditions that are not true of a provider object, and whether
// it is Ready.
func providerSay(p *unstructured.Unstructured) (string, bool) {
	version, _, _ := unstructured.NestedString(p.Object, "spec", "version")
	conditions, _, _ := unstructured.NestedSlice(p.Object, "status", "conditions")
	var say []string
	ready := false
	for _, c := range conditions {
		m, ok := c.(map[string]any)
		if !ok {
			continue
		}
		typ, _, _ := unstructured.NestedString(m, "type")
		status, _, _ := unstructured.NestedString(m, "status")
		message, _, _ := unstructured.NestedString(m, "message")
		if typ == "Ready" && status == "True" {
			ready = true
		}
		if status == "True" {
			continue
		}
		s := typ + " is " + status
		if message != "" {
			s += " (" + short(message) + ")"
		}
		say = append(say, s)
	}
	return " " + version + ": " + strings.Join(say, "; "), ready
}

// latestWarnings is the last Warning events of the namespaces, oldest first.
func latestWarnings(ctx context.Context, kube kubernetes.Interface, spaces []string) []string {
	var events []corev1.Event
	for _, ns := range slices.Compact(slices.Sorted(slices.Values(spaces))) {
		list, err := kube.CoreV1().Events(ns).List(ctx, metav1.ListOptions{FieldSelector: "type=Warning"})
		if err != nil {
			continue
		}
		for i := range list.Items {
			if list.Items[i].Type == corev1.EventTypeWarning {
				events = append(events, list.Items[i])
			}
		}
	}
	slices.SortStableFunc(events, func(x, y corev1.Event) int { return eventTime(&x).Compare(eventTime(&y)) })
	events = events[max(0, len(events)-maxWaits):]
	out := make([]string, 0, len(events))
	for i := range events {
		e := &events[i]
		out = append(out, fmt.Sprintf("%s/%s %s: %s", e.Namespace, e.InvolvedObject.Name, e.Reason, short(e.Message)))
	}
	return out
}

func eventTime(e *corev1.Event) time.Time {
	if !e.LastTimestamp.IsZero() {
		return e.LastTimestamp.Time
	}
	if !e.EventTime.IsZero() {
		return e.EventTime.Time
	}
	return e.CreationTimestamp.Time
}

// waitingPods says, one line per pod, why pods of the cluster do not run or are not ready, and under
// the line of a pod with a container that exited non-zero the end of that container's log. The
// reason is the last line of the first such log.
func waitingPods(ctx context.Context, kube kubernetes.Interface) ([]string, string) {
	pods, err := kube.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, ""
	}
	var out []string
	var reason string
	named := 0
	for i := range pods.Items {
		p := &pods.Items[i]
		why := podWait(p)
		if why == "" {
			continue
		}
		if named == maxWaits {
			out = append(out, "and more")
			break
		}
		named++
		out = append(out, "Pod "+p.Namespace+"/"+p.Name+" "+why)
		// A Job's pod is read with its Job.
		if _, ok := p.Labels["job-name"]; ok {
			continue
		}
		logs, last := failedLogs(ctx, kube, p)
		out = append(out, logs...)
		if reason == "" {
			reason = last
		}
	}
	return out, reason
}

// failedLogs is the lines under a pod of the end of the log of each container that exited non-zero,
// and the last line of the first.
func failedLogs(ctx context.Context, kube kubernetes.Interface, p *corev1.Pod) ([]string, string) {
	var out []string
	var reason string
	statuses := slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses)
	for i := range statuses {
		c := &statuses[i]
		if t := c.State.Terminated; t == nil || t.ExitCode == 0 {
			continue
		}
		lines := containerLog(ctx, kube, p, c.Name)
		for _, l := range lines {
			out = append(out, "  "+c.Name+": "+l)
		}
		if reason == "" && len(lines) > 0 {
			reason = strings.TrimPrefix(lines[len(lines)-1], "Error: ")
		}
	}
	return out, reason
}

// containerLog is the last lines of a container's log, each cut to the cap of a message, or none
// where the log cannot be read.
func containerLog(ctx context.Context, kube kubernetes.Interface, p *corev1.Pod, container string) []string {
	tail, limit := int64(logTail), int64(logBytes)
	stream, err := kube.CoreV1().Pods(p.Namespace).GetLogs(p.Name, &corev1.PodLogOptions{Container: container, TailLines: &tail, LimitBytes: &limit}).Stream(ctx)
	if err != nil {
		return nil
	}
	defer func() { _ = stream.Close() }()
	data, err := io.ReadAll(io.LimitReader(stream, logBytes))
	if err != nil && len(data) == 0 {
		return nil
	}
	var lines []string
	for l := range strings.Lines(string(data)) {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, short(l))
		}
	}
	return lines[max(0, len(lines)-logTail):]
}

// podWait says why a pod does not run or is not ready, or returns "" for one that is, or is done.
func podWait(p *corev1.Pod) string {
	if p.Status.Phase == corev1.PodSucceeded {
		return ""
	}
	if c := condition(p, corev1.PodScheduled); c != nil && c.Status == corev1.ConditionFalse {
		return "is not scheduled: " + short(c.Message)
	}
	statuses := slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses)
	for i := range statuses {
		cs := &statuses[i]
		if w := cs.State.Waiting; w != nil && w.Reason != "" && w.Reason != "PodInitializing" {
			if w.Message == "" {
				return fmt.Sprintf("waits: container %s is in %s", cs.Name, w.Reason)
			}
			return fmt.Sprintf("waits: container %s is in %s: %s", cs.Name, w.Reason, short(w.Message))
		}
	}
	if p.Status.Phase == corev1.PodFailed {
		return "failed: " + short(p.Status.Message)
	}
	if c := condition(p, corev1.PodReady); c != nil && c.Status == corev1.ConditionFalse {
		return "runs but is not ready"
	}
	return ""
}

func condition(p *corev1.Pod, t corev1.PodConditionType) *corev1.PodCondition {
	for i := range p.Status.Conditions {
		if p.Status.Conditions[i].Type == t {
			return &p.Status.Conditions[i]
		}
	}
	return nil
}

func short(s string) string {
	r := []rune(s)
	if len(r) <= maxWaitMessage {
		return s
	}
	return string(r[:maxWaitMessage]) + "…"
}
