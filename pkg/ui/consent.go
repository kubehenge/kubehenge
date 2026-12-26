package ui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/kubehenge/kubehenge/pkg/oauth"
)

// serveOAuth serves the OAuth server's paths, which no session or cookie reaches.
func (s *Server) serveOAuth(w http.ResponseWriter, r *http.Request) {
	if s.oauth == nil {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), assistantTimeout)
	defer cancel()
	s.oauth.ServeHTTP(w, r.WithContext(ctx))
}

type consentView struct {
	Client   string `json:"client"`
	Redirect string `json:"redirect"`
	Onward   string `json:"onward"`
	// Again names the assistant this sign-in goes back to.
	Again         string `json:"again,omitempty"`
	ForbidAllowed bool   `json:"forbidAllowed"`
}

func (s *Server) pendingConsent(w http.ResponseWriter, r *http.Request, u user) {
	if s.oauth == nil {
		s.consentError(w, r, oauth.ErrNoRequest)
		return
	}
	req, err := s.oauth.Pending(r.PathValue("id"), person(u))
	if err != nil {
		s.consentError(w, r, err)
		return
	}
	v := consentView{Client: req.Name, Redirect: req.Host, Onward: req.Onward, ForbidAllowed: s.noAllowed(r.Context())}
	if s.grants != nil {
		if again, err := s.signedOutOf(r.Context(), person(u), req.ClientID, req.Name); err == nil && again != nil {
			v.Again = again.Name
		}
	}
	writeJSON(w, http.StatusOK, v)
}

// decideConsent allows or denies a waiting request.
func (s *Server) decideConsent(w http.ResponseWriter, r *http.Request, u user) {
	var req struct {
		Allow bool `json:"allow"`
		grantRequest
	}
	if !readJSON(w, r, &req) {
		return
	}
	if s.oauth == nil {
		s.consentError(w, r, oauth.ErrNoRequest)
		return
	}
	id, ctx := r.PathValue("id"), r.Context()
	var answer json.RawMessage
	if req.Allow {
		if why := s.oauthStopped(); why != "" {
			s.assistantError(w, r, conflict(why))
			return
		}
		pending, err := s.oauth.Pending(id, person(u))
		if err != nil {
			s.consentError(w, r, err)
			return
		}
		if req.Name == "" {
			req.Name = pending.Name
		}
		if problem := req.problem(s.now()); problem != "" {
			writeError(w, http.StatusUnprocessableEntity, problem)
			return
		}
		if answer, err = json.Marshal(&req.grantRequest); err != nil {
			s.consentError(w, r, err)
			return
		}
		ctx = context.WithValue(ctx, consentKey{}, u)
	}
	location, err := s.oauth.Finish(ctx, id, person(u), req.Allow, answer)
	if err != nil {
		s.consentError(w, r, err)
		return
	}
	s.Log.InfoContext(ctx, "assistant sign-in decided", "user", u.ticket.Username, "allow", req.Allow)
	writeJSON(w, http.StatusOK, map[string]string{"location": location})
}

func (s *Server) consentError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, oauth.ErrNoRequest):
		writeError(w, http.StatusNotFound, "no such request")
	case errors.Is(err, oauth.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "Sign-in is unavailable. Try again")
	default:
		s.assistantError(w, r, err)
	}
}
