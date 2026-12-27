package ui

import (
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
)

func TestAssistantsSeeTheDemosFaultsAndRuns(t *testing.T) {
	t.Parallel()
	var passed atomic.Int64
	s := &Server{Assets: fstest.MapFS{"index.html": {Data: []byte("demo")}}}
	cleanup, err := SetUpDemo(t.Context(), s, func() time.Time { return demoAt.Add(time.Duration(passed.Load())) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	key, err := s.AddDemoAssistant(t.Context(), []byte(`{"choice":"Look only","switches":{"get_logs":"on","back_up_cluster":"allowed","take_etcd_snapshot":"allowed","cordon_machine":"allowed"}}`))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	session := mcpSession(t, srv, key)
	call := func(tool string, args map[string]any, want ...string) string {
		t.Helper()
		text, failed := toolText(t, session, tool, args)
		if failed {
			t.Fatalf("%s: %s", tool, text)
		}
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("%s lacks %q: %s", tool, w, text)
			}
		}
		return text
	}
	on := func(cluster string, more ...string) map[string]any {
		args := map[string]any{"namespace": demoNamespace, "cluster": cluster}
		for i := 0; i+1 < len(more); i += 2 {
			args[more[i]] = more[i+1]
		}
		return args
	}

	call("list_backups", nil, "before-ingress-change")
	call("get_history", on("web"))
	call("get_history", map[string]any{"view": "events", "days": 7}, `"events":{"items":`)

	pod := "invoice-worker-" + demoSuffix("invoice-worker")
	call("check_cluster_health", nil, pod, "CrashLoopBackOff", `"failingPods":1`)
	call("get_logs", on("payments", "pod_namespace", "billing", "pod", pod), "cannot reach the database")

	call("check_upgrade", on("staging", "version", "v1.40.0"), "one minor version at a time", "Upgrade to v1.")
	machines := call("get_cluster", on("web"))
	machine := regexp.MustCompile(`"name":"(web-[^"]*md-0[^"]*)"`).FindStringSubmatch(machines)
	if machine == nil {
		t.Fatal(machines)
	}
	call("cordon_machine", on("web", "machine", machine[1], "reason", "needed"), `"state":"done"`)

	backup := regexp.MustCompile(`kubehenge-\d{5}`)
	call("back_up_cluster", on("web", "reason", "needed"), "Requested, not finished")
	call("take_etcd_snapshot", on("web", "reason", "needed"), "Requested, not finished")
	name := backup.FindString(call("list_backups", on("web")))
	if name == "" {
		t.Fatal("no backup was made")
	}
	call("list_backups", on("web", "view", "etcd"), `"requested":true`)
	passed.Store(int64(demoRunTakes))
	done := call("list_backups", on("web"))
	if !regexp.MustCompile(`"name":"` + name + `","phase":"Completed"`).MatchString(done) {
		t.Errorf("%s is not finished: %s", name, done)
	}
	deadline := time.Now().Add(4 * demoRunTakes)
	for {
		text := call("list_backups", on("web", "view", "etcd"))
		if strings.Contains(text, `"requested":false`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(text)
		}
		time.Sleep(200 * time.Millisecond)
	}
	b := &demoBrowser{t: t, handler: s.Handler()}
	b.signIn()
	for range 2 {
		rec := b.do("GET", "/api/clusters/"+demoNamespace+"/web/backups/"+name+"/log", "")
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Backup completed") {
			t.Errorf("the log of %s: %d %s", name, rec.Code, rec.Body)
		}
	}
}
