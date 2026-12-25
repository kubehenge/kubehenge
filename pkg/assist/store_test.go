package assist

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type testCounter struct {
	n     uint64
	fail  error
	tries int
}

func (c *testCounter) Kept(context.Context) (uint64, error) { return c.n, c.fail }

func (c *testCounter) Keep(_ context.Context, n uint64) error {
	c.tries++
	switch {
	case c.fail != nil:
		return c.fail
	case n < c.n:
		return errors.New("the counter is never lowered")
	}
	c.n = n
	return nil
}

type fixture struct {
	dir, keys string
	counter   testCounter
	clock     time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	return &fixture{dir: t.TempDir(), keys: t.TempDir(), clock: time.Date(2030, 1, 2, 12, 0, 0, 0, time.UTC)}
}

// open is the store as after a restart.
func (f *fixture) open(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore(f.dir, f.keys, &f.counter)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return f.clock }
	return s
}

func (f *fixture) add(t *testing.T, s *Store, person string) (Grant, string) {
	t.Helper()
	g, key, err := s.Add(t.Context(), &NewGrant{
		Person: person, Name: "laptop", Made: ByKey, PVEToken: "u@pve!t=secret",
		Switches: map[string]State{"add_nodes": Allowed}, Ends: f.clock.Add(GrantMaxAge),
	})
	if err != nil {
		t.Fatal(err)
	}
	return g, key
}

func count(t *testing.T, s *Store) int {
	t.Helper()
	all, err := s.Grants(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return len(all)
}

func TestKeptSealedAndHashed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.open(t)
	g, key := f.add(t, s, "a@pve")
	sealed, err := os.ReadFile(s.file)
	if err != nil || bytes.Contains(sealed, []byte("a@pve")) {
		t.Fatal("the file is not sealed", err)
	}
	c, err := open(s.key, sealed)
	if err != nil || string(c.Grants[0].PVE) != "u@pve!t=secret" || !bytes.Equal(c.Grants[0].KeyHash, hashOf(key)) {
		t.Fatal("the grant is not kept as a hash", err)
	}
	s = f.open(t)
	got, err := s.Authenticate(t.Context(), key)
	if err != nil || got.ID != g.ID || !got.LastUse.Equal(f.clock) {
		t.Fatal("the key does not work after a restart", err)
	}
	if token, err := s.PVEToken(t.Context(), g.ID); err != nil || token != "u@pve!t=secret" {
		t.Fatal("token", err)
	}
	if _, err := s.Authenticate(t.Context(), key+"x"); !errors.Is(err, ErrNoGrant) {
		t.Fatal("a wrong key works", err)
	}
	f.clock = f.clock.Add(GrantMaxAge)
	if _, err := s.Authenticate(t.Context(), key); !errors.Is(err, ErrNoGrant) {
		t.Fatal("an ended grant works", err)
	}
}

func TestLostFileEndsEveryGrant(t *testing.T) {
	t.Parallel()
	for name, harm := range map[string]func(t *testing.T, s *Store, older []byte){
		"older": func(t *testing.T, s *Store, older []byte) {
			t.Helper()
			if err := os.WriteFile(s.file, older, 0o600); err != nil { //nolint:gosec // G703: a path of the test's own
				t.Fatal(err)
			}
		},
		"missing": func(t *testing.T, s *Store, _ []byte) {
			t.Helper()
			if err := os.Remove(s.file); err != nil {
				t.Fatal(err)
			}
		},
		"no key": func(t *testing.T, s *Store, _ []byte) {
			t.Helper()
			if err := os.Remove(s.keyFile); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			s := f.open(t)
			g, key := f.add(t, s, "a@pve")
			older, err := os.ReadFile(s.file)
			if err != nil {
				t.Fatal(err)
			}
			f.add(t, s, "b@pve")
			if _, err := s.End(t.Context(), g.ID); err != nil {
				t.Fatal(err)
			}
			harm(t, s, older)
			for range 2 {
				s = f.open(t)
				if _, err := s.Authenticate(t.Context(), key); !errors.Is(err, ErrNoGrant) || count(t, s) != 0 {
					t.Fatal("access is left", err)
				}
				if lost, err := s.Lost(t.Context()); err != nil || lost == nil || lost.Why == "" {
					t.Fatal("it does not say so", err)
				}
			}
			f.add(t, s, "a@pve")
			if lost, _ := s.Lost(t.Context()); lost != nil || count(t, f.open(t)) != 1 {
				t.Fatal("no new start")
			}
		})
	}
}

func TestCrashBetweenFileAndCounter(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.open(t)
	g, _ := f.add(t, s, "a@pve")
	f.add(t, s, "b@pve")
	f.counter.fail = errors.New("unreachable")
	ended, err := s.End(t.Context(), g.ID)
	if !errors.Is(err, ErrCounter) || !slices.Equal(ended, []string{g.ID}) {
		t.Fatal(ended, err)
	}
	if _, err := f.open(t).Grants(t.Context()); err == nil {
		t.Fatal("grants open without their counter")
	}
	f.counter.fail = nil
	if n := count(t, f.open(t)); n != 1 || f.counter.n != 3 {
		t.Fatal("after the restart:", n, f.counter.n)
	}
}

func TestFailedWriteStillNarrows(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.open(t)
	g, key := f.add(t, s, "a@pve")
	file := s.file
	s.file = file + "/no/such"
	if err := s.Raise(t.Context(), g.ID, map[string]State{"reboot_machine": Allowed}); err == nil {
		t.Fatal("no error")
	}
	if got, _ := s.Grant(t.Context(), g.ID); got.Switches["reboot_machine"] != "" {
		t.Fatal("an unsaved raise holds")
	}
	if _, err := s.End(t.Context(), g.ID); err == nil {
		t.Fatal("no error")
	}
	if _, err := s.Authenticate(t.Context(), key); !errors.Is(err, ErrNoGrant) {
		t.Fatal("still works", err)
	}
	s.file = file
	if _, err := s.End(t.Context(), g.ID); err != nil || count(t, f.open(t)) != 0 {
		t.Fatal("the next try does not save it", err)
	}
}

func TestHeldEndingIsWrittenAgain(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.open(t)
	g, _ := f.add(t, s, "a@pve")
	file := s.file
	s.file = file + "/no/such"
	if _, err := s.End(t.Context(), g.ID); err == nil {
		t.Fatal("no error")
	}
	s.file = file
	f.clock = f.clock.Add(retryPause)
	count(t, s)
	if count(t, f.open(t)) != 0 || f.counter.n != 2 {
		t.Fatal("a later call does not save it", f.counter.n)
	}
}

func TestCounterIsTriedAgain(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.open(t)
	g, _ := f.add(t, s, "a@pve")
	f.counter.fail = errors.New("unreachable")
	if _, err := s.End(t.Context(), g.ID); !errors.Is(err, ErrCounter) {
		t.Fatal(err)
	}
	f.counter.fail = nil
	tries := f.counter.tries
	f.clock = f.clock.Add(retryPause - time.Second)
	count(t, s)
	if f.counter.tries != tries {
		t.Fatal("tried within the pause")
	}
	f.clock = f.clock.Add(time.Second)
	count(t, s)
	count(t, s)
	if f.counter.n != 2 || f.counter.tries != tries+1 {
		t.Fatal(f.counter.n, f.counter.tries-tries)
	}
}

func TestCloneNeverLowersTheCounter(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.open(t)
	g, _ := f.add(t, s, "a@pve")
	dir, keys := t.TempDir(), t.TempDir()
	if err := errors.Join(os.CopyFS(dir, os.DirFS(f.dir)), os.CopyFS(keys, os.DirFS(f.keys))); err != nil {
		t.Fatal(err)
	}
	clone, err := NewStore(dir, keys, &f.counter)
	if err != nil {
		t.Fatal(err)
	}
	clone.now = s.now
	count(t, clone)
	f.add(t, s, "b@pve")
	f.add(t, s, "c@pve")
	if _, err := clone.End(t.Context(), g.ID); !errors.Is(err, ErrCounter) || f.counter.n != 3 {
		t.Fatal(f.counter.n, err)
	}
}

func TestOAuthGrant(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.open(t)
	ctx := t.Context()
	g, key, err := s.Add(ctx, &NewGrant{
		Person: "a@pve", Name: "laptop", Made: ByOAuth, Client: "one", PVEToken: "u@pve!t=secret", Ends: f.clock.Add(time.Hour),
	})
	if err != nil || key != "" {
		t.Fatal(key, err)
	}
	if err := s.SaveTokens(ctx, g.ID, json.RawMessage(`"first"`)); err != nil {
		t.Fatal(err)
	}
	file := s.file
	s.file = file + "/no/such"
	if err := s.SaveTokens(ctx, g.ID, json.RawMessage(`"unsaved"`)); err == nil || errors.Is(err, ErrCounter) {
		t.Fatal("not told apart from a kept change", err)
	}
	if got, err := s.Grant(ctx, g.ID); err != nil || string(got.Tokens) != `"first"` {
		t.Fatal("tokens that are not kept", err)
	}
	s.file = file
	f.counter.fail = errors.New("unreachable")
	if err := s.SaveTokens(ctx, g.ID, json.RawMessage(`"second"`)); !errors.Is(err, ErrCounter) {
		t.Fatal(err)
	}
	f.counter.fail = nil
	if got, err := f.open(t).Grant(ctx, g.ID); err != nil || got.Client != "one" || string(got.Tokens) != `"second"` {
		t.Fatal("not kept over a restart", err)
	}
	byKey, _ := f.add(t, s, "b@pve")
	if err := s.SaveTokens(ctx, byKey.ID, json.RawMessage(`"x"`)); !errors.Is(err, ErrNoGrant) {
		t.Fatal("a key grant takes tokens", err)
	}
}

func TestEndedGrantsAreDropped(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.open(t)
	g, _ := f.add(t, s, "a@pve")
	f.clock = g.Ends
	s = f.open(t)
	if count(t, s) != 0 {
		t.Fatal("an ended grant is listed")
	}
	sealed, err := os.ReadFile(s.file)
	if err != nil {
		t.Fatal(err)
	}
	if c, openErr := open(s.key, sealed); openErr != nil || len(c.Grants) != 0 {
		t.Fatal("it is still in the file", openErr)
	}
	all, err := s.Dropped(t.Context())
	if err != nil || len(all) != 1 || all[0].ID != g.ID || all[0].PVEToken != "u@pve!t=secret" {
		t.Fatal("not handed to the caller", all, err)
	}
	if all, err := s.Dropped(t.Context()); err != nil || all != nil {
		t.Fatal("handed out twice", err)
	}
}

func TestSwitches(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.open(t)
	g, _ := f.add(t, s, "a@pve")
	ctx := t.Context()
	if err := s.Raise(ctx, g.ID, map[string]State{"add_nodes": Approval}); err == nil {
		t.Fatal("raise lowers")
	}
	if _, err := s.Lower(ctx, g.ID, map[string]State{"reboot_machine": Allowed}); err == nil {
		t.Fatal("lower raises")
	}
	for name, state := range map[string]State{"add_nodes": On, "get_request": On, "nothing": Off} {
		if err := s.Raise(ctx, g.ID, map[string]State{name: state}); err == nil {
			t.Fatal("accepted", name, state)
		}
	}
	f.clock = f.clock.Add(time.Hour)
	if err := s.Raise(ctx, g.ID, map[string]State{"add_nodes": Allowed}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Grant(ctx, g.ID); !got.AllowedAt["add_nodes"].Equal(f.clock) {
		t.Fatal("raising again does not renew")
	}
	if ids, err := s.Lower(ctx, g.ID, map[string]State{"add_nodes": Off}); err != nil || !slices.Equal(ids, []string{g.ID}) {
		t.Fatal(ids, err)
	}
	if ids, err := s.Lower(ctx, g.ID, map[string]State{"add_nodes": Off}); err != nil || ids != nil {
		t.Fatal("no change is reported", ids, err)
	}
}

func TestStop(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.open(t)
	a, _ := f.add(t, s, "a@pve")
	b, _ := f.add(t, s, "b@pve")
	if ids, err := s.StopAll(t.Context(), "a@pve"); err != nil || !slices.Equal(ids, []string{a.ID}) {
		t.Fatal(ids, err)
	}
	if ids, err := s.StopEveryone(t.Context()); err != nil || !slices.Equal(ids, []string{b.ID}) {
		t.Fatal(ids, err)
	}
}

func TestOneWinner(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.open(t)
	g, _ := f.add(t, s, "a@pve")
	var wg sync.WaitGroup
	var won atomic.Int32
	for range 50 {
		wg.Go(func() {
			if ids, err := s.End(t.Context(), g.ID); err == nil && len(ids) == 1 {
				won.Add(1)
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatal("end winners:", won.Load())
	}
}
