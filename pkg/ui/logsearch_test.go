package ui

import (
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestASearchFindsTheLineInAWholeLog(t *testing.T) {
	t.Parallel()
	q, err := logSearchOf(url.Values{"search": {"ERROR"}, "since": {"2026-01-02T00:00:00Z"}})
	if err != nil {
		t.Fatal(err)
	}
	log := `time="2026-01-01T00:00:00Z" level=error msg=old
time="2026-01-03T00:00:00Z" level=error msg=first
time="2026-01-03T00:00:01Z" level=error msg=second
` + strings.Repeat("level=info msg=fine\n", 2000)
	lines, more, _, err := q.lines(strings.NewReader(log), 1)
	if err != nil || !more || !slices.Equal(lines, []string{`time="2026-01-03T00:00:01Z" level=error msg=second`}) {
		t.Errorf("%q, %v, %v", lines, more, err)
	}
	if _, err := logSearchOf(url.Values{"since": {"yesterday"}}); err == nil {
		t.Error("a time that is none passes")
	}
}

func TestASearchFindsNoSecret(t *testing.T) {
	t.Parallel()
	// Put together here so that no scanner takes a test value for a real one.
	log := "-----BEGIN " + "PRIVATE KEY-----\n" + strings.Repeat("MIIEplantedplanted\n", 3) + "password=hunter2x"
	for _, text := range []string{"planted", "hunter2x"} {
		lines, _, _, err := logSearch{text: text}.lines(strings.NewReader(log), 10)
		if err != nil || len(lines) != 0 {
			t.Errorf("%s: %q, %v", text, lines, err)
		}
	}
}

func TestASearchReadsPastALongLineAndSaysWhatItSearched(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", maxVeleroLogLine+10)
	lines, _, searched, err := logSearch{text: "fail|error"}.lines(strings.NewReader(long+"\nan error\nfine\nit failed"), 10)
	if err != nil || searched != nil || !slices.Equal(lines, []string{"an error", "it failed"}) {
		t.Errorf("%q, %v, %v", lines, searched, err)
	}
	lines, _, searched, err = logSearch{text: "panic"}.lines(strings.NewReader(long+"\nfine"), 10)
	if err != nil || len(lines) != 0 || searched == nil || *searched != 2 {
		t.Errorf("%q, %v, %v", lines, searched, err)
	}
}
