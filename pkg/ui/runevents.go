package ui

import (
	"cmp"
	"net/http"
	"slices"
	"strings"
	"time"
)

const runEventsKept = runsFailedShown

func (s *Server) runEvents(w http.ResponseWriter, r *http.Request, u user) {
	c, _, ok := s.cluster(w, r, u)
	if !ok {
		return
	}
	since, err := time.Parse(time.RFC3339, r.URL.Query().Get("since"))
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "since: a time such as 2026-10-31T09:00:00Z")
		return
	}
	since = later(since, s.now().Add(-runEventsKept))
	m := readManagement(r.Context(), u.kube, c)
	if m.eventsErr != nil {
		s.Log.ErrorContext(r.Context(), "reading a cluster's events", "cluster", c.Namespace+"/"+c.Name, "error", m.eventsErr)
		writeError(w, http.StatusBadGateway, "the events could not be read: "+problem(m.eventsErr))
		return
	}
	ours := clusterObject(c, &m)
	merged := eventMerge{}
	for i := range m.events {
		if ours(m.events[i].InvolvedObject) {
			merged.add(sourceManagement, &m.events[i], since)
		}
	}
	list := make([]eventView, 0, len(merged))
	for _, e := range merged {
		e.First = later(e.First, since)
		list = append(list, *e)
	}
	slices.SortFunc(list, func(x, y eventView) int {
		return cmp.Or(x.First.Compare(y.First), strings.Compare(x.Object, y.Object), strings.Compare(x.Message, y.Message))
	})
	if len(list) > eventsShown {
		list = list[len(list)-eventsShown:]
	}
	writeJSON(w, http.StatusOK, list)
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
