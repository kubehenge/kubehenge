package mcp

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/assist"
)

const specHead = "# Secrets: sealed, 1\n"

func specOf(t *testing.T, f *fake, spec string) string {
	t.Helper()
	f.answers["GET /api/clusters/a/demo/spec"] = spec
	res := callTool(t, f, "get_cluster", map[string]any{"namespace": "a", "cluster": "demo", "view": "spec"})
	var out struct {
		Spec string `json:"spec"`
	}
	if err := json.Unmarshal([]byte(res.text), &out); err != nil || res.IsError {
		t.Fatal(err, res.text)
	}
	return out.Spec
}

func TestALongSpecIsReadInPartsAndCopiedWhole(t *testing.T) {
	t.Parallel()
	spec := specHead + "kind: Cluster\nmetadata:\n  name: demo\n  annotations:\n" +
		strings.Repeat("    note: <a & b> ünïcode\n", 2000) + "    long: " + strings.Repeat("é", 20_000) + "\n"
	f := newFake()
	f.answers = map[string]string{"GET /api/clusters/a/demo/spec": spec}
	var joined strings.Builder
	for part, parts := 1, 1; part <= parts; part++ {
		res := callTool(t, f, "get_cluster", map[string]any{"namespace": "a", "cluster": "demo", "view": "spec", "part": part})
		var out struct {
			Spec  string `json:"spec"`
			Parts int    `json:"parts"`
		}
		if err := json.Unmarshal([]byte(res.text), &out); err != nil || res.IsError || len(res.text) > maxAnswer || out.Parts < 2 {
			t.Fatal(err, out.Parts, res.text[:200])
		}
		parts = out.Parts
		joined.WriteString(out.Spec)
	}
	if joined.String() != spec {
		t.Fatal("the parts are not the spec")
	}
	if res := callTool(t, f, "create_cluster", map[string]any{"spec": joined.String()}); len(f.asked) != 1 {
		t.Error(res.text)
	}
}

func TestASpecWithNothingHiddenCanBeCopied(t *testing.T) {
	t.Parallel()
	spec := specHead + `kind: Cluster
metadata:
  name: demo
spec:
  topology:
    variables:
    - name: auditWebhook
      value:
        secret: payments-siem
    - name: monitoring
      value:
        tlsSecret: web-tls
        url: https://metrics.example/write
    - name: trustedCAs
      value: |
        -----BEGIN CERTIFICATE-----
        MIIBszCCAVmgAwIBAgIUQ2x1c3RlcjAKBggqhkjOPQQDAjAS
        -----END CERTIFICATE-----
---
apiVersion: v1
data:
  token: ""
kind: Secret
metadata:
  name: demo-token
`
	f := newFake()
	f.answers = map[string]string{}
	got := specOf(t, f, spec)
	if got != spec {
		t.Fatalf("changed: %s", got)
	}
	callTool(t, f, "create_cluster", map[string]any{"spec": got})
	if len(f.asked) != 1 {
		t.Errorf("asked %d times", len(f.asked))
	}
}

func TestASpecWithAHiddenPartIsRefused(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.answers = map[string]string{}
	got := specOf(t, f, specHead+`kind: Cluster
spec:
  topology:
    variables:
    - name: nodeCustomisation
      value:
        apiServerArgs:
        - name: oidc-client-secret
          value: planted1
        files:
        - path: /etc/netrc
          content: |
            machine m login u password planted2
`)
	if strings.Contains(got, "planted") || !strings.HasPrefix(got, specHead) {
		t.Fatalf("shown: %s", got)
	}
	res := callTool(t, f, "create_cluster", map[string]any{"spec": got})
	for _, want := range []string{"variables[nodeCustomisation].value.apiServerArgs[oidc-client-secret].value", "copy the cluster in Kubehenge"} {
		if !res.IsError || !strings.Contains(res.text, want) {
			t.Errorf("lacks %s: %s", want, res.text)
		}
	}
	if len(f.asked) != 0 {
		t.Errorf("asked %d times", len(f.asked))
	}
}

func TestLogsOfAPodAskForItsNamespace(t *testing.T) {
	t.Parallel()
	res := callTool(t, newFake(), "get_logs", map[string]any{"namespace": "a", "cluster": "demo", "pod": "p"})
	if !res.IsError || !strings.Contains(res.text, "needs pod_namespace") {
		t.Error(res.text)
	}
}

func TestEventsWithoutAClusterAreReadFromTheActivity(t *testing.T) {
	t.Parallel()
	f := newFake()
	f.answers = map[string]string{"GET /api/activity?days=7": `{"events":{"items":[{"reason":"Scaled"}]}}`}
	res := callTool(t, f, "get_history", map[string]any{"view": "events", "days": 7})
	if res.IsError || !strings.Contains(res.text, "Scaled") {
		t.Error(res.text)
	}
}

func TestTheEtcdViewSaysWhyASnapshotWasNotTaken(t *testing.T) {
	t.Parallel()
	messages := map[string]string{
		"Failed":           "taking the snapshot: access denied",
		"WaitingForVolume": "Waiting for the backup volume to wake.",
		"":                 "",
	}
	for name, message := range messages {
		f := newFake()
		condition := ""
		if name != "" {
			condition = `"condition":{"type":"EtcdSnapshotSucceeded","status":"False","reason":"` + name +
				`","message":"` + message + `","since":"2026-01-02T03:04:05Z"},`
		}
		f.answers = map[string]string{"GET /api/clusters/a/demo/etcd-snapshots": `{"enabled":true,` + condition + `"requested":false}`}
		res := callTool(t, f, "list_backups", map[string]any{"namespace": "a", "cluster": "demo", "view": "etcd"})
		for _, w := range []string{`"reason":"` + name + `"`, `"cluster_output":"condition.message: ` + message + `"`} {
			if name != "" && (res.IsError || !strings.Contains(res.text, w)) {
				t.Errorf("%s: lacks %s: %s", name, w, res.text)
			}
		}
		if name == "" && (res.IsError || strings.Contains(res.text, "condition")) {
			t.Errorf("no condition: %s", res.text)
		}
	}
}

func TestEveryChangeSaysWhereToLookUntilItIsFinished(t *testing.T) {
	t.Parallel()
	const atOnce = ""
	want := map[string]string{
		"withdraw_request": atOnce, assist.ActionChangeAccess: atOnce, assist.ActionPause: atOnce, "cordon_machine": atOnce,
		assist.ActionSilence: atOnce, "test_notifications": atOnce, "rotate_deploy_key": atOnce, "set_release_pin": atOnce,
		"set_appliance_upgrades": atOnce, "delete_template": atOnce, "add_appliance_backup": atOnce, assist.ActionCredential: atOnce,
		"back_up_cluster": "list_backups view backups", assist.ActionDeleteBackup: "list_backups view backups",
		"restore_backup": "list_backups view backups", assist.ActionSnapshot: "list_backups view etcd",
		assist.ActionRestoreEtcd: "list_backups view etcd", "snapshot_management_cluster": "get_appliance view backups",
		"build_template": "get_history view runs", "upgrade_appliance": "get_appliance view upgrades",
		"change_plugin":     "get_appliance view plugins",
		assist.ActionCreate: "get_history view runs", assist.ActionUpgrade: "get_history view runs",
		assist.ActionContinue: "get_history view runs", assist.ActionAdd: "get_history view runs",
		assist.ActionRemove: "get_history view runs", "reboot_machine": "get_history view runs",
		assist.ActionReplace: "get_history view runs", assist.ActionDelete: "get_history view runs",
		"recover_control_plane": "get_history view runs", assist.ActionSettings: "get_history view runs",
		assist.ActionLossy: "get_history view runs", assist.ActionTrust: "get_history view runs",
		assist.ActionDefrag: "get_history view events", assist.ActionAbandon: "get_cluster", "forget_machine": "get_cluster",
		assist.ActionRollOut: "get_cluster", "change_certificate": "get_appliance view certificate",
		"change_management_cluster": "get_appliance view setup", "remove_management_cluster": "get_appliance view setup",
		"recover_management_cluster": "get_appliance view setup",
	}
	for i := range assist.Actions {
		a := &assist.Actions[i]
		if a.Effect == assist.Reads {
			continue
		}
		look, listed := want[a.Name]
		if !listed {
			t.Errorf("%s: say where to look once it is approved", a.Name)
			continue
		}
		got := whenDone(a.Name)
		if look == atOnce && strings.Contains(got, "not finished") || look != atOnce && !strings.Contains(got, look) {
			t.Errorf("%s: %s", a.Name, got)
		}
		tool, name, named := strings.Cut(look, " view ")
		if named && !slices.ContainsFunc(reads[tool], func(v view) bool { return v.name == name }) {
			t.Errorf("%s: %s has no view %s", a.Name, tool, name)
		}
	}
}

func TestAReportSaysWhenNamesStayedInIt(t *testing.T) {
	t.Parallel()
	for status, kept := range map[int]bool{0: false, 503: true} {
		f := newFake()
		f.status = status
		f.answers = map[string]string{"GET /api/clusters": "[]", "GET " + routeNodes: "[]"}
		res := callTool(t, f, "report_problem", map[string]any{"text": "cluster demo failed"})
		if res.IsError || strings.Contains(res.text, "could not all be removed") != kept {
			t.Errorf("%d: %s", status, res.text)
		}
	}
}
