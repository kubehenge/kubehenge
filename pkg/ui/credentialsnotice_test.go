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

func TestManagementCredentialsEndingSoonAreWarnedOf(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name    string
		expires time.Time
		want    bool
	}{
		{"a year left", now.AddDate(1, 0, 0), false},
		{"29 days left", now.Add(29 * 24 * time.Hour), true},
		{"ended", now.Add(-time.Hour), true},
		{"not recorded", time.Time{}, false},
	} {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "management"), 0o750); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(appliance.Applied{CredentialsExpire: c.expires})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "management", "applied.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		s := &Server{Appliance: &appliance.Appliance{Dir: dir}, clock: func() time.Time { return now }}
		found := notifyFound{}
		s.findCredentials(&found)
		if got := len(found.problems) == 1 && found.problems[0].Key == notifyCredentialsKey && found.problems[0].Severity == notify.Warning; got != c.want {
			t.Errorf("%s: problems %+v", c.name, found.problems)
		}
	}
}
