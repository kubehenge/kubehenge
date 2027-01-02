package ui

import (
	"crypto/rand"
	"maps"
	"sync"
	"time"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

const formSignInLife = 10 * time.Minute

type signInAt struct {
	person, address, ca string
	insecure            bool
}

type formSignIn struct {
	at     signInAt
	host   *pve.Accounts
	ticket *pve.Ticket
	until  time.Time
}

// formSignIns keeps the sign-in of a form in memory for the add that follows, as a one-time code signs in once.
type formSignIns struct {
	mu   sync.Mutex
	held map[string]*formSignIn
}

func (f *formSignIns) keep(s *formSignIn) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	if f.held == nil {
		f.held = map[string]*formSignIn{}
	}
	maps.DeleteFunc(f.held, func(_ string, old *formSignIn) bool { return now.After(old.until) })
	handle := rand.Text()
	s.until = now.Add(formSignInLife)
	f.held[handle] = s
	return handle
}

// take hands a sign-in out once, to the same person for the same Proxmox VE and trust.
func (f *formSignIns) take(handle string, at signInAt) (*formSignIn, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.held[handle]
	if !ok || s.at != at || time.Now().After(s.until) {
		return nil, false
	}
	delete(f.held, handle)
	return s, true
}
