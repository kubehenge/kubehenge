package provisioner

import (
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
	// refusedPodsLimit bounds the pods a check lists, podCheckListLimit those it reads, a page of
	// podCheckPage at a time.
	refusedPodsLimit  = 500
	podCheckListLimit = 5000
	podCheckPage      = 250
	// podCheckTimeout bounds admission's check, which also ends with the validation's own deadline.
	podCheckTimeout = 3 * time.Second
	// warnedPods is how many refused pods the admission warning names.
	warnedPods = 10
)

// PodSecurityCheck is what the restricted Pod Security level would refuse of the pods a cluster
// runs now.
type PodSecurityCheck struct {
	// Checked counts the pods looked at, those of exempt namespaces and finished ones left out.
	Checked int `json:"checked"`
	// Truncated says the cluster has more pods than were read, or more refused than are listed.
	Truncated bool         `json:"truncated"`
	Unread    bool         `json:"-"`
	Refused   []RefusedPod `json:"refused"`
	Skipped   string       `json:"skipped,omitempty"`
}

// RefusedPod is a pod the restricted level would refuse, and why.
type RefusedPod struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Reasons   string `json:"reasons"`
}

// CheckRestricted reads a cluster's pods and judges them by the restricted level. Namespaces with an
// enforce label of their own keep it, so theirs are left out. A read that stops short, at the time
// limit or the number of pods, returns what it judged as Unread.
func CheckRestricted(ctx context.Context, kube kubernetes.Interface, exempt []string) (PodSecurityCheck, error) {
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
		judged, err := restrictedCheck(pods.Items, exempt)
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
		if read >= podCheckListLimit || ctx.Err() != nil {
			break
		}
	}
	out.Truncated, out.Unread = true, true
	return out, nil
}

// restrictedCheck judges pods by the restricted level at the newest version, as the cluster's
// admission enforces it. Pods in the exempt namespaces and finished pods are left out.
func restrictedCheck(pods []corev1.Pod, exempt []string) (PodSecurityCheck, error) {
	evaluator, err := policy.NewEvaluator(policy.DefaultChecks(), nil)
	if err != nil {
		return PodSecurityCheck{}, fmt.Errorf("setting up the Pod Security checks: %w", err)
	}
	level := psapi.LevelVersion{Level: psapi.LevelRestricted, Version: psapi.LatestVersion()}
	out := PodSecurityCheck{Refused: []RefusedPod{}}
	for i := range pods {
		p := &pods[i]
		if slices.Contains(exempt, p.Namespace) || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		out.Checked++
		result := policy.AggregateCheckResults(evaluator.EvaluatePod(level, &p.ObjectMeta, &p.Spec))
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

// enforcesRestricted is whether Pod Security Admission enforces restricted in the cluster.
func enforcesRestricted(c *clusterv1.Cluster) bool {
	cis, _, _ := optionalVariable[bool](c, cisVariable)
	p, _, _ := optionalVariable[PodSecurity](c, podSecurityVariable)
	return cis || p.Admission == string(psapi.LevelRestricted)
}

// restrictedWarnings warns of the running pods a change to the restricted level would refuse, or
// that they could not be checked.
func (h *Hooks) restrictedWarnings(ctx context.Context, old, c *clusterv1.Cluster) admission.Warnings {
	if old == nil || !enforcesRestricted(c) || enforcesRestricted(old) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, podCheckTimeout)
	defer cancel()
	kube, err := healthClient(ctx, h.Reader, c, h.now(), podCheckTimeout, "kubehenge-admission")
	var check PodSecurityCheck
	if err == nil {
		check, err = CheckRestricted(ctx, kube, append(h.PodSecurityExempt.all(), metav1.NamespaceSystem))
	}
	if err != nil {
		ctrl.LoggerFrom(ctx).Info("the running pods were not checked against restricted", "why", err.Error())
		// The interface drops this warning by its start, where its own Pods check says it.
		return admission.Warnings{"Running pods were not checked"}
	}
	n := len(check.Refused)
	if n == 0 {
		if check.Unread {
			return admission.Warnings{fmt.Sprintf("Running pods were not checked in full: none of the %d checked would be refused", check.Checked)}
		}
		return nil
	}
	names := make([]string, 0, warnedPods)
	for _, p := range check.Refused[:min(n, warnedPods)] {
		names = append(names, p.Namespace+"/"+p.Name)
	}
	count, more := strconv.Itoa(n), ""
	if check.Truncated {
		count += " or more"
	}
	if n > warnedPods {
		more = fmt.Sprintf(" and %d more", n-warnedPods)
	}
	if check.Unread {
		more += "; the rest were not checked"
	}
	// The interface drops this warning by its start, where its own Pods check says it.
	return admission.Warnings{fmt.Sprintf("Pods: %s would be refused: %s%s", count, strings.Join(names, ", "), more)}
}
