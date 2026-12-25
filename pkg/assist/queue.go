package assist

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// RequestState is where a change request stands.
type RequestState string

// The states of a request. Waiting and acting are open, the others are final.
const (
	Waiting   RequestState = "waiting"
	Acting    RequestState = "acting"
	Done      RequestState = "done"
	Failed    RequestState = "failed"
	Refused   RequestState = "refused"
	Withdrawn RequestState = "withdrawn"
	Cancelled RequestState = "cancelled"
	Expired   RequestState = "expired"
	Outdated  RequestState = "outdated"
	Unknown   RequestState = "unknown"
)

const (
	// RequestLife is how long a request waits, and how long a finished one is kept.
	RequestLife = 24 * time.Hour
	refusedFor  = time.Hour
	maxWaiting  = 20
	maxReason   = 500
	pauseAction = "pause_or_resume_cluster"
	cutOff      = "cut off by a restart"
)

var (
	// ErrNoRequest says that no request has this id.
	ErrNoRequest = errors.New("no such request")
	// ErrNotWaiting says that the request was already decided, run or ended.
	ErrNotWaiting = errors.New("the request is no longer waiting")
	// ErrRefusedBefore says that a person refused the same change within the last hour.
	ErrRefusedBefore = errors.New("this change was refused less than an hour ago")
	// ErrTooManyWaiting says that the assistant has as many requests waiting as it may.
	ErrTooManyWaiting = errors.New("20 requests already wait for this assistant")
	// ErrLongReason says that the reason is over its limit.
	ErrLongReason = errors.New("the reason is over 500 characters")
)

// OneWaitingError says that another change already waits for one of the clusters.
type OneWaitingError struct{ ID string }

func (e *OneWaitingError) Error() string {
	return "another change already waits for this cluster: request " + e.ID
}

// Request is one change an assistant asked for.
type Request struct {
	ID        string `json:"id"`
	Grant     string `json:"grant"`
	Assistant string `json:"assistant"`
	Person    string `json:"person"`
	Action    string `json:"action"`
	// Args is the call's canonical arguments, which tell one change from another.
	Args json.RawMessage `json:"args"`
	// Reason is the assistant's own words.
	Reason      string          `json:"reason,omitempty"`
	Clusters    []string        `json:"clusters,omitempty"`
	Preview     json.RawMessage `json:"preview"`
	Digest      string          `json:"digest"`
	NeedsSecret bool            `json:"needsSecret,omitempty"`
	State       RequestState    `json:"state"`
	Created     time.Time       `json:"created"`
	Finished    time.Time       `json:"finished,omitzero"`
	// By is who approved or refused it.
	By      string `json:"by,omitempty"`
	Note    string `json:"note,omitempty"`
	Outcome string `json:"outcome,omitempty"`
}

// Open tells whether the request may still change.
func (r *Request) Open() bool { return r.State == Waiting || r.State == Acting }

func (r *Request) clone() Request {
	c := *r
	c.Args, c.Preview = slices.Clone(r.Args), slices.Clone(r.Preview)
	c.Clusters = slices.Clone(r.Clusters)
	return c
}

func (r *Request) end(state RequestState, outcome string, now time.Time) {
	r.State, r.Outcome, r.Finished = state, outcome, now
}

// plain is a person's or an assistant's words without control characters.
func plain(words string) string {
	return strings.TrimSpace(strings.Map(func(c rune) rune {
		if c != '\n' && unicode.IsControl(c) {
			return -1
		}
		return c
	}, words))
}

func (c *contents) request(id string) *Request {
	for _, r := range c.Requests {
		if r.ID == id {
			return r
		}
	}
	return nil
}

// cancel ends the waiting requests that match, and tells whether there were any.
func (c *contents) cancel(match func(*Request) bool, why string, now time.Time) bool {
	found := false
	for _, r := range c.Requests {
		if r.State == Waiting && match(r) {
			r.end(Cancelled, why, now)
			found = true
		}
	}
	return found
}

// admit answers with the open request for the same call, or why the new one is not taken.
func (c *contents) admit(n *Request, now time.Time) (*Request, bool, error) {
	waiting := 0
	var other string
	for _, r := range c.Requests {
		same := r.Person == n.Person && r.Action == n.Action && bytes.Equal(r.Args, n.Args)
		switch {
		case same && r.Grant == n.Grant && r.Open():
			return r, true, nil
		case same && r.State == Refused && now.Sub(r.Finished) < refusedFor:
			return nil, false, ErrRefusedBefore
		case r.State != Waiting:
			continue
		}
		if r.Grant == n.Grant {
			waiting++
		}
		if r.Action != pauseAction && slices.ContainsFunc(r.Clusters, func(cl string) bool { return slices.Contains(n.Clusters, cl) }) {
			other = r.ID
		}
	}
	switch {
	case n.State != Waiting:
	case waiting >= maxWaiting:
		return nil, false, ErrTooManyWaiting
	case other != "" && n.Action != pauseAction:
		return nil, false, &OneWaitingError{ID: other}
	}
	return nil, false, nil
}

// Submit stores a new request, waiting, or acting for one that runs at once. The same call asked
// again while its request is open answers that request and false. An acting request comes with
// ErrCounter when it must not run.
func (s *Store) Submit(ctx context.Context, n *Request) (Request, bool, error) {
	r := n.clone()
	r.Reason = plain(r.Reason)
	if utf8.RuneCountInString(r.Reason) > maxReason {
		return Request{}, false, ErrLongReason
	}
	id, _ := newSecret("")
	now := s.now()
	var out Request
	added := false
	err := s.change(ctx, func(c *contents) (effect, error) {
		g := c.find(r.Grant)
		if g == nil {
			return unchanged, ErrNoGrant
		}
		r.ID, r.Person, r.Assistant, r.Created = id, g.Person, g.Name, now
		open, found, err := c.admit(&r, now)
		if err != nil {
			return unchanged, err
		}
		if found {
			out = open.clone()
			return unchanged, nil
		}
		c.Requests = append(c.Requests, &r)
		out, added = r.clone(), true
		return widens, nil
	})
	if errors.Is(err, ErrCounter) && (!added || out.State == Waiting) {
		err = nil
	}
	if err != nil && !errors.Is(err, ErrCounter) {
		return Request{}, false, err
	}
	return out, added, err
}

// Request is the request with this id.
func (s *Store) Request(ctx context.Context, id string) (Request, error) {
	var found *Request
	err := s.read(ctx, func(c *contents) {
		if r := c.request(id); r != nil {
			out := r.clone()
			found = &out
		}
	})
	if err != nil {
		return Request{}, err
	}
	if found == nil {
		return Request{}, ErrNoRequest
	}
	return *found, nil
}

// Requests are all requests kept, oldest first.
func (s *Store) Requests(ctx context.Context) ([]Request, error) {
	var all []Request
	err := s.read(ctx, func(c *contents) {
		for _, r := range c.Requests {
			all = append(all, r.clone())
		}
	})
	return all, err
}

// move edits one request that is in the state from.
func (s *Store) move(ctx context.Context, id string, from RequestState, does effect, edit func(*Request)) (Request, error) {
	var out Request
	err := s.change(ctx, func(c *contents) (effect, error) {
		r := c.request(id)
		if r == nil {
			return unchanged, ErrNoRequest
		}
		if r.State != from {
			return unchanged, ErrNotWaiting
		}
		edit(r)
		out = r.clone()
		return does, nil
	})
	return out, err
}

// Claim takes a waiting request to run it. Of any number of callers one gets it. With ErrCounter it
// is claimed and must not run.
func (s *Store) Claim(ctx context.Context, id, by, note string) (Request, error) {
	return s.move(ctx, id, Waiting, widens, func(r *Request) { r.State, r.By, r.Note = Acting, by, plain(note) })
}

// Release puts a claimed request back to wait, when nothing was done.
func (s *Store) Release(ctx context.Context, id string) (Request, error) {
	return s.move(ctx, id, Acting, narrows, func(r *Request) { r.State, r.By, r.Note = Waiting, "", "" })
}

// Finish ends a claimed request.
func (s *Store) Finish(ctx context.Context, id string, state RequestState, outcome string) (Request, error) {
	now := s.now()
	return s.move(ctx, id, Acting, narrows, func(r *Request) { r.end(state, outcome, now) })
}

// Close ends a waiting request, as refused or withdrawn.
func (s *Store) Close(ctx context.Context, id string, state RequestState, by, note string) (Request, error) {
	now := s.now()
	return s.move(ctx, id, Waiting, narrows, func(r *Request) {
		r.end(state, "", now)
		r.By, r.Note = by, plain(note)
	})
}

// Changed is closed at the next change of what the store holds.
func (s *Store) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.changed == nil {
		s.changed = make(chan struct{})
	}
	return s.changed
}

// wake tells those waiting on Changed. The caller holds the lock.
func (s *Store) wake() {
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}
