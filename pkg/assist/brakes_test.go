package assist

import (
	"testing"
	"time"
)

const actionDelete = "delete_cluster"

func losing(g *Grant, args, cluster string) *Request {
	r := asked(g, actionDelete, args, cluster)
	r.State = Delayed
	return r
}

func TestSeveralLossesAreDelayedAtOnce(t *testing.T) {
	t.Parallel()
	f, s, g := queued(t)
	for _, args := range []string{`{"a":1}`, `{"a":2}`} {
		q := submit(t, s, losing(&g, args, "default/one"))
		if q.State != Delayed || !q.Loses || !q.RunsAt.Equal(f.clock.Add(LossDelay)) {
			t.Fatalf("%+v", q)
		}
	}
}

func TestARestartStartsTheDelayAgain(t *testing.T) {
	t.Parallel()
	f, s, g := queued(t)
	q := submit(t, s, losing(&g, `{}`, "default/one"))
	f.clock = f.clock.Add(time.Hour)
	after := f.open(t)
	told, err := after.Restarted(t.Context())
	if err != nil || len(told) != 1 || told[0].ID != q.ID || told[0].State != Delayed || !told[0].RunsAt.Equal(f.clock.Add(LossDelay)) {
		t.Fatalf("%+v %v", told, err)
	}
	if again, err := after.Restarted(t.Context()); err != nil || len(again) != 0 {
		t.Fatal("told twice", again, err)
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
		Switches: map[string]State{actionDelete: Allowed}, Ends: f.clock.Add(GrantMaxAge),
	})
	if err != nil {
		t.Fatal(err)
	}
	q := submit(t, s, losing(&g, `{}`, "default/one"))
	if _, err := s.Lower(t.Context(), g.ID, map[string]State{actionDelete: Off}); err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(time.Hour)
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
	if count(t, s) != 0 || stateOf(t, s, q.ID) != Cancelled {
		t.Fatal("it did not stop", count(t, s), stateOf(t, s, q.ID))
	}
}
