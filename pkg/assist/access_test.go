package assist

import (
	"strings"
	"testing"
)

func TestAllowOptionNamesACallThatWorks(t *testing.T) {
	t.Parallel()
	for action, state := range map[string]State{ActionDelete: Approval, "get_logs": On} {
		want := `right {"name":"` + action + `","state":"` + string(state) + `"}`
		if got := AllowOption(action, CodeSwitchOff).Means; !strings.HasSuffix(got, want) {
			t.Errorf("%s: %s", action, got)
		}
		if right := (&Right{Name: action, State: state}); right.Switches()[action] != state {
			t.Errorf("%s: %s is no state it takes", action, state)
		}
	}
	if got := AllowOption(ActionDelete, CodeReadOnly).Means; !strings.HasSuffix(got, "read_only false for the cluster") {
		t.Errorf("read only: %s", got)
	}
}
