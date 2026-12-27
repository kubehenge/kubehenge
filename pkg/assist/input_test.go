package assist

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

func inputsFor(t *testing.T, action string, args *Args) []Input {
	t.Helper()
	rep, err := ReplayOf(action, args)
	if err != nil {
		t.Fatal(err)
	}
	return InputOf(&rep)
}

func TestChangingLeavesOutWhatTheClusterHas(t *testing.T) {
	t.Parallel()
	in := []Input{
		{Field: "pools.md-0.machine.cores", Value: "4"},
		{Field: "pools.md-0.machine.memoryMiB", Value: "32768"},
		{Field: "pools.md-0.replicas", Value: "3"},
		{Field: "variables.ntp.servers[0]", Value: "a"},
		{Field: "variables.proxy.password", Hidden: true},
		{Field: "variables.sizes.cores", Value: "2"},
		{Field: "version", Value: "v1.37.2"},
	}
	got := Changing(slices.Clone(in), []string{"pools[md-0].machine.memoryMiB", "ntp.servers"})
	if want := []Input{in[1], in[2], in[3], in[4], in[6]}; !reflect.DeepEqual(got, want) {
		t.Errorf("Changing = %v, want %v", got, want)
	}
}

func TestADelayedChangeStandsAsWhatHappenedToIt(t *testing.T) {
	t.Parallel()
	for want, r := range map[string]Request{
		"cancelled":                           {State: Refused, Loses: true, By: "admin@pve"},
		"refused":                             {State: Refused, By: "admin@pve"},
		"done":                                {State: Done, Loses: true, By: "admin@pve"},
		"ran after 15 minutes, not cancelled": {State: Done, Loses: true},
	} {
		if got := r.Standing(); got != want {
			t.Errorf("Standing = %q, want %q", got, want)
		}
	}
}

func TestInputListsEveryValueThatRuns(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		action string
		args   Args
		want   []Input
	}{
		"a node command keeps its lines": {
			action: "change_trusted_settings",
			args: Args{Namespace: "default", Cluster: "web", Body: json.RawMessage(
				`{"variables":{"nodeCustomisation":{"commands":["set -e\nrm -rf /var/lib/x"]}}}`)},
			want: []Input{{Field: "variables.nodeCustomisation.commands[0]", Value: "set -e\nrm -rf /var/lib/x"}},
		},
		"false, null, empty and numbers are named": {
			action: "restore_backup",
			args: Args{Namespace: "default", Cluster: "web", Body: json.RawMessage(
				`{"backup":"kept","volumeData":false,"namespaces":[],"later":null,"n":12345678901234567890}`)},
			want: []Input{
				{Field: "backup", Value: "kept"},
				{Field: "later", Value: "null"},
				{Field: "n", Value: "12345678901234567890"},
				{Field: "namespaces", Value: "[]"},
				{Field: "volumeData", Value: "false"},
			},
		},
		"a password by its field and an address with a query are hidden and named": {
			action: "change_trusted_settings",
			args: Args{Namespace: "default", Cluster: "web", Body: json.RawMessage(
				`{"a":{"password":"x","url":"https://h/p?sig=1","login":"https://u:p@h","plain":"https://h/p",` +
					`"tokenId":"a@pve!b","run":"curl https://h/p?q=1 | sh"}}`)},
			want: []Input{
				{Field: "a.login", Hidden: true},
				{Field: "a.password", Hidden: true},
				{Field: "a.plain", Value: "https://h/p"},
				{Field: "a.run", Value: "curl https://h/p?q=1 | sh"},
				{Field: "a.tokenId", Value: "a@pve!b"},
				{Field: "a.url", Hidden: true},
			},
		},
		"the confirmation is the approver's to type": {
			action: "delete_cluster",
			args:   Args{Namespace: "default", Cluster: "web"},
			want:   nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := inputsFor(t, tc.action, &tc.args); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("input = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestManagementSettingsGoInTheirField(t *testing.T) {
	t.Parallel()
	rep, err := ReplayOf("change_management_cluster", &Args{Body: json.RawMessage(`{"tokenId":"a@pve!b"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(rep.Body); got != `{"settings":{"tokenId":"a@pve!b"}}` {
		t.Errorf("body = %s", got)
	}
}
