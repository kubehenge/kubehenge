package assist

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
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

const (
	// GrantMaxAge is the longest a grant lasts.
	GrantMaxAge = 90 * 24 * time.Hour
	accessLife  = time.Hour
	refreshIdle = 30 * 24 * time.Hour
	// refreshGrace lets two windows of one client race without ending the grant.
	refreshGrace = time.Minute
	secretBytes  = 32
)

var (
	// ErrNoGrant says that no live grant answers to what was given.
	ErrNoGrant = errors.New("no such grant")
	errSwitch  = errors.New("no such switch or state")
)

// Grant is what one person lets one assistant do.
type Grant struct {
	ID       string           `json:"id"`
	Person   string           `json:"person"`
	Name     string           `json:"name"`
	Made     Made             `json:"made"`
	Switches map[string]State `json:"switches"`
	// AllowedAt says when each switch was last set to allowed.
	AllowedAt map[string]time.Time `json:"allowedAt"`
	Created   time.Time            `json:"created"`
	Ends      time.Time            `json:"ends"`
	LastUse   time.Time            `json:"lastUse"`
}

// NewGrant is what a person chose when connecting an assistant.
type NewGrant struct {
	Person string
	Name   string
	Made   Made
	// PVEToken is the Proxmox VE API token the assistant's calls run with.
	PVEToken string
	Switches map[string]State
	Ends     time.Time
}

// Issued are the secrets of a grant, shown once: a key, or an OAuth access and refresh token.
type Issued struct {
	Key     string
	Access  string
	Refresh string
}

type record struct {
	Grant
	PVE          []byte    `json:"pve"`
	KeyHash      []byte    `json:"keyHash,omitempty"`
	AccessHash   []byte    `json:"accessHash,omitempty"`
	RefreshHash  []byte    `json:"refreshHash,omitempty"`
	PreviousHash []byte    `json:"previousHash,omitempty"`
	AccessUntil  time.Time `json:"accessUntil"`
	RefreshUntil time.Time `json:"refreshUntil"`
	Rotated      time.Time `json:"rotated"`
}

func (g *Grant) clone() Grant {
	c := *g
	c.Switches, c.AllowedAt = maps.Clone(g.Switches), maps.Clone(g.AllowedAt)
	return c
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

// issueTokens replaces r's OAuth tokens.
func (r *record) issueTokens(now time.Time) Issued {
	var t Issued
	t.Access, r.AccessHash = newSecret("kha_")
	t.Refresh, r.RefreshHash = newSecret("khr_")
	r.AccessUntil, r.RefreshUntil = now.Add(accessLife), now.Add(refreshIdle)
	return t
}

func (c *contents) find(id string) *record {
	for _, r := range c.Grants {
		if r.ID == id {
			return r
		}
	}
	return nil
}

// Grants are all grants, ended by date or not.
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

// Add makes a grant. With ErrCounter the grant stands.
func (s *Store) Add(ctx context.Context, n *NewGrant) (Grant, Issued, error) {
	now := s.now()
	if n.Person == "" || n.Name == "" || n.PVEToken == "" || n.Made != ByKey && n.Made != ByOAuth {
		return Grant{}, Issued{}, errors.New("a grant needs a person, a name, a token and how it is made")
	}
	if !n.Ends.After(now) || n.Ends.After(now.Add(GrantMaxAge)) {
		return Grant{}, Issued{}, errors.New("a grant ends within 90 days")
	}
	r := &record{
		Grant: Grant{
			Person: n.Person, Name: n.Name, Made: n.Made, Created: now, Ends: n.Ends,
			Switches: map[string]State{}, AllowedAt: map[string]time.Time{},
		},
		PVE: []byte(n.PVEToken),
	}
	r.ID, _ = newSecret("")
	for name, state := range n.Switches {
		if !validSwitch(name, state) {
			return Grant{}, Issued{}, fmt.Errorf("%s: %w", name, errSwitch)
		}
		r.set(name, state, now)
	}
	var issued Issued
	if n.Made == ByKey {
		issued.Key, r.KeyHash = newSecret("khk_")
	} else {
		issued = r.issueTokens(now)
	}
	g := r.clone()
	err := s.change(ctx, false, func(c *contents) (bool, error) {
		c.Grants = append(c.Grants, r)
		c.Lost = nil
		return true, nil
	})
	if err != nil && !errors.Is(err, ErrCounter) {
		return Grant{}, Issued{}, err
	}
	return g, issued, err
}

// Authenticate finds the live grant of a key or access token and notes the use.
func (s *Store) Authenticate(ctx context.Context, secret string) (Grant, error) {
	hash, now := hashOf(secret), s.now()
	var g Grant
	err := s.use(ctx, func(c *contents) bool {
		for _, r := range c.Grants {
			key := subtle.ConstantTimeCompare(r.KeyHash, hash)
			access := subtle.ConstantTimeCompare(r.AccessHash, hash)
			if (key == 1 || access == 1 && now.Before(r.AccessUntil)) && now.Before(r.Ends) {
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

// Exchange trades a refresh token for new tokens, once. A second use after a minute ends the grant,
// whose id is then returned as ended. With ErrCounter the outcome stands.
func (s *Store) Exchange(ctx context.Context, refresh string) (Grant, Issued, []string, error) {
	hash, now := hashOf(refresh), s.now()
	var g Grant
	var issued Issued
	var ended []string
	err := s.change(ctx, true, func(c *contents) (bool, error) {
		for i, r := range c.Grants {
			current := subtle.ConstantTimeCompare(r.RefreshHash, hash)
			previous := subtle.ConstantTimeCompare(r.PreviousHash, hash)
			switch {
			case current == 1 && now.Before(r.RefreshUntil) && now.Before(r.Ends):
				r.PreviousHash, r.Rotated, r.LastUse = r.RefreshHash, now, now
				issued = r.issueTokens(now)
				g = r.clone()
				return true, nil
			case previous == 1 && now.Sub(r.Rotated) > refreshGrace:
				ended = []string{r.ID}
				c.Grants = slices.Delete(c.Grants, i, i+1)
				return true, nil
			}
		}
		return false, ErrNoGrant
	})
	if err == nil && g.ID == "" {
		err = ErrNoGrant
	}
	return g, issued, ended, err
}

func validSwitch(name string, state State) bool {
	a, ok := actionNamed(name)
	return ok && a.Switch && validState(a, state)
}

func (r *record) set(name string, state State, now time.Time) {
	r.Switches[name] = state
	if state == Allowed {
		r.AllowedAt[name] = now
	} else {
		delete(r.AllowedAt, name)
	}
}

// ranks orders the states of one switch.
var ranks = map[State]int{Off: 0, Approval: 1, On: 2, Allowed: 2}

// Raise sets switches a person chose anew, and starts the 8 hours of each set to allowed.
func (s *Store) Raise(ctx context.Context, id string, switches map[string]State) error {
	_, err := s.setSwitches(ctx, id, switches, false)
	return err
}

// Lower lowers switches and returns the grant's id when one changed. With ErrCounter it stands.
func (s *Store) Lower(ctx context.Context, id string, switches map[string]State) ([]string, error) {
	return s.setSwitches(ctx, id, switches, true)
}

func (s *Store) setSwitches(ctx context.Context, id string, switches map[string]State, lower bool) ([]string, error) { //nolint:revive // flag-parameter: the two directions share every check
	now := s.now()
	var changed []string
	err := s.change(ctx, lower, func(c *contents) (bool, error) {
		r := c.find(id)
		if r == nil || !lower && !now.Before(r.Ends) {
			return false, ErrNoGrant
		}
		write := false
		for name, state := range switches {
			old := cmp.Or(r.Switches[name], Off)
			step := ranks[state] - ranks[old]
			if !validSwitch(name, state) || lower && step > 0 || !lower && step < 0 {
				return false, fmt.Errorf("%s: %w", name, errSwitch)
			}
			// Raising to allowed again is how a person renews it.
			if step != 0 || !lower && state == Allowed {
				r.set(name, state, now)
				write = true
			}
		}
		if write {
			changed = []string{id}
		}
		return write, nil
	})
	return changed, err
}

// End ends a grant and returns its id when it was there. With ErrCounter it stands.
func (s *Store) End(ctx context.Context, id string) ([]string, error) {
	return s.end(ctx, func(r *record) bool { return r.ID == id })
}

// StopAll ends every grant of a person and returns their ids. With ErrCounter it stands.
func (s *Store) StopAll(ctx context.Context, person string) ([]string, error) {
	return s.end(ctx, func(r *record) bool { return r.Person == person })
}

// StopEveryone ends every grant and returns their ids. With ErrCounter it stands.
func (s *Store) StopEveryone(ctx context.Context) ([]string, error) {
	return s.end(ctx, func(*record) bool { return true })
}

func (s *Store) end(ctx context.Context, ends func(*record) bool) ([]string, error) {
	var ended []string
	err := s.change(ctx, true, func(c *contents) (bool, error) {
		c.Grants = slices.DeleteFunc(c.Grants, func(r *record) bool {
			if !ends(r) {
				return false
			}
			ended = append(ended, r.ID)
			return true
		})
		return len(ended) > 0, nil
	})
	return ended, err
}
