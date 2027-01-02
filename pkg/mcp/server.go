package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubehenge/kubehenge/pkg/assist"
)

type Tokens interface {
	Authenticate(ctx context.Context, token string) (*assist.Grant, error)
	Refuse(w http.ResponseWriter, r *http.Request, err error)
}

type Reader interface {
	Read(ctx context.Context, g *assist.Grant, method, path string, body []byte) (status int, answer []byte, err error)
}

type Request struct {
	ID      string
	Action  string
	State   string
	Outcome string
	Note    string
	Link    string
	Detail  string
}

var ErrNoCluster = errors.New("the management cluster does not answer")

var ErrNoRequest = errors.New("no such request")

type Requests interface {
	Ask(ctx context.Context, g *assist.Grant, action string, args *assist.Args, reason string) (Request, error)
	Get(ctx context.Context, g *assist.Grant, id string, wait time.Duration) (Request, error)
	Withdraw(ctx context.Context, g *assist.Grant, id string) (Request, error)
	Open(ctx context.Context, g *assist.Grant) ([]Request, error)
}

type Config struct {
	Tokens   Tokens
	Reader   Reader
	Requests Requests
	Version  string
	Hosts    func() []string
	Address  func() string
	Now      func() time.Time
}

const (
	switchPage = "/assistants"
	bearer     = "Bearer "
	listTTL    = time.Minute
)

type grantKey struct{}

var errNoToken = errors.New("no bearer token")

type server struct{ *Config }

func NewHandler(c *Config) http.Handler {
	s := &server{c}
	srv := sdk.NewServer(&sdk.Implementation{Name: "kubehenge", Title: "Kubehenge", Version: c.Version}, &sdk.ServerOptions{
		Instructions: Instructions,
		Capabilities: &sdk.ServerCapabilities{Tools: &sdk.ToolCapabilities{}},
		SetCacheable: func(_ context.Context, _ sdk.Request, cache *sdk.Cacheable) {
			cache.CacheScope, cache.TTLMs = "private", int(listTTL.Milliseconds())
		},
	})
	for i := range assist.Actions {
		srv.AddTool(s.tool(&assist.Actions[i]))
	}
	streamable := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return srv }, &sdk.StreamableHTTPOptions{
		Stateless:                  true,
		JSONResponse:               true,
		DisableLocalhostProtection: true,
	})
	return s.guard(streamable)
}

func (s *server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.ours(r) {
			refused := "Forbidden"
			if s.Address != nil {
				refused = "Use " + s.Address() + "/mcp"
			}
			http.Error(w, refused, http.StatusForbidden)
			return
		}
		header := r.Header.Get("Authorization")
		if len(header) <= len(bearer) || !strings.EqualFold(header[:len(bearer)], bearer) {
			s.Tokens.Refuse(w, r, errNoToken)
			return
		}
		g, err := s.Tokens.Authenticate(r.Context(), header[len(bearer):])
		if err != nil {
			s.Tokens.Refuse(w, r, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), grantKey{}, g)))
	})
}

func (s *server) ours(r *http.Request) bool {
	hosts := s.Hosts()
	known := func(name string) bool {
		return slices.ContainsFunc(hosts, func(h string) bool { return strings.EqualFold(h, name) })
	}
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = strings.Trim(r.Host, "[]")
	}
	if !known(host) {
		return false
	}
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	origin, err := url.Parse(origins[0])
	return len(origins) == 1 && err == nil && origin.Scheme == "https" && known(origin.Hostname())
}

func asType[T any](v any) T {
	t, ok := v.(T)
	if !ok {
		var zero T
		return zero
	}
	return t
}

func grantFrom(ctx context.Context) *assist.Grant {
	g := asType[*assist.Grant](ctx.Value(grantKey{}))
	return g
}

func (s *server) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func switchedOff(g *assist.Grant, a *assist.Action) bool {
	return a.Switch && (g == nil || g.State(a.Name) == assist.Off)
}

type call func(ctx context.Context, g *assist.Grant, args arguments) *sdk.CallToolResult

func (s *server) tool(a *assist.Action) (*sdk.Tool, sdk.ToolHandler) {
	in, out, run := s.kind(a)
	destroys, open := a.Effect == assist.Loses, false
	tool := &sdk.Tool{
		Name:        a.Name,
		Title:       a.Title,
		Description: a.Description,
		Annotations: &sdk.ToolAnnotations{
			Title:           a.Title,
			ReadOnlyHint:    a.Effect == assist.Reads,
			DestructiveHint: &destroys,
			OpenWorldHint:   &open,
		},
		InputSchema: in,
	}
	if out != nil {
		tool.OutputSchema = out
	}
	return tool, func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		g := grantFrom(ctx)
		d := assist.Decide(&assist.Call{Grant: g, Action: a.Name, Now: s.now()})
		if d.Code == assist.CodeSwitchOff {
			return askToAllow(a.Title+" is switched off for this assistant", assist.AllowOption(a.Name, d.Code)), nil
		}
		if d.Code == assist.CodeNoGrant || d.Code == assist.CodeGrantEnded {
			return refused(d), nil
		}
		args, err := readArguments(req.Params.Arguments, in)
		if err != nil {
			return failed(codeBadInput, err.Error(), nextInput), nil
		}
		return run(ctx, g, args), nil
	}
}

func (s *server) kind(a *assist.Action) (map[string]any, map[string]any, call) {
	switch a.Name {
	case "get_request":
		return inputSchema([]string{"id"}), requestsSchema(), s.getRequest
	case "withdraw_request":
		return inputSchema([]string{"id"}, "id"), requestSchema(), s.withdrawRequest
	case "report_problem":
		return reportInput(), reportSchema(), s.reportProblem
	}
	if views, ok := reads[a.Name]; ok {
		return hinted(a.Name, readInput(views)), readOutput(a, views), s.read(a, views)
	}
	c := changes()[a.Name]
	return hinted(a.Name, c.input()), nil, s.ask(a, &c)
}

const locationHint = "A Proxmox VE's id from get_setting_options view locations. Without it, the first. " +
	"To add one, send the person to /administration/proxmox"

var hints = map[string]map[string]string{
	"get_capacity":        {argLocation: locationHint},
	"get_setting_options": {argLocation: locationHint},
	"propose_cluster":     {argLocation: locationHint},
	"get_history": {
		argSince:   "Events since this time, RFC 3339. Without it, the last days, else 24 hours",
		argCluster: "Leave it and namespace out of view events for the activity and every cluster's events of the last day",
	},
	toolGetCluster: {argPart: "A long spec comes in parts, from 1. Join them all before sending it back"},
	"list_backups": {argNamespace: "Leave out to list every cluster's"},
	"get_logs": {
		"container": "Leave out for a pod's only container",
		argSearch:   "Plain text in a line, not a pattern. a|b finds either",
		argSince:    "Only lines since this time, RFC 3339, such as 2026-01-02T15:04:05Z",
	},
	"check_cluster_health": {argCluster: "Leave out to check all clusters"},
	"plan_change":          {argChange: `The fields change_settings takes, such as {"workerPools":{"md-0":6}} or {"pools":{"md-0":{"replicas":6}}}`},
	assist.ActionAdd: {
		argWorkerPools: "Raises a pool to a new total, not by a number to add",
		argCount:       "The pool's new total, not a number to add",
	},
	assist.ActionRemove: {argCount: "The pool's new total"},
}

func hinted(tool string, in map[string]any) map[string]any {
	properties := asType[map[string]any](in[keyProperties])
	for name, hint := range hints[tool] {
		if property, ok := properties[name].(map[string]any); ok {
			property["description"] = hint
		}
	}
	return in
}

const (
	codeBadInput    = "bad_input"
	codeForbidden   = "forbidden"
	codeNotFound    = "not_found"
	codeConflict    = "conflict"
	codeUnavailable = "unavailable"
	codeFailed      = "failed"

	nextInput = "Correct the arguments and call again"
	nextRetry = "Call again shortly"
	nextTell  = "Tell the person what the message says"
)

func refused(d assist.Decision) *sdk.CallToolResult {
	return failed(string(d.Code), d.Reason, "Ask the person")
}

func question(q *assist.Question) *sdk.CallToolResult {
	raw, err := json.Marshal(map[string]any{"ask": q, "changed": false})
	if err != nil {
		return failed(codeFailed, "The question cannot be written", nextRetry)
	}
	return answered(raw)
}

func askToAllow(why string, allow assist.Option) *sdk.CallToolResult {
	return question(&assist.Question{
		Argument: toolChangeAccess, Question: why + ". Allow this?",
		Options: []assist.Option{allow},
	})
}

func (s *server) page() string { return strings.TrimSuffix(s.Address(), "/") + switchPage }

func failed(code, message, next string) *sdk.CallToolResult {
	return failedWith(map[string]any{keyCode: code, "message": message, "next": next})
}

func failedWith(body map[string]any) *sdk.CallToolResult {
	raw, err := json.Marshal(body)
	if err != nil {
		raw = []byte(`{"code":"failed"}`)
	}
	return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: string(raw)}}}
}

func answered(raw []byte) *sdk.CallToolResult {
	return &sdk.CallToolResult{
		Content:           []sdk.Content{&sdk.TextContent{Text: string(raw)}},
		StructuredContent: json.RawMessage(raw),
	}
}
