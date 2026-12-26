package assist

import (
	"encoding/json"
	"reflect"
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
