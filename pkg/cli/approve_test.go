package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// approvals is an interface holding one request, which a decision ends.
type approvals struct {
	request map[string]any
	after   map[string]any

	mu   sync.Mutex
	sent []string
}

func (a *approvals) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	a.mu.Lock()
	defer a.mu.Unlock()
	answer := a.request
	if r.Method == http.MethodPost {
		a.sent = append(a.sent, r.Header.Get("Authorization")+" "+r.URL.Path+" "+string(body))
		answer = a.after
	}
	if err := json.NewEncoder(w).Encode(answer); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func deletion(over map[string]any) *approvals {
	q := map[string]any{
		"id": "r1", "title": "Delete cluster", "assistant": "laptop", "person": "dev@pve", "state": "waiting",
		"digest": "d1", "confirm": "web", "clusters": []string{"default/web"}, "reason": "Nothing runs there.",
		"answers": map[string]string{"backup": "take_first"},
		"preview": map[string]any{"lost": []map[string]string{{"kind": "Cluster", "name": "default/web"}}},
	}
	done := map[string]any{"id": "r1", "state": "done", "digest": "d1"}
	maps.Copy(q, over)
	return &approvals{request: q, after: done}
}

func approve(t *testing.T, fake *approvals, typed string, args ...string) (string, error) {
	t.Helper()
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	var out bytes.Buffer
	cmd := newApproveCommand()
	cmd.SetIn(strings.NewReader(typed))
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(append([]string{"r1"}, args...))
	err := cmd.ExecuteContext(loggedIn(t, srv.URL, "dev@pve!ci=secret"))
	return out.String(), err
}

func TestApproveAsksForTheNameAndApprovesWithAnAPIToken(t *testing.T) {
	t.Parallel()
	fake := deletion(nil)
	out, err := approve(t, fake, "web\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Delete cluster on default/web", "laptop, for dev@pve: waiting", "Nothing runs there.",
		"Answer backup: take_first", "Lost: Cluster default/web", "done",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("out\n%s\nmissing %s", out, want)
		}
	}
	want := `PVEAPIToken=dev@pve!ci=secret /api/assistants/requests/r1/approve {"confirm":"web","digest":"d1","note":""}`
	if len(fake.sent) != 1 || fake.sent[0] != want {
		t.Errorf("sent %q", fake.sent)
	}
}

func TestApproveSaysWhatHappensToTheMachines(t *testing.T) {
	t.Parallel()
	out, err := approve(t, deletion(map[string]any{"preview": map[string]any{"effect": "workers", "replaced": 2}}), "web\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := "Machines: Replaces 2 workers one by one"; !strings.Contains(out, want) {
		t.Errorf("out\n%s\nmissing %s", out, want)
	}
}

func TestApproveSaysWhenNoReasonWasGivenAndWhyItWaits(t *testing.T) {
	t.Parallel()
	out, err := approve(t, deletion(map[string]any{"reason": "", "held": "Read only for assistants: default/web"}), "web\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"No reason given", "Read only for assistants: default/web"} {
		if !strings.Contains(out, want) {
			t.Errorf("out\n%s\nmissing %s", out, want)
		}
	}
}

func TestApproveSendsNothingWithoutWhatTheApproverEnters(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		over  map[string]any
		typed string
		says  string
	}{
		"another name":  {nil, "wep\n", "was not typed"},
		"no answer":     {nil, "", "was not typed"},
		"no secret":     {map[string]any{"confirm": "", "secrets": []string{"gitops.password"}}, "\n", "was not entered"},
		"no rights":     {map[string]any{"cannotApprove": "only ops@pve approves this"}, "web\n", "only ops@pve approves this. It still waits"},
		"already ended": {map[string]any{"state": "refused", "by": "ops@pve"}, "web\n", "is refused, by ops@pve"},
	} {
		fake := deletion(c.over)
		if _, err := approve(t, fake, c.typed); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
		}
		if len(fake.sent) != 0 {
			t.Errorf("%s: sent %q", name, fake.sent)
		}
	}
}

func TestApproveSendsSecretsAndTheBackupChoice(t *testing.T) {
	t.Parallel()
	fake := deletion(map[string]any{"secrets": []string{"gitops.username", "gitops.password"}})
	if _, err := approve(t, fake, "web\ngit\nhunter2\n", "--back-up=false"); err != nil {
		t.Fatal(err)
	}
	want := `{"answers":{"backup":"none"},"confirm":"web","digest":"d1","note":"","secrets":{"gitops.password":"hunter2","gitops.username":"git"}}`
	if len(fake.sent) != 1 || !strings.HasSuffix(fake.sent[0], want) {
		t.Errorf("sent %q", fake.sent)
	}
}

func TestApproveLeavesOutOnlyTheSecretsThatMayStayEmpty(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		action, secret, typed string
		goes                  bool
	}{
		"passphrase":         {"apply_settings", "passphrase", "\n", false},
		"proxy password":     {"apply_settings", "proxy.password", "\n", true},
		"later access key":   {"create_cluster", "backup.accessKeyID", "\n", true},
		"later secret key":   {"create_cluster", "backup.secretAccessKey", "\n", true},
		"a needed key":       {"change_backups", "backup.accessKeyID", "\n", false},
		"a given passphrase": {"apply_settings", "passphrase", "correct horse\n", true},
	} {
		fake := deletion(map[string]any{"confirm": "", "action": c.action, "secrets": []string{c.secret}})
		_, err := approve(t, fake, c.typed)
		if (err == nil) != c.goes || (len(fake.sent) == 1) != c.goes {
			t.Errorf("%s: %v, sent %q", name, err, fake.sent)
		}
		if given := strings.TrimSpace(c.typed); c.goes && strings.Contains(fake.sent[0], `"secrets"`) != (given != "") {
			t.Errorf("%s: sent %q", name, fake.sent)
		}
	}
}

func TestApproveRefusesAndSaysANewToken(t *testing.T) {
	t.Parallel()
	fake := deletion(nil)
	out, err := approve(t, fake, "", "--refuse", "--note", "Not now")
	if err != nil || !strings.HasSuffix(out, "Refused\n") {
		t.Fatalf("%q, %v", out, err)
	}
	if len(fake.sent) != 1 || !strings.HasSuffix(fake.sent[0], `/r1/refuse {"confirm":"","note":"Not now"}`) {
		t.Errorf("sent %q", fake.sent)
	}

	fake = deletion(map[string]any{"confirm": ""})
	fake.after["once"] = "dev@pve!ci2=s3cret"
	if out, err := approve(t, fake, ""); err != nil || !strings.Contains(out, "New API token, shown once: dev@pve!ci2=s3cret\n") {
		t.Errorf("%q, %v", out, err)
	}
}

func TestApproveFailsWhenTheChangeDoes(t *testing.T) {
	t.Parallel()
	fake := deletion(map[string]any{"confirm": ""})
	fake.after["state"], fake.after["outcome"] = "failed", "the cluster is busy"
	if _, err := approve(t, fake, ""); err == nil || err.Error() != "failed: the cluster is busy" {
		t.Errorf("%v", err)
	}
}
