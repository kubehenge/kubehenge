package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kubehenge/kubehenge/pkg/assist"
)

var samples = map[string][]string{
	"pause_or_resume_cluster": {`{"namespace":"a","cluster":"b"}`, `{"namespace":"a","cluster":"b","undo":true}`},
	"cordon_machine": {
		`{"namespace":"a","cluster":"b","machine":"m"}`, `{"namespace":"a","cluster":"b","machine":"m","undo":true}`,
	},
	"silence_alerts": {
		`{"namespace":"a","cluster":"b","until":"2030-01-02T03:04:05Z"}`,
		`{"namespace":"a","cluster":"b","machine":"m","change":true}`,
		`{"namespace":"a","cluster":"b","undo":true}`,
		`{"namespace":"a","cluster":"b","machine":"m","undo":true}`,
	},
	"defragment_etcd":             {`{"namespace":"a","cluster":"b"}`},
	"test_notifications":          {`{}`},
	"back_up_cluster":             {`{"namespace":"a","cluster":"b"}`},
	"take_etcd_snapshot":          {`{"namespace":"a","cluster":"b"}`},
	"snapshot_management_cluster": {`{}`},
	"add_nodes": {
		`{"namespace":"a","cluster":"b","workerPools":{"md-0":5},"controlPlaneReplicas":3}`,
		`{"namespace":"a","cluster":"b","autoscaling":{"md-0":{"min":1,"max":5}}}`,
	},
	"remove_nodes": {
		`{"namespace":"a","cluster":"b","workerPools":{"md-0":1}}`, `{"namespace":"a","cluster":"b","machine":"m"}`,
	},
	"create_cluster": {
		`{"name":"b","class":"kubehenge-talos","version":"v1.34.0","controlPlaneReplicas":3,"workerReplicas":2,
		"namespace":"a","workerAutoscaling":{"min":1,"max":3},"variables":{"storage":"local"},"pods":["10.1.0.0/16"],
		"services":["10.2.0.0/16"],"controlPlaneTimeouts":{"nodeDrainTimeoutSeconds":60},"workerTimeouts":{}}`,
		`{"spec":"kind: Cluster","withoutSecrets":true}`,
	},
	"upgrade_cluster": {`{"namespace":"a","cluster":"b","version":"v1.34.1"}`},
	"continue_upgrade": {
		`{"namespace":"a","cluster":"b"}`, `{"namespace":"a","cluster":"b","step":"addon-changes"}`,
		`{"namespace":"a","cluster":"b","step":"accept","version":"v1.34.1"}`,
	},
	"change_settings": {`{"namespace":"a","cluster":"b","autoscaling":{"md-0":null},"pools":{"gpu":{"add":true,"replicas":1,
		"machine":{"cores":4,"memoryMiB":8192,"diskGiB":40},"nodes":{"labels":[{"key":"k","value":"v"}],
		"taints":[{"key":"k","effect":"NoSchedule"}]},"timeouts":{"nodeDeletionTimeoutSeconds":10}}}}`},
	"change_lossy_settings":   {`{"namespace":"a","cluster":"b","pools":{"gpu":null}}`, `{"undo":true}`},
	"change_trusted_settings": {`{"namespace":"a","cluster":"b","variables":{"firewall":{"enabled":false}}}`},
	"reboot_machine":          {`{"namespace":"a","cluster":"b","machine":"m"}`},
	"replace_machine": {
		`{"namespace":"a","cluster":"b","machine":"m"}`, `{"namespace":"a","cluster":"b","machine":"m","undo":true}`,
	},
	"delete_cluster": {`{"namespace":"a","cluster":"b","deleteEtcdSnapshots":true}`},
	"delete_backup": {
		`{"namespace":"a","cluster":"b","backup":"x"}`, `{"namespace":"a","cluster":"b","step":"removed-snapshots"}`,
	},
	"restore_backup": {`{"namespace":"a","cluster":"b","backup":"x","namespaces":["default"],"excludedNamespaces":[],
		"resources":[],"excludedResources":[],"volumeData":false}`},
	"restore_etcd":          {`{"namespace":"a","cluster":"b","snapshot":"s"}`},
	"recover_control_plane": {`{"namespace":"a","cluster":"b","machine":"m"}`},
	"forget_machine":        {`{"namespace":"a","cluster":"b","machine":"m"}`},
	"abandon_deletion":      {`{"namespace":"a","cluster":"b"}`},
	"rotate_deploy_key":     {`{"namespace":"a","cluster":"b"}`},
	"set_release_pin":       {`{"version":"v1.34.0+rke2r1","file":"aa","script":"bb"}`, `{"version":"v1.34.0+rke2r1","undo":true}`},
	"change_plugin": {
		`{"plugin":"autoscaler","step":"hold"}`, `{"plugin":"autoscaler","step":"hold","version":"1.2.3"}`,
		`{"plugin":"autoscaler","step":"unhold"}`, `{"plugin":"autoscaler","step":"update"}`,
		`{"plugin":"autoscaler","step":"retry"}`, `{"plugin":"autoscaler","step":"rollback"}`,
		`{"plugin":"acme.web","step":"updates","updates":"all"}`,
	},
	"upgrade_appliance": {`{"version":"v1.2.3"}`},
	"set_appliance_upgrades": {
		`{"policy":"patch","hour":3,"timeZone":"UTC"}`, `{"undo":true}`,
		`{"step":"management","policy":"patch","hour":3,"timeZone":"UTC"}`, `{"step":"management_token"}`,
	},
	"build_template": {
		`{"distribution":"talos","talosVersion":"v1.12.0","kubernetesVersion":"v1.34.0","node":"n","storage":"s",
		"importStorage":"i","isoStorage":"o","cpuType":"host","nodeOS":"","ssd":true,"discard":true,"ioThread":true,"numa":false}`,
		`{"step":"refresh"}`,
	},
	"roll_out_template":    {`{"vmid":900}`},
	"delete_template":      {`{"vmid":900}`},
	"add_appliance_backup": {`{}`},
	"change_access": {
		`{"right":{"name":"Data loss","state":"approval"}}`, `{"namespace":"a","cluster":"b","read_only":false}`,
		`{"api_token":{"create":"ci"}}`,
	},
	"change_management_cluster": {
		`{"settings":{"timeServers":["ntp.example.com"]}}`, `{"step":"take_over"}`, `{"step":"cancel"}`,
		`{"step":"state_passphrase"}`, `{"step":"spec_key"}`, `{"step":"import","bundle":"aGVsbG8="}`,
	},
	"change_certificate": {
		`{"step":"self_signed"}`, `{"step":"appliance_ca"}`, `{"step":"installer"}`,
		`{"step":"address","name":"k.example.com"}`, `{"step":"order"}`,
		`{"step":"acme","directory":"https://acme.example.com/d","email":"a@example.com","proof":"tls-alpn-01"}`,
		`{"step":"upload","certificate":"pem"}`,
	},
	"change_credential": {
		`{"namespace":"a","cluster":"b","purpose":"gitops"}`, `{"purpose":"backups"}`,
		`{"namespace":"a","cluster":"b","purpose":"gitops","undo":true}`, `{"purpose":"backups","undo":true}`,
	},
	"recover_management_cluster": {
		`{"step":"restore","snapshot":"s"}`, `{"step":"recreate","snapshot":"s"}`, `{"step":"recover"}`,
	},
	"remove_management_cluster": {`{}`, `{"removeBackups":true}`},
}

var changeAccess = assist.Action{Name: assist.ActionChangeAccess, Category: assist.Read, Effect: assist.Changes}

func listedAction(name string) bool {
	return slices.ContainsFunc(assist.Actions, func(a assist.Action) bool { return a.Name == name })
}

func sample(t *testing.T, raw string) map[string]any {
	t.Helper()
	var args map[string]any
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		t.Fatal(err)
	}
	args["reason"] = "The queue is full"
	return args
}

func TestANewClusterKeepsItsVersion(t *testing.T) {
	t.Parallel()
	const settings = `"namespace":"a","name":"b","class":"kubehenge-k3s","controlPlaneReplicas":1`
	for name, raw := range map[string]string{
		"as its own argument": `{` + settings + `,"version":"v1.34.0+k3s1"}`,
		"as an answer":        `{` + settings + `,"answers":{"version":"v1.34.0+k3s1"}}`,
		"as both":             `{` + settings + `,"version":"v1.34.0+k3s1","answers":{"version":"v1.34.0+k3s1"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake()
			f.answers = map[string]string{}
			res := callTool(t, f, "create_cluster", sample(t, raw))
			if len(f.asked) != 1 {
				t.Fatal(res.text)
			}
			if body := string(f.asked[0].args.Body); !strings.Contains(body, `"version":"v1.34.0+k3s1"`) {
				t.Error(body)
			}
		})
	}
}

func TestEverySettingOfACallReachesItsRequest(t *testing.T) {
	t.Parallel()
	for name, c := range changes() {
		for _, raw := range samples[name] {
			args := sample(t, raw)
			of, err := c.call(name, args)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			body := map[string]any{}
			if len(of.Body) > 0 {
				if err = json.Unmarshal(of.Body, &body); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
			}
			for setting := range c.body {
				taken := name == assist.ActionContinue && setting == argVersion && of.Version != ""
				if _, given := args[setting]; given && body[setting] == nil && !taken {
					t.Errorf("%s drops %s of %s", name, setting, raw)
				}
			}
		}
	}
}

func TestEveryActionIsReadOrAskedFor(t *testing.T) {
	t.Parallel()
	for i := range assist.Actions {
		a := &assist.Actions[i]
		_, asks := changes()[a.Name]
		switch {
		case a.Effect == assist.Reads, a.Name == "withdraw_request":
			if asks {
				t.Errorf("%s has a change schema", a.Name)
			}
		case !asks || len(samples[a.Name]) == 0:
			t.Errorf("%s has no change schema or no sample", a.Name)
		}
	}
}

func TestEverySampleReachesTheQueue(t *testing.T) {
	t.Parallel()
	for name, calls := range samples {
		if !listedAction(name) {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, raw := range calls {
				f := newFake()
				got := callTool(t, f, name, sample(t, raw))
				if got.IsError || len(f.asked) != 1 || f.asked[0].action != name {
					t.Fatalf("%s: %s", raw, got.text)
				}
				asked := f.asked[0].args
				if name == assist.ActionChangeAccess {
					asked.Grant = "g"
				}
				if _, err := assist.ReplayOf(name, &asked); err != nil {
					t.Errorf("%s: %v", raw, err)
				}
			}
		})
	}
}

func TestAddingNodesAnswersWithTheWaitingRequest(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.request.Link = "https://pve.test/approvals"
	got := callTool(t, f, "add_nodes", sample(t, `{"namespace":"a","cluster":"b","workerPools":{"md-0":5}}`))
	next := asType[string](got.fields["next"])
	if got.IsError || got.fields["id"] != "r1" || got.fields["state"] != "waiting" ||
		got.fields["link"] != "https://pve.test/approvals" || !strings.Contains(next, "get_request") {
		t.Errorf("%s", got.text)
	}
	if len(f.asked) != 1 || f.asked[0].reason != "The queue is full" || string(f.asked[0].args.Body) != `{"workerPools":{"md-0":5}}` {
		t.Errorf("asked %+v", f.asked)
	}
}

func TestAChangeNeedsNoReason(t *testing.T) {
	t.Parallel()
	f := newFake()
	got := callTool(t, f, "add_nodes", map[string]any{"namespace": "a", "cluster": "b", "workerPools": map[string]any{"md-0": 5}})
	if got.IsError || len(f.asked) != 1 || f.asked[0].reason != "" {
		t.Errorf("%s, asked %+v", got.text, f.asked)
	}
}

func TestBadChangesSayWhatToCorrect(t *testing.T) {
	t.Parallel()
	const cluster = `"namespace":"a","cluster":"b","reason":"why"`
	for _, c := range []struct{ tool, args, says string }{
		{"add_nodes", `{` + cluster + `,"replicas":2}`, `unknown argument "replicas"`},
		{"change_settings", `{` + cluster + `,"pools":{"md-0":{"size":2}}}`, `unknown argument "pools.md-0.size"`},
		{"change_settings", `{` + cluster + `,"pools":{"md-0":null}}`, "pools.md-0 is not of type object"},
		{"add_nodes", `{` + cluster + `,"controlPlaneReplicas":2}`, "controlPlaneReplicas is not one of"},
		{"add_nodes", `{` + cluster + `,"workerPools":{"md-0":101}}`, "workerPools.md-0 is over 100"},
		{"add_nodes", `{` + cluster + `,"autoscaling":{"md-0":{"max":1}}}`, "autoscaling.md-0.min is required"},
		{"upgrade_cluster", `{` + cluster + `,"version":""}`, "version is missing"},
		{"add_nodes", `{` + cluster + `,"answers":{"backup":1}}`, "answers.backup is not of type string"},
		{"reboot_machine", `{"namespace":"a","cluster":"..","machine":"m","reason":"why"}`, "cluster is missing or not a name"},
		{"remove_nodes", `{` + cluster + `,"machine":"m","workerPools":{"md-0":1}}`, "it takes no settings"},
		{"change_lossy_settings", `{` + cluster + `,"undo":true}`, "is not used here"},
		{"delete_backup", `{` + cluster + `,"backup":"x","step":"removed-snapshots"}`, "backup is not used here"},
	} {
		f := newFake()
		f.replays = true
		var args map[string]any
		if err := json.Unmarshal([]byte(c.args), &args); err != nil {
			t.Fatal(err)
		}
		got := callTool(t, f, c.tool, args)
		message := asType[string](got.fields["message"])
		if got.fields["code"] != "bad_input" || !strings.Contains(message, c.says) {
			t.Errorf("%s %s: %s", c.tool, c.args, got.text)
		}
	}
}

func TestASwitchedOffChangeIsListedAndOffersChangeAccess(t *testing.T) {
	t.Parallel()
	f := newFake()
	delete(f.grant.Switches, "delete_cluster")
	if !slices.Contains(f.list(t), "delete_cluster") {
		t.Error("off and not listed")
	}
	got := callTool(t, f, "delete_cluster", sample(t, samples["delete_cluster"][0]))
	if !offersAccess(got) || len(f.asked) != 0 {
		t.Errorf("%s, asked %+v", got.text, f.asked)
	}
}

func TestAQuestionIsAnAnswerAndTheReplyReachesTheQueue(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.askErr = &assist.Question{
		Argument: "answers.backup", Question: "Back up first?",
		Options: []assist.Option{{Value: "take_first", Means: "Back up, then delete"}},
	}
	got := callTool(t, f, "delete_cluster", sample(t, `{"namespace":"a","cluster":"b"}`))
	const want = `{"ask":{"argument":"answers.backup","question":"Back up first?",` +
		`"options":[{"value":"take_first","means":"Back up, then delete"}]},"changed":false}`
	if got.IsError || got.text != want {
		t.Errorf("%s", got.text)
	}
	f.askErr = nil
	callTool(t, f, "delete_cluster", sample(t, `{"namespace":"a","cluster":"b","answers":{"backup":"take_first"}}`))
	if len(f.asked) != 2 || f.asked[1].args.Answers["backup"] != "take_first" {
		t.Errorf("asked %+v", f.asked)
	}
}

func TestEveryChangeToolWithOnlyItsClusterAsksOrQueues(t *testing.T) {
	t.Parallel()
	for name, tool := range changes() {
		if !listedAction(name) {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			args := map[string]any{"reason": "why"}
			if slices.Contains(tool.path, "cluster") {
				args["namespace"], args["cluster"] = "a", "b"
			}
			f := newFake()
			f.replays = true
			got := callTool(t, f, name, args)
			if got.IsError || got.fields["ask"] == nil && got.fields["id"] != "r1" {
				t.Errorf("%s", got.text)
			}
		})
	}
}

func TestEveryChangeToolTakesAnswers(t *testing.T) {
	t.Parallel()
	var l listed
	rpc(t, newFake().handler(), "tools/list", map[string]any{}, &l)
	for _, tool := range l.Tools {
		_, change := changes()[tool.Name]
		schema := asType[map[string]any](tool.InputSchema)
		properties := asType[map[string]any](schema["properties"])
		if change && properties["answers"] == nil {
			t.Errorf("%s takes no answers", tool.Name)
		}
		if required := asType[[]any](schema["required"]); change &&
			slices.ContainsFunc(required, func(name any) bool { return name != "namespace" && name != "cluster" }) {
			t.Errorf("%s requires %v", tool.Name, required)
		}
	}
}

func TestSettingUpManagementBackupsKeepsTheSavedOnes(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.answers = map[string]string{"GET /api/appliance/etcd-backups": `{"targets":["a","b"],"settings":{"target":"a","everyHours":12,"keep":5,"by":"admin@pve","since":"2026-01-01T00:00:00Z"}}`}
	got := callTool(t, f, "change_management_cluster", map[string]any{"step": "backups", "settings": map[string]any{"target": "b", "useTargetKey": true}})
	if got.IsError || len(f.asked) != 1 || string(f.asked[0].args.Body) != `{"everyHours":12,"keep":5,"target":"b","useTargetKey":true}` {
		t.Errorf("%s, asked %+v", got.text, f.asked)
	}
}

func TestChangingTheManagementClusterKeepsTheSavedSettings(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.answers = map[string]string{"GET /api/setup": `{"settings":{"bridge":"vmbr0","timeServers":["old"]}}`}
	got := callTool(t, f, "change_management_cluster", sample(t, samples["change_management_cluster"][0]))
	if got.IsError || len(f.asked) != 1 || strings.Contains(got.text, "vmbr0") ||
		string(f.asked[0].args.Body) != `{"bridge":"vmbr0","timeServers":["ntp.example.com"]}` {
		t.Errorf("%s, asked %+v", got.text, f.asked)
	}
}

func TestAChangeFromSettingsReadEarlierIsAskedAgain(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.answers = map[string]string{"GET /api/setup": `{"settings":{"mtu":9000,"dnsServers":["10.0.0.1"]},"settingsStamp":"now"}`}
	if read := callTool(t, f, "get_appliance", map[string]any{"view": "setup"}); !strings.Contains(read.text, `"settingsStamp":"now"`) {
		t.Fatalf("the assistant cannot read the version: %s", read.text)
	}
	sent := map[string]any{"mtu": 1500, "dnsServers": []any{"10.0.0.2"}}
	got := callTool(t, f, "change_management_cluster", map[string]any{"settings": sent, "settingsStamp": "then"})
	if !got.IsError || len(f.asked) != 0 || !strings.Contains(got.text, "dnsServers, mtu") || !strings.Contains(got.text, "Read get_appliance view setup again") {
		t.Fatalf("%s, asked %+v", got.text, f.asked)
	}
	got = callTool(t, f, "change_management_cluster", map[string]any{"settings": map[string]any{"dnsServers": []any{"10.0.0.2"}}, "settingsStamp": "now"})
	if got.IsError || len(f.asked) != 1 || string(f.asked[0].args.Body) != `{"dnsServers":["10.0.0.2"],"mtu":9000}` {
		t.Errorf("%s, asked %+v", got.text, f.asked)
	}
}

func TestPinningReadsTheDigestsOfTheRelease(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.answers = map[string]string{"POST /api/release-pins/check": `{"version":"v1.34.0+rke2r1","file":"aa","script":"bb"}`}
	got := callTool(t, f, "set_release_pin", sample(t, `{"version":"v1.34.0+rke2r1"}`))
	if got.IsError || len(f.asked) != 1 || string(f.asked[0].args.Body) != `{"file":"aa","script":"bb","version":"v1.34.0+rke2r1"}` ||
		len(f.bodies) != 1 || f.bodies[0] != `{"version":"v1.34.0+rke2r1"}` {
		t.Errorf("%s, asked %+v, read %v", got.text, f.asked, f.bodies)
	}
}

func TestChangeAccessAsksForARight(t *testing.T) {
	t.Parallel()
	for _, raw := range samples["change_access"] {
		f := newFake()
		s := &server{&Config{Reader: f, Requests: f, Now: time.Now}}
		_, handle := s.tool(&changeAccess)
		arguments, err := json.Marshal(sample(t, raw))
		if err != nil {
			t.Fatal(err)
		}
		result, err := handle(context.WithValue(t.Context(), grantKey{}, f.grant), &sdk.CallToolRequest{
			Params: &sdk.CallToolParamsRaw{Name: changeAccess.Name, Arguments: arguments},
		})
		if err != nil || result.IsError || len(f.asked) != 1 || f.asked[0].action != changeAccess.Name {
			t.Errorf("%s: %v %+v, asked %+v", raw, err, result, f.asked)
		}
	}
}

func TestARefusedRequestSaysWhatNext(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err        error
		code, next string
	}{
		{assist.ErrTooManyWaiting, "conflict", "withdraw_request"},
		{assist.ErrRefusedBefore, "forbidden", "Do not ask again"},
		{assist.ErrLongReason, "bad_input", "Correct"},
		{errors.New("nothing would change"), "failed", "Tell the person"},
	} {
		f := newFake()
		f.askErr = c.err
		got := callTool(t, f, "add_nodes", sample(t, samples["add_nodes"][0]))
		next := asType[string](got.fields["next"])
		if !got.IsError || got.fields["code"] != c.code || got.fields["message"] != c.err.Error() || !strings.Contains(next, c.next) {
			t.Errorf("%v: %s", c.err, got.text)
		}
	}
}
