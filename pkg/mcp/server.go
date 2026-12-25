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
	// ReadOnly names the clusters marked read only as namespace/name.
	ReadOnly(ctx context.Context) (map[string]bool, error)
}

// Change is a change asked for, as the interface's own call.
type Change struct {
	Action, Method, Path string
	Body                 []byte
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

// ErrNoRequest is an id that is not one of the grant's requests.
var ErrNoRequest = errors.New("no such request")

// Requests is the queue of changes. A grant sees only its own.
type Requests interface {
	Ask(ctx context.Context, g *assist.Grant, c *Change) (Request, error)
	// Get waits up to wait for the request to change.
	Get(ctx context.Context, g *assist.Grant, id string, wait time.Duration) (Request, error)
	Withdraw(ctx context.Context, g *assist.Grant, id string) (Request, error)
}

// Config is what the endpoint is made from.
type Config struct {
	Tokens   Tokens
	Reader   Reader
	Requests Requests
	Version  string
	// Hosts are the names the appliance answers to. None refuses every request.
	Hosts func() []string
	// Address is the interface's public base address, for page links.
	Address func() string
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
	srv.AddReceivingMiddleware(listSwitchedOn)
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
			http.Error(w, "Forbidden", http.StatusForbidden)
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

func grantFrom(ctx context.Context) *assist.Grant {
	g, _ := ctx.Value(grantKey{}).(*assist.Grant)
	return g
}

func switchedOff(g *assist.Grant, a *assist.Action) bool {
	return a.Switch && (g == nil || g.State(a.Name, time.Now()) == assist.Off)
}

// listSwitchedOn leaves switched-off tools out of the list. They stay callable, to be refused with
// their page.
func listSwitchedOn(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
		result, err := next(ctx, method, req)
		list, ok := result.(*sdk.ListToolsResult)
		if err != nil || !ok {
			return result, err
		}
		g := grantFrom(ctx)
		shown := *list
		shown.Tools = slices.DeleteFunc(slices.Clone(list.Tools), func(t *sdk.Tool) bool {
			i := slices.IndexFunc(assist.Actions, func(a assist.Action) bool { return a.Name == t.Name })
			return i < 0 || switchedOff(g, &assist.Actions[i])
		})
		return &shown, nil
	}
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
		d := assist.Decide(&assist.Call{Grant: g, Action: a.Name, Now: time.Now()})
		if d.Code == assist.CodeSwitchOff || d.Code == assist.CodeNoGrant || d.Code == assist.CodeGrantEnded {
			return s.refused(d), nil
		}
		args, err := readArguments(req.Params.Arguments, in)
		if err != nil {
			return failed(codeBadInput, err.Error(), nextInput), nil
		}
		return run(ctx, g, args), nil
	}
}

// kind is a tool's schemas and what runs it. The change tools are listed only.
func (s *server) kind(a *assist.Action) (map[string]any, map[string]any, call) {
	switch a.Name {
	case "get_request":
		return inputSchema([]string{"id"}, "id"), requestSchema(), s.getRequest
	case "withdraw_request":
		return inputSchema([]string{"id"}, "id"), requestSchema(), s.withdrawRequest
	case "report_problem":
		return inputSchema([]string{"code", "action", "distribution", "proxmox"}), reportSchema(), s.reportProblem
	}
	if views, ok := reads[a.Name]; ok {
		return readInput(views), readOutput(a, views), s.read(a, views)
	}
	return changeTool()
}

// changeTool is the list entry of every change tool.
func changeTool() (map[string]any, map[string]any, call) {
	return inputSchema(nil), nil, func(context.Context, *assist.Grant, arguments) *sdk.CallToolResult {
		return failed("not_available", "This change cannot be asked for yet", "Ask the person to make it in the interface")
	}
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
)

func (s *server) refused(d assist.Decision) *sdk.CallToolResult {
	next := "Ask the person"
	if d.Code == assist.CodeSwitchOff {
		next = "Ask the person to switch it on at " + s.page() + ", then reconnect"
	}
	return failed(string(d.Code), d.Reason, next)
}

func (s *server) page() string { return strings.TrimSuffix(s.Address(), "/") + switchPage }

func failed(code, message, next string) *sdk.CallToolResult {
	return failedWith(map[string]any{"code": code, "message": message, "next": next})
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
