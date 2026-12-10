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

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

// TemplateMissingCondition is true on a Cluster while a template line its machines run has no build
// in the pool. The topology patch fails until one exists, so nothing scales, upgrades or replaces a
// machine meanwhile. The reason is the state of the build: HealWaiting, HealBuilding, HealFailed or HealOff.
const TemplateMissingCondition = "TemplateMissing"

// The reasons of TemplateMissingCondition.
const (
	HealWaiting  = "Waiting"
	HealBuilding = "Building"
	HealFailed   = "Failed"
	// HealOff is the reason where the template refresh is off, so nothing builds the line.
	HealOff = "RefreshOff"
)

const (
	// healRequestBy is who the controller's own requests for a missing line name.
	healRequestBy = "the missing template check"
	// healBackoff is the wait after one failed Job before the line is asked for again. Each failure
	// in a row doubles it, up to healBackoffMax.
	healBackoff    = 15 * time.Minute
	healBackoffMax = 6 * time.Hour
	// healBackoffDoublings is how many failures in a row still double the wait.
	healBackoffDoublings = 5
)

// missingLines are the template lines the cluster's machines run that the pool has no build of, as
// request keys such as rke2-almalinux-10. A cluster that clones nothing, as a Talos one, has none.
func missingLines(c *clusterv1.Cluster, builds NodeImageBuilds) ([]string, error) {
	if !RefreshesNodes(c) {
		return nil, nil
	}
	lines, err := ClusterLines(c)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, line := range lines {
		if len(builds[templates.LineKey(line)]) > 0 {
			continue
		}
		req, ok := templates.RequestOf(line)
		if !ok {
			continue
		}
		if key := RequestLine(&req); key != "" {
			out = append(out, key)
		}
	}
	return out, nil
}

// healQueue is what the controller needs to know of the builds under way, read afresh each pass.
type healQueue struct {
	// asked are the request keys waiting for their Job.
	asked map[string]bool
	// running says a refresh Job has not finished.
	running bool
	// retryAt is when a line may be asked for again after failures. Zero is now.
	retryAt time.Time
	// failure is why the last Job failed.
	failure string
}

// readHealQueue reads the requests, the Jobs and how the last run went. It is false where the
// requests ConfigMap does not exist, which is where the refresh is off.
func (p *TemplateVersions) readHealQueue(ctx context.Context) (healQueue, *corev1.ConfigMap, error) {
	requests := &corev1.ConfigMap{}
	err := p.Reader.Get(ctx, client.ObjectKey{Namespace: p.ClassNamespace, Name: TemplateRequestsName}, requests)
	if apierrors.IsNotFound(err) {
		return healQueue{}, nil, nil
	}
	if err != nil {
		return healQueue{}, nil, fmt.Errorf("reading the template requests: %w", err)
	}
	q := healQueue{asked: map[string]bool{}}
	for key := range requests.Data {
		q.asked[key] = true
	}
	var jobs batchv1.JobList
	if err := p.Reader.List(ctx, &jobs, client.InNamespace(p.ClassNamespace), client.HasLabels{TemplateRefreshLabel}); err != nil {
		return q, nil, fmt.Errorf("listing the template refresh's Jobs: %w", err)
	}
	slices.SortFunc(jobs.Items, func(a, b batchv1.Job) int { return b.CreationTimestamp.Compare(a.CreationTimestamp.Time) })
	failures := 0
	var failedAt time.Time
	for i := range jobs.Items {
		j := &jobs.Items[i]
		if !jobFinished(j) {
			q.running = true
		}
	}
	for i := range jobs.Items {
		at, failed := jobFailedAt(&jobs.Items[i])
		if !failed {
			break
		}
		if failures == 0 {
			failedAt = at
		}
		failures++
	}
	if failures > 0 {
		wait := min(healBackoff<<min(failures-1, healBackoffDoublings), healBackoffMax)
		q.retryAt = failedAt.Add(wait)
		q.failure = "the build Job failed"
		status := &corev1.ConfigMap{}
		err := p.Reader.Get(ctx, client.ObjectKey{Namespace: p.ClassNamespace, Name: TemplateRefreshName}, status)
		if err == nil && status.Data[RefreshState] == "failed" && status.Data[RefreshError] != "" {
			q.failure = status.Data[RefreshError]
		}
	}
	return q, requests, nil
}

func jobFailedAt(j *batchv1.Job) (time.Time, bool) {
	for _, c := range j.Status.Conditions {
		if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
			return c.LastTransitionTime.Time, true
		}
	}
	return time.Time{}, false
}

// healMissing builds the template lines clusters need that the pool has no build of, through the
// refresh's own Job (TemplateRequests), which one run at a time holds the Lease of. The decision is
// read afresh each pass from the pool, the requests and the Jobs, so a restart in the middle asks
// for nothing twice and forgets nothing. A line that has a build is never asked for. A failed Job
// delays the next ask, longer each time. Every cluster that waits for a line carries
// TemplateMissingCondition with the state, and the others lose it.
func (p *TemplateVersions) healMissing(ctx context.Context, seen *poolTemplates) error {
	if p.Reader == nil {
		return nil
	}
	var list clusterv1.ClusterList
	if err := p.Client.List(ctx, &list); err != nil {
		return fmt.Errorf("listing the clusters: %w", err)
	}
	waiting, needed, errs := p.waitingClusters(&list, seen)
	now := time.Now()
	if p.Now != nil {
		now = p.Now()
	}
	verdict := healVerdict{reason: HealWaiting}
	if len(needed) > 0 {
		verdict = p.decideHeal(ctx, needed, now)
		errs = append(errs, verdict.err)
		if verdict.stop {
			return errors.Join(errs...)
		}
	}
	return errors.Join(append(errs, p.markWaiting(ctx, &list, waiting, verdict)...)...)
}

// waitingClusters finds the clusters that wait for template lines the pool has no build of: the lines
// by the cluster's index in list, and every line needed. A cluster that cannot be read is an error.
func (p *TemplateVersions) waitingClusters(list *clusterv1.ClusterList, seen *poolTemplates) (map[int][]string, map[string]bool, []error) {
	waiting := map[int][]string{}
	needed := map[string]bool{}
	var errs []error
	for i := range list.Items {
		c := &list.Items[i]
		if !ownedAndLive(c, p.ClassNamespace) {
			continue
		}
		missing, err := missingLines(c, seen.builds)
		if err != nil {
			errs = append(errs, fmt.Errorf("cluster %s/%s: %w", c.Namespace, c.Name, err))
			continue
		}
		if len(missing) > 0 {
			waiting[i] = missing
			for _, key := range missing {
				needed[key] = true
			}
		}
	}
	return waiting, needed, errs
}

// healVerdict is what a pass decided for the lines clusters need: the reason their clusters carry,
// and why a failed build failed. stop is set when the queue could not be read.
type healVerdict struct {
	reason, why string
	err         error
	stop        bool
}

// decideHeal waits for a Job already asked for or running, holds back a retry after a failure,
// and otherwise asks for the lines nobody has asked for.
func (p *TemplateVersions) decideHeal(ctx context.Context, needed map[string]bool, now time.Time) healVerdict {
	v := healVerdict{reason: HealWaiting}
	q, requests, err := p.readHealQueue(ctx)
	if err != nil {
		return healVerdict{err: err, stop: true}
	}
	if requests == nil {
		return healVerdict{reason: HealOff}
	}
	fresh := slices.DeleteFunc(slices.Sorted(maps.Keys(needed)), func(key string) bool { return q.asked[key] })
	switch {
	case len(fresh) < len(needed):
		// Asked for, and its Job not started yet.
	case q.running:
		v.reason = HealBuilding
	case now.Before(q.retryAt):
		failure, _, _ := strings.Cut(strings.TrimSpace(q.failure), "\n")
		v.reason, v.why = HealFailed, fmt.Sprintf("%s. Retries at %s", MessageHead(failure), q.retryAt.UTC().Format("15:04 UTC"))
	default:
		v.err = p.askForLines(ctx, fresh, now)
	}
	return v
}

// markWaiting sets TemplateMissingCondition on every cluster that waits for a line, and clears it
// on the others.
func (p *TemplateVersions) markWaiting(ctx context.Context, list *clusterv1.ClusterList, waiting map[int][]string, v healVerdict) []error {
	var errs []error
	for i := range list.Items {
		c := &list.Items[i]
		if !ownedAndLive(c, p.ClassNamespace) {
			continue
		}
		var cond *metav1.Condition
		if lines := waiting[i]; len(lines) > 0 {
			msg := "Machine changes wait for template " + strings.Join(lines, ", ")
			switch v.reason {
			case HealBuilding:
				msg += ". Building now"
			case HealFailed:
				msg += ". Build failed: " + v.why
			case HealOff:
				msg += ". The template refresh is off. Build it with: kubehenge template refresh --missing " +
					strings.Join(lines, " --missing ") + " --missing-only --node <node>"
			default:
				msg += ". The build starts soon"
			}
			cond = &metav1.Condition{Type: TemplateMissingCondition, Status: metav1.ConditionTrue, Reason: v.reason, Message: msg}
		}
		_, err := markCluster(ctx, p.Client, nil, client.ObjectKeyFromObject(c), TemplateMissingCondition, cond)
		errs = append(errs, err)
	}
	return errs
}

// askForLines adds a request for each line to the requests ConfigMap.
func (p *TemplateVersions) askForLines(ctx context.Context, keys []string, now time.Time) error {
	raw, err := json.Marshal(TemplateRequest{By: healRequestBy, At: now.UTC().Truncate(time.Second)})
	if err != nil {
		return fmt.Errorf("writing the request: %w", err)
	}
	asked := map[string]string{}
	for _, key := range keys {
		asked[key] = string(raw)
	}
	patch, err := json.Marshal(map[string]any{"data": asked})
	if err != nil {
		return fmt.Errorf("writing the requests: %w", err)
	}
	back := &corev1.ConfigMap{Namespace: p.ClassNamespace, Name: TemplateRequestsName}
	if err := p.Client.Patch(ctx, back, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return fmt.Errorf("asking for the missing templates: %w", err)
	}
	return nil
}
