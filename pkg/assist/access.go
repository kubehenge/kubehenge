package assist

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const ActionChangeAccess = "change_access"

const (
	switchesPattern = "/api/assistants/{id}/switches"
	readOnlyPattern = clusterPattern + "/assistants"
	tokensPattern   = "/api/tokens"
	tokenPattern    = tokensPattern + "/{name}"
)

var accessRoutes = []string{
	http.MethodPut + " " + switchesPattern, http.MethodPut + " " + readOnlyPattern,
	http.MethodPost + " " + tokensPattern, http.MethodDelete + " " + tokenPattern,
}

type Access struct {
	Right    *Right      `json:"right,omitempty"`
	ReadOnly *bool       `json:"read_only,omitempty"`
	APIToken *TokenOrder `json:"api_token,omitempty"`
}

type Right struct {
	Name  string `json:"name"`
	State State  `json:"state,omitempty"`
	Loss  Loss   `json:"loss,omitempty"`
}

type TokenOrder struct {
	Create  string `json:"create,omitempty"`
	Delete  string `json:"delete,omitempty"`
	Privsep bool   `json:"privsep,omitempty"`
}

func AccessOf(a *Args) (Access, error) {
	var out Access
	if len(a.Body) > 0 {
		if err := decodeOne(a.Body, &out); err != nil {
			return out, err
		}
	}
	asked := 0
	for _, given := range []bool{out.Right != nil, out.ReadOnly != nil, out.APIToken != nil} {
		if given {
			asked++
		}
	}
	if asked != 1 {
		return out, fmt.Errorf("%w: give one of right, cluster with read_only, or api_token", ErrNoReplay)
	}
	return out, nil
}

func (r *Right) Switches() map[string]State {
	out := map[string]State{}
	for i := range Actions {
		a := &Actions[i]
		if a.Switch && (a.Name == r.Name || string(a.Category) == r.Name) && validState(a, r.State) {
			out[a.Name] = r.State
		}
	}
	return out
}

func AllowOption(action string, code Code) Option {
	call := "read_only false for the cluster"
	if code != CodeReadOnly {
		state := Approval
		if a, ok := actionNamed(action); ok && !validState(a, state) {
			state = On
		}
		call = fmt.Sprintf(`right {"name":%q,"state":%q}`, action, state)
	}
	return Option{Value: ActionChangeAccess, Means: "They allow it: call change_access with " + call}
}

func accessReplay(a *Args) (Replay, error) {
	access, err := AccessOf(a)
	if err != nil {
		return Replay{}, err
	}
	var method, pattern string
	var body any
	values := map[string]string{}
	switch {
	case access.Right != nil:
		switches := access.Right.Switches()
		if a.Grant == "" || access.Right.State != "" && len(switches) == 0 || access.Right.State == "" && access.Right.Loss == "" {
			return Replay{}, fmt.Errorf("%w: right takes an action or category with a state it has, or when a loss runs", ErrNoReplay)
		}
		method, pattern, values["id"] = http.MethodPut, switchesPattern, a.Grant
		body = map[string]any{"switches": switches, "loss": access.Right.Loss}
	case access.ReadOnly != nil:
		method, pattern, values["namespace"], values["name"] = http.MethodPut, readOnlyPattern, a.Namespace, a.Cluster
		body = map[string]any{"readOnly": *access.ReadOnly}
	case access.APIToken.Create != "" && access.APIToken.Delete == "":
		method, pattern = http.MethodPost, tokensPattern
		body = map[string]any{"name": access.APIToken.Create, "privsep": access.APIToken.Privsep}
	case access.APIToken.Delete != "" && access.APIToken.Create == "":
		method, pattern, values["name"] = http.MethodDelete, tokenPattern, access.APIToken.Delete
	default:
		return Replay{}, fmt.Errorf("%w: api_token takes create or delete", ErrNoReplay)
	}
	path := pattern
	for key, value := range values {
		if value == "" || value == "." || value == ".." || strings.Contains(value, "/") {
			return Replay{}, fmt.Errorf("%w: %s is missing or not a name", ErrNoReplay, key)
		}
		path = strings.Replace(path, "{"+key+"}", url.PathEscape(value), 1)
	}
	out := Replay{Method: method, Route: method + " " + pattern, Path: path, Values: values}
	if body != nil {
		if out.Body, err = json.Marshal(body); err != nil {
			return Replay{}, fmt.Errorf("writing the settings: %w", err)
		}
	}
	return out, nil
}
