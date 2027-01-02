package provisioner

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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

const trueText, falseText = "true", "false"

const proxmoxAccessEnv = "KUBEHENGE_PROXMOX_TOKEN"

const (
	TemplateRefreshName  = "kubehenge-template-refresh"
	TemplateRequestsName = "kubehenge-template-requests"
	TemplateRefreshLabel = "kubehenge.dev/template-refresh"

	RefreshRequest = "refresh"

	OlderRequestPrefix = "older."
)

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

type RefreshSchedule struct {
	Weekday       string
	Time          string
	TimeZone      string
	Soak          time.Duration
	CreatorBuilds bool
}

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

type TemplateRequest struct {
	By string    `json:"by"`
	At time.Time `json:"at"`
}

func RequestLine(req *templates.Request) string {
	t, err := templates.Plan(req)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(t.LineName, lineNamePrefix)
}

const lineNamePrefix = "kubehenge-"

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

type TemplateRequests struct {
	Client    client.Client
	Reader    client.Reader
	Namespace string
	Interval  time.Duration
}

func (*TemplateRequests) NeedLeaderElection() bool { return true }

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
	log := ctrl.LoggerFrom(ctx).WithName("template-requests")
	requests, unread := readableRequests(cm.Data)
	for _, key := range slices.Sorted(maps.Keys(unread)) {
		log.Info("warning: dropping a template request that does not read", "key", key, "reason", unread[key].Error())
	}
	if len(unread) > 0 {
		dropped := maps.Clone(cm.Data)
		maps.DeleteFunc(dropped, func(k, _ string) bool { return unread[k] == nil })
		if err = t.take(ctx, dropped); err != nil {
			return fmt.Errorf("dropping the template requests that do not read: %w", err)
		}
	}
	byLocation := map[string]map[string]string{}
	for key, value := range requests {
		base, location := cutLocationKey(key)
		if byLocation[location] == nil {
			byLocation[location] = map[string]string{}
		}
		byLocation[location][base] = value
	}
	var errs []error
	for _, location := range slices.Sorted(maps.Keys(byLocation)) {
		errs = append(errs, t.startAt(ctx, location, byLocation[location]))
	}
	return errors.Join(errs...)
}

func (t *TemplateRequests) startAt(ctx context.Context, location string, requests map[string]string) error {
	running, err := t.running(ctx, location)
	if err != nil || running {
		return err
	}
	cron := &batchv1.CronJob{}
	err = t.Reader.Get(ctx, client.ObjectKey{Namespace: t.Namespace, Name: TemplateRefreshName}, cron)
	if err != nil {
		return fmt.Errorf("reading CronJob %s: %w", TemplateRefreshName, err)
	}
	job, err := requestedJob(cron, requests)
	if err != nil {
		return err
	}
	if location != "" {
		atLocationJob(job, location)
	}
	if err = t.Client.Create(ctx, job); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("starting Job %s: %w", job.Name, err)
	}
	taken := map[string]string{}
	for key, value := range requests {
		taken[LocationKey(key, location)] = value
	}
	if err = t.take(ctx, taken); err != nil {
		return fmt.Errorf("taking the template requests: %w", err)
	}
	ctrl.LoggerFrom(ctx).WithName("template-requests").Info("template build started", "job", job.Name, "requests", slices.Sorted(maps.Keys(requests)))
	return nil
}

// atLocationJob has the first Proxmox VE's build Job build on a location, with that location's builder token.
func atLocationJob(job *batchv1.Job, location string) {
	job.Name += "-" + requestsHash(map[string]string{LocationLabel: location})
	job.Labels[LocationLabel] = location
	secret := SecretOfLocation(location, LocationBuilderUse)
	c := &job.Spec.Template.Spec.Containers[0]
	c.Args = slices.DeleteFunc(c.Args, func(a string) bool {
		flag, _, _ := strings.Cut(a, "=")
		return slices.Contains([]string{
			"--node", "--storage", "--import-storage", "--iso-storage", "--pool", "--vm-id-range", "--proxmox-ca", "--proxmox-insecure", "--token-secret",
		}, flag)
	})
	c.Args = append(c.Args, "--location="+location, "--token-secret="+secret)
	for i := range c.Env {
		if ref := c.Env[i].ValueFrom; ref != nil && ref.SecretKeyRef != nil && c.Env[i].Name == proxmoxAccessEnv {
			ref.SecretKeyRef.Name, ref.SecretKeyRef.Key = secret, LocationTokenKey
		}
	}
}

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

func (t *TemplateRequests) running(ctx context.Context, location string) (bool, error) {
	var jobs batchv1.JobList
	if err := t.Reader.List(ctx, &jobs, client.InNamespace(t.Namespace), client.HasLabels{TemplateRefreshLabel}); err != nil {
		return false, fmt.Errorf("listing the template refresh's Jobs: %w", err)
	}
	return slices.ContainsFunc(jobsOf(jobs.Items, location), func(j batchv1.Job) bool { return !jobFinished(&j) }), nil
}

func jobsOf(jobs []batchv1.Job, location string) []batchv1.Job {
	return slices.DeleteFunc(slices.Clone(jobs), func(j batchv1.Job) bool { return j.Labels[LocationLabel] != location })
}

func jobFinished(j *batchv1.Job) bool {
	return slices.ContainsFunc(j.Status.Conditions, func(c batchv1.JobCondition) bool {
		return (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) && c.Status == corev1.ConditionTrue
	})
}

func readableRequests(requests map[string]string) (map[string]string, map[string]error) {
	good, unread := map[string]string{}, map[string]error{}
	for key, value := range requests {
		var req TemplateRequest
		err := json.Unmarshal([]byte(value), &req)
		base, _ := cutLocationKey(key)
		if err == nil && base != RefreshRequest {
			_, err = ParseRequestLine(strings.TrimPrefix(base, OlderRequestPrefix))
		}
		if err != nil {
			unread[key] = err
			continue
		}
		good[key] = value
	}
	return good, unread
}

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
			triggers = append(triggers, "Rebuild all by "+req.By)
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

func requestsHash(requests map[string]string) string {
	var b strings.Builder
	for _, key := range slices.Sorted(maps.Keys(requests)) {
		fmt.Fprintf(&b, "%q:%q\n", key, requests[key])
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])[:10]
}
