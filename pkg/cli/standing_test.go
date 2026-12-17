package cli

import (
	"encoding/json"
	"maps"
	"os"
	"testing"
	"time"
)

type standingCase struct {
	Name    string         `json:"name"`
	Cluster map[string]any `json:"cluster"`
	Health  []healthAnswer `json:"health"`
	Expect  standing       `json:"expect"`
}

type standingCases struct {
	Now   time.Time      `json:"now"`
	Base  map[string]any `json:"base"`
	Cases []standingCase `json:"cases"`
}

// The same cases web/src/standing.test.ts runs against the page's standing().
func TestStandingMatchesThePage(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../web/src/standing.cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var file standingCases
	if err = json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	for _, c := range file.Cases {
		merged := maps.Clone(file.Base)
		maps.Copy(merged, c.Cluster)
		body, err := json.Marshal(merged)
		if err != nil {
			t.Fatal(err)
		}
		var state clusterState
		if err = json.Unmarshal(body, &state); err != nil {
			t.Fatal(err)
		}
		var health *healthAnswer
		if len(c.Health) > 0 {
			health = &c.Health[0]
		}
		got := standingOf(&state, health, file.Now)
		if got != c.Expect {
			t.Errorf("%s: standing %+v, want %+v", c.Name, got, c.Expect)
		}
	}
}
