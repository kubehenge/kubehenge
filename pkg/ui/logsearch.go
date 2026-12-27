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
	line = strings.ToLower(line)
	// a|b finds either, as a search is no pattern.
	asked := false
	for word := range strings.SplitSeq(q.text, "|") {
		if word != "" {
			if strings.Contains(line, word) {
				return true
			}
			asked = true
		}
	}
	return !asked
}

// lineCut ends a line that was too long to read whole.
const lineCut = " [line cut]"

// eachLine gives each line of a log, a longer one than most cut there.
func eachLine(r io.Reader, most int, take func(string)) error {
	br := bufio.NewReader(r)
	var line []byte
	cut := false
	for {
		part, more, err := br.ReadLine()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("the log: %w", err)
		}
		room := min(len(part), most-len(line))
		line, cut = append(line, part[:room]...), cut || room < len(part)
		if more {
			continue
		}
		if cut {
			line = append(line, lineCut...)
		}
		take(string(line))
		line, cut = line[:0], false
	}
}

// takeBackReach is how many redacted lines a later one can still change.
const takeBackReach = 256

// lines is the last n lines of a log that the search keeps, whether it left earlier ones out, and
// how many it searched where it kept none. They are redacted before they are searched, so that no search finds a secret or a part of a key.
func (q logSearch) lines(r io.Reader, n int) ([]string, bool, *int, error) {
	found, more, searched := []string{}, false, 0
	var redacted redact.Lines
	take := func(held int) {
		done := max(0, len(redacted.Out)-held)
		for _, l := range redacted.Out[:done] {
			searched++
			if q.keeps(l) {
				found = append(found, l)
			}
		}
		redacted.Out = slices.Delete(redacted.Out, 0, done)
		if len(found) > n {
			found, more = slices.Delete(found, 0, len(found)-n), true
		}
	}
	err := eachLine(io.LimitReader(r, maxVeleroLog), maxVeleroLogLine, func(line string) {
		redacted.Add(line)
		if len(redacted.Out) > takeBackReach+takeBackReach {
			take(takeBackReach)
		}
	})
	take(0)
	if len(found) > 0 {
		return found, more, nil, err
	}
	return found, more, &searched, err
}
