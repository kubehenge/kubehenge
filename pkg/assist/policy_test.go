package assist

import (
	"testing"
	"time"
)

func TestDecide(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 1, 2, 12, 0, 0, 0, time.UTC)
	allow, ban := false, true
	grant := func(name string, state State, age time.Duration) *Grant {
		return &Grant{
			Made: ByKey, Ends: now.Add(time.Hour),
			Switches:  map[string]State{name: state},
			AllowedAt: map[string]time.Time{name: now.Add(-age)},
		}
	}
	call := func(name string, state State, age time.Duration) Call {
		return Call{
			Grant: grant(name, state, age), Action: name, Now: now, NoAllowed: &allow,
			Facts: &Facts{Clusters: []string{"a/b"}}, ReadOnly: map[string]bool{},
		}
	}
	for label, tc := range map[string]struct {
		call    Call
		edit    func(*Call)
		verdict Verdict
		code    Code
	}{
		"no grant":        {call("list_clusters", On, 0), func(c *Call) { c.Grant = nil }, Refuse, CodeNoGrant},
		"ended":           {call("list_clusters", On, 0), func(c *Call) { c.Now = now.Add(time.Hour) }, Refuse, CodeGrantEnded},
		"made unknown":    {call("list_clusters", On, 0), func(c *Call) { c.Grant.Made = "x" }, Refuse, CodeUnreadableCall},
		"unknown action":  {call("approve", Allowed, 0), nil, Refuse, CodeUnknownAction},
		"off":             {call("add_nodes", Off, 0), nil, Refuse, CodeSwitchOff},
		"not set":         {call("add_nodes", Allowed, 0), func(c *Call) { c.Action = "create_cluster" }, Refuse, CodeSwitchOff},
		"bad state":       {call("add_nodes", On, 0), nil, Refuse, CodeUnreadableCall},
		"read":            {call("list_clusters", On, 0), func(c *Call) { c.Facts = nil }, Run, CodeAllowed},
		"no switch":       {call("get_request", Off, 0), nil, Run, CodeAllowed},
		"no preview":      {call("add_nodes", Allowed, 0), func(c *Call) { c.Facts = nil }, Refuse, CodeUnreadableCall},
		"marks unread":    {call("add_nodes", Allowed, 0), func(c *Call) { c.ReadOnly = nil }, Refuse, CodeUnreadableCall},
		"ban unread":      {call("add_nodes", Allowed, 0), func(c *Call) { c.NoAllowed = nil }, Refuse, CodeUnreadableCall},
		"read only":       {call("add_nodes", Allowed, 0), func(c *Call) { c.ReadOnly["a/b"] = true }, Refuse, CodeReadOnly},
		"read only file":  {call("get_kubeconfig", On, 0), func(c *Call) { c.ReadOnly["a/b"] = true }, Refuse, CodeReadOnly},
		"approval":        {call("add_nodes", Approval, 0), nil, Wait, CodeNeedsApproval},
		"allowed":         {call("add_nodes", Allowed, 24*time.Hour), nil, Run, CodeAllowed},
		"banned":          {call("add_nodes", Allowed, 0), func(c *Call) { c.NoAllowed = &ban }, Wait, CodeAllowedBanned},
		"warning":         {call("add_nodes", Allowed, 0), func(c *Call) { c.Facts.Warning = "Unhealthy" }, Wait, CodeWarning},
		"needs a secret":  {call("add_nodes", Allowed, 0), func(c *Call) { c.Facts.NeedsSecret = true }, Wait, CodeSecret},
		"losing tool":     {call("remove_nodes", Allowed, 0), nil, Delay, CodeDelayed},
		"set in future":   {call("remove_nodes", Allowed, -time.Hour), nil, Wait, CodeAllowedEnded},
		"loses":           {call("delete_cluster", Allowed, 0), func(c *Call) { c.Facts.Loses = true }, Delay, CodeDelayed},
		"loses after 8h":  {call("delete_cluster", Allowed, allowedFor), func(c *Call) { c.Facts.Loses = true }, Wait, CodeAllowedEnded},
		"any tool loses":  {call("change_settings", Allowed, allowedFor), func(c *Call) { c.Facts.Loses = true }, Wait, CodeAllowedEnded},
		"guarded":         {call("set_release_pin", Allowed, 0), nil, Run, CodeAllowed},
		"guarded after":   {call("set_release_pin", Allowed, allowedFor), nil, Wait, CodeAllowedEnded},
		"clock went back": {call("set_release_pin", Allowed, -time.Hour), nil, Wait, CodeAllowedEnded},
		"one worker":      {call("replace_machine", Allowed, allowedFor), nil, Run, CodeAllowed},
	} {
		if tc.edit != nil {
			tc.edit(&tc.call)
		}
		if got := Decide(&tc.call); got.Verdict != tc.verdict || got.Code != tc.code || got.Reason == "" {
			t.Errorf("%s: %+v, want %s %s", label, got, tc.verdict, tc.code)
		}
	}
}

func TestShownState(t *testing.T) {
	t.Parallel()
	now := time.Now()
	g := &Grant{Switches: map[string]State{"delete_cluster": Allowed, "add_nodes": Allowed}, AllowedAt: map[string]time.Time{"delete_cluster": now, "add_nodes": now}}
	later := now.Add(allowedFor)
	if g.State("delete_cluster", now) != Allowed || g.State("delete_cluster", later) != Approval || g.State("add_nodes", later) != Allowed || g.State("reboot_machine", now) != Off {
		t.Error("an ended allowed shows as approval, for braked switches only")
	}
}
