package ui

import (
	"net/http"

	"github.com/kubehenge/kubehenge/pkg/assist"
)

// assistantRoutes are the routes of AI assistants.
func (s *Server) assistantRoutes(mux router) {
	mux.HandleFunc("GET /api/assistants/actions", s.signedIn(assistantActions))
	s.requestRoutes(mux)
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
