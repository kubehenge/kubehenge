package provisioner

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

// trueText and falseText are how annotations, labels, Secret data and environment variables spell a
// boolean.
const trueText, falseText = "true", "false"

const (
	// TemplateRefreshName names the CronJob that builds the templates again, its ServiceAccount, and
	// the ConfigMap that holds its schedule and how its last run went.
	TemplateRefreshName = "kubehenge-template-refresh"
	// TemplateRequestsName is the ConfigMap the interface asks for builds in: a key per request,
	// RefreshRequest or a line (RequestLine), whose value is a TemplateRequest.
	TemplateRequestsName = "kubehenge-template-requests"
	// TemplateRefreshLabel marks the refresh's Jobs, whoever started them.
	TemplateRefreshLabel = "kubehenge.dev/template-refresh"

	// RefreshRequest asks for a refresh of every line now, as the schedule would.
	RefreshRequest = "refresh"

	// OlderRequestPrefix starts the key of a request, by the controller, to build a line once more
	// because its newest build has an older kernel than the build before: older.<line>.
	OlderRequestPrefix = "older."
)

// The keys of TemplateRefreshName's ConfigMap. The chart writes the schedule's, the refresh its
// run's.
const (
	RefreshWeekday       = "weekday"
	RefreshTime          = "time"
	RefreshTimeZone      = "timeZone"
	RefreshSoakHours     = "soakHours"
	RefreshCreatorBuilds = "creatorBuilds"
	RefreshState         = "state"
	RefreshStarted       = "started"
	RefreshFinished      = "finished"
	RefreshTrigger       = "trigger"
	RefreshLines         = "lines"
	RefreshError         = "error"
	RefreshLog           = "log"
)

// RefreshSchedule is when the CronJob builds the templates again, as its ConfigMap records it.
type RefreshSchedule struct {
	Weekday  string
	Time     string
	TimeZone string
	Soak     time.Duration
	// CreatorBuilds lets those who may create clusters ask for a missing template.
	CreatorBuilds bool
}

// ParseRefreshSchedule reads the schedule from the refresh's ConfigMap.
func ParseRefreshSchedule(data map[string]string) (RefreshSchedule, error) {
	hours, err := strconv.Atoi(data[RefreshSoakHours])
	if err != nil || hours < 0 {
		return RefreshSchedule{}, fmt.Errorf("%s: soakHours %q is no number of hours", TemplateRefreshName, data[RefreshSoakHours])
	}
	s := RefreshSchedule{
		Weekday: data[RefreshWeekday], Time: data[RefreshTime], TimeZone: data[RefreshTimeZone],
		Soak: time.Duration(hours) * time.Hour, CreatorBuilds: data[RefreshCreatorBuilds] == trueText,
	}
	if _, err := s.Next(time.Now()); err != nil {
		return RefreshSchedule{}, err
	}
	return s, nil
}

// Next is when the next scheduled run starts after from.
func (s *RefreshSchedule) Next(from time.Time) (time.Time, error) {
	loc, err := time.LoadLocation(cmp.Or(s.TimeZone, "UTC"))
	if err != nil {
		return time.Time{}, fmt.Errorf("%s: time zone: %w", TemplateRefreshName, err)
	}
	hm, err := time.Parse("15:04", s.Time)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s: time: %w", TemplateRefreshName, err)
	}
	t := from.In(loc)
	for ahead := range 8 {
		day := t.AddDate(0, 0, ahead)
		starts := time.Date(day.Year(), day.Month(), day.Day(), hm.Hour(), hm.Minute(), 0, 0, loc)
		if day.Weekday().String()[:3] == s.Weekday && starts.After(from) {
			return starts, nil
		}
	}
	return time.Time{}, fmt.Errorf("%s: no weekday %q", TemplateRefreshName, s.Weekday)
}

// TemplateRequest is one request for a build: who asked, and when.
type TemplateRequest struct {
	By string    `json:"by"`
	At time.Time `json:"at"`
}

// RequestLine is the request key of a missing line, or "" for none Kubehenge builds: the line's
// name without the kubehenge- every line starts with, so talos-<release> for a Talos release's
// template, which no node OS is part of.
func RequestLine(req *templates.Request) string {
	t, err := templates.Plan(req)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(t.LineName, lineNamePrefix)
}

const lineNamePrefix = "kubehenge-"

// ParseRequestLine is the template request a line key names: <distribution>-<node OS>, for kubeadm
// <distribution>-<Kubernetes version>-<node OS>, and for Talos, which is its own OS,
// talos-<Talos release>.
func ParseRequestLine(key string) (templates.Request, error) {
	dist, rest, _ := strings.Cut(key, "-")
	req := templates.Request{Distribution: templates.Distribution(dist)}
	switch req.Distribution {
	case templates.RKE2, templates.K3s:
	case templates.Kubeadm:
		req.KubernetesVersion, rest, _ = strings.Cut(rest, "-")
	case templates.Talos:
		req.TalosVersion = rest
	default:
		return req, fmt.Errorf("no template line %q", key)
	}
	if req.Distribution != templates.Talos {
		o, err := templates.ParseNodeOS(rest)
		if err != nil {
			return req, fmt.Errorf("template line %q: %w", key, err)
		}
		req.NodeOS = o
	}
	if _, err := templates.Plan(&req); err != nil {
		return req, fmt.Errorf("template line %q: %w", key, err)
	}
	if RequestLine(&req) != key {
		return req, fmt.Errorf("no template line %q", key)
	}
	return req, nil
}

// TemplateRequests starts a run of the refresh CronJob's Job for the builds asked for in
// TemplateRequestsName, one run at a time: an administrator's Build now, or a cluster creator's
// missing template. The interface never starts Jobs itself, which would let it run any pod.
type TemplateRequests struct {
	Client client.Client
	// Reader reads past any cache: Jobs and these ConfigMaps are watched by nothing else here.
	Reader    client.Reader
	Namespace string
	Interval  time.Duration
}

// NeedLeaderElection implements manager.LeaderElectionRunnable.
func (*TemplateRequests) NeedLeaderElection() bool { return true }

// Start implements manager.Runnable.
func (t *TemplateRequests) Start(ctx context.Context) error {
	tick := time.NewTicker(t.Interval)
	defer tick.Stop()
	for {
		if err := t.runOnce(ctx); err != nil && ctx.Err() == nil {
			ctrl.LoggerFrom(ctx).WithName("template-requests").Error(err, "starting a requested template build")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

func (t *TemplateRequests) runOnce(ctx context.Context) error {
	cm := &corev1.ConfigMap{}
	err := t.Reader.Get(ctx, client.ObjectKey{Namespace: t.Namespace, Name: TemplateRequestsName}, cm)
	if apierrors.IsNotFound(err) || err == nil && len(cm.Data) == 0 {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading the template requests: %w", err)
	}
	running, err := t.running(ctx)
	if err != nil || running {
		return err
	}
	cron := &batchv1.CronJob{}
	err = t.Reader.Get(ctx, client.ObjectKey{Namespace: t.Namespace, Name: TemplateRefreshName}, cron)
	if err != nil {
		return fmt.Errorf("reading CronJob %s: %w", TemplateRefreshName, err)
	}
	log := ctrl.LoggerFrom(ctx).WithName("template-requests")
	requests, unread := readableRequests(cm.Data)
	for _, key := range slices.Sorted(maps.Keys(unread)) {
		log.Info("warning: dropping a template request that does not read", "key", key, "reason", unread[key].Error())
	}
	var job *batchv1.Job
	if len(requests) > 0 {
		if job, err = requestedJob(cron, requests); err != nil {
			return err
		}
		// The Job first, so that a kill between the two calls loses no request. Its name comes from
		// the requests, so a retry gets AlreadyExists and only takes them.
		if err = t.Client.Create(ctx, job); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("starting Job %s: %w", job.Name, err)
		}
	}
	// Only what was read is taken: a request that came in meanwhile stays for the next run.
	if err = t.take(ctx, cm.Data); err != nil {
		return fmt.Errorf("taking the template requests: %w", err)
	}
	if job != nil {
		log.Info("template build started", "job", job.Name, "requests", slices.Sorted(maps.Keys(requests)))
	}
	return nil
}

// take removes the requests a Job was started for, and only those. A conflict means the requests
// changed since they were read, so it reads them again and retries.
func (t *TemplateRequests) take(ctx context.Context, taken map[string]string) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cm := &corev1.ConfigMap{}
		err := t.Reader.Get(ctx, client.ObjectKey{Namespace: t.Namespace, Name: TemplateRequestsName}, cm)
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading the template requests: %w", err)
		}
		maps.DeleteFunc(cm.Data, func(k, v string) bool { return taken[k] == v })
		return t.Client.Update(ctx, cm)
	})
	if err != nil {
		return fmt.Errorf("updating them: %w", err)
	}
	return nil
}

// running tells whether a run of the refresh, scheduled or asked for, has not finished.
func (t *TemplateRequests) running(ctx context.Context) (bool, error) {
	var jobs batchv1.JobList
	if err := t.Reader.List(ctx, &jobs, client.InNamespace(t.Namespace), client.HasLabels{TemplateRefreshLabel}); err != nil {
		return false, fmt.Errorf("listing the template refresh's Jobs: %w", err)
	}
	return slices.ContainsFunc(jobs.Items, func(j batchv1.Job) bool { return !jobFinished(&j) }), nil
}

func jobFinished(j *batchv1.Job) bool {
	return slices.ContainsFunc(j.Status.Conditions, func(c batchv1.JobCondition) bool {
		return (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) && c.Status == corev1.ConditionTrue
	})
}

// readableRequests splits the requests into those requestedJob can read and the keys it cannot,
// with why, since kubectl can write any key.
func readableRequests(requests map[string]string) (map[string]string, map[string]error) {
	good, unread := map[string]string{}, map[string]error{}
	for key, value := range requests {
		var req TemplateRequest
		err := json.Unmarshal([]byte(value), &req)
		if err == nil && key != RefreshRequest {
			_, err = ParseRequestLine(strings.TrimPrefix(key, OlderRequestPrefix))
		}
		if err != nil {
			unread[key] = err
			continue
		}
		good[key] = value
	}
	return good, unread
}

// requestedJob is the CronJob's Job for the requests: a full refresh for RefreshRequest, else only
// the missing lines asked for, each as --missing, with --trigger saying who asked.
func requestedJob(cron *batchv1.CronJob, requests map[string]string) (*batchv1.Job, error) {
	tmpl := cron.Spec.JobTemplate
	spec := tmpl.Spec.DeepCopy()
	if len(spec.Template.Spec.Containers) == 0 {
		return nil, fmt.Errorf("CronJob %s has no container", cron.Name)
	}
	var triggers, extra []string
	full := false
	for _, key := range slices.Sorted(maps.Keys(requests)) {
		var req TemplateRequest
		if err := json.Unmarshal([]byte(requests[key]), &req); err != nil {
			return nil, fmt.Errorf("template request %s: %w", key, err)
		}
		if key == RefreshRequest {
			full = true
			triggers = append(triggers, "Build now by "+req.By)
			continue
		}
		if line, again := strings.CutPrefix(key, OlderRequestPrefix); again {
			if _, err := ParseRequestLine(line); err != nil {
				return nil, fmt.Errorf("template request %s: %w", key, err)
			}
			triggers = append(triggers, line+" again, its kernel being older ("+req.By+")")
			extra = append(extra, "--again="+line)
			continue
		}
		if _, err := ParseRequestLine(key); err != nil {
			return nil, fmt.Errorf("template request %s: %w", key, err)
		}
		triggers = append(triggers, key+" for "+req.By)
		extra = append(extra, "--missing="+key)
	}
	if !full {
		extra = append(extra, "--missing-only")
	}
	c := &spec.Template.Spec.Containers[0]
	c.Args = slices.DeleteFunc(c.Args, func(a string) bool { return strings.HasPrefix(a, "--trigger=") })
	c.Args = append(append(c.Args, "--trigger="+strings.Join(triggers, "; ")), extra...)
	job := &batchv1.Job{
		Namespace:   cron.Namespace,
		Name:        cron.Name + "-" + requestsHash(requests),
		Labels:      maps.Clone(tmpl.Labels),
		Annotations: maps.Clone(tmpl.Annotations),
		// Owned by the CronJob so that it goes with it, but not controlled by it: the CronJob controller
		// warns about every Job it controls that it did not start.
		OwnerReferences: []metav1.OwnerReference{{
			APIVersion: "batch/v1", Kind: "CronJob", Name: cron.Name, UID: cron.UID,
		}},
		Spec: *spec,
	}
	if job.Labels == nil {
		job.Labels = map[string]string{}
	}
	job.Labels[TemplateRefreshLabel] = trueText
	return job, nil
}

// requestsHash names a set of requests, each carrying the time it was asked at, so that the same set
// always gives the same Job and a new ask never does.
func requestsHash(requests map[string]string) string {
	var b strings.Builder
	for _, key := range slices.Sorted(maps.Keys(requests)) {
		fmt.Fprintf(&b, "%q:%q\n", key, requests[key])
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])[:10]
}
