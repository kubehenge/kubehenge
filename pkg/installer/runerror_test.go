package installer

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestLogRunError(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	x := &OSExec{Log: &log}
	logRunError(x, nil)
	if log.Len() != 0 {
		t.Fatalf("a successful run wrote %q", log.String())
	}
	logRunError(x, errors.New("container 100 did not start"))
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	if last := lines[len(lines)-1]; !strings.Contains(last, "run failed") || !strings.Contains(last, "container 100 did not start") {
		t.Fatalf("last log line %q", last)
	}
	logRunError(&fakeExecForLog{}, errors.New("x"))
}

func TestRunnerLogsGivingUp(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	r := &Runner{Exec: &OSExec{Log: &log}}
	r.logGaveUp("start", errors.New("container 100 did not start"))
	if got := log.String(); got != "gave up at step start: container 100 did not start\n" {
		t.Fatalf("log %q", got)
	}
}

type fakeExecForLog struct{ Exec }
