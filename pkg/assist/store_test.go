package assist

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type testCounter struct {
	n    uint64
	fail error
}

func (c *testCounter) Kept(context.Context) (uint64, error) { return c.n, c.fail }

func (c *testCounter) Keep(_ context.Context, n uint64) error {
	if c.fail == nil {
		c.n = n
	}
	return c.fail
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

func (f *fixture) add(t *testing.T, s *Store, person string, made Made) (Grant, Issued) {
	t.Helper()
	g, issued, err := s.Add(t.Context(), &NewGrant{
		Person: person, Name: "laptop", Made: made, PVEToken: "u@pve!t=secret",
		Switches: map[string]State{"add_nodes": Allowed}, Ends: f.clock.Add(GrantMaxAge),
	})
	if err != nil {
		t.Fatal(err)
	}
	return g, issued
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
	g, issued := f.add(t, s, "a@pve", ByKey)
	sealed, err := os.ReadFile(s.file)
	if err != nil || bytes.Contains(sealed, []byte("a@pve")) {
		t.Fatal("the file is not sealed", err)
	}
	c, err := open(s.key, sealed)
	if err != nil || string(c.Grants[0].PVE) != "u@pve!t=secret" || !bytes.Equal(c.Grants[0].KeyHash, hashOf(issued.Key)) {
		t.Fatal("the grant is not kept as a hash", err)
	}
	s = f.open(t)
	got, err := s.Authenticate(t.Context(), issued.Key)
	if err != nil || got.ID != g.ID || !got.LastUse.Equal(f.clock) {
		t.Fatal("the key does not work after a restart", err)
	}
	if token, err := s.PVEToken(t.Context(), g.ID); err != nil || token != "u@pve!t=secret" {
		t.Fatal("token", err)
	}
	if _, err := s.Authenticate(t.Context(), issued.Key+"x"); !errors.Is(err, ErrNoGrant) {
		t.Fatal("a wrong key works", err)
	}
	f.clock = f.clock.Add(GrantMaxAge)
	if _, err := s.Authenticate(t.Context(), issued.Key); !errors.Is(err, ErrNoGrant) {
		t.Fatal("an ended grant works", err)
	}
}

func TestLostFileEndsEveryGrant(t *testing.T) {
	t.Parallel()
	for name, harm := range map[string]func(t *testing.T, s *Store, older []byte){
		"older": func(t *testing.T, s *Store, older []byte) {
			t.Helper()
			if err := os.WriteFile(s.file, older, 0o600); err != nil {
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
			g, issued := f.add(t, s, "a@pve", ByKey)
			older, err := os.ReadFile(s.file)
			if err != nil {
				t.Fatal(err)
			}
			f.add(t, s, "b@pve", ByKey)
			if _, err := s.End(t.Context(), g.ID); err != nil {
				t.Fatal(err)
			}
			harm(t, s, older)
			for range 2 {
				s = f.open(t)
				if _, err := s.Authenticate(t.Context(), issued.Key); !errors.Is(err, ErrNoGrant) || count(t, s) != 0 {
					t.Fatal("access is left", err)
				}
				if lost, err := s.Lost(t.Context()); err != nil || lost == nil || lost.Why == "" {
					t.Fatal("it does not say so", err)
				}
			}
			f.add(t, s, "a@pve", ByKey)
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
	g, _ := f.add(t, s, "a@pve", ByKey)
	f.add(t, s, "b@pve", ByKey)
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
	g, issued := f.add(t, s, "a@pve", ByKey)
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
	if _, err := s.Authenticate(t.Context(), issued.Key); !errors.Is(err, ErrNoGrant) {
		t.Fatal("still works", err)
	}
	s.file = file
	if _, err := s.End(t.Context(), g.ID); err != nil || count(t, f.open(t)) != 0 {
		t.Fatal("the next try does not save it", err)
	}
}

func TestSwitches(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.open(t)
	g, _ := f.add(t, s, "a@pve", ByKey)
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
	a, _ := f.add(t, s, "a@pve", ByKey)
	b, _ := f.add(t, s, "b@pve", ByKey)
	if ids, err := s.StopAll(t.Context(), "a@pve"); err != nil || !slices.Equal(ids, []string{a.ID}) {
		t.Fatal(ids, err)
	}
	if ids, err := s.StopEveryone(t.Context()); err != nil || !slices.Equal(ids, []string{b.ID}) {
		t.Fatal(ids, err)
	}
}

// parallel runs f many times at once and counts who won.
func parallel(f func() bool) int32 {
	var wg sync.WaitGroup
	var won atomic.Int32
	for range 50 {
		wg.Go(func() {
			if f() {
				won.Add(1)
			}
		})
	}
	wg.Wait()
	return won.Load()
}

func TestOneWinner(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.open(t)
	g, issued := f.add(t, s, "a@pve", ByOAuth)
	ctx := t.Context()
	var next Issued
	won := parallel(func() bool {
		_, got, _, err := s.Exchange(ctx, issued.Refresh)
		if err == nil {
			next = got
		}
		return err == nil
	})
	if won != 1 || count(t, s) != 1 {
		t.Fatal("refresh winners:", won)
	}
	if _, err := s.Authenticate(ctx, next.Access); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(ctx, issued.Access); !errors.Is(err, ErrNoGrant) {
		t.Fatal("the old access token works", err)
	}
	f.clock = f.clock.Add(refreshGrace + time.Second)
	if _, _, ended, err := s.Exchange(ctx, issued.Refresh); !errors.Is(err, ErrNoGrant) || !slices.Equal(ended, []string{g.ID}) {
		t.Fatal("reuse keeps the grant", ended, err)
	}
	g, _ = f.add(t, s, "a@pve", ByKey)
	won = parallel(func() bool {
		ids, err := s.End(ctx, g.ID)
		return err == nil && len(ids) == 1
	})
	if won != 1 {
		t.Fatal("end winners:", won)
	}
}
