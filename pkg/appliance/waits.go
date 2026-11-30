package appliance

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

// waitsTimeout bounds the look at the management cluster after a failed run, which may find its
// API server down.
const waitsTimeout = 30 * time.Second

// maxWaits is how many pods a failed run's log names, so that a cluster that does not start at all
// does not bury the run's own lines.
const maxWaits = 10

// maxWaitMessage is the most of a pod's message a line carries. Image pull errors run long.
const maxWaitMessage = 300

// logTail is how many of a failed container's last log lines the run's log carries, and logBytes
// the most read to find them.
const (
	logTail  = 20
	logBytes = 64 << 10
)

// explainWaits adds to the job's log what keeps the management cluster's pods from running, after a
// run that failed. Helm, waiting for a release, says only that its time ran out. The admin
// kubeconfig is in the state once the cluster exists, also after a failed run, and stays in memory.
// It returns the last line of the first failed container's log, which is the reason a hook gave
// for failing, or "" where there is none.
func (a *Appliance) explainWaits(ctx context.Context, j *Job, env []string) string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), waitsTimeout)
	defer cancel()
	admin, err := a.output(ctx, env, "kubeconfig")
	if err != nil {
		return ""
	}
	cfg, err := clientcmd.RESTConfigFromKubeConfig([]byte(admin))
	if err != nil {
		return ""
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return ""
	}
	waits, reason := waitingPods(ctx, kube)
	if len(waits) == 0 {
		return ""
	}
	j.Add("What the management cluster's pods wait for:")
	for _, w := range waits {
		j.Add(w)
	}
	return reason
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
		statuses := slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses)
		for j := range statuses {
			c := &statuses[j]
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
