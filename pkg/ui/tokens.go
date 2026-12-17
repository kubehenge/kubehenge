package ui

import (
	"crypto/sha256"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

const tokenPrefix = "PVEAPIToken=" //nolint:gosec // the header's scheme, not a credential

const tokenRecheck = time.Minute

type tokenUsers struct {
	mu   sync.Mutex
	seen map[[sha256.Size]byte]tokenSeen
}

type tokenSeen struct {
	ticket *pve.Ticket
	until  time.Time
}

const maxTokensSeen = 1024

func (s *Server) tokenUser(w http.ResponseWriter, r *http.Request, token string) *pve.Ticket {
	key := sha256.Sum256([]byte(token))
	now := time.Now()
	s.tokens.mu.Lock()
	seen, ok := s.tokens.seen[key]
	s.tokens.mu.Unlock()
	if ok && now.Before(seen.until) {
		return seen.ticket
	}
	id := redactToken(token)
	done, allowed := s.limiter.reserve(signInCounts(id, r)...)
	if !allowed {
		writeError(w, http.StatusTooManyRequests, "too many failed sign-ins. Try again later")
		return nil
	}
	ticket, err := s.Accounts.TokenUser(r.Context(), token)
	done(errors.Is(err, pve.ErrAuthentication))
	if err != nil {
		if errors.Is(err, pve.ErrAuthentication) {
			s.Log.Info("API token refused", "token", id, "address", clientAddress(r))
			writeError(w, http.StatusUnauthorized, "Proxmox VE refused the API token")
			return nil
		}
		s.anonymousProxmoxError(w, r, err)
		return nil
	}
	s.tokens.mu.Lock()
	defer s.tokens.mu.Unlock()
	if s.tokens.seen == nil || len(s.tokens.seen) >= maxTokensSeen {
		s.tokens.seen = map[[sha256.Size]byte]tokenSeen{}
	}
	s.tokens.seen[key] = tokenSeen{ticket: ticket, until: now.Add(tokenRecheck)}
	return ticket
}

func redactToken(token string) string {
	id, _, named := strings.Cut(token, "=")
	if !named {
		return ""
	}
	return id
}
