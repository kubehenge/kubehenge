package assist

import (
	"testing"
	"time"
)

func TestDecide(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 1, 2, 12, 0, 0, 0, time.UTC)
	allow, ban := false, true
	grant := func(name string, state State) *Grant {
		return &Grant{
			Made: ByKey, Ends: now.Add(time.Hour),
			Switches: map[string]State{name: state},
		}
	}
	call := func(name string, state State) Call {
		return Call{
			Grant: grant(name, state), Action: name, Now: now, NoAllowed: &allow,
			Facts: &Facts{Clusters: []string{"a/b"}}, ReadOnly: map[string]bool{},
		}
	}
	for label, tc := range map[string]struct {
		call    Call
		edit    func(*Call)
		verdict Verdict
		code    Code
	}{
		"no grant":        {call("list_clusters", On), func(c *Call) { c.Grant = nil }, Refuse, CodeNoGrant},
		"ended":           {call("list_clusters", On), func(c *Call) { c.Now = now.Add(time.Hour) }, Refuse, CodeGrantEnded},
		"made unknown":    {call("list_clusters", On), func(c *Call) { c.Grant.Made = "x" }, Refuse, CodeUnreadableCall},
		"unknown action":  {call("approve", Allowed), nil, Refuse, CodeUnknownAction},
		"off":             {call("add_nodes", Off), nil, Refuse, CodeSwitchOff},
		"not set":         {call("add_nodes", Allowed), func(c *Call) { c.Action = "create_cluster" }, Refuse, CodeSwitchOff},
		"bad state":       {call("add_nodes", On), nil, Refuse, CodeUnreadableCall},
		"read":            {call("list_clusters", On), func(c *Call) { c.Facts = nil }, Run, CodeAllowed},
		"no switch":       {call("get_request", Off), nil, Run, CodeAllowed},
		"no preview":      {call("add_nodes", Allowed), func(c *Call) { c.Facts = nil }, Refuse, CodeUnreadableCall},
		"marks unread":    {call("add_nodes", Allowed), func(c *Call) { c.ReadOnly = nil }, Refuse, CodeUnreadableCall},
		"ban unread":      {call("add_nodes", Allowed), func(c *Call) { c.NoAllowed = nil }, Refuse, CodeUnreadableCall},
		"read only":       {call("add_nodes", Allowed), func(c *Call) { c.ReadOnly["a/b"] = true }, Refuse, CodeReadOnly},
		"read only file":  {call("get_kubeconfig", On), func(c *Call) { c.ReadOnly["a/b"] = true }, Run, CodeAllowed},
		"read only logs":  {call("get_boot_log", On), func(c *Call) { c.ReadOnly["a/b"] = true }, Run, CodeAllowed},
		"approval":        {call("add_nodes", Approval), nil, Wait, CodeNeedsApproval},
		"allowed":         {call("add_nodes", Allowed), nil, Run, CodeAllowed},
		"banned":          {call("add_nodes", Allowed), func(c *Call) { c.NoAllowed = &ban }, Wait, CodeAllowedBanned},
		"warning":         {call("add_nodes", Allowed), func(c *Call) { c.Facts.Warning = "Unhealthy" }, Wait, CodeWarning},
		"needs a secret":  {call("add_nodes", Allowed), func(c *Call) { c.Facts.NeedsSecret = true }, Wait, CodeSecret},
		"losing tool":     {call("remove_nodes", Allowed), nil, Delay, CodeDelayed},
		"loses":           {call("delete_cluster", Allowed), func(c *Call) { c.Facts.Loses = true }, Delay, CodeDelayed},
		"any tool loses":  {call("change_settings", Allowed), func(c *Call) { c.Facts.Loses = true }, Delay, CodeDelayed},
		"loses now":       {call("remove_nodes", Allowed), func(c *Call) { c.Grant.Loss = LossNow }, Run, CodeAllowed},
		"loses asks":      {call("remove_nodes", Allowed), func(c *Call) { c.Grant.Loss = LossAsk }, Wait, CodeNeedsApproval},
		"deletion now":    {call("delete_cluster", Allowed), func(c *Call) { c.Grant.Loss = LossNow }, Run, CodeAllowed},
		"guarded":         {call("set_release_pin", Allowed), nil, Run, CodeAllowed},
		"one worker":      {call("replace_machine", Allowed), nil, Run, CodeAllowed},
		"platform marked": {call("change_management_cluster", Allowed), func(c *Call) { c.ReadOnly["a/b"] = true }, Wait, CodeReadOnly},
	} {
		if tc.edit != nil {
			tc.edit(&tc.call)
		}
		if got := Decide(&tc.call); got.Verdict != tc.verdict || got.Code != tc.code || got.Reason == "" {
			t.Errorf("%s: %+v, want %s %s", label, got, tc.verdict, tc.code)
		}
	}
}
