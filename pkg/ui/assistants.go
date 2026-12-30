package ui

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/release"
)

const (
	// assistantTokenPrefix starts the name of every Proxmox VE token made for a grant.
	assistantTokenPrefix = "kubehenge-mcp-" //nolint:gosec // the start of token names, no secret
	tokenSuffixBytes     = 8
	assistantNameMax     = 64
)

// assistantRoutes are the routes of AI assistants.
func (s *Server) assistantRoutes(mux router) {
	mux.HandleFunc("GET /api/assistants/actions", s.signedIn(assistantActions))
	s.requestRoutes(mux)
	mux.HandleFunc("GET /api/assistants", s.signedIn(bounded(s.listAssistants)))
	mux.HandleFunc("POST /api/assistants", s.withGrants(s.addAssistant))
	mux.HandleFunc("PUT /api/assistants/{id}/switches", s.withGrants(s.setAssistantSwitches))
	mux.HandleFunc("DELETE /api/assistants/{id}", s.withGrants(s.endAssistant))
	mux.HandleFunc("PUT /api/assistants/{id}/stopped", s.withGrants(s.setAssistantStopped))
	mux.HandleFunc("PUT /api/assistants/{id}/ends", s.withGrants(s.setAssistantEnds))
	mux.HandleFunc("PUT /api/assistants/{id}/key", s.withGrants(s.newAssistantKey))
	mux.HandleFunc("POST /api/assistants/stop", s.withGrants(s.stopAssistants))
	mux.HandleFunc("POST /api/assistants/stop-all", s.withGrants(s.stopAllAssistants))
	mux.HandleFunc("PUT /api/assistants/policy", s.withGrants(s.setAssistantPolicy))
	mux.HandleFunc("GET /api/assistants/consent/{id}", s.withGrants(s.pendingConsent))
	mux.HandleFunc("POST /api/assistants/consent/{id}", s.withGrants(s.decideConsent))
	mux.HandleFunc("PUT /api/clusters/{namespace}/{name}/assistants", s.managed(s.setAssistantsReadOnly))
	mux.HandleFunc("/.well-known/", s.serveOAuth)
	mux.HandleFunc("/oauth/", s.serveOAuth)
}

type signedInHandler = func(http.ResponseWriter, *http.Request, user)

// bounded gives a request's calls a deadline: a counter that is not kept is retried inside one.
func bounded(next signedInHandler) signedInHandler {
	return func(w http.ResponseWriter, r *http.Request, u user) {
		ctx, cancel := context.WithTimeout(r.Context(), assistantTimeout)
		defer cancel()
		next(w, r.WithContext(ctx), u)
	}
}

func (s *Server) withGrants(next signedInHandler) http.HandlerFunc {
	return s.signedIn(bounded(func(w http.ResponseWriter, r *http.Request, u user) {
		if s.grants == nil {
			writeError(w, http.StatusConflict, noAssistants)
			return
		}
		next(w, r, u)
	}))
}

const noAssistants = "Assistants need the appliance"

// conflict is why a change to assistants cannot be made now.
type conflict string

func (c conflict) Error() string { return string(c) }

const errAllowedForbidden conflict = "An administrator has every assistant ask first"

// refusedTokenError is Proxmox VE's refusal to make a grant's token.
type refusedTokenError struct{ err error }

func (r refusedTokenError) Error() string { return r.err.Error() }

func (s *Server) assistantError(w http.ResponseWriter, r *http.Request, err error) {
	var why conflict
	var refused refusedTokenError
	switch {
	case errors.Is(err, errStopUnsaved):
		s.Log.ErrorContext(r.Context(), "assistants failed", "error", err)
		writeError(w, http.StatusServiceUnavailable, "Stopped, but not saved: a restart undoes it")
	case errors.As(err, &why):
		writeError(w, http.StatusConflict, why.Error())
	case errors.As(err, &refused):
		s.proxmoxError(w, r, refused.err)
	case errors.Is(err, assist.ErrNoGrant):
		writeError(w, http.StatusNotFound, "no such assistant")
	case errors.Is(err, assist.ErrUnchecked):
		writeError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, assist.ErrSwitch), errors.Is(err, assist.ErrEnds):
		writeError(w, http.StatusUnprocessableEntity, err.Error())
	default:
		s.Log.ErrorContext(r.Context(), "assistants failed", "error", err)
		writeError(w, http.StatusServiceUnavailable, "The grants cannot be changed")
	}
}

// stands reports whether a change was made: one whose counter was not kept was.
func (s *Server) stands(ctx context.Context, err error) bool {
	if errors.Is(err, assist.ErrCounter) {
		s.Log.WarnContext(ctx, "assistants", "error", err)
		return true
	}
	return err == nil
}

// person is the user a request acts for, also when signed in with one of their API tokens.
func person(u user) string {
	name, _, _ := strings.Cut(u.ticket.Username, "!")
	return name
}

// inBrowser reports whether the user signed in here rather than for the command line, or approved
// this change, and answers when not.
func inBrowser(w http.ResponseWriter, u user) bool {
	if !u.approved && (u.session == nil || u.session.cli) {
		writeError(w, http.StatusForbidden, "A command-line session may only approve, refuse, lower, end and stop")
		return false
	}
	return true
}

func (s *Server) administrator(ctx context.Context, u user) (bool, error) {
	held, err := s.Accounts.Privileges(ctx, u.ticket, "/")
	if err != nil {
		return false, err //nolint:wrapcheck // proxmoxError reads Proxmox VE's own error
	}
	return held.Has(setupPrivileges...), nil
}

// viewOnly tells whether the user holds nothing to change a cluster with. A failed read offers all, as
// Proxmox VE still refuses what the user may not do.
func (s *Server) viewOnly(ctx context.Context, u user) bool {
	may, err := s.holdsInPool(ctx, u, privChange, privKubeconfig, privPower)
	return err == nil && !may
}

// assistantsStopped says why no assistant can connect, or nothing when one can.
func (s *Server) assistantsStopped(ctx context.Context) string {
	switch {
	case s.grants == nil:
		return noAssistants
	case s.upgrading():
		return "Kubehenge is upgrading"
	case s.currentKube() == nil:
		return "The management cluster is not set up yet"
	}
	// Any other failed read passes: it refuses only what needs the ban.
	if _, _, err := s.assistantsState(ctx); apierrors.IsNotFound(err) {
		return string(unreadState(err))
	}
	if _, err := s.grants.Lost(ctx); err != nil {
		s.Log.ErrorContext(ctx, "assistants: reading the grants", "error", err)
		return "The grants cannot be read"
	}
	return ""
}

func (s *Server) oauthStopped() string {
	switch {
	case s.oauth == nil:
		return "The OAuth key cannot be kept"
	case !strings.HasPrefix(s.PublicAddress(), "https://"):
		return "Set a public https address"
	}
	return ""
}

func (s *Server) privateCA() bool {
	if s.Certificate == nil {
		return false
	}
	served := s.Certificate.served()
	return served != nil && !publiclyTrusted(served.pair.Leaf, served.chain, s.now())
}

type grantView struct {
	assist.Grant

	Mine bool `json:"mine"`
	// ClientID is a sign-in's OAuth client id, by which its computer knows it.
	ClientID string `json:"clientId,omitempty"`
	// SignedOut is a sign-in whose tokens ended, which the same client signs in to again.
	SignedOut bool `json:"signedOut,omitempty"`
}

// shown is a grant without its tokens, its client by the name it registered.
func (s *Server) shown(g *assist.Grant, u user) grantView {
	v := grantView{Grant: *g, Mine: g.Person == person(u)}
	v.SignedOut = signedOut(g)
	v.Tokens = nil
	if g.Made == assist.ByOAuth {
		v.ClientID = g.Client
	}
	if s.oauth != nil && g.Made == assist.ByOAuth {
		if name := s.oauth.ClientName(g.Client); name != "" {
			v.Client = name
		}
	}
	return v
}

type assistantsView struct {
	Key           bool         `json:"key"`
	OAuth         bool         `json:"oauth"`
	Why           string       `json:"why,omitempty"`
	Address       string       `json:"address"`
	Version       string       `json:"version"`
	Fingerprint   string       `json:"fingerprint,omitempty"`
	PrivateCA     bool         `json:"privateCA"`
	Administrator bool         `json:"administrator"`
	ViewOnly      bool         `json:"viewOnly,omitempty"`
	ForbidAllowed bool         `json:"forbidAllowed"`
	Lost          *assist.Lost `json:"lost,omitempty"`
	Grants        []grantView  `json:"grants"`
	Restored      bool         `json:"restored,omitempty"`
	OldNodes      []string     `json:"oldNodes,omitempty"`
}

func (s *Server) listAssistants(w http.ResponseWriter, r *http.Request, u user) {
	ctx := r.Context()
	admin, err := s.administrator(ctx, u)
	if err != nil {
		s.proxmoxError(w, r, err)
		return
	}
	v := assistantsView{
		Address: strings.TrimSuffix(s.PublicAddress(), "/"), PrivateCA: s.privateCA(), Administrator: admin,
		Grants: []grantView{}, Version: release.Version, Fingerprint: s.pinned(r),
	}
	if v.Address == "" {
		v.Address = "https://" + r.Host
	}
	v.ViewOnly = !admin && s.viewOnly(ctx, u)
	v.Why = s.assistantsStopped(ctx)
	if v.Key = v.Why == ""; v.Key {
		v.Why = s.oauthStopped()
		v.OAuth = v.Why == ""
	}
	if s.grants != nil {
		v.ForbidAllowed = errors.Is(s.noAllowed(ctx), errAllowedForbidden)
		v.OldNodes = s.Accounts.OldAccessControl(ctx, u.ticket)
		if s.readAssistants(ctx, u, &v) && !r.URL.Query().Has("keepNotice") {
			restored, err := s.grants.SeeRestored(ctx, person(u))
			v.Restored = restored && s.stands(ctx, err)
		}
	}
	writeJSON(w, http.StatusOK, v)
}

// readAssistants adds what the grants hold, and tells false, adding nothing, while they cannot be read.
func (s *Server) readAssistants(ctx context.Context, u user, v *assistantsView) bool {
	grants, err := s.grants.Grants(ctx)
	if err != nil {
		return false
	}
	// The grants were just read, so these cannot fail to.
	v.Lost, _ = s.grants.Lost(ctx)
	for i := range grants {
		if g := s.shown(&grants[i], u); g.Mine || v.Administrator {
			v.Grants = append(v.Grants, g)
		}
	}
	return true
}

// sweepTokens deletes the user's Proxmox VE tokens of ours that no grant holds.
func (s *Server) sweepTokens(ctx context.Context, u user) {
	owner := tokenOwner(u)
	if owner == "" || s.grants == nil {
		return
	}
	s.making.Lock()
	defer s.making.Unlock()
	if err := s.deleteUnheld(ctx, u, owner); err != nil {
		s.Log.WarnContext(ctx, "assistants: deleting left-over API tokens", "user", owner, "error", err)
	}
}

func (s *Server) deleteUnheld(ctx context.Context, u user, owner string) error {
	listed, err := s.Accounts.ListTokens(ctx, u.ticket, owner)
	if err != nil {
		return err //nolint:wrapcheck // Proxmox VE's error says it
	}
	var names []string
	for i := range listed {
		if strings.HasPrefix(listed[i].Name, assistantTokenPrefix) {
			names = append(names, listed[i].Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	mark, err := s.grants.Mark(ctx)
	if err != nil {
		return err //nolint:wrapcheck // the store's error says it
	}
	grants, err := s.grants.Grants(ctx)
	if err != nil {
		return err //nolint:wrapcheck // the store's error says it
	}
	held := map[string]bool{}
	for i := range grants {
		if grants[i].Person != owner {
			continue
		}
		token, err := s.grants.PVEToken(ctx, grants[i].ID)
		if err != nil {
			return err //nolint:wrapcheck // the store's error says it
		}
		id, _, _ := strings.Cut(token, "=")
		_, name, _ := strings.Cut(id, "!")
		held[name] = true
	}
	for _, name := range names {
		if strings.HasPrefix(name, assistantTokenPrefix+mark+"-") && !held[name] {
			if err := s.Accounts.DeleteToken(ctx, u.ticket, owner, name); err != nil {
				return err //nolint:wrapcheck // Proxmox VE's error says it
			}
		}
	}
	return nil
}

// dropAssistants ends every assistant and deletes its Proxmox VE token, as far as the ticket's
// user may. A token that stays is named in the job.
func (s *Server) dropAssistants(ctx context.Context, ticket *pve.Ticket, j *appliance.Job) {
	if s.grants == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), assistantTimeout)
	defer cancel()
	const where = ". Delete it under Datacenter, Permissions, API Tokens"
	grants, err := s.grants.Grants(ctx)
	if err != nil {
		s.Log.ErrorContext(ctx, "assistants: reading the grants", "error", err)
		j.LeaveBehind("any API token whose name starts with " + assistantTokenPrefix + where)
		return
	}
	var tokens []string
	for i := range grants {
		token, unread := s.grants.PVEToken(ctx, grants[i].ID)
		id, _, _ := strings.Cut(token, "=")
		// A sign-in with an API token acts with that token, which is its owner's to keep.
		if unread == nil && strings.Contains(id, "!"+assistantTokenPrefix) {
			tokens = append(tokens, id)
		}
	}
	ids, err := s.grants.EndEveryone(ctx)
	if err = s.ended(ctx, ids, err); err != nil {
		s.Log.WarnContext(ctx, "assistants: removing them", "error", err)
	}
	for _, id := range tokens {
		owner, name, _ := strings.Cut(id, "!")
		err := s.Accounts.DeleteToken(ctx, ticket, owner, name)
		if err != nil && !pve.IsNoSuchToken(err) && !pve.IsNoSuchUser(err) {
			s.Log.WarnContext(ctx, "assistants: deleting an API token", "token", id, "error", err)
			j.LeaveBehind("API token " + id + where)
		}
	}
	s.sweepTokens(ctx, user{ticket: ticket})
}

// sweepSoon sweeps after a sign-in without making it wait.
func (s *Server) sweepSoon(ctx context.Context, ticket *pve.Ticket) {
	s.finishing.Go(func() {
		bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), assistantTimeout)
		defer cancel()
		s.sweepTokens(bounded, user{ticket: ticket})
	})
}

type grantRequest struct {
	Name     string                  `json:"name"`
	Switches map[string]assist.State `json:"switches"`
	Ends     time.Time               `json:"ends"`
	Loss     assist.Loss             `json:"loss"`
	// New asks for another assistant rather than the one this client is signed out of.
	New bool `json:"new,omitempty"`
}

func validLoss(l assist.Loss) bool {
	return l == "" || l == assist.LossNow || l == assist.LossWait || l == assist.LossAsk
}

func hidden(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }

func (g *grantRequest) problem(now time.Time) string {
	switch {
	case g.Name == "" || utf8.RuneCountInString(g.Name) > assistantNameMax || strings.ContainsFunc(g.Name, hidden):
		return "Name it in 1 to 64 characters"
	case !g.Ends.IsZero() && !g.Ends.After(now):
		return assist.ErrEnds.Error()
	case !validLoss(g.Loss):
		return "A change that loses data runs at once, waits or asks"
	}
	return ""
}

// connectAssistant makes a grant and the Proxmox VE token it acts with. With assist.ErrCounter it
// stands. A sign-in with an API token cannot make one, so the grant acts with that token.
func (s *Server) connectAssistant(ctx context.Context, u user, req *grantRequest, made assist.Made, client string) (assist.Grant, string, error) {
	var none assist.Grant
	if why := s.assistantsStopped(ctx); why != "" {
		return none, "", conflict(why)
	}
	banned := s.noAllowed(ctx)
	for _, state := range req.Switches {
		if banned != nil && state == assist.Allowed {
			return none, "", banned
		}
	}
	g, key, err := s.addGrant(ctx, u, req, made, client)
	if err != nil && !errors.Is(err, assist.ErrCounter) {
		s.sweepTokens(context.WithoutCancel(ctx), u)
	}
	return g, key, err
}

func (s *Server) addGrant(ctx context.Context, u user, req *grantRequest, made assist.Made, client string) (assist.Grant, string, error) {
	var none assist.Grant
	s.making.Lock()
	defer s.making.Unlock()
	token := u.ticket.Token
	if owner := tokenOwner(u); owner != "" {
		mark, err := s.grants.Mark(ctx)
		if err != nil {
			return none, "", err //nolint:wrapcheck // the store's error says it
		}
		suffix := make([]byte, tokenSuffixBytes)
		_, _ = rand.Read(suffix) // crypto/rand.Read never fails
		name := assistantTokenPrefix + mark + "-" + hex.EncodeToString(suffix)
		id, secret, err := s.Accounts.CreateToken(ctx, u.ticket, owner, name, "Kubehenge assistant: "+req.Name, 0, false)
		if err != nil {
			return none, "", refusedTokenError{err}
		}
		token = id + "=" + secret
	}
	g, key, err := s.grants.Add(ctx, &assist.NewGrant{
		Person: person(u), Name: req.Name, Made: made, Client: client, PVEToken: token,
		Switches: req.Switches, Ends: req.Ends, Loss: req.Loss,
	})
	return g, key, err //nolint:wrapcheck // the store's error says it
}

func (s *Server) addAssistant(w http.ResponseWriter, r *http.Request, u user) {
	var req grantRequest
	if !readJSON(w, r, &req) {
		return
	}
	if problem := req.problem(s.now()); problem != "" {
		writeError(w, http.StatusUnprocessableEntity, problem)
		return
	}
	g, key, err := s.connectAssistant(r.Context(), u, &req, assist.ByKey, "")
	if !s.stands(r.Context(), err) {
		s.assistantError(w, r, err)
		return
	}
	s.Log.InfoContext(r.Context(), "assistant connected", "user", u.ticket.Username, "assistant", g.Name)
	writeJSON(w, http.StatusCreated, map[string]any{"grant": s.shown(&g, u), "key": key})
}

// reachable is the grant of the request's id, for its owner or an administrator.
func (s *Server) reachable(w http.ResponseWriter, r *http.Request, u user) (*assist.Grant, bool) {
	g, err := s.grants.Grant(r.Context(), r.PathValue("id"))
	if err != nil {
		s.assistantError(w, r, err)
		return nil, false
	}
	if g.Person == person(u) {
		return g, true
	}
	admin, err := s.administrator(r.Context(), u)
	switch {
	case err != nil:
		s.proxmoxError(w, r, err)
	case !admin:
		s.assistantError(w, r, assist.ErrNoGrant)
	default:
		return g, true
	}
	return nil, false
}

func (s *Server) setAssistantSwitches(w http.ResponseWriter, r *http.Request, u user) {
	var req struct {
		Switches map[string]assist.State `json:"switches"`
		Loss     assist.Loss             `json:"loss"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if !validLoss(req.Loss) {
		writeError(w, http.StatusUnprocessableEntity, "A change that loses data runs at once, waits or asks")
		return
	}
	g, ok := s.reachable(w, r, u)
	if !ok {
		return
	}
	lower, raise, err := g.Split(req.Switches)
	if err != nil {
		s.assistantError(w, r, err)
		return
	}
	if len(raise) > 0 && !s.mayRaise(w, r, u, g, raise) {
		return
	}
	loosens := req.Loss == assist.LossNow && g.Loss != assist.LossNow ||
		req.Loss == assist.LossWait && g.Loss == assist.LossAsk
	if loosens && !mayLoosen(w, u, g) {
		return
	}
	ctx := r.Context()
	if err = s.keepSwitches(ctx, g.ID, req.Loss, lower, raise); err != nil {
		s.assistantError(w, r, err)
		return
	}
	if g, err = s.grants.Grant(ctx, g.ID); err != nil {
		s.assistantError(w, r, err)
		return
	}
	said := []any{"user", u.ticket.Username, "assistant", g.Name, "rights", rightsOf(g.Switches)}
	if req.Loss != "" {
		said = append(said, "deletions", req.Loss)
	}
	s.Log.InfoContext(ctx, "assistant rights changed", said...)
	writeJSON(w, http.StatusOK, map[string]any{"grant": s.shown(g, u)})
}

// rightsOf names the choice the switches match.
func rightsOf(switches map[string]assist.State) string {
	for _, c := range assist.Choices {
		if !slices.ContainsFunc(assist.Actions, func(a assist.Action) bool {
			return a.Switch && cmp.Or(switches[a.Name], assist.Off) != c.States[a.Category]
		}) {
			return c.Name
		}
	}
	return "Custom"
}

// keepSwitches stores what setAssistantSwitches checked. An empty part stays as it is.
func (s *Server) keepSwitches(ctx context.Context, id string, loss assist.Loss, lower, raise map[string]assist.State) error {
	if loss != "" {
		if err := s.grants.SetLoss(ctx, id, loss); !s.stands(ctx, err) {
			return err //nolint:wrapcheck // the store's own words
		}
	}
	if len(lower) > 0 {
		if _, err := s.grants.Lower(ctx, id, lower); !s.stands(ctx, err) {
			return err //nolint:wrapcheck // the store's own words
		}
	}
	if len(raise) > 0 {
		if err := s.grants.Raise(ctx, id, raise); !s.stands(ctx, err) {
			return err //nolint:wrapcheck // the store's own words
		}
	}
	return nil
}

// mayLoosen checks who lets a loss run sooner.
func mayLoosen(w http.ResponseWriter, u user, g *assist.Grant) bool {
	if g.Person != person(u) {
		writeError(w, http.StatusForbidden, "Only its owner changes this")
		return false
	}
	return inBrowser(w, u)
}

// mayRaise checks who raises, and takes renewals of a forbidden "allowed" out of raise.
func (s *Server) mayRaise(w http.ResponseWriter, r *http.Request, u user, g *assist.Grant, raise map[string]assist.State) bool {
	if g.Person != person(u) {
		writeError(w, http.StatusForbidden, "Only its owner can give it more rights")
		return false
	}
	banned := s.noAllowed(r.Context())
	for name, state := range raise {
		if banned == nil || state != assist.Allowed {
			continue
		}
		if g.Switches[name] != assist.Allowed {
			s.assistantError(w, r, banned)
			return false
		}
		delete(raise, name)
	}
	return len(raise) == 0 || inBrowser(w, u)
}

// ended is the error of an ending of ids: one that cannot be written still holds in memory.
func (s *Server) ended(ctx context.Context, ids []string, err error) error {
	switch {
	case s.stands(ctx, err):
		return nil
	case len(ids) == 0:
		return err
	}
	return fmt.Errorf("%w: %w", errStopUnsaved, err)
}

func (s *Server) endAssistant(w http.ResponseWriter, r *http.Request, u user) {
	g, ok := s.reachable(w, r, u)
	if !ok {
		return
	}
	ids, err := s.grants.End(r.Context(), g.ID)
	err = s.ended(r.Context(), ids, err)
	s.sweepTokens(context.WithoutCancel(r.Context()), u)
	if err != nil {
		s.assistantError(w, r, err)
		return
	}
	s.Log.InfoContext(r.Context(), "assistant removed", "user", u.ticket.Username, "assistant", g.Name)
	w.WriteHeader(http.StatusNoContent)
}

// owners reports whether the grant is the user's own, signed in here, and answers when not.
func owners(w http.ResponseWriter, u user, g *assist.Grant) bool {
	if g.Person != person(u) {
		writeError(w, http.StatusForbidden, "Only its owner can do that")
		return false
	}
	return inBrowser(w, u)
}

func (s *Server) answerGrant(w http.ResponseWriter, r *http.Request, u user, id, what string, more map[string]any) {
	g, err := s.grants.Grant(r.Context(), id)
	if err != nil {
		s.assistantError(w, r, err)
		return
	}
	if more == nil {
		more = map[string]any{}
	}
	more["grant"] = s.shown(g, u)
	s.Log.InfoContext(r.Context(), what, "user", u.ticket.Username, "assistant", g.Name)
	writeJSON(w, http.StatusOK, more)
}

func (s *Server) setAssistantStopped(w http.ResponseWriter, r *http.Request, u user) {
	var req struct {
		Stopped bool `json:"stopped"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	g, ok := s.reachable(w, r, u)
	if !ok || !req.Stopped && !owners(w, u, g) {
		return
	}
	ctx := r.Context()
	var err error
	what := "assistant started"
	if req.Stopped {
		what = "assistant stopped"
		ids, stopErr := s.grants.Stop(ctx, g.ID)
		err = s.ended(ctx, ids, stopErr)
	} else if err = s.grants.Start(ctx, g.ID); s.stands(ctx, err) {
		err = nil
	}
	if err != nil {
		s.assistantError(w, r, err)
		return
	}
	s.answerGrant(w, r, u, g.ID, what, nil)
}

func (s *Server) setAssistantEnds(w http.ResponseWriter, r *http.Request, u user) {
	var req struct {
		Ends time.Time `json:"ends"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	g, ok := s.reachable(w, r, u)
	if !ok {
		return
	}
	later := !g.Ends.IsZero() && (req.Ends.IsZero() || req.Ends.After(g.Ends))
	if later && !owners(w, u, g) {
		return
	}
	if err := s.grants.SetEnds(r.Context(), g.ID, req.Ends); !s.stands(r.Context(), err) {
		s.assistantError(w, r, err)
		return
	}
	s.answerGrant(w, r, u, g.ID, "assistant end date changed", nil)
}

func (s *Server) newAssistantKey(w http.ResponseWriter, r *http.Request, u user) {
	g, ok := s.reachable(w, r, u)
	if !ok || !owners(w, u, g) {
		return
	}
	key, err := s.grants.NewKey(r.Context(), g.ID)
	if !s.stands(r.Context(), err) {
		s.assistantError(w, r, err)
		return
	}
	s.answerGrant(w, r, u, g.ID, "assistant key replaced", map[string]any{"key": key})
}

func (s *Server) setAssistantPolicy(w http.ResponseWriter, r *http.Request, u user) {
	var req struct {
		ForbidAllowed bool `json:"forbidAllowed"`
	}
	if !readJSON(w, r, &req) || !s.require(w, r, u, "/", setupPrivileges...) || !req.ForbidAllowed && !inBrowser(w, u) {
		return
	}
	if err := s.forbidAllowed(r.Context(), req.ForbidAllowed); err != nil {
		s.assistantError(w, r, err)
		return
	}
	must := "off"
	if req.ForbidAllowed {
		must = "on"
	}
	s.Log.InfoContext(r.Context(), "assistant policy changed", "user", u.ticket.Username, "assistants must ask first", must)
	w.WriteHeader(http.StatusNoContent)
}

// setAssistantsReadOnly marks a cluster that assistants only read.
func (s *Server) setAssistantsReadOnly(w http.ResponseWriter, r *http.Request, u user) {
	var req struct {
		ReadOnly *bool `json:"readOnly"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.ReadOnly == nil {
		writeError(w, http.StatusUnprocessableEntity, "readOnly is true or false")
		return
	}
	c, ok := s.liveCluster(w, r, u, privChange)
	if !ok || !*req.ReadOnly && !inBrowser(w, u) {
		return
	}
	var mark any
	if *req.ReadOnly {
		mark = "true"
	}
	if err := annotate(r.Context(), u.kube, c, map[string]any{assist.ReadOnlyAnnotation: mark}); err != nil {
		s.kubeError(w, r, err)
		return
	}
	s.Log.InfoContext(r.Context(), "read-only mark changed", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name, "readOnly", *req.ReadOnly)
	w.WriteHeader(http.StatusNoContent)
}

type assistantAction struct {
	Name   string `json:"name"`
	Title  string `json:"title"`
	Switch bool   `json:"switch"`
	Loses  bool   `json:"loses,omitempty"`
	// CanLose marks an action whose preview may report a loss.
	CanLose bool `json:"canLose,omitempty"`
}

func canLose(a *assist.Action) bool {
	return a.Effect == assist.Loses || slices.Contains([]string{"roll_out_template", "change_management_cluster", "change_certificate", assist.ActionCredential}, a.Name)
}

type assistantCategory struct {
	Name    assist.Category   `json:"name"`
	Actions []assistantAction `json:"actions"`
}

// assistantActions answers with what assistants can do and the choices of what one may do.
func assistantActions(w http.ResponseWriter, _ *http.Request, _ user) {
	categories := make([]assistantCategory, len(assist.Categories))
	for i, c := range assist.Categories {
		categories[i].Name = c
		for _, a := range assist.Actions {
			if a.Category == c {
				categories[i].Actions = append(categories[i].Actions, assistantAction{
					Name: a.Name, Title: a.Title, Switch: a.Switch, Loses: a.Effect == assist.Loses, CanLose: canLose(&a),
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"categories": categories, "choices": assist.Choices})
}
