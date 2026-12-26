package assist

import (
	"errors"
	"testing"
	"time"
)

const actionDelete = "delete_cluster"

func losing(g *Grant, args, cluster string) *Request {
	r := asked(g, actionDelete, args, cluster)
	r.State = Delayed
	return r
}

func TestOneLosingChangeAtATimeForEachPerson(t *testing.T) {
	t.Parallel()
	f, s, g := queued(t)
	second, _ := f.add(t, s, "a@pve")
	other, _ := f.add(t, s, "b@pve")
	q := submit(t, s, losing(&g, `{"a":1}`, "default/one"))
	if q.State != Delayed || !q.Loses || !q.RunsAt.Equal(f.clock.Add(LossDelay)) {
		t.Fatalf("%+v", q)
	}
	refused := func(r *Request) {
		t.Helper()
		_, _, err := s.Submit(t.Context(), r)
		if under, ok := errors.AsType[*OneLosingError](err); !ok || under.ID != q.ID {
			t.Fatal("a second losing change starts", err)
		}
	}
	refused(losing(&g, `{"a":2}`, "default/two"))
	refused(losing(&second, `{"a":2}`, "default/two"))
	submit(t, s, losing(&other, `{"a":2}`, "default/two"))
	if _, err := s.Due(t.Context(), q.ID); err != nil {
		t.Fatal(err)
	}
	refused(losing(&second, `{"a":3}`, "default/three"))
}

func TestARestartTurnsADelayedRequestIntoAWaitingOne(t *testing.T) {
	t.Parallel()
	f, s, g := queued(t)
	q := submit(t, s, losing(&g, `{}`, "default/one"))
	after := f.open(t)
	got, err := after.Request(t.Context(), q.ID)
	if err != nil || got.State != Waiting || !got.RunsAt.IsZero() {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := after.Due(t.Context(), q.ID); !errors.Is(err, ErrNotWaiting) {
		t.Fatal("it runs after the restart", err)
	}
}

func TestEndingOrLoweringCancelsADelayedRequest(t *testing.T) {
	t.Parallel()
	_, s, g := queued(t)
	lowered := asked(&g, "add_nodes", `{}`, "default/one")
	lowered.State = Delayed
	first := submit(t, s, lowered)
	if _, err := s.Lower(t.Context(), g.ID, map[string]State{"add_nodes": Off}); err != nil {
		t.Fatal(err)
	}
	second := submit(t, s, losing(&g, `{}`, "default/two"))
	if _, err := s.StopAll(t.Context(), "a@pve"); err != nil {
		t.Fatal(err)
	}
	if a, b := stateOf(t, s, first.ID), stateOf(t, s, second.ID); a != Cancelled || b != Cancelled {
		t.Fatal(a, b)
	}
}

func TestRaisingASwitchAgainKeepsTheBrakes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.open(t)
	g, _, err := s.Add(t.Context(), &NewGrant{
		Person: "a@pve", Name: "laptop", Made: ByKey, PVEToken: "u@pve!t=secret",
		Switches: map[string]State{actionDelete: Allowed}, Ends: f.clock.Add(grantLife),
	})
	if err != nil {
		t.Fatal(err)
	}
	q := submit(t, s, losing(&g, `{}`, "default/one"))
	if _, err := s.Lower(t.Context(), g.ID, map[string]State{actionDelete: Off}); err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(allowedFor)
	if err := s.Raise(t.Context(), g.ID, map[string]State{actionDelete: Allowed}); err != nil {
		t.Fatal(err)
	}
	if got := stateOf(t, s, q.ID); got != Cancelled {
		t.Fatal("raising the switch brings the request back", got)
	}
	again, err := s.Grant(t.Context(), g.ID)
	if err != nil {
		t.Fatal(err)
	}
	forbidden := false
	d := Decide(&Call{
		Grant: again, Action: actionDelete, Facts: &Facts{}, ReadOnly: map[string]bool{},
		NoAllowed: &forbidden, Now: f.clock,
	})
	if d.Verdict != Delay {
		t.Fatal("a switch raised again runs without the delay", d)
	}
}

func TestStoppingStandsInMemoryWhenTheStoreCannotBeWritten(t *testing.T) {
	t.Parallel()
	_, s, g := queued(t)
	q := submit(t, s, losing(&g, `{}`, "default/one"))
	s.file += "/no/such"
	if _, err := s.StopAll(t.Context(), "a@pve"); err == nil {
		t.Fatal("the failed write is not told")
	}
	if got, err := s.Grant(t.Context(), g.ID); err != nil || !got.Stopped || stateOf(t, s, q.ID) != Cancelled {
		t.Fatal("it did not stop", err, stateOf(t, s, q.ID))
	}
}

func TestAWeakenedBackupSettingIsRemembered(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.open(t)
	see := func(s *Store, settings string, weaker bool) time.Time {
		t.Helper()
		at, err := s.SeeBackups(t.Context(), "default/one", settings, func(string) bool { return weaker })
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	if !see(s, "a", true).IsZero() {
		t.Fatal("the first sight is a cut")
	}
	cut := f.clock
	if got := see(s, "b", true); !got.Equal(cut) {
		t.Fatal(got)
	}
	f.clock = f.clock.Add(time.Hour)
	if got := see(s, "a", false); !got.Equal(cut) {
		t.Fatal("restoring the setting forgets the cut", got)
	}
	if got := see(f.open(t), "a", false); !got.Equal(cut) {
		t.Fatal("a restart forgets the cut", got)
	}
}

func TestOnlyAllowedThatEndsShowsWhen(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	g, _, err := f.open(t).Add(t.Context(), &NewGrant{
		Person: "a@pve", Name: "laptop", Made: ByKey, PVEToken: "u@pve!t=secret",
		Switches: map[string]State{"add_nodes": Allowed, actionDelete: Allowed}, Ends: f.clock.Add(grantLife),
	})
	if err != nil {
		t.Fatal(err)
	}
	until := g.AllowedUntil()
	if len(until) != 1 || !until[actionDelete].Equal(f.clock.Add(allowedFor)) {
		t.Fatal(until)
	}
}
