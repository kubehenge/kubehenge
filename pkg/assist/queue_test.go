package assist

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func asked(g *Grant, action, args, cluster string) *Request {
	return &Request{
		Grant: g.ID, Action: action, Args: []byte(args), Clusters: []string{cluster},
		Preview: []byte(`{}`), Digest: "d", State: Waiting,
	}
}

func submit(t *testing.T, s *Store, r *Request) Request {
	t.Helper()
	q, _, err := s.Submit(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func stateOf(t *testing.T, s *Store, id string) RequestState {
	t.Helper()
	q, err := s.Request(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return q.State
}

func queued(t *testing.T) (*fixture, *Store, Grant) {
	t.Helper()
	f := newFixture(t)
	s := f.open(t)
	g, _ := f.add(t, s, "a@pve")
	return f, s, g
}

func TestAskingTwiceGivesTheSameRequest(t *testing.T) {
	t.Parallel()
	_, s, g := queued(t)
	first := asked(&g, "add_nodes", `{"a":1}`, "default/one")
	first.Reason = "load"
	q := submit(t, s, first)
	again := asked(&g, "add_nodes", `{"a":1}`, "default/one")
	again.Reason = "other words"
	got, added, err := s.Submit(t.Context(), again)
	if err != nil || added || got.ID != q.ID || got.Reason != "load" || got.Person != "a@pve" || got.Assistant != "laptop" {
		t.Fatalf("%+v %v %v", got, added, err)
	}
}

func TestSeveralChangesWaitForOneCluster(t *testing.T) {
	t.Parallel()
	_, s, g := queued(t)
	first := submit(t, s, asked(&g, "add_nodes", `{"a":1}`, "default/one"))
	second := submit(t, s, asked(&g, "add_nodes", `{"a":2}`, "default/one"))
	if first.ID == second.ID || second.State != Waiting {
		t.Fatalf("%+v", second)
	}
}

func TestARefusedChangeCannotBeAskedForAnHour(t *testing.T) {
	t.Parallel()
	f, s, g := queued(t)
	q := submit(t, s, asked(&g, "add_nodes", `{}`, "default/one"))
	if _, err := s.Close(t.Context(), q.ID, Refused, "b@pve", "no"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Submit(t.Context(), asked(&g, "add_nodes", `{}`, "default/one")); !errors.Is(err, ErrRefusedBefore) {
		t.Fatal("asked again at once", err)
	}
	f.clock = f.clock.Add(time.Hour)
	submit(t, s, asked(&g, "add_nodes", `{}`, "default/one"))
}

func TestARefusedChangeThatMayBeAskedAgainIsTaken(t *testing.T) {
	t.Parallel()
	_, s, g := queued(t)
	q := submit(t, s, asked(&g, "add_nodes", `{}`, "default/one"))
	if _, err := s.Close(t.Context(), q.ID, Refused, "b@pve", "no"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AskAgain(t.Context(), q.ID); err != nil {
		t.Fatal(err)
	}
	submit(t, s, asked(&g, "add_nodes", `{}`, "default/one"))
}

func TestAnAssistantHasAtMostTwentyWaiting(t *testing.T) {
	t.Parallel()
	_, s, g := queued(t)
	for i := range maxWaiting {
		cluster := "default/" + strings.Repeat("c", i+1)
		submit(t, s, asked(&g, "add_nodes", fmt.Sprintf(`{"n":%d}`, i), cluster))
	}
	if _, _, err := s.Submit(t.Context(), asked(&g, "add_nodes", `{"a":1}`, "default/last")); !errors.Is(err, ErrTooManyWaiting) {
		t.Fatal("a twenty-first waits", err)
	}
}

func TestAReasonIsPlainAndShort(t *testing.T) {
	t.Parallel()
	_, s, g := queued(t)
	r := asked(&g, "add_nodes", `{}`, "default/one")
	r.Reason = strings.Repeat("a", maxReason+1)
	if _, _, err := s.Submit(t.Context(), r); !errors.Is(err, ErrLongReason) {
		t.Fatal("a long reason is taken", err)
	}
	r.Reason = " a\x1b[31mb "
	if q := submit(t, s, r); q.Reason != "a[31mb" {
		t.Fatalf("%q", q.Reason)
	}
}

func TestAStrayArgumentIsNoOtherChange(t *testing.T) {
	t.Parallel()
	_, s, g := queued(t)
	q := submit(t, s, asked(&g, "cordon_machine", `{"namespace":"default","cluster":"one","machine":"m"}`, "default/one"))
	if _, err := s.Close(t.Context(), q.ID, Refused, "b@pve", "no"); err != nil {
		t.Fatal(err)
	}
	stray := asked(&g, "cordon_machine", `{"namespace":"default","cluster":"one","machine":"m","version":"x"}`, "default/one")
	if _, _, err := s.Submit(t.Context(), stray); !errors.Is(err, ErrRefusedBefore) {
		t.Fatal("asked again at once", err)
	}
}

func TestARequestStoppedWhileClaimedIsNotBroughtBack(t *testing.T) {
	t.Parallel()
	_, s, g := queued(t)
	q := submit(t, s, asked(&g, "add_nodes", `{}`, "default/one"))
	if _, err := s.Claim(t.Context(), q.ID, "b@pve", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StopAll(t.Context(), "a@pve"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Postpone(t.Context(), q.ID, &Later{Why: "busy", Keep: true})
	if err != nil || got.State != Cancelled {
		t.Fatal(got.State, err)
	}
}

func TestFinishedRequestsAreKeptToANumber(t *testing.T) {
	t.Parallel()
	_, s, g := queued(t)
	ended := func(args string, state RequestState) {
		t.Helper()
		q := submit(t, s, asked(&g, "add_nodes", args, "default/one"))
		if _, err := s.Close(t.Context(), q.ID, state, "a@pve", ""); err != nil {
			t.Fatal(err)
		}
	}
	ended(`{"a":0}`, Refused)
	for i := range keptFinished + 5 {
		ended(fmt.Sprintf(`{"n":%d}`, i), Withdrawn)
	}
	all, err := s.Requests(t.Context())
	if err != nil || len(all) != keptFinished+1 {
		t.Fatal(len(all), err)
	}
	if _, _, err := s.Submit(t.Context(), asked(&g, "add_nodes", `{"a":0}`, "default/one")); !errors.Is(err, ErrRefusedBefore) {
		t.Fatal("the refusal was dropped", err)
	}
}

func TestARequestWaitsUntilDecidedAndAFinishedOneIsDropped(t *testing.T) {
	t.Parallel()
	f, s, g := queued(t)
	q := submit(t, s, asked(&g, "add_nodes", `{}`, "default/one"))
	f.clock = f.clock.Add(30 * keptFor)
	if got := stateOf(t, s, q.ID); got != Waiting {
		t.Fatal(got)
	}
	if _, err := s.Close(t.Context(), q.ID, Withdrawn, "a@pve", ""); err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(keptFor)
	if _, err := s.Request(t.Context(), q.ID); !errors.Is(err, ErrNoRequest) {
		t.Fatal("kept", err)
	}
}

func TestFiftyClaimsHaveOneWinner(t *testing.T) {
	t.Parallel()
	_, s, g := queued(t)
	q := submit(t, s, asked(&g, "add_nodes", `{}`, "default/one"))
	var won atomic.Int32
	var all sync.WaitGroup
	for range 50 {
		all.Go(func() {
			_, err := s.Claim(t.Context(), q.ID, "b@pve", "")
			switch {
			case err == nil:
				won.Add(1)
			case !errors.Is(err, ErrNotWaiting):
				t.Error(err)
			}
		})
	}
	all.Wait()
	if won.Load() != 1 {
		t.Fatal(won.Load(), "claims")
	}
}

func TestARestartKeepsWaitingAndMakesActingUnknown(t *testing.T) {
	t.Parallel()
	f, s, g := queued(t)
	waits := submit(t, s, asked(&g, "add_nodes", `{"cluster":"one"}`, "default/one"))
	acts := submit(t, s, asked(&g, "add_nodes", `{"cluster":"two"}`, "default/two"))
	if _, err := s.Claim(t.Context(), acts.ID, "b@pve", ""); err != nil {
		t.Fatal(err)
	}
	s = f.open(t)
	if got := stateOf(t, s, waits.ID); got != Waiting {
		t.Fatal(got)
	}
	if got := stateOf(t, s, acts.ID); got != Unknown {
		t.Fatal(got)
	}
	if _, err := s.Claim(t.Context(), acts.ID, "b@pve", ""); !errors.Is(err, ErrNotWaiting) {
		t.Fatal("a cut-off change runs again", err)
	}
}

func TestEndingAGrantOrLoweringASwitchCancelsWhatWaits(t *testing.T) {
	t.Parallel()
	_, s, g := queued(t)
	lowered := submit(t, s, asked(&g, "add_nodes", `{}`, "default/one"))
	ended := submit(t, s, asked(&g, actionPause, `{}`, "default/two"))
	if _, err := s.Lower(t.Context(), g.ID, map[string]State{"add_nodes": Off}); err != nil {
		t.Fatal(err)
	}
	if a, b := stateOf(t, s, lowered.ID), stateOf(t, s, ended.ID); a != Cancelled || b != Waiting {
		t.Fatal(a, b)
	}
	if _, err := s.End(t.Context(), g.ID); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, s, ended.ID); got != Cancelled {
		t.Fatal(got)
	}
}
