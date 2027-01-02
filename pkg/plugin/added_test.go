package plugin

import (
	"slices"
	"testing"
)

func TestAddedNamesOnlyWhatIsNewOrWider(t *testing.T) {
	t.Parallel()
	before := Reach{Roles: []string{"view"}, Rules: []string{"get core secrets *", "* apps * *"}}
	after := Reach{
		Roles:      []string{"admin", "view"},
		Rules:      []string{"get core secrets token", "list core secrets *", "delete apps deployments *", "get core pods *"},
		Privileged: []string{"DaemonSet web/agent"},
	}
	want := []string{
		"the cluster role admin", "the right to list secrets", "the right to get pods", "privileged pods DaemonSet web/agent",
	}
	if got := before.Added(&after); !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
	if got := after.Added(&after); len(got) != 0 {
		t.Errorf("nothing is new in itself: %q", got)
	}
}
