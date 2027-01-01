package installer

import (
	"bytes"
	"context"
	"regexp"
	"testing"
)

func TestTheLogDatesEveryCommand(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	if _, err := (&OSExec{Log: &log}).Run(context.Background(), "go", "version"); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ [\d.]+[µm]?s \$ go version\n`).MatchString(log.String()) {
		t.Errorf("the log: %q", log.String())
	}
}
