package ui

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/pve"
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

const errAllowedForbidden conflict = "An administrator forbids allowed"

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
	case errors.Is(err, assist.ErrSwitch):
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

// inBrowser reports whether the user signed in here rather than for the command line, and answers
// when not.
func inBrowser(w http.ResponseWriter, u user) bool {
	if u.session == nil || u.session.cli {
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

// assistantsStopped says why no assistant can connect, or nothing when one can.
func (s *Server) assistantsStopped(ctx context.Context, u user) string {
	switch {
	case s.grants == nil:
		return noAssistants
	case s.upgrading():
		return "Kubehenge is upgrading"
	case s.currentKube() == nil:
		return "The management cluster is not set up yet"
	}
	if err := s.Accounts.CheckAccessControl(ctx, u.ticket); err != nil {
		if errors.Is(err, pve.ErrAccessControlOld) {
			return err.Error()
		}
		s.Log.ErrorContext(ctx, "assistants: asking Proxmox VE for its version", "error", err)
		return "Proxmox VE does not say its version"
	}
	if _, err := s.grants.Lost(ctx); err != nil {
		if apierrors.IsNotFound(err) {
			return "Upgrade the management cluster"
		}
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
}

// shown is a grant without its tokens.
func shown(g *assist.Grant, u user) grantView {
	v := grantView{Grant: *g, Mine: g.Person == person(u)}
	v.Tokens = nil
	return v
}

type leftToken struct {
	Person string `json:"person"`
	ID     string `json:"id"`
}

type assistantsView struct {
	Key           bool         `json:"key"`
	OAuth         bool         `json:"oauth"`
	Why           string       `json:"why,omitempty"`
	Address       string       `json:"address"`
	PrivateCA     bool         `json:"privateCA"`
	Administrator bool         `json:"administrator"`
	ForbidAllowed bool         `json:"forbidAllowed"`
	Lost          *assist.Lost `json:"lost,omitempty"`
	Grants        []grantView  `json:"grants"`
	LeftTokens    []leftToken  `json:"leftTokens"`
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
		Grants: []grantView{}, LeftTokens: []leftToken{},
	}
	if v.Address == "" {
		v.Address = "https://" + r.Host
	}
	v.Why = s.assistantsStopped(ctx, u)
	if v.Key = v.Why == ""; v.Key {
		v.Why = s.oauthStopped()
		v.OAuth = v.Why == ""
	}
	if s.grants != nil {
		v.ForbidAllowed = s.noAllowed(ctx)
		s.readAssistants(ctx, u, &v)
	}
	writeJSON(w, http.StatusOK, v)
}

// readAssistants adds what the grants hold, and nothing while they cannot be read.
func (s *Server) readAssistants(ctx context.Context, u user, v *assistantsView) {
	grants, err := s.grants.Grants(ctx)
	if err != nil {
		return
	}
	// The grants were just read, so these cannot fail to.
	v.Lost, _ = s.grants.Lost(ctx)
	for i := range grants {
		if g := shown(&grants[i], u); g.Mine || v.Administrator {
			v.Grants = append(v.Grants, g)
		}
	}
	v.LeftTokens = s.leftTokens(ctx, u, grants)
}

// leftTokens are the user's Proxmox VE tokens of ours that no grant holds.
func (s *Server) leftTokens(ctx context.Context, u user, grants []assist.Grant) []leftToken {
	left := []leftToken{}
	owner := tokenOwner(u)
	if owner == "" {
		return left
	}
	listed, err := s.Accounts.ListTokens(ctx, u.ticket, owner)
	if err != nil {
		s.Log.WarnContext(ctx, "assistants: listing API tokens", "error", err)
		return left
	}
	held := s.heldTokens(ctx, owner, grants)
	for i := range listed {
		name := listed[i].Name
		if strings.HasPrefix(name, assistantTokenPrefix) && !slices.Contains(slices.Collect(maps.Values(held)), name) {
			left = append(left, leftToken{Person: owner, ID: name})
		}
	}
	return left
}

// heldTokens are the names of the Proxmox VE tokens of owner's grants, by grant.
func (s *Server) heldTokens(ctx context.Context, owner string, grants []assist.Grant) map[string]string {
	held := map[string]string{}
	for i := range grants {
		if grants[i].Person != owner {
			continue
		}
		if token, err := s.grants.PVEToken(ctx, grants[i].ID); err == nil {
			id, _, _ := strings.Cut(token, "=")
			_, held[grants[i].ID], _ = strings.Cut(id, "!")
		}
	}
	return held
}

type grantRequest struct {
	Name     string                  `json:"name"`
	Switches map[string]assist.State `json:"switches"`
	Loss     assist.Loss             `json:"loss"`
	Ends     time.Time               `json:"ends"`
}

func validLoss(l assist.Loss) bool {
	return l == "" || l == assist.LossNow || l == assist.LossWait || l == assist.LossAsk
}

func hidden(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }

func (g *grantRequest) problem(now time.Time) string {
	switch {
	case g.Name == "" || utf8.RuneCountInString(g.Name) > assistantNameMax || strings.ContainsFunc(g.Name, hidden):
		return "Name it in 1 to 64 characters"
	case !g.Ends.After(now) || g.Ends.After(now.Add(assist.GrantMaxAge)):
		return "It ends within 90 days"
	case !validLoss(g.Loss):
		return "A loss runs now, waits or asks"
	}
	return ""
}

// connectAssistant makes a grant and the Proxmox VE token it acts with. With assist.ErrCounter it stands.
func (s *Server) connectAssistant(ctx context.Context, u user, req *grantRequest, made assist.Made, client string) (assist.Grant, string, error) {
	var none assist.Grant
	if why := s.assistantsStopped(ctx, u); why != "" {
		return none, "", conflict(why)
	}
	owner := tokenOwner(u)
	if owner == "" {
		return none, "", conflict(keyLoginRefused)
	}
	forbidden := s.noAllowed(ctx)
	for _, state := range req.Switches {
		if forbidden && state == assist.Allowed {
			return none, "", errAllowedForbidden
		}
	}
	suffix := make([]byte, tokenSuffixBytes)
	_, _ = rand.Read(suffix) // crypto/rand.Read never fails
	name := assistantTokenPrefix + hex.EncodeToString(suffix)
	id, secret, err := s.Accounts.CreateToken(ctx, u.ticket, owner, name, "Kubehenge assistant: "+req.Name, req.Ends.Unix(), false)
	if err != nil {
		return none, "", refusedTokenError{err}
	}
	g, key, err := s.grants.Add(ctx, &assist.NewGrant{
		Person: owner, Name: req.Name, Made: made, Client: client, PVEToken: id + "=" + secret,
		Switches: req.Switches, Loss: req.Loss, Ends: req.Ends,
	})
	if err != nil && !errors.Is(err, assist.ErrCounter) {
		s.deleteToken(ctx, u, name)
	}
	return g, key, err //nolint:wrapcheck // the store's error says it
}

// deleteToken deletes a grant's Proxmox VE token. One that stays shows as left over.
func (s *Server) deleteToken(ctx context.Context, u user, name string) {
	if err := s.Accounts.DeleteToken(context.WithoutCancel(ctx), u.ticket, tokenOwner(u), name); err != nil {
		s.Log.WarnContext(ctx, "assistants: deleting an API token", "token", name, "error", err)
	}
}

func (s *Server) addAssistant(w http.ResponseWriter, r *http.Request, u user) {
	var req grantRequest
	if !readJSON(w, r, &req) || !inBrowser(w, u) {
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
	writeJSON(w, http.StatusCreated, map[string]any{"grant": shown(&g, u), "key": key})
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
		writeError(w, http.StatusUnprocessableEntity, "A loss runs now, waits or asks")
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
	if loosens && !s.mayLoosen(w, u, g) {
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
	s.Log.InfoContext(ctx, "assistant switches changed", "user", u.ticket.Username, "assistant", g.Name)
	writeJSON(w, http.StatusOK, map[string]any{"grant": shown(g, u)})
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
func (s *Server) mayLoosen(w http.ResponseWriter, u user, g *assist.Grant) bool {
	if g.Person != person(u) {
		writeError(w, http.StatusForbidden, "Only its owner changes this")
		return false
	}
	return inBrowser(w, u)
}

// mayRaise checks who raises, and takes renewals of a forbidden "allowed" out of raise.
func (s *Server) mayRaise(w http.ResponseWriter, r *http.Request, u user, g *assist.Grant, raise map[string]assist.State) bool {
	if g.Person != person(u) {
		writeError(w, http.StatusForbidden, "Only its owner raises a switch")
		return false
	}
	forbidden := s.noAllowed(r.Context())
	for name, state := range raise {
		if !forbidden || state != assist.Allowed {
			continue
		}
		if g.Switches[name] != assist.Allowed {
			s.assistantError(w, r, errAllowedForbidden)
			return false
		}
		delete(raise, name)
	}
	return len(raise) == 0 || inBrowser(w, u)
}

// endGrants runs end and deletes the Proxmox VE tokens of the user's own grants that it ended.
func (s *Server) endGrants(ctx context.Context, u user, end func(context.Context) ([]string, error)) (int, error) {
	held := map[string]string{}
	if owner := tokenOwner(u); owner != "" {
		grants, err := s.grants.Grants(ctx)
		if err != nil {
			return 0, err //nolint:wrapcheck // the store's error says it
		}
		held = s.heldTokens(ctx, owner, grants)
	}
	// An ending that cannot be written still holds in memory.
	ids, err := end(ctx)
	var unsaved error
	if !s.stands(ctx, err) {
		if len(ids) == 0 {
			return 0, err
		}
		unsaved = fmt.Errorf("%w: %w", errStopUnsaved, err)
	}
	for _, id := range ids {
		if name := held[id]; name != "" {
			s.deleteToken(ctx, u, name)
		}
	}
	s.Log.InfoContext(ctx, "assistants ended", "user", u.ticket.Username, "ended", len(ids))
	return len(ids), unsaved
}

func (s *Server) endAssistant(w http.ResponseWriter, r *http.Request, u user) {
	g, ok := s.reachable(w, r, u)
	if !ok {
		return
	}
	_, err := s.endGrants(r.Context(), u, func(ctx context.Context) ([]string, error) { return s.grants.End(ctx, g.ID) })
	if err != nil {
		s.assistantError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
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
	s.Log.InfoContext(r.Context(), "assistant policy changed", "user", u.ticket.Username, "forbidAllowed", req.ForbidAllowed)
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
				categories[i].Actions = append(categories[i].Actions, assistantAction{Name: a.Name, Title: a.Title, Switch: a.Switch})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"categories": categories, "choices": assist.Choices})
}
