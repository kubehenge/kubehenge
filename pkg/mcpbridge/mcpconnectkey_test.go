package mcpbridge

import (
	"strings"
	"testing"
)

func TestMCPWithAKeyListsNoConnectTool(t *testing.T) {
	t.Parallel()
	list := []byte(`{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`)
	for key, want := range map[string]bool{"": true, mcpTestKey: false} {
		got := (&mcpBridge{key: key}).amend(list, &mcpMessage{Method: mcpToolsList})
		if strings.Contains(string(got), `"connect"`) != want {
			t.Errorf("key %q: %s", key, got)
		}
	}
}
