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

// The states a job, or the updater, ends in, as the interface reports them.
const (
	StateRunning   = "running"
	StateSucceeded = "succeeded"
	StateFailed    = "failed"
)

// Job is one run of the module.
type Job struct {
	User string `json:"user"`
	// Automatic tells a run the appliance started on its own, as User, from an automatic upgrade.
	Automatic bool `json:"automatic,omitempty"`
	// Kind is apply or remove.
	Kind     string    `json:"kind"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished,omitzero"`
	// State is running, succeeded or failed.
	State string `json:"state"`
	Error string `json:"error,omitempty"`
	// Stale is set when the run was refused for a state older than the management cluster's.
	Stale *StaleStateError `json:"stale,omitempty"`
	// Request is what the run was started with, with nothing secret in it, for starting it again.
	Request json.RawMessage `json:"request,omitempty"`
	// LeftBehind names what the run could not delete, for the user to delete by hand.
	LeftBehind []string `json:"leftBehind,omitempty"`

	mu     sync.Mutex
	log    []string
	hidden *strings.Replacer
	// stop interrupts the running job and done is closed once its outcome is recorded. Both are
	// nil for a job read back from disk.
	stop context.CancelCauseFunc
	done chan struct{}
	// cancelled is set once a user has cancelled the job.
	cancelled bool
}

// Hide has Add replace each of the secrets in every line from now on, with a mark.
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

// Log returns the job's messages so far, an empty list rather than none: it is sent and stored as
// JSON, where the interface reads a list.
func (j *Job) Log() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]string{}, j.log...)
}

// Add logs a line into the job, for steps a caller runs within it.
func (j *Job) Add(line string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.hidden != nil {
		line = j.hidden.Replace(line)
	}
	j.log = append(j.log, line)
}

// LeaveBehind logs what the run could not delete and keeps it beside the outcome.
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

// running reports whether j, which may be nil, is still running. The job's goroutine sets its
// outcome under j.mu alone.
func (j *Job) running() bool {
	if j == nil {
		return false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.State == StateRunning
}

// view is the job as the interface shows it. It is nil for none.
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

// JobView is a job as the interface shows it.
type JobView struct {
	User      string    `json:"user"`
	Automatic bool      `json:"automatic,omitempty"`
	Kind      string    `json:"kind"`
	Started   time.Time `json:"started"`
	Finished  time.Time `json:"finished,omitzero"`
	State     string    `json:"state"`
	Error     string    `json:"error,omitempty"`
	// Stale holds the generations of a run refused for a state older than the management
	// cluster's, which an administrator may take over.
	Stale *StaleStateError `json:"stale,omitempty"`
	// Request is what the run was started with, with nothing secret in it, for starting it again.
	Request json.RawMessage `json:"request,omitempty"`
	// LeftBehind names what a removal could not delete.
	LeftBehind []string `json:"leftBehind,omitempty"`
	Log        []string `json:"log"`
	// Lines is how many lines the log has in all, where Log holds only the last of them.
	Lines int `json:"lines,omitempty"`
	// Stages are the named parts of an apply or a removal and where each stands.
	Stages []JobStage `json:"stages,omitempty"`
}

// shownLines is how much of a job's log its view carries: the interface polls it every few seconds
// and shows the last 500 lines, while an apply of the management cluster logs thousands as it waits.
const shownLines = 500

// ErrBusy is a job already running.
var ErrBusy = errors.New("the management cluster is being applied or removed. Try again once that has finished")

// ErrSettingsChanged is a save made from settings that someone has saved over since.
var ErrSettingsChanged = errors.New("the management settings changed meanwhile. Reload and try again")

// ErrUpgrading is the appliance's software being replaced or checked, which restarts the interface
// and would cut a run off.
var ErrUpgrading = errors.New("the appliance upgrade is finishing its checks. Try again in a minute or two")

// ErrTemplateBusy is a VM template being built, which holds the same lock as runs of the module.
var ErrTemplateBusy = errors.New("a VM template is being built. Try again once that has finished")

// ErrStopping is the appliance's service shutting down, which refuses new jobs.
var ErrStopping = errors.New("the appliance is stopping. Try again once it is back")

// ErrServiceStopped is what a job is interrupted with when the service stops under it.
var ErrServiceStopped = errors.New("the appliance's service stopped, as for a migration, a backup in stop mode or a reboot")

// ErrCancelled is what a job is interrupted with when a user cancels it. OpenTofu finishes its calls
// under way and saves its state, so running again carries on from there.
var ErrCancelled = errors.New("the run was cancelled")

// ErrNothingRunning is a cancel with no apply or removal under way.
var ErrNothingRunning = errors.New("no apply or removal of the management cluster is running")

var errLocked = errors.New("locked")

// LockJobs keeps jobs from starting until the returned unlock is called, and fails with ErrBusy
// while one runs. The updater holds it across replacing the software and restarting the service.
// The installer takes the same lock on Dir with flock(1). The kernel drops it when its holder ends,
// so a crash leaves none behind.
func LockJobs(dir string) (func(), error) {
	unlock, err := tryLock(dir)
	if errors.Is(err, errLocked) {
		return nil, ErrBusy
	}
	return unlock, err
}
