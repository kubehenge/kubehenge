package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/luthermonson/go-proxmox"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

const (
	HAJobTemplate    = "kubehenge-proxmox-ha"
	GuestJobTemplate = "kubehenge-guest-agent"
)

const TokenJobLabel = "kubehenge.dev/token-job" //nolint:gosec // a label's name, not a credential

const (
	TokenJobRequestKey = "request"
	TokenJobNameKey    = "job"
)

const tokenJobResultMode = 0o600

const (
	tokenJobStart  = 5 * time.Minute
	tokenJobTTL    = 10 * time.Minute
	tokenJobPoll   = time.Second
	tokenJobOutput = 1500
	tokenJobError  = 2000
)

type TokenJob struct {
	Client    client.Client
	Reader    client.Reader
	Namespace string
	Template  string
	Poll      time.Duration
}

type TokenJobResult struct {
	Output    string `json:"output,omitempty"`
	Error     string `json:"error,omitempty"`
	NotFound  bool   `json:"notFound,omitempty"`
	AgentDown bool   `json:"agentDown,omitempty"`
}

func InputSecret(template string) string { return template + "-input" }

func (j *TokenJob) Run(ctx context.Context, request any, timeout time.Duration) (string, error) {
	raw, err := json.Marshal(request)
	if err != nil {
		return "", fmt.Errorf("the request: %w", err)
	}
	tmpl := &corev1.PodTemplate{}
	if err = j.Reader.Get(ctx, client.ObjectKey{Namespace: j.Namespace, Name: j.Template}, tmpl); err != nil {
		return "", fmt.Errorf("reading PodTemplate %s: %w", j.Template, err)
	}
	release, err := j.takeTurn(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	name := j.Template + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if err = j.putInput(ctx, name, raw); err != nil {
		return "", err
	}
	defer j.cleanUp(context.WithoutCancel(ctx), name)
	if err = j.Client.Create(ctx, TokenJobFrom(tmpl, name, timeout)); err != nil {
		return "", fmt.Errorf("starting Job %s: %w", name, err)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout+tokenJobStart+time.Minute)
	defer cancel()
	finished, err := j.wait(ctx, name)
	if err != nil {
		return "", err
	}
	result, found, err := j.result(ctx, name)
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("token Job %s ended without a result: %s", name, jobFailure(finished))
	}
	return result.Outcome()
}

func (r TokenJobResult) Outcome() (string, error) {
	switch {
	case r.Error == "":
		return r.Output, nil
	case r.NotFound:
		return r.Output, fmt.Errorf("%w: %s", proxmox.ErrNotFound, r.Error)
	case r.AgentDown:
		return r.Output, fmt.Errorf("%w: %s", pve.ErrGuestAgentDown, r.Error)
	default:
		return r.Output, errors.New(r.Error)
	}
}

type TokenRunner interface {
	Run(ctx context.Context, request any, timeout time.Duration) (string, error)
}

var _ TokenRunner = &TokenJob{}

func TokenJobFrom(tmpl *corev1.PodTemplate, name string, timeout time.Duration) *batchv1.Job {
	labels := maps.Clone(tmpl.Template.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	labels[TokenJobLabel] = tmpl.Name
	deadline := int64((timeout + tokenJobStart) / time.Second)
	job := &batchv1.Job{
		Namespace: tmpl.Namespace,
		Name:      name,
		Labels:    map[string]string{TokenJobLabel: tmpl.Name},
		Spec: batchv1.JobSpec{
			BackoffLimit:            new(int32(0)),
			ActiveDeadlineSeconds:   &deadline,
			TTLSecondsAfterFinished: new(int32(tokenJobTTL / time.Second)),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: tmpl.Template.ObjectMeta,
				Spec:       *tmpl.Template.Spec.DeepCopy(),
			},
		},
	}
	job.Spec.Template.Labels = labels
	return job
}

var tokenJobTurns = struct {
	sync.Mutex

	of map[client.ObjectKey]chan struct{}
}{of: map[client.ObjectKey]chan struct{}{}}

func (j *TokenJob) takeTurn(ctx context.Context) (func(), error) {
	key := client.ObjectKey{Namespace: j.Namespace, Name: InputSecret(j.Template)}
	tokenJobTurns.Lock()
	turn, ok := tokenJobTurns.of[key]
	if !ok {
		turn = make(chan struct{}, 1)
		tokenJobTurns.of[key] = turn
	}
	tokenJobTurns.Unlock()
	select {
	case turn <- struct{}{}:
		return func() { <-turn }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting for the other request of %s: %w", j.Template, ctx.Err())
	}
}

func (j *TokenJob) putInput(ctx context.Context, job string, request []byte) error {
	data := map[string][]byte{TokenJobRequestKey: request, TokenJobNameKey: []byte(job)}
	s := &corev1.Secret{Namespace: j.Namespace, Name: InputSecret(j.Template), Type: corev1.SecretTypeOpaque, Data: data}
	err := j.Client.Create(ctx, s)
	if !apierrors.IsAlreadyExists(err) {
		if err != nil {
			return fmt.Errorf("writing Secret %s: %w", s.Name, err)
		}
		return nil
	}
	if err = j.Reader.Get(ctx, client.ObjectKeyFromObject(s), s); err != nil {
		return fmt.Errorf("reading Secret %s: %w", s.Name, err)
	}
	s.Data = data
	if err = j.Client.Update(ctx, s); err != nil {
		return fmt.Errorf("writing Secret %s: %w", s.Name, err)
	}
	return nil
}

func (j *TokenJob) cleanUp(ctx context.Context, name string) {
	job := &batchv1.Job{Namespace: j.Namespace, Name: name}
	_ = client.IgnoreNotFound(j.Client.Delete(ctx, job, client.PropagationPolicy("Background")))
	input := &corev1.Secret{Namespace: j.Namespace, Name: InputSecret(j.Template)}
	_ = client.IgnoreNotFound(j.Client.Delete(ctx, input))
}

func (j *TokenJob) wait(ctx context.Context, name string) (*batchv1.Job, error) {
	poll := j.Poll
	if poll == 0 {
		poll = tokenJobPoll
	}
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		job := &batchv1.Job{}
		if err := j.Reader.Get(ctx, client.ObjectKey{Namespace: j.Namespace, Name: name}, job); err != nil {
			return nil, fmt.Errorf("reading Job %s: %w", name, err)
		}
		if jobFinished(job) {
			return job, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for Job %s: %w", name, ctx.Err())
		case <-t.C:
		}
	}
}

func (j *TokenJob) result(ctx context.Context, name string) (TokenJobResult, bool, error) {
	var pods corev1.PodList
	err := j.Reader.List(ctx, &pods, client.InNamespace(j.Namespace), client.MatchingLabels{batchv1.JobNameLabel: name})
	if err != nil {
		return TokenJobResult{}, false, fmt.Errorf("listing the pods of Job %s: %w", name, err)
	}
	for i := range pods.Items {
		for j := range pods.Items[i].Status.ContainerStatuses {
			done := pods.Items[i].Status.ContainerStatuses[j].State.Terminated
			if done == nil || done.Message == "" {
				continue
			}
			var r TokenJobResult
			if err := json.Unmarshal([]byte(done.Message), &r); err != nil {
				return TokenJobResult{}, false, fmt.Errorf("the result of Job %s: %w", name, err)
			}
			return r, true, nil
		}
	}
	return TokenJobResult{}, false, nil
}

func jobFailure(job *batchv1.Job) string {
	i := slices.IndexFunc(job.Status.Conditions, func(c batchv1.JobCondition) bool {
		return c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue
	})
	if i < 0 {
		return "it completed"
	}
	return job.Status.Conditions[i].Reason + ": " + job.Status.Conditions[i].Message
}

func ServeTokenJob(ctx context.Context, dir, job, resultPath string, run func(context.Context, []byte) (string, error)) error {
	var out string
	err := errors.New("this pod runs no Job: the downward API names none")
	if job != "" {
		out, err = runTokenJobRequest(ctx, dir, job, run)
	}
	r := TokenJobResult{Output: tail(out, tokenJobOutput)}
	if err != nil {
		r.Error, r.NotFound, r.AgentDown = tail(err.Error(), tokenJobError), proxmox.IsNotFound(err), pve.GuestAgentDown(err)
	}
	raw, merr := json.Marshal(r)
	if merr != nil {
		return fmt.Errorf("the result: %w", merr)
	}
	if werr := os.WriteFile(resultPath, raw, tokenJobResultMode); werr != nil {
		return fmt.Errorf("writing the result: %w", werr)
	}
	return nil
}

func runTokenJobRequest(ctx context.Context, dir, job string, run func(context.Context, []byte) (string, error)) (string, error) {
	for _, f := range []string{TokenJobNameKey, TokenJobRequestKey} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			return "", fmt.Errorf("no request: %w", err)
		}
	}
	forJob, err := os.ReadFile(filepath.Join(dir, TokenJobNameKey)) //nolint:gosec // the pod's own Secret volume
	if err != nil {
		return "", fmt.Errorf("reading the request: %w", err)
	}
	if string(forJob) != job {
		return "", fmt.Errorf("the request is for Job %s, not %s", forJob, job)
	}
	request, err := os.ReadFile(filepath.Join(dir, TokenJobRequestKey)) //nolint:gosec // the pod's own Secret volume
	if err != nil {
		return "", fmt.Errorf("reading the request: %w", err)
	}
	return run(ctx, request)
}
