package mcp

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/assist"
)

// samples are calls of each change tool, one for every request it can stand for.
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
	"create_cluster": {`{"name":"b","class":"kubehenge-talos","version":"v1.34.0","controlPlaneReplicas":3,"workerReplicas":2,
		"namespace":"a","workerAutoscaling":{"min":1,"max":3},"variables":{"storage":"local"},"pods":["10.1.0.0/16"],
		"services":["10.2.0.0/16"],"controlPlaneTimeouts":{"nodeDrainTimeoutSeconds":60},"workerTimeouts":{}}`},
	"upgrade_cluster": {`{"namespace":"a","cluster":"b","version":"v1.34.1"}`},
	"continue_upgrade": {
		`{"namespace":"a","cluster":"b"}`, `{"namespace":"a","cluster":"b","step":"addon-changes"}`,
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
	"restore_etcd":           {`{"namespace":"a","cluster":"b","snapshot":"s"}`},
	"recover_control_plane":  {`{"namespace":"a","cluster":"b","machine":"m"}`},
	"forget_machine":         {`{"namespace":"a","cluster":"b","machine":"m"}`},
	"abandon_deletion":       {`{"namespace":"a","cluster":"b"}`},
	"rotate_deploy_key":      {`{"namespace":"a","cluster":"b"}`},
	"set_release_pin":        {`{"version":"v1.34.0+rke2r1","file":"aa","script":"bb"}`, `{"version":"v1.34.0+rke2r1","undo":true}`},
	"upgrade_appliance":      {`{"version":"v1.2.3"}`},
	"set_appliance_upgrades": {`{"policy":"patch","hour":3,"timeZone":"UTC"}`, `{"undo":true}`},
	"build_template": {
		`{"distribution":"talos","talosVersion":"v1.12.0","kubernetesVersion":"v1.34.0","node":"n","storage":"s",
		"importStorage":"i","isoStorage":"o","cpuType":"host","nodeOS":"","ssd":true,"discard":true,"ioThread":true,"numa":false}`,
		`{"step":"refresh"}`,
	},
	"roll_out_template":    {`{"vmid":900}`},
	"delete_template":      {`{"vmid":900}`},
	"add_appliance_backup": {`{}`},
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

func TestEveryActionIsReadOrAskedForOrNotOffered(t *testing.T) {
	t.Parallel()
	for i := range assist.Actions {
		a := &assist.Actions[i]
		_, asks := changes()[a.Name]
		switch {
		case a.Effect == assist.Reads, a.Name == "withdraw_request":
			if asks {
				t.Errorf("%s has a change schema", a.Name)
			}
		case slices.Contains(notOffered, a.Name):
			if asks || slices.Contains(newFake().list(t), a.Name) {
				t.Errorf("%s is offered", a.Name)
			}
		case !asks || len(samples[a.Name]) == 0:
			t.Errorf("%s has no change schema or no sample", a.Name)
		}
	}
}

func TestEverySampleReachesTheQueue(t *testing.T) {
	t.Parallel()
	for name, calls := range samples {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, raw := range calls {
				f := newFake()
				got := callTool(t, f, name, sample(t, raw))
				if got.IsError || len(f.asked) != 1 || f.asked[0].action != name {
					t.Fatalf("%s: %s", raw, got.text)
				}
				if _, err := assist.ReplayOf(name, &f.asked[0].args); err != nil {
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

func TestBadChangesSayWhatToCorrect(t *testing.T) {
	t.Parallel()
	const cluster = `"namespace":"a","cluster":"b","reason":"why"`
	for _, c := range []struct{ tool, args, says string }{
		{"add_nodes", `{"namespace":"a","cluster":"b"}`, "reason is required"},
		{"add_nodes", `{"namespace":"a","cluster":"b","reason":" "}`, "reason is required"},
		{"add_nodes", `{` + cluster + `,"replicas":2}`, `unknown argument "replicas"`},
		{"change_settings", `{` + cluster + `,"pools":{"md-0":{"size":2}}}`, `unknown argument "pools.md-0.size"`},
		{"change_settings", `{` + cluster + `,"pools":{"md-0":null}}`, "pools.md-0 is not of type object"},
		{"add_nodes", `{` + cluster + `,"controlPlaneReplicas":2}`, "controlPlaneReplicas is not one of"},
		{"add_nodes", `{` + cluster + `,"workerPools":{"md-0":101}}`, "workerPools.md-0 is over 100"},
		{"add_nodes", `{` + cluster + `,"autoscaling":{"md-0":{"max":1}}}`, "autoscaling.md-0.min is required"},
		{"upgrade_cluster", `{` + cluster + `}`, "version is required"},
		{"upgrade_cluster", `{` + cluster + `,"version":""}`, "version is missing"},
		{"reboot_machine", `{"namespace":"a","cluster":"..","machine":"m","reason":"why"}`, "cluster is missing or not a name"},
		{"remove_nodes", `{` + cluster + `,"machine":"m","workerPools":{"md-0":1}}`, "it takes no settings"},
		{"change_lossy_settings", `{"reason":"why"}`, "namespace is required"},
		{"change_lossy_settings", `{` + cluster + `,"undo":true}`, "is not used here"},
		{"delete_backup", `{` + cluster + `}`, "backup is required"},
		{"delete_backup", `{` + cluster + `,"backup":"x","step":"removed-snapshots"}`, "backup is not used here"},
		{"set_appliance_upgrades", `{"reason":"why"}`, "policy is required"},
	} {
		f := newFake()
		var args map[string]any
		if err := json.Unmarshal([]byte(c.args), &args); err != nil {
			t.Fatal(err)
		}
		got := callTool(t, f, c.tool, args)
		message := asType[string](got.fields["message"])
		if got.fields["code"] != "bad_input" || !strings.Contains(message, c.says) || len(f.asked) != 0 {
			t.Errorf("%s %s: %s", c.tool, c.args, got.text)
		}
	}
}

func TestASwitchedOffChangeIsNeitherListedNorRun(t *testing.T) {
	t.Parallel()
	f := newFake()
	delete(f.grant.Switches, "add_nodes")
	if slices.Contains(f.list(t), "add_nodes") {
		t.Error("off and listed")
	}
	got := callTool(t, f, "add_nodes", sample(t, samples["add_nodes"][0]))
	if got.fields["code"] != "switch_off" || len(f.asked) != 0 {
		t.Errorf("%s, asked %+v", got.text, f.asked)
	}
}

func TestARefusedRequestSaysWhatNext(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err        error
		code, next string
	}{
		{&assist.OneWaitingError{ID: "r9"}, "conflict", "r9"},
		{&assist.OneLosingError{ID: "r8"}, "conflict", "r8"},
		{assist.ErrTooManyWaiting, "conflict", "withdraw_request"},
		{assist.ErrRefusedBefore, "forbidden", "Do not ask again"},
		{assist.ErrLongReason, "bad_input", "Correct"},
		{errors.New("nothing would change"), "failed", "Read the state"},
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
