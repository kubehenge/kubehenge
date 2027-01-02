package provisioner

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	psapi "k8s.io/pod-security-admission/api"
	"k8s.io/pod-security-admission/policy"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

const (
	refusedPodsLimit  = 500
	podCheckListLimit = 5000
	podCheckPage      = 250
	podCheckTimeout   = 3 * time.Second
	warnedPods        = 10
)

type PodSecurityCheck struct {
	Checked   int          `json:"checked"`
	Truncated bool         `json:"truncated"`
	Unread    bool         `json:"-"`
	Refused   []RefusedPod `json:"refused"`
	Skipped   string       `json:"skipped,omitempty"`
}

type RefusedPod struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Reasons   string `json:"reasons"`
}

func CheckPods(ctx context.Context, kube kubernetes.Interface, level psapi.Level, exempt []string) (PodSecurityCheck, error) {
	out := PodSecurityCheck{Refused: []RefusedPod{}}
	labelled, err := kube.CoreV1().Namespaces().List(ctx, metav1.ListOptions{LabelSelector: psapi.EnforceLevelLabel})
	if err != nil {
		return out, err //nolint:wrapcheck // the interface says it as the API server did
	}
	exempt = slices.Clone(exempt)
	for i := range labelled.Items {
		exempt = append(exempt, labelled.Items[i].Name)
	}
	// No resourceVersion: at "0" the API server ignores the limit and sends every pod at once.
	page := metav1.ListOptions{Limit: podCheckPage}
	read := 0
reading:
	for {
		pods, err := kube.CoreV1().Pods(metav1.NamespaceAll).List(ctx, page)
		switch {
		case err != nil && page.Continue == "":
			return out, err //nolint:wrapcheck // the interface says it as the API server did
		case err != nil:
			ctrl.LoggerFrom(ctx).Info("the rest of the running pods were not read", "why", err.Error())
			break reading
		}
		judged, err := judgePods(pods.Items, level, exempt)
		if err != nil {
			return out, err
		}
		keep := min(len(judged.Refused), refusedPodsLimit-len(out.Refused))
		out.Checked += judged.Checked
		out.Refused = append(out.Refused, judged.Refused[:keep]...)
		out.Truncated = out.Truncated || judged.Truncated || keep < len(judged.Refused)
		read += len(pods.Items)
		page.Continue = pods.Continue
		if page.Continue == "" {
			return out, nil
		}
		if read >= podCheckListLimit {
			break
		}
	}
	out.Truncated, out.Unread = true, true
	return out, nil
}

func judgePods(pods []corev1.Pod, level psapi.Level, exempt []string) (PodSecurityCheck, error) {
	evaluator, err := policy.NewEvaluator(policy.DefaultChecks(), nil)
	if err != nil {
		return PodSecurityCheck{}, fmt.Errorf("setting up the Pod Security checks: %w", err)
	}
	at := psapi.LevelVersion{Level: level, Version: psapi.LatestVersion()}
	out := PodSecurityCheck{Refused: []RefusedPod{}}
	for i := range pods {
		p := &pods[i]
		if slices.Contains(exempt, p.Namespace) || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		out.Checked++
		result := policy.AggregateCheckResults(evaluator.EvaluatePod(at, &p.ObjectMeta, &p.Spec))
		if result.Allowed {
			continue
		}
		if len(out.Refused) == refusedPodsLimit {
			out.Truncated = true
			continue
		}
		out.Refused = append(out.Refused, RefusedPod{Namespace: p.Namespace, Name: p.Name, Reasons: result.ForbiddenReason()})
	}
	return out, nil
}

func enforcedLevel(c *clusterv1.Cluster) psapi.Level {
	if cis, _, _ := optionalVariable[bool](c, cisVariable); cis {
		return psapi.LevelRestricted
	}
	p, _, _ := optionalVariable[PodSecurity](c, podSecurityVariable)
	return psapi.Level(cmp.Or(p.Admission, string(psapi.LevelPrivileged)))
}

func Tightens(old, c *clusterv1.Cluster) (psapi.Level, bool) {
	level := enforcedLevel(c)
	return level, psapi.CompareLevels(level, enforcedLevel(old)) > 0
}

func (c *PodSecurityCheck) Summary() string {
	n := len(c.Refused)
	names := make([]string, 0, warnedPods)
	for _, p := range c.Refused[:min(n, warnedPods)] {
		names = append(names, p.Namespace+"/"+p.Name)
	}
	count, more := strconv.Itoa(n), ""
	if c.Truncated {
		count += " or more"
	}
	if n > warnedPods {
		more = fmt.Sprintf(" and %d more", n-warnedPods)
	}
	if c.Unread {
		more += "; the rest were not checked"
	}
	return fmt.Sprintf("Pods: %s would be refused: %s%s", count, strings.Join(names, ", "), more)
}

func (h *Hooks) tighteningWarnings(ctx context.Context, old, c *clusterv1.Cluster) admission.Warnings {
	if old == nil {
		return nil
	}
	level, tightens := Tightens(old, c)
	if !tightens {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, podCheckTimeout)
	defer cancel()
	kube, err := healthClient(ctx, h.Reader, c, h.now(), podCheckTimeout, "kubehenge-admission")
	var check PodSecurityCheck
	if err == nil {
		check, err = CheckPods(ctx, kube, level, append(h.PodSecurityExempt.all(), metav1.NamespaceSystem))
	}
	if err != nil {
		ctrl.LoggerFrom(ctx).Info("the running pods were not checked against the new Pod Security level", "why", err.Error())
		return admission.Warnings{"Running pods were not checked"}
	}
	if len(check.Refused) == 0 {
		if check.Unread {
			return admission.Warnings{fmt.Sprintf("Running pods were not checked in full: none of the %d checked would be refused", check.Checked)}
		}
		return nil
	}
	return admission.Warnings{check.Summary()}
}
