package assist

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestEveryReplayIsARouteOfItsTool(t *testing.T) {
	t.Parallel()
	for key, r := range replays {
		name, _, _ := strings.Cut(key, "/")
		a, ok := actionNamed(name)
		if route := r.method + " " + r.pattern; !ok || !a.Switch || !slices.Contains(a.Routes, route) {
			t.Errorf("%s replays %s, which is no route of it", key, route)
		}
	}
}

func TestAReplayFillsThePathAndTheConfirmation(t *testing.T) {
	t.Parallel()
	r, err := ReplayOf("delete_cluster", &Args{Namespace: "default", Cluster: "one", Body: []byte(`{"confirm":"two"}`)})
	if err != nil || r.Path != "/api/clusters/default/one" || r.Confirm != "one" || string(r.Body) != `{"confirm":"one"}` {
		t.Fatalf("%+v %v", r, err)
	}
	r, err = ReplayOf("pause_or_resume_cluster", &Args{Namespace: "default", Cluster: "one", Undo: true})
	if err != nil || string(r.Body) != `{"paused":false}` {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestSwitchingCISOffTakesTheClustersName(t *testing.T) {
	t.Parallel()
	for _, settings := range []string{`{"variables":{"cis":false}}`, `{"variables":{"cis":null}}`} {
		r, err := ReplayOf(ActionSettings, &Args{Namespace: "default", Cluster: "one", Body: []byte(settings)})
		if err != nil || r.Confirm != "one" || !strings.Contains(string(r.Body), `"confirm":"one"`) {
			t.Errorf("%s: %+v %v", settings, r, err)
		}
	}
}

func TestAReplayRefusesWhatItCannotName(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		action string
		args   Args
	}{
		"a path in a name":  {"defragment_etcd", Args{Namespace: "default", Cluster: "../x"}},
		"no name":           {"defragment_etcd", Args{Namespace: "default"}},
		"no preview":        {"get_logs", Args{}},
		"an unknown step":   {"delete_backup", Args{Namespace: "default", Cluster: "one", Step: "all"}},
		"settings not took": {"defragment_etcd", Args{Namespace: "default", Cluster: "one", Body: []byte(`{}`)}},
	} {
		if _, err := ReplayOf(c.action, &c.args); !errors.Is(err, ErrNoReplay) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTheSameCallHasOneSpelling(t *testing.T) {
	t.Parallel()
	a, errA := (&Args{Body: []byte(`{"b":1, "a":2}`)}).Canonical()
	b, errB := (&Args{Body: []byte(`{"a":2,"b":1}`)}).Canonical()
	if errA != nil || errB != nil || string(a) != string(b) {
		t.Fatal(string(a), string(b), errA, errB)
	}
}
