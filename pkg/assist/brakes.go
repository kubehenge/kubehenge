package assist

import (
	"context"
	"errors"
	"time"
)

// OneLosingError says that another change of the person that takes something is under way.
type OneLosingError struct{ ID string }

func (e *OneLosingError) Error() string {
	return "one change that loses something at a time: request " + e.ID + " is under way"
}

func (r *Request) pending() bool { return r.State == Waiting || r.State == Delayed }

func (r *Request) hold(why string) { r.State, r.Note, r.RunsAt = Waiting, why, time.Time{} }

// Due takes a delayed request to run it. With ErrCounter it is claimed and must not run.
func (s *Store) Due(ctx context.Context, id string) (Request, error) {
	return s.move(ctx, id, widens, func(r *Request) { r.State = Acting }, Delayed)
}

// Hold makes a delayed request wait for approval.
func (s *Store) Hold(ctx context.Context, id, why string) (Request, error) {
	return s.move(ctx, id, narrows, func(r *Request) { r.hold(why) }, Delayed)
}

// Waited tells whether the delay has passed by the monotonic clock too.
func (s *Store) Waited(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.began[id]
	return ok && s.now().Sub(at) >= LossDelay
}

// SetBackup notes the backup a delayed request waits on.
func (s *Store) SetBackup(ctx context.Context, id, backup string) (Request, error) {
	return s.move(ctx, id, narrows, func(r *Request) { r.Backup = backup }, Delayed)
}

type backupsSeen struct {
	Settings string    `json:"settings"`
	Weakened time.Time `json:"weakened,omitzero"`
}

// SeeBackups notes a cluster's backup settings, and answers when they were last seen weakened.
func (s *Store) SeeBackups(ctx context.Context, cluster, settings string, weaker func(was string) bool) (time.Time, error) {
	var weakened time.Time
	now := s.now()
	err := s.change(ctx, func(c *contents) (effect, error) {
		seen := c.Backups[cluster]
		if seen != nil && seen.Settings == settings {
			weakened = seen.Weakened
			return unchanged, nil
		}
		next := &backupsSeen{Settings: settings}
		if seen != nil {
			next.Weakened = seen.Weakened
			if weaker(seen.Settings) {
				next.Weakened = now
			}
		}
		if c.Backups == nil {
			c.Backups = map[string]*backupsSeen{}
		}
		c.Backups[cluster], weakened = next, next.Weakened
		return narrows, nil
	})
	if errors.Is(err, ErrCounter) {
		err = nil
	}
	return weakened, err
}

// AllowedUntil is when each "allowed" that ends by itself does.
func (g *Grant) AllowedUntil() map[string]time.Time {
	until := map[string]time.Time{}
	for name, state := range g.Switches {
		a, ok := actionNamed(name)
		if ok && state == Allowed && (guarded(a.Category) || loses(a)) {
			until[name] = g.AllowedAt[name].Add(allowedFor)
		}
	}
	return until
}
