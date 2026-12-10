package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/notify"
)

// The management cluster's credentials are told while they run out within 30 days or have, and the
// problem clears once an apply renewed them.
func TestCredentialsRunningOutAreTold(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		expires  time.Time
		severity string
		title    string
	}{
		"far":     {now.AddDate(0, 0, 200), "", ""},
		"soon":    {now.AddDate(0, 0, 10), notify.Warning, "Management cluster's credentials run out on 2026-12-20"},
		"expired": {now.AddDate(0, 0, -1), notify.Error, "Management cluster's credentials ran out on 2026-12-09"},
	} {
		a := &appliance.Appliance{Dir: t.TempDir()}
		dir := filepath.Join(a.Dir, "management")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(appliance.Applied{CredentialsExpire: tc.expires})
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(dir, "applied.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		s := &Server{Appliance: a, clock: func() time.Time { return now }}
		var found notifyFound
		s.findCredentials(&found)
		if tc.title == "" {
			if len(found.problems) != 0 {
				t.Errorf("%s: got %+v", name, found.problems)
			}
			continue
		}
		if len(found.problems) != 1 || found.problems[0].Key != notifyCredentialsKey || found.problems[0].Severity != tc.severity || found.problems[0].Title != tc.title {
			t.Errorf("%s: got %+v", name, found.problems)
		}
	}
}

func TestRenewedCredentialsAreResolved(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := &notifyState{Since: now}
	soon := notify.Notice{Key: notifyCredentialsKey, Severity: notify.Warning, Title: "soon"}
	if got := st.step(now, &notifyFound{problems: []notify.Notice{soon}, listed: true}); len(got) != 0 {
		t.Fatalf("told before the hold: %v", got)
	}
	later := now.Add(notifyHold)
	if got := st.step(later, &notifyFound{problems: []notify.Notice{soon}, listed: true}); len(got) != 1 || got[0].Severity != notify.Warning {
		t.Fatalf("got %v", got)
	}
	gone := notify.Notice{Key: notifyCredentialsKey, Severity: notify.Error, Title: "gone"}
	if got := st.step(later.Add(time.Minute), &notifyFound{problems: []notify.Notice{gone}, listed: true}); len(got) != 1 || got[0].Severity != notify.Error {
		t.Fatalf("an expiry is told as an error: %v", got)
	}
	if got := st.step(later.Add(2*time.Minute), &notifyFound{read: map[string]bool{"": true}, listed: true}); len(got) != 1 || got[0].Severity != notify.Resolved {
		t.Errorf("renewed: got %v", got)
	}
}
