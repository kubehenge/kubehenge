package ui

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/kubehenge/kubehenge/pkg/redact"
)

// logSearch is what of a whole log is asked for: the lines holding text, written since then.
type logSearch struct {
	text  string
	since time.Time
}

func logSearchOf(query url.Values) (logSearch, error) {
	q := logSearch{text: strings.ToLower(query.Get("search"))}
	if since := query.Get("since"); since != "" {
		at, err := time.Parse(time.RFC3339, since)
		if err != nil {
			return q, errors.New("since is an RFC 3339 time, such as 2026-01-02T15:04:05Z")
		}
		q.since = at
	}
	return q, nil
}

func (q logSearch) asked() bool { return q.text != "" || !q.since.IsZero() }

// The time of a line as Velero writes it.
var lineTime = regexp.MustCompile(`\btime="([^"]+)"`)

func (q logSearch) keeps(line string) bool {
	if m := lineTime.FindStringSubmatch(line); m != nil && !q.since.IsZero() {
		if at, err := time.Parse(time.RFC3339, m[1]); err == nil && at.Before(q.since) {
			return false
		}
	}
	return strings.Contains(strings.ToLower(line), q.text)
}

// takeBackReach is how many redacted lines a later one can still change.
const takeBackReach = 256

// lines is the last n lines of a log that the search keeps, and whether it left earlier ones out.
// They are redacted before they are searched, so that no search finds a secret or a part of a key.
func (q logSearch) lines(r io.Reader, n int) ([]string, bool, error) {
	found, more := []string{}, false
	var redacted redact.Lines
	take := func(held int) {
		done := max(0, len(redacted.Out)-held)
		for _, l := range redacted.Out[:done] {
			if q.keeps(l) {
				found = append(found, l)
			}
		}
		redacted.Out = slices.Delete(redacted.Out, 0, done)
		if len(found) > n {
			found, more = slices.Delete(found, 0, len(found)-n), true
		}
	}
	scan := bufio.NewScanner(io.LimitReader(r, maxVeleroLog))
	scan.Buffer(make([]byte, 0, bufio.MaxScanTokenSize), maxVeleroLogLine)
	for scan.Scan() {
		redacted.Add(scan.Text())
		if len(redacted.Out) > takeBackReach+takeBackReach {
			take(takeBackReach)
		}
	}
	take(0)
	if err := scan.Err(); err != nil {
		return found, more, fmt.Errorf("the log: %w", err)
	}
	return found, more, nil
}
