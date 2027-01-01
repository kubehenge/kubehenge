package appliance

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	StateRunning   = "running"
	StateSucceeded = "succeeded"
	StateFailed    = "failed"
)

type Job struct {
	User       string           `json:"user"`
	Automatic  bool             `json:"automatic,omitempty"`
	Kind       string           `json:"kind"`
	Started    time.Time        `json:"started"`
	Finished   time.Time        `json:"finished,omitzero"`
	State      string           `json:"state"`
	Error      string           `json:"error,omitempty"`
	Stale      *StaleStateError `json:"stale,omitempty"`
	Request    json.RawMessage  `json:"request,omitempty"`
	LeftBehind []string         `json:"leftBehind,omitempty"`

	mu        sync.Mutex
	log       []string
	hidden    *strings.Replacer
	stop      context.CancelCauseFunc
	done      chan struct{}
	cancelled bool
}

func (j *Job) Hide(secrets ...string) {
	var pairs []string
	for _, s := range secrets {
		if s != "" {
			pairs = append(pairs, s, redactedPassword)
		}
	}
	if len(pairs) == 0 {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.hidden = strings.NewReplacer(pairs...)
}

func (j *Job) Log() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]string{}, j.log...)
}

func (j *Job) Add(line string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.hidden != nil {
		line = j.hidden.Replace(line)
	}
	j.log = append(j.log, line)
}

func (j *Job) LeaveBehind(what string) {
	line := "Left behind in Proxmox VE: " + what
	j.Add(line)
	j.mu.Lock()
	defer j.mu.Unlock()
	j.LeftBehind = append(j.LeftBehind, line)
}

func (j *Job) left() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.LeftBehind)
}

func (j *Job) running() bool {
	if j == nil {
		return false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.State == StateRunning
}

func (j *Job) view() *JobView {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	shown := j.log[max(0, len(j.log)-shownLines):]
	v := &JobView{User: j.User, Automatic: j.Automatic, Kind: j.Kind, Started: j.Started, Finished: j.Finished, State: j.State, Error: j.Error, Stale: j.Stale, Request: j.Request, LeftBehind: slices.Clone(j.LeftBehind), Log: append([]string{}, shown...), Stages: stagesOf(j.Kind, j.State, j.log)}
	if len(shown) < len(j.log) {
		v.Lines = len(j.log)
	}
	return v
}

type JobView struct {
	User       string           `json:"user"`
	Automatic  bool             `json:"automatic,omitempty"`
	Kind       string           `json:"kind"`
	Started    time.Time        `json:"started"`
	Finished   time.Time        `json:"finished,omitzero"`
	State      string           `json:"state"`
	Error      string           `json:"error,omitempty"`
	Stale      *StaleStateError `json:"stale,omitempty"`
	Request    json.RawMessage  `json:"request,omitempty"`
	LeftBehind []string         `json:"leftBehind,omitempty"`
	Log        []string         `json:"log"`
	Lines      int              `json:"lines,omitempty"`
	Stages     []JobStage       `json:"stages,omitempty"`
}

const shownLines = 500

var ErrBusy = errors.New("the management cluster is being applied or removed. Try again once that has finished")

var ErrSettingsChanged = errors.New("the management settings changed meanwhile. Reload and try again")

var ErrUpgrading = errors.New("the appliance upgrade is finishing its checks. Try again in a minute or two")

var ErrTemplateBusy = errors.New("a VM template is being built. Try again once that has finished")

var ErrStopping = errors.New("the appliance is stopping. Try again once it is back")

var ErrServiceStopped = errors.New("the appliance's service stopped, as for a migration, a backup in stop mode or a reboot")

var ErrCancelled = errors.New("the run was cancelled")

var ErrNothingRunning = errors.New("no apply or removal of the management cluster is running")

var errLocked = errors.New("locked")

func LockJobs(dir string) (func(), error) {
	unlock, err := tryLock(dir)
	if errors.Is(err, errLocked) {
		return nil, ErrBusy
	}
	return unlock, err
}
