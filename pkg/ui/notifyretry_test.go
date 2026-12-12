package ui

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/notify"
)

// fakeTarget is a target that takes notices, or refuses them while down.
type fakeTarget struct {
	kind  string
	down  bool
	calls int
	got   []string
}

func (f *fakeTarget) Kind() string { return f.kind }

func (f *fakeTarget) Send(_ context.Context, n *notify.Notice) error {
	f.calls++
	if f.down {
		return errors.New("down")
	}
	f.got = append(f.got, n.Title)
	return nil
}

func problemToTell(key string) notify.Notice {
	return notify.Notice{Key: key, Severity: notify.Error, Title: "Problem " + key}
}

// A target that failed is left alone for a delay that doubles, and gets only what it missed, while
// the others got their notice once. The queue and delays survive a restart.
func TestATargetThatFailedGetsOnlyWhatItMissedAfterAGrowingDelay(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	good := &fakeTarget{kind: notify.PurposeNtfy}
	bad := &fakeTarget{kind: notify.PurposeWebhook, down: true}
	n := &h.server.notifier
	n.targets = []notify.Target{bad, good}
	h.server.send(t.Context(), n, []notify.Notice{problemToTell("a")})
	if len(good.got) != 1 || bad.calls != 1 || len(n.state.Queue) != 1 || !n.state.Backoff[bad.kind].Next.Equal(h.clock.Add(notifyEvery)) {
		t.Fatalf("good got %v, bad was called %d times, queue %d, backoff %+v", good.got, bad.calls, len(n.state.Queue), n.state.Backoff)
	}
	raw, err := json.Marshal(&n.state)
	if err != nil {
		t.Fatal(err)
	}
	var restarted notifyState
	if err = json.Unmarshal(raw, &restarted); err != nil || len(restarted.Queue) != 1 || restarted.Backoff[bad.kind].Fails != 1 {
		t.Fatalf("a restart kept %+v (%v)", restarted, err)
	}
	// Until its delay ends the target is not tried.
	h.server.send(t.Context(), n, nil)
	if bad.calls != 1 {
		t.Fatal("the target was tried again inside its delay")
	}
	h.clock = h.clock.Add(notifyEvery)
	h.server.send(t.Context(), n, []notify.Notice{problemToTell("b")})
	if bad.calls != 2 || !n.state.Backoff[bad.kind].Next.Equal(h.clock.Add(2*notifyEvery)) {
		t.Fatalf("bad was called %d times, backoff %+v, want the delay doubled", bad.calls, n.state.Backoff)
	}
	// The delay stops growing at an hour.
	for range 10 {
		h.clock = n.state.Backoff[bad.kind].Next
		h.server.send(t.Context(), n, nil)
	}
	if got := n.state.Backoff[bad.kind].Next.Sub(h.clock); got != notifyRetryCap {
		t.Errorf("the delay is %v, want %v", got, notifyRetryCap)
	}
	bad.down = false
	h.clock = n.state.Backoff[bad.kind].Next
	h.server.send(t.Context(), n, nil)
	if len(bad.got) != 2 || bad.got[0] != "Problem a" || bad.got[1] != "Problem b" || len(n.state.Queue) != 0 || len(n.state.Backoff) != 0 {
		t.Errorf("bad got %v, queue %d, backoff %v", bad.got, len(n.state.Queue), n.state.Backoff)
	}
	if len(good.got) != 2 {
		t.Errorf("good got %v, want each notice once", good.got)
	}
}

// A problem's resolution that no target took is not lost.
func TestAResolvedNoticeNoTargetTookIsToldAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	only := &fakeTarget{kind: notify.PurposeWebhook, down: true}
	n := &h.server.notifier
	n.targets = []notify.Target{only}
	n.state.Since = h.clock
	n.state.Problems = map[string]*notifyProblem{"c/x": {Notice: problemNotice("default/a", "VM paused", h.clock), Told: true}}
	tell := n.state.step(h.clock, &notifyFound{read: map[string]bool{"default/a": true}, listed: true})
	h.server.send(t.Context(), n, tell)
	if len(tell) != 1 || only.calls != 1 {
		t.Fatalf("told %v, called %d times", titles(tell), only.calls)
	}
	only.down = false
	h.clock = h.clock.Add(notifyEvery)
	h.server.send(t.Context(), n, nil)
	if len(only.got) != 1 || only.got[0] != "Resolved: default/a: VM paused" {
		t.Errorf("got %v, want the resolution", only.got)
	}
}

// A failed run is told again until a target takes it, without being found a second time.
func TestAFailedRunNoTargetTookIsToldAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	only := &fakeTarget{kind: notify.PurposeWebhook, down: true}
	n := &h.server.notifier
	n.targets = []notify.Target{only}
	n.state.Since = h.clock
	run := notify.Notice{Key: "run/template/x", Severity: notify.Error, Title: "Build template failed", At: h.clock.Add(time.Minute)}
	tell := n.state.step(h.clock.Add(2*time.Minute), &notifyFound{runs: []notify.Notice{run}})
	h.server.send(t.Context(), n, tell)
	only.down = false
	h.clock = h.clock.Add(notifyEvery)
	h.server.send(t.Context(), n, n.state.step(h.clock, &notifyFound{runs: []notify.Notice{run}}))
	if len(only.got) != 1 || only.got[0] != run.Title {
		t.Errorf("got %v, want the run once", only.got)
	}
}

// A notice no target took for a day is not sent once more, and its problem is raised again.
func TestAnExpiredNoticeRaisesItsProblemAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	only := &fakeTarget{kind: notify.PurposeWebhook, down: true}
	n := &h.server.notifier
	n.targets = []notify.Target{only}
	n.state.Since = h.clock
	n.state.Problems = map[string]*notifyProblem{"c/x": {Notice: problemNotice("default/a", "VM paused", h.clock), Told: true}}
	h.server.send(t.Context(), n, []notify.Notice{problemNotice("default/a", "VM paused", h.clock)})
	n.state.Problems["default/a/VM paused"] = &notifyProblem{Notice: problemNotice("default/a", "VM paused", h.clock), Told: true}
	h.clock = h.clock.Add(notifyQueueKept + time.Minute)
	calls := only.calls
	h.server.send(t.Context(), n, nil)
	if only.calls != calls || len(n.state.Queue) != 0 || n.state.Problems["default/a/VM paused"].Told {
		t.Errorf("calls %d to %d, queue %d, problem %+v", calls, only.calls, len(n.state.Queue), n.state.Problems["default/a/VM paused"])
	}
}

type blockedTarget struct {
	entered, release chan struct{}
}

func (*blockedTarget) Kind() string { return notify.PurposeWebhook }

func (b *blockedTarget) Send(context.Context, *notify.Notice) error {
	close(b.entered)
	<-b.release
	return nil
}

// The Administration page reads the notifier's state while a slow target is being sent to.
func TestTheNotifierIsNotLockedWhileATargetIsSentTo(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	b := &blockedTarget{entered: make(chan struct{}), release: make(chan struct{})}
	n := &h.server.notifier
	n.targets = []notify.Target{b}
	done := make(chan struct{})
	go func() {
		h.server.send(t.Context(), n, []notify.Notice{problemToTell("a")})
		close(done)
	}()
	<-b.entered
	if !n.mu.TryLock() {
		t.Error("the notifier is locked while a target is sent to")
	} else {
		n.mu.Unlock()
	}
	close(b.release)
	<-done
}
