package ui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/mcp"
	"github.com/kubehenge/kubehenge/pkg/oauth"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/release"
)

const (
	// assistantsFile is the record of what assistants read and asked, apart from the activity log so
	// that a flood of it pushes nothing else out.
	assistantsFile = "assistant-activity.jsonl"
	approvalsPage  = "/approvals"
	// unreadServe bounds a read while the management cluster does not answer.
	unreadServe = 15 * time.Second
)

// mcpEndpoint is the interface as the Model Context Protocol asks for it.
type mcpEndpoint struct{ s *Server }

func (s *Server) mcpHandler() http.Handler {
	e := mcpEndpoint{s}
	return mcp.NewHandler(&mcp.Config{
		Tokens: e, Reader: e, Requests: e, Version: release.Version,
		Hosts: s.ownNames, Address: s.PublicAddress, Now: s.now,
	})
}

// ownNames are the public address's host and the names of the certificate being served.
func (s *Server) ownNames() []string {
	names, ips := s.certificateCovers()
	for _, ip := range ips {
		names = append(names, ip.String())
	}
	if host := s.publicHost(); host != "" {
		names = append(names, host)
	}
	if s.demo != nil {
		// Its test assistant connects over loopback, and no outside name can be one of these.
		names = append(names, "127.0.0.1", "::1", "localhost")
	}
	return names
}

// Authenticate takes a key or an OAuth access token. What cannot be checked is unavailable.
func (e mcpEndpoint) Authenticate(ctx context.Context, token string) (*assist.Grant, error) {
	s := e.s
	if s.upgrading() {
		return nil, oauth.ErrUnavailable
	}
	g, err := s.grants.Authenticate(ctx, token)
	switch {
	case err == nil:
		return &g, nil
	case !errors.Is(err, assist.ErrNoGrant):
		s.Log.ErrorContext(ctx, "assistants: reading the grants", "error", err)
		return nil, oauth.ErrUnavailable
	case s.oauth == nil:
		return nil, err //nolint:wrapcheck // the store's own words
	}
	id, err := s.oauth.Access(ctx, token)
	if err != nil {
		return nil, err //nolint:wrapcheck // Refuse tells them apart
	}
	found, err := s.grants.Grant(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", oauth.ErrUnavailable, err)
	}
	return found, nil
}

// Refuse answers a token that was not taken.
func (e mcpEndpoint) Refuse(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case e.s.oauth != nil:
		e.s.oauth.Refuse(w, r, err)
	case errors.Is(err, oauth.ErrUnavailable):
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
	default:
		w.Header().Set("WWW-Authenticate", "Bearer")
		w.WriteHeader(http.StatusUnauthorized)
	}
}

// Read answers through the interface's own route, as the grant's person.
func (e mcpEndpoint) Read(ctx context.Context, g *assist.Grant, method, path string, body []byte) (int, []byte, error) {
	s := e.s
	route, _, _ := strings.Cut(path, "?")
	var cluster string
	if parts := strings.Split(route, "/"); len(parts) > 4 && parts[2] == "clusters" {
		cluster = parts[3] + "/" + parts[4]
	}
	details := map[string]string{"route": method + " " + route}
	u, err := s.grantUser(ctx, s.grants, g)
	// Signed in with an unread management cluster: what the appliance itself knows still reads.
	unread := err != nil && u.ticket != nil
	serving := ctx
	if unread {
		var cancel context.CancelFunc
		serving, cancel = context.WithTimeout(ctx, unreadServe)
		defer cancel()
	}
	u.ownKeys = g.State(trustedAction) == assist.Off
	var a *answer
	if err == nil || unread {
		a, err = s.serve(serving, u, &assist.Replay{Method: method, Path: path, Body: body}, 0)
	}
	if err == nil && (unread || u.kube == nil) && (a.status == http.StatusBadGateway || a.status == http.StatusServiceUnavailable) &&
		!strings.HasPrefix(a.refusal(), "Proxmox VE") {
		err = mcp.ErrNoCluster
	}
	if err != nil {
		s.noteAssistant(ctx, g, "assistant read", cluster, true, details)
		return 0, nil, err
	}
	details["status"] = strconv.Itoa(a.status)
	s.noteAssistant(ctx, g, "assistant read", cluster, a.status >= http.StatusBadRequest, details)
	return a.status, a.body.Bytes(), nil
}

// Ask puts a change in the queue, or runs it where the grant allows.
func (e mcpEndpoint) Ask(ctx context.Context, g *assist.Grant, action string, args *assist.Args, reason string) (mcp.Request, error) {
	q, err := e.s.AskChange(ctx, g.ID, action, args, reason)
	var cluster string
	if args.Cluster != "" {
		cluster = args.Namespace + "/" + args.Cluster
	}
	details := map[string]string{"action": action}
	if q.ID != "" {
		details["request"], details["state"] = q.ID, string(q.State)
	}
	e.s.noteAssistant(ctx, g, "assistant asked for a change", cluster, err != nil, details)
	if err != nil {
		return mcp.Request{}, err
	}
	return e.request(&q), nil
}

// Get is a request of the grant, after waiting up to wait for it to end.
func (e mcpEndpoint) Get(ctx context.Context, g *assist.Grant, id string, wait time.Duration) (mcp.Request, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	q, err := e.s.AwaitRequest(ctx, g.ID, id)
	return e.answered(ctx, g, "assistant read a request", id, &q, err)
}

// Open lists the grant's requests that have not ended.
func (e mcpEndpoint) Open(ctx context.Context, g *assist.Grant) ([]mcp.Request, error) {
	all, err := e.s.grants.Requests(ctx)
	e.s.noteAssistant(ctx, g, "assistant read its requests", "", err != nil, map[string]string{})
	if err != nil {
		return nil, fmt.Errorf("reading the requests: %w", err)
	}
	var open []mcp.Request
	for i := range all {
		if all[i].Grant == g.ID && all[i].Open() {
			open = append(open, e.request(&all[i]))
		}
	}
	return open, nil
}

// Withdraw ends a request of the grant that still waits.
func (e mcpEndpoint) Withdraw(ctx context.Context, g *assist.Grant, id string) (mcp.Request, error) {
	q, err := e.s.WithdrawRequest(ctx, g.ID, id)
	return e.answered(ctx, g, "assistant withdrew a request", id, &q, err)
}

func (e mcpEndpoint) answered(ctx context.Context, g *assist.Grant, what, id string, q *assist.Request, err error) (mcp.Request, error) {
	details := map[string]string{}
	var cluster string
	if err == nil {
		details["request"], details["action"], details["state"] = id, q.Action, string(q.State)
		if q.By != "" {
			details["approver"] = q.By
		}
		if len(q.Clusters) > 0 {
			cluster = q.Clusters[0]
		}
	}
	e.s.noteAssistant(ctx, g, what, cluster, err != nil, details)
	switch {
	case errors.Is(err, assist.ErrNoRequest):
		return mcp.Request{}, mcp.ErrNoRequest
	case err != nil:
		return mcp.Request{}, err
	}
	return e.request(q), nil
}

func (e mcpEndpoint) request(q *assist.Request) mcp.Request {
	r := mcp.Request{
		ID: q.ID, Action: q.Action, State: string(q.State), Note: q.Note,
		Link: strings.TrimSuffix(e.s.PublicAddress(), "/") + approvalsPage + "/" + q.ID,
	}
	// A run's error can hold text a workload wrote.
	if q.State == assist.Failed || q.State == assist.Unknown {
		r.Detail = q.Outcome
	} else {
		r.Outcome = q.Outcome
	}
	return r
}

// noteAssistant writes one line of the assistants' log. It takes no token and no answer.
func (s *Server) noteAssistant(ctx context.Context, g *assist.Grant, what, cluster string, failed bool, details map[string]string) {
	details = maps.Clone(details)
	details["assistant"] = g.Name
	err := s.assistantLog.add(&activityEntry{
		At: s.now().UTC(), User: g.Person, What: what, Cluster: cluster, Failed: failed, Details: details,
	})
	if err != nil {
		s.Log.ErrorContext(ctx, "keeping the assistants' log", "error", err)
	}
}

// siteMirrors are the registry mirrors the appliance gives every cluster.
func (s *Server) siteMirrors() []provisioner.RegistryMirror {
	if s.Appliance == nil {
		return nil
	}
	saved := s.Appliance.SavedSettings()
	if saved == nil {
		return nil
	}
	var mirrors []provisioner.RegistryMirror
	for _, registry := range slices.Sorted(maps.Keys(saved.RegistryMirrors)) {
		mirrors = append(mirrors, provisioner.RegistryMirror{Registry: registry, Endpoints: saved.RegistryMirrors[registry]})
	}
	return mirrors
}
