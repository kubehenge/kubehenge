package assist

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"
)

// Made is how a grant was made.
type Made string

// The ways a grant is made.
const (
	ByKey   Made = "key"
	ByOAuth Made = "oauth"
)

const secretBytes = 32

var (
	// ErrNoGrant says that no live grant answers to what was given.
	ErrNoGrant = errors.New("no such grant")
	// ErrSwitch is a switch or state that does not exist.
	ErrSwitch = errors.New("no such switch or state")
	// ErrEnds says that the end date has passed.
	ErrEnds = errors.New("the end date has passed")
)

// Loss is when an allowed change that loses something runs.
type Loss string

// When an allowed change that loses something runs.
const (
	LossNow  Loss = "now"
	LossWait Loss = "wait"
	LossAsk  Loss = "ask"
)

// Grant is what one person lets one assistant do.
type Grant struct {
	ID     string `json:"id"`
	Person string `json:"person"`
	Name   string `json:"name"`
	Made   Made   `json:"made"`
	// Client is the OAuth client id the grant was made for.
	Client string `json:"client,omitempty"`
	// Tokens is what the OAuth server keeps of its tokens, which holds no secret.
	Tokens   json.RawMessage  `json:"tokens,omitempty"`
	Switches map[string]State `json:"switches"`
	Loss     Loss             `json:"loss,omitempty"`
	Created  time.Time        `json:"created"`
	// Ends is zero for a grant without an end date.
	Ends    time.Time `json:"ends,omitzero"`
	LastUse time.Time `json:"lastUse"`
	// Stopped keeps the grant but lets nothing through until it is started.
	Stopped bool `json:"stopped,omitempty"`
}

// NewGrant is what a person chose when connecting an assistant.
type NewGrant struct {
	Person string
	Name   string
	Made   Made
	Client string
	// PVEToken is the Proxmox VE API token the assistant's calls run with.
	PVEToken string
	Switches map[string]State
	Loss     Loss
	Ends     time.Time
}

type record struct {
	Grant

	PVE     []byte `json:"pve"`
	KeyHash []byte `json:"keyHash,omitempty"`
}

func newSecret(prefix string) (string, []byte) {
	b := make([]byte, secretBytes)
	_, _ = rand.Read(b) // crypto/rand.Read never fails
	secret := prefix + base64.RawURLEncoding.EncodeToString(b)
	return secret, hashOf(secret)
}

func hashOf(secret string) []byte {
	h := sha256.Sum256([]byte(secret))
	return h[:]
}

func (c *contents) find(id string) *record {
	for _, r := range c.Grants {
		if r.ID == id {
			return r
		}
	}
	return nil
}

// Grants are all live grants, the stopped ones included.
func (s *Store) Grants(ctx context.Context) ([]Grant, error) {
	var all []Grant
	err := s.read(ctx, func(c *contents) {
		for _, r := range c.Grants {
			all = append(all, r.clone())
		}
	})
	return all, err
}

// Grant is the grant with this id.
func (s *Store) Grant(ctx context.Context, id string) (*Grant, error) {
	var found *Grant
	err := s.read(ctx, func(c *contents) {
		if r := c.find(id); r != nil {
			g := r.clone()
			found = &g
		}
	})
	if err == nil && found == nil {
		err = ErrNoGrant
	}
	return found, err
}

// PVEToken is the Proxmox VE API token of a grant.
func (s *Store) PVEToken(ctx context.Context, id string) (string, error) {
	var token string
	err := s.read(ctx, func(c *contents) {
		if r := c.find(id); r != nil {
			token = string(r.PVE)
		}
	})
	if err == nil && token == "" {
		err = ErrNoGrant
	}
	return token, err
}

// Add makes a grant and, when it is made by key, its key. With ErrCounter the grant stands.
func (s *Store) Add(ctx context.Context, n *NewGrant) (Grant, string, error) {
	now := s.now()
	if n.Person == "" || n.Name == "" || n.PVEToken == "" || n.Made != ByKey && n.Made != ByOAuth {
		return Grant{}, "", errors.New("a grant needs a person, a name, a token and how it is made")
	}
	if !n.Ends.IsZero() && !n.Ends.After(now) {
		return Grant{}, "", ErrEnds
	}
	r := &record{
		Person: n.Person, Name: n.Name, Made: n.Made, Client: n.Client, Created: now, Ends: n.Ends,
		Switches: map[string]State{}, Loss: n.Loss, PVE: []byte(n.PVEToken),
	}
	r.ID, _ = newSecret("")
	for name, state := range n.Switches {
		if !validSwitch(name, state) {
			return Grant{}, "", fmt.Errorf("%s: %w", name, ErrSwitch)
		}
		r.Switches[name] = state
	}
	var key string
	if n.Made == ByKey {
		key, r.KeyHash = newSecret("khk_")
	}
	g := r.clone()
	err := s.change(ctx, func(c *contents) (effect, error) {
		c.Grants = append(c.Grants, r)
		c.Lost = nil
		return widens, nil
	})
	if err != nil && !errors.Is(err, ErrCounter) {
		return Grant{}, "", err
	}
	return g, key, err
}

// Authenticate finds the live grant of a key and notes the use.
func (s *Store) Authenticate(ctx context.Context, secret string) (Grant, error) {
	hash, now := hashOf(secret), s.now()
	var g Grant
	err := s.use(ctx, func(c *contents) bool {
		for _, r := range c.Grants {
			if subtle.ConstantTimeCompare(r.KeyHash, hash) == 1 && !r.Stopped {
				stale := now.Sub(r.LastUse) >= time.Minute
				if stale {
					r.LastUse = now
				}
				g = r.clone()
				return stale
			}
		}
		return false
	})
	if err == nil && g.ID == "" {
		err = ErrNoGrant
	}
	return g, err
}

// SaveTokens keeps the tokens of a grant made through OAuth. With ErrCounter they are kept.
func (s *Store) SaveTokens(ctx context.Context, id string, tokens json.RawMessage) error {
	return s.change(ctx, func(c *contents) (effect, error) {
		r := c.find(id)
		if r == nil || r.Made != ByOAuth {
			return unchanged, ErrNoGrant
		}
		r.Tokens = tokens
		return widens, nil
	})
}

func validSwitch(name string, state State) bool {
	a, ok := actionNamed(name)
	return ok && a.Switch && validState(a, state)
}

// The ranks order the states of one switch.
const (
	rankOff = iota
	rankAsk
	rankRun
)

var ranks = map[State]int{Off: rankOff, Approval: rankAsk, On: rankRun, Allowed: rankRun}

// direction is the sign of the steps a change of switches may take.
type direction int

const (
	lowering direction = -1
	raising  direction = 1
)

// apply sets the switches in one direction and says whether that wrote any.
func (r *record) apply(switches map[string]State, way direction) (bool, error) {
	wrote := false
	for name, state := range switches {
		step := ranks[state] - ranks[cmp.Or(r.Switches[name], Off)]
		if !validSwitch(name, state) || step*int(way) < 0 {
			return false, fmt.Errorf("%s: %w", name, ErrSwitch)
		}
		if step != 0 {
			r.Switches[name] = state
			wrote = true
		}
	}
	return wrote, nil
}

// Split parts the switches asked for into those that lower the grant and those that raise it.
func (g *Grant) Split(switches map[string]State) (map[string]State, map[string]State, error) {
	lower, raise := map[string]State{}, map[string]State{}
	for name, state := range switches {
		if !validSwitch(name, state) {
			return nil, nil, fmt.Errorf("%s: %w", name, ErrSwitch)
		}
		switch step := ranks[state] - ranks[cmp.Or(g.Switches[name], Off)]; {
		case step < 0:
			lower[name] = state
		case step > 0:
			raise[name] = state
		}
	}
	return lower, raise, nil
}

func (g *Grant) clone() Grant {
	c := *g
	c.Switches = maps.Clone(g.Switches)
	c.Tokens = slices.Clone(g.Tokens)
	return c
}

// EndUnused ends every grant made through OAuth before then that never got tokens. With ErrCounter
// it stands.
func (s *Store) EndUnused(ctx context.Context, before time.Time) ([]string, error) {
	return s.endWhere(ctx, func(r *record) bool {
		return r.Made == ByOAuth && len(r.Tokens) == 0 && r.Created.Before(before)
	})
}

// Raise sets switches a person chose anew.
func (s *Store) Raise(ctx context.Context, id string, switches map[string]State) error {
	_, err := s.setSwitches(ctx, id, switches, raising)
	return err
}

// Lower lowers switches and returns the grant's id when one changed. With ErrCounter it stands.
func (s *Store) Lower(ctx context.Context, id string, switches map[string]State) ([]string, error) {
	return s.setSwitches(ctx, id, switches, lowering)
}

func (s *Store) setSwitches(ctx context.Context, id string, switches map[string]State, way direction) ([]string, error) {
	now := s.now()
	var changed []string
	err := s.change(ctx, func(c *contents) (effect, error) {
		r := c.find(id)
		if r == nil {
			return unchanged, ErrNoGrant
		}
		before := maps.Clone(r.Switches)
		wrote, err := r.apply(switches, way)
		if err != nil || !wrote {
			return unchanged, err
		}
		changed = []string{id}
		if way == lowering {
			c.cancel(func(q *Request) bool {
				return q.Grant == id && r.Switches[q.Action] != before[q.Action] && r.State(q.Action) == Off
			}, "this was switched off", now)
			for _, q := range c.Requests {
				if q.Grant == id && q.State == Delayed && r.Switches[q.Action] != before[q.Action] {
					q.hold("this now asks you first")
				}
			}
			return narrows, nil
		}
		return widens, nil
	})
	return changed, err
}

// SetLoss changes when an allowed loss runs. With ErrCounter it stands.
func (s *Store) SetLoss(ctx context.Context, id string, loss Loss) error {
	return s.change(ctx, func(c *contents) (effect, error) {
		r := c.find(id)
		if r == nil {
			return unchanged, ErrNoGrant
		}
		if r.Loss == loss {
			return unchanged, nil
		}
		was := r.Loss
		r.Loss = loss
		if loss == LossAsk {
			for _, q := range c.Requests {
				if q.Grant == id && q.State == Delayed {
					q.hold("changes that lose data now ask you first")
				}
			}
		}
		if loss == LossNow || was == LossAsk {
			return widens, nil
		}
		return narrows, nil
	})
}

// End ends a grant and returns its id when it was there. With ErrCounter it stands.
func (s *Store) End(ctx context.Context, id string) ([]string, error) {
	return s.endWhere(ctx, func(r *record) bool { return r.ID == id })
}

// EndEveryone ends every grant and returns their ids. With ErrCounter it stands.
func (s *Store) EndEveryone(ctx context.Context) ([]string, error) {
	return s.endWhere(ctx, func(*record) bool { return true })
}

// Stop stops a grant until it is started and returns its id when it ran. With ErrCounter it stands.
func (s *Store) Stop(ctx context.Context, id string) ([]string, error) {
	return s.stopWhere(ctx, func(r *record) bool { return r.ID == id })
}

// StopAll stops every grant of a person and returns their ids. With ErrCounter it stands.
func (s *Store) StopAll(ctx context.Context, person string) ([]string, error) {
	return s.stopWhere(ctx, func(r *record) bool { return r.Person == person })
}

// StopEveryone stops every grant and returns their ids. With ErrCounter it stands.
func (s *Store) StopEveryone(ctx context.Context) ([]string, error) {
	return s.stopWhere(ctx, func(*record) bool { return true })
}

func (s *Store) stopWhere(ctx context.Context, stops func(*record) bool) ([]string, error) {
	var stopped []string
	err := s.change(ctx, func(c *contents) (effect, error) {
		for _, r := range c.Grants {
			if !r.Stopped && stops(r) {
				r.Stopped = true
				stopped = append(stopped, r.ID)
			}
		}
		c.cancel(func(q *Request) bool { return slices.Contains(stopped, q.Grant) }, "the assistant was stopped", s.now())
		if len(stopped) == 0 {
			return unchanged, nil
		}
		return narrows, nil
	})
	return stopped, err
}

// Start lets a stopped grant through again. With ErrCounter it stands.
func (s *Store) Start(ctx context.Context, id string) error {
	return s.edit(ctx, id, func(r *record) { r.Stopped = false })
}

// SetEnds sets a grant's end date, zero for none. With ErrCounter it stands.
func (s *Store) SetEnds(ctx context.Context, id string, ends time.Time) error {
	if !ends.IsZero() && !ends.After(s.now()) {
		return ErrEnds
	}
	return s.edit(ctx, id, func(r *record) { r.Ends = ends })
}

// NewKey replaces the key of a grant made by key. With ErrCounter the new key stands.
func (s *Store) NewKey(ctx context.Context, id string) (string, error) {
	key, hash := newSecret("khk_")
	err := s.change(ctx, func(c *contents) (effect, error) {
		r := c.find(id)
		if r == nil || r.Made != ByKey {
			return unchanged, ErrNoGrant
		}
		r.KeyHash = hash
		return widens, nil
	})
	if err != nil && !errors.Is(err, ErrCounter) {
		return "", err
	}
	return key, err
}

// SetClient names the OAuth client that holds a grant.
func (s *Store) SetClient(ctx context.Context, id, client string) error {
	return s.edit(ctx, id, func(r *record) { r.Client = client })
}

func (s *Store) edit(ctx context.Context, id string, f func(*record)) error {
	return s.change(ctx, func(c *contents) (effect, error) {
		r := c.find(id)
		if r == nil {
			return unchanged, ErrNoGrant
		}
		f(r)
		return widens, nil
	})
}

func (s *Store) endWhere(ctx context.Context, ends func(*record) bool) ([]string, error) {
	var ended []string
	err := s.change(ctx, func(c *contents) (effect, error) {
		c.Grants = slices.DeleteFunc(c.Grants, func(r *record) bool {
			if !ends(r) {
				return false
			}
			ended = append(ended, r.ID)
			return true
		})
		c.cancel(func(q *Request) bool { return slices.Contains(ended, q.Grant) }, "the assistant's access ended", s.now())
		if len(ended) == 0 {
			return unchanged, nil
		}
		return narrows, nil
	})
	return ended, err
}
