package assist

import (
	"errors"
	"maps"
	"testing"
	"time"
)

func TestSplit(t *testing.T) {
	t.Parallel()
	g := &Grant{Switches: map[string]State{"add_nodes": Allowed}}
	lower, raise, err := g.Split(map[string]State{"add_nodes": Allowed})
	if err != nil || len(lower) != 0 || !maps.Equal(raise, map[string]State{"add_nodes": Allowed}) {
		t.Fatal("a renewal", lower, raise, err)
	}
	lower, raise, err = g.Split(map[string]State{"add_nodes": Off})
	if err != nil || len(raise) != 0 || !maps.Equal(lower, map[string]State{"add_nodes": Off}) {
		t.Fatal("a lowering", lower, raise, err)
	}
	if _, _, err := g.Split(map[string]State{"no_such": Off}); !errors.Is(err, ErrSwitch) {
		t.Fatal(err)
	}
}

func TestReadOnly(t *testing.T) {
	t.Parallel()
	// spellchecker:disable-next-line
	for value, want := range map[string]bool{"true": true, "": true, "flase": true, "False": true, "false": false} {
		if ReadOnly(map[string]string{ReadOnlyAnnotation: value}) != want {
			t.Errorf("%q: want %v", value, want)
		}
	}
	if ReadOnly(nil) {
		t.Error("no mark")
	}
}

func TestEndUnused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.open(t)
	ctx := t.Context()
	f.add(t, s, "a@pve") // made by key, without tokens
	add := func() Grant {
		g, _, err := s.Add(ctx, &NewGrant{
			Person: "a@pve", Name: "editor", Made: ByOAuth, Client: "one", PVEToken: "u@pve!t=secret", Ends: f.clock.Add(time.Hour),
		})
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	unused, used := add(), add()
	if err := s.SaveTokens(ctx, used.ID, []byte(`"tokens"`)); err != nil {
		t.Fatal(err)
	}
	if ids, err := s.EndUnused(ctx, f.clock); err != nil || len(ids) != 0 {
		t.Fatal("ended a grant made no earlier", ids, err)
	}
	ids, err := s.EndUnused(ctx, f.clock.Add(time.Second))
	if err != nil || len(ids) != 1 || ids[0] != unused.ID || count(t, s) != 2 {
		t.Fatal(ids, err)
	}
}
