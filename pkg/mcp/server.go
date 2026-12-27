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

// Tokens tells whose grant a bearer token is.
type Tokens interface {
	// Authenticate takes a key or an OAuth access token.
	Authenticate(ctx context.Context, token string) (*assist.Grant, error)
	// Refuse writes the 401 with its challenge, or the 503 while the appliance cannot answer.
	Refuse(w http.ResponseWriter, r *http.Request, err error)
}

// Reader asks the interface on a grant's behalf.
type Reader interface {
	// Read answers as the interface does to the grant's person.
	Read(ctx context.Context, g *assist.Grant, method, path string, body []byte) (status int, answer []byte, err error)
}

// Request is a change as the queue holds it.
type Request struct {
	ID      string
	Action  string
	State   string
	Outcome string
	// Note is what the person who decided wrote.
	Note string
	Link string
	// Detail is text a workload can write, such as a run's error.
	Detail string
}

// ErrNoCluster is a read that needs the management cluster while it does not answer.
var ErrNoCluster = errors.New("the management cluster does not answer")

// ErrNoRequest is an id that is not one of the grant's requests.
var ErrNoRequest = errors.New("no such request")

// Requests is the queue of changes. A grant sees only its own.
type Requests interface {
	Ask(ctx context.Context, g *assist.Grant, action string, args *assist.Args, reason string) (Request, error)
	// Get waits up to wait for the request to change.
	Get(ctx context.Context, g *assist.Grant, id string, wait time.Duration) (Request, error)
	Withdraw(ctx context.Context, g *assist.Grant, id string) (Request, error)
	// Open lists the grant's requests that have not ended.
	Open(ctx context.Context, g *assist.Grant) ([]Request, error)
}

// Config is what the endpoint is made from.
type Config struct {
	Tokens   Tokens
	Reader   Reader
	Requests Requests
	Version  string
	// Hosts are the names the appliance answers to. None refuses every request.
	Hosts func() []string
	// Address is the interface's public base address, for page links and refusals.
	Address func() string
	// Now is the interface's clock. Nil is the system's.
	Now func() time.Time
}

const (
	// switchPage is where a person switches tools on.
	switchPage = "/assistants"
	bearer     = "Bearer "
	// listTTL is how long a client may keep the tool list.
	listTTL = time.Minute
)

type grantKey struct{}

var errNoToken = errors.New("no bearer token")

type server struct{ *Config }

// NewHandler serves the Model Context Protocol over stateless Streamable HTTP.
func NewHandler(c *Config) http.Handler {
	s := &server{c}
	srv := sdk.NewServer(&sdk.Implementation{Name: "kubehenge", Title: "Kubehenge", Version: c.Version}, &sdk.ServerOptions{
		Instructions: Instructions,
		Capabilities: &sdk.ServerCapabilities{Tools: &sdk.ToolCapabilities{}},
		// What a grant is shown is its own.
		SetCacheable: func(_ context.Context, _ sdk.Request, cache *sdk.Cacheable) {
			cache.CacheScope, cache.TTLMs = "private", int(listTTL.Milliseconds())
		},
	})
	for i := range assist.Actions {
		srv.AddTool(s.tool(&assist.Actions[i]))
	}
	streamable := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return srv }, &sdk.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
		// Its check is for a server on loopback. Host and Origin are checked here.
		DisableLocalhostProtection: true,
	})
	return s.guard(streamable)
}

// guard lets a request through with its grant, and reads nothing but the Authorization header.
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

// ours checks Host, and Origin where a browser sends one, against DNS rebinding.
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

// asType is v as a T, or T's zero.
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

// call runs a tool for a grant with the arguments read.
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
		// Before the arguments are read, so that a tool that is off says only that.
		d := assist.Decide(&assist.Call{Grant: g, Action: a.Name, Now: s.now()})
		if d.Code == assist.CodeSwitchOff {
			return askToAllow(a.Title + " is switched off for this assistant"), nil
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

// kind is a tool's schemas and what runs it.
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
	// No output schema, which keeps the tool list within its size.
	return hinted(a.Name, c.input()), nil, s.ask(a, &c)
}

// hints say what a name alone does not.
var hints = map[string]map[string]string{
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

// The error codes, stable from the first release on, beside those of assist.Decide.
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

// question says that nothing changed and what the person has to decide.
func question(q *assist.Question) *sdk.CallToolResult {
	raw, err := json.Marshal(map[string]any{"ask": q, "changed": false})
	if err != nil {
		return failed(codeFailed, "The question cannot be written", nextRetry)
	}
	return answered(raw)
}

// askToAllow offers to change the rights that stop a call.
func askToAllow(why string) *sdk.CallToolResult {
	return question(&assist.Question{
		Argument: toolChangeAccess, Question: why + ". Allow this?",
		Options: []assist.Option{{Value: toolChangeAccess, Means: "They allow it: call change_access"}},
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
