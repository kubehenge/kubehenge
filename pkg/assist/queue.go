package assist

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type RequestState string

const (
	Waiting   RequestState = "waiting"
	Delayed   RequestState = "delayed"
	Acting    RequestState = "acting"
	Done      RequestState = "done"
	Failed    RequestState = "failed"
	Refused   RequestState = "refused"
	Withdrawn RequestState = "withdrawn"
	Cancelled RequestState = "cancelled"
	Outdated  RequestState = "outdated"
	Unknown   RequestState = "unknown"
)

const (
	keptFor      = 24 * time.Hour
	refusedFor   = time.Hour
	maxWaiting   = 20
	maxReason    = 500
	keptFinished = 20
	cutOff       = "cut off by a restart"
)

var (
	ErrNoRequest      = errors.New("no such request")
	ErrNotWaiting     = errors.New("the request is no longer waiting")
	ErrRefusedBefore  = errors.New("this change was refused less than an hour ago")
	ErrTooManyWaiting = errors.New("20 requests already wait for this assistant")
	ErrLongReason     = errors.New("the reason is over 500 characters")
)

type Request struct {
	ID        string            `json:"id"`
	Grant     string            `json:"grant"`
	Assistant string            `json:"assistant"`
	Person    string            `json:"person"`
	Action    string            `json:"action"`
	Args      json.RawMessage   `json:"args"`
	Opened    json.RawMessage   `json:"opened,omitempty"`
	Reason    string            `json:"reason,omitempty"`
	Clusters  []string          `json:"clusters,omitempty"`
	Preview   json.RawMessage   `json:"preview"`
	Digest    string            `json:"digest"`
	Answers   map[string]string `json:"answers,omitempty"`
	Secrets   []string          `json:"secrets,omitempty"`
	State     RequestState      `json:"state"`
	Created   time.Time         `json:"created"`
	Finished  time.Time         `json:"finished,omitzero"`
	Loses     bool              `json:"loses,omitempty"`
	RunsAt    time.Time         `json:"runsAt,omitzero"`
	Backup    string            `json:"backup,omitempty"`
	By        string            `json:"by,omitempty"`
	Note      string            `json:"note,omitempty"`
	Outcome   string            `json:"outcome,omitempty"`
	Stopped   string            `json:"stopped,omitempty"`
	Held      string            `json:"held,omitempty"`
}

func (r *Request) Standing() string {
	switch {
	case r.Loses && r.State == Refused:
		return string(Cancelled)
	case r.Loses && r.State == Done && r.By == "":
		return "ran after " + strconv.Itoa(int(LossDelay.Minutes())) + " minutes, not cancelled"
	}
	return string(r.State)
}

func (r *Request) Open() bool { return r.pending() || r.State == Acting }

func (r *Request) clone() Request {
	c := *r
	c.Args, c.Preview, c.Opened = slices.Clone(r.Args), slices.Clone(r.Preview), slices.Clone(r.Opened)
	c.Clusters, c.Secrets = slices.Clone(r.Clusters), slices.Clone(r.Secrets)
	c.Answers = maps.Clone(r.Answers)
	return c
}

func (r *Request) end(state RequestState, outcome string, now time.Time) {
	r.State, r.Outcome, r.Finished = state, outcome, now
}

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

func (c *contents) cancel(match func(*Request) bool, why string, now time.Time) {
	for _, r := range c.Requests {
		if !r.Open() || !match(r) {
			continue
		}
		if r.State == Acting {
			r.Stopped = why
		} else {
			r.end(Cancelled, why, now)
		}
	}
}

func effectOf(action string, args json.RawMessage) []byte {
	var a Args
	if json.Unmarshal(args, &a) != nil {
		return args
	}
	r, err := ReplayOf(action, &a)
	if err != nil {
		return args
	}
	return []byte(r.Method + " " + r.Path + " " + string(r.Body))
}

func sameAnswers(a, b map[string]string) bool {
	chosen := func(m map[string]string) map[string]string {
		c := maps.Clone(m)
		delete(c, AnswerAskedAgain)
		return c
	}
	return maps.Equal(chosen(a), chosen(b))
}

func (c *contents) admit(n *Request, now time.Time) (*Request, bool, error) {
	waiting := 0
	does := effectOf(n.Action, n.Args)
	for _, r := range c.Requests {
		same := r.Person == n.Person && r.Action == n.Action && bytes.Equal(effectOf(r.Action, r.Args), does)
		switch {
		case same && r.Grant == n.Grant && r.Open() && sameAnswers(r.Answers, n.Answers):
			return r, true, nil
		case same && r.State == Refused && now.Sub(r.Finished) < refusedFor && n.Answers[AnswerAskedAgain] != "yes":
			return nil, false, ErrRefusedBefore
		case r.pending() && r.Grant == n.Grant:
			waiting++
		}
	}
	if n.State != Acting && waiting >= maxWaiting {
		return nil, false, ErrTooManyWaiting
	}
	return nil, false, nil
}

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
		if g == nil || g.Stopped {
			return unchanged, ErrNoGrant
		}
		r.ID, r.Person, r.Assistant, r.Created = id, g.Person, g.Name, now
		if r.State == Delayed {
			r.Loses, r.RunsAt = true, now.Add(LossDelay)
		}
		open, found, err := c.admit(&r, now)
		if err != nil {
			return unchanged, err
		}
		if found {
			out = open.clone()
			return unchanged, nil
		}
		c.Requests = append(c.Requests, &r)
		if r.State == Delayed {
			if s.began == nil {
				s.began = map[string]time.Time{}
			}
			s.began[r.ID] = now
		}
		out, added = r.clone(), true
		return widens, nil
	})
	if errors.Is(err, ErrCounter) && (!added || out.State != Acting) {
		err = nil
	}
	if err != nil && !errors.Is(err, ErrCounter) {
		return Request{}, false, err
	}
	return out, added, err
}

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

func (s *Store) Requests(ctx context.Context) ([]Request, error) {
	var all []Request
	err := s.read(ctx, func(c *contents) {
		for _, r := range c.Requests {
			all = append(all, r.clone())
		}
	})
	return all, err
}

func (s *Store) move(ctx context.Context, id string, does effect, edit func(*Request), from ...RequestState) (Request, error) {
	var out Request
	err := s.change(ctx, func(c *contents) (effect, error) {
		r := c.request(id)
		if r == nil {
			return unchanged, ErrNoRequest
		}
		if !slices.Contains(from, r.State) {
			return unchanged, ErrNotWaiting
		}
		edit(r)
		out = r.clone()
		return does, nil
	})
	return out, err
}

func (s *Store) Claim(ctx context.Context, id, by, note string) (Request, error) {
	return s.move(ctx, id, widens, func(r *Request) { r.State, r.By, r.Note, r.Held = Acting, by, plain(note), "" }, Waiting, Delayed)
}

type Later struct {
	Why      string
	Keep     bool
	Preview  json.RawMessage
	Digest   string
	Secrets  []string
	Clusters []string
	Backup   *string
	RunsAt   time.Time
}

func (s *Store) Postpone(ctx context.Context, id string, l *Later) (Request, error) {
	now := s.now()
	return s.move(ctx, id, narrows, func(r *Request) {
		if r.Stopped != "" {
			r.end(Cancelled, r.Stopped, now)
			return
		}
		if l.Preview != nil {
			r.Preview, r.Digest, r.Secrets, r.Clusters = l.Preview, l.Digest, l.Secrets, l.Clusters
		}
		if l.Backup != nil {
			r.Backup = *l.Backup
		}
		if r.RunsAt.IsZero() {
			r.RunsAt = l.RunsAt
		}
		switch {
		case !l.Keep:
			r.By, r.Note = "", ""
			r.hold(l.Why)
		case r.By == "" && !r.RunsAt.IsZero():
			r.State, r.Held = Delayed, l.Why
		default:
			r.hold(l.Why)
		}
	}, Acting)
}

func (s *Store) Answer(ctx context.Context, id, name, value string) (Request, error) {
	return s.move(ctx, id, narrows, func(r *Request) {
		if r.Answers == nil {
			r.Answers = map[string]string{}
		}
		r.Answers[name] = value
	}, Waiting, Delayed)
}

func (s *Store) Finish(ctx context.Context, id string, state RequestState, outcome string) (Request, error) {
	now := s.now()
	return s.move(ctx, id, narrows, func(r *Request) { r.end(state, outcome, now) }, Acting)
}

func (s *Store) Close(ctx context.Context, id string, state RequestState, by, note string) (Request, error) {
	now := s.now()
	return s.move(ctx, id, narrows, func(r *Request) {
		r.end(state, "", now)
		r.By, r.Note, r.Held = by, plain(note), ""
	}, Waiting, Delayed)
}

func (s *Store) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.changed == nil {
		s.changed = make(chan struct{})
	}
	return s.changed
}

func (s *Store) wake() {
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}
