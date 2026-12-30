package ui

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/assist"
)

type recordedRoutes map[string]bool

func (r recordedRoutes) HandleFunc(pattern string, _ func(http.ResponseWriter, *http.Request)) {
	r[pattern] = true
}

func TestEveryRouteIsServedByAnActionOrWithheld(t *testing.T) {
	t.Parallel()
	registered := recordedRoutes{}
	(&Server{}).routes(registered)
	served := map[string]string{}
	for _, a := range assist.Actions {
		for _, route := range a.Routes {
			served[route] = a.Name
		}
	}
	for route := range registered {
		tool, withheld := served[route], assist.Withheld[route]
		if (tool == "") == (withheld == "") {
			t.Errorf("%q: served by %q, withheld as %q: want exactly one", route, tool, withheld)
		}
	}
	for route, tool := range served {
		if !registered[route] {
			t.Errorf("%s names %q, which is no route", tool, route)
		}
	}
	for route := range assist.Withheld {
		if !registered[route] {
			t.Errorf("%q is withheld and no route", route)
		}
	}
}

func TestTheActionsAreForSignedInUsers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	expect(t, h.browser().do("GET", "/api/assistants/actions", ""), http.StatusUnauthorized)

	viewer := &browser{h: h, token: "viewer@pve!ci=secret"} //nolint:gosec // the fake accounts' own
	rec := viewer.do("GET", "/api/assistants/actions", "")
	expect(t, rec, http.StatusOK)
	var got struct {
		Categories []assistantCategory `json:"categories"`
		Choices    []assist.Choice     `json:"choices"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	listed := 0
	for _, c := range got.Categories {
		listed += len(c.Actions)
	}
	if len(got.Categories) != len(assist.Categories) || listed != len(assist.Actions) || len(got.Choices) != len(assist.Choices) {
		t.Errorf("%d categories, %d actions, %d choices", len(got.Categories), listed, len(got.Choices))
	}
	if first := got.Categories[0].Actions[0]; first != (assistantAction{Name: "list_clusters", Title: "List clusters", Switch: true}) {
		t.Errorf("first action = %+v", first)
	}
	for _, c := range got.Categories {
		for _, a := range c.Actions {
			if want := a.Name == "delete_cluster"; want && !a.Loses || a.Name == "list_clusters" && a.Loses {
				t.Errorf("%s loses = %v", a.Name, a.Loses)
			}
		}
	}
}
