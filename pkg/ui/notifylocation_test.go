package ui

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/notify"
)

func TestALocationIsToldOnceEachWayAcrossARestart(t *testing.T) {
	t.Parallel()
	start := time.Date(2027, 1, 1, 6, 0, 0, 0, time.UTC)
	down := &notifyFound{read: map[string]bool{"": true}, listed: true, locationsRead: true, problems: []notify.Notice{
		{Key: notifyLocationKey + "berlin", Severity: notify.Error, Title: "Location berlin not reachable", At: start},
	}}
	st := notifyState{Problems: map[string]*notifyProblem{"team-a/web/x/Nodes": {Notice: notify.Notice{Cluster: "team-a/web"}, Seen: start}}}
	down.quiet = map[string]bool{"team-a/web": true}
	down.read["team-a/web"] = false
	if got := st.step(start.Add(notifyHold), down); len(got) != 1 {
		t.Fatalf("told %v", got)
	}
	if len(st.Problems) != 1 {
		t.Errorf("the cluster's untold problem is kept: %v", st.Problems)
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var again notifyState
	if err := json.Unmarshal(raw, &again); err != nil {
		t.Fatal(err)
	}
	if got := again.step(start.Add(time.Hour), down); len(got) != 0 {
		t.Errorf("told again after a restart: %v", got)
	}
	unread := &notifyFound{read: map[string]bool{"": true}, listed: true}
	if got := again.step(start.Add(2*time.Hour), unread); len(got) != 0 {
		t.Errorf("resolved without reading the locations: %v", got)
	}
	up := &notifyFound{read: map[string]bool{"": true}, listed: true, locationsRead: true}
	if got := again.step(start.Add(3*time.Hour), up); len(got) != 1 || got[0].Severity != notify.Resolved {
		t.Fatalf("told %v", got)
	}
}
