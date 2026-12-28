package assist

import (
	"encoding/json"
	"testing"
)

func TestReverseOfTellsTheWayByThePreview(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ action, preview, want string }{
		{ActionSilence, `{"changes":[{"name":"Machine silence","old":"until lifted"}]}`, "Lift silence"},
		{ActionSilence, `{"changes":[{"name":"Machine silence","new":"until lifted"}]}`, ""},
		{ActionPause, `{"changes":[{"name":"paused","old":"on","new":"off"}]}`, "Resume cluster"},
		{ActionReplace, `{"changes":[{"name":"replacement","new":"cancelled"}]}`, "Cancel replacement"},
		{ActionReplace, `{}`, ""},
	} {
		if r, _ := ReverseOf(c.action, json.RawMessage(c.preview)); r.Button != c.want {
			t.Errorf("%s %s: %q, want %q", c.action, c.preview, r.Button, c.want)
		}
	}
}
