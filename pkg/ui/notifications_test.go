package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/notify"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// hook is a webhook target that keeps what it was sent.
type hook struct {
	*httptest.Server

	mu   sync.Mutex
	got  []notify.Notice
	fail bool
}

func newHook(t *testing.T) *hook {
	t.Helper()
	h := &hook{}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.fail {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		var n notify.Notice
		if err := json.NewDecoder(r.Body).Decode(&n); err != nil {
			t.Error(err)
		}
		h.got = append(h.got, n)
	}))
	t.Cleanup(h.Close)
	return h
}

// taken returns what the hook was sent since it was last asked.
func (h *hook) taken() []notify.Notice {
	h.mu.Lock()
	defer h.mu.Unlock()
	got := h.got
	h.got = nil
	return got
}

func notifyTarget(t *testing.T, h *harness, purpose string, values map[string]string) {
	t.Helper()
	data := map[string][]byte{}
	for k, v := range values {
		data[k] = []byte(v)
	}
	secret := &corev1.Secret{
		Namespace: "default", Name: provisioner.CredentialName("", purpose), Labels: map[string]string{provisioner.CredentialLabel: purpose},
		Type: provisioner.CredentialType, Data: data,
	}
	if err := h.kube.Create(t.Context(), secret); err != nil {
		t.Fatal(err)
	}
}

func titles(list []notify.Notice) []string {
	out := make([]string, len(list))
	for i, n := range list {
		out[i] = n.Severity + " " + n.Title
	}
	return out
}

func TestAClusterProblemIsToldOnceItHasStoodAndAgainWhenItClears(t *testing.T) {
	t.Parallel()
	c := cluster("default", "one")
	h := newHarness(t, c, machineHealthCheckOf(c))
	h.server.PublicURL = "https://kubehenge.example"
	target := newHook(t)
	notifyTarget(t, h, notify.PurposeWebhook, map[string]string{"url": target.URL})
	ctx := t.Context()
	setVMs := func(status metav1.ConditionStatus) {
		t.Helper()
		var live clusterv1.Cluster
		if err := h.kube.Get(ctx, client.ObjectKeyFromObject(c), &live); err != nil {
			t.Fatal(err)
		}
		meta.SetStatusCondition(&live.Status.Conditions, metav1.Condition{
			Type: provisioner.VMsCondition, Status: status, Reason: provisioner.VMsPaused, Message: "one-md-0-abc is paused.",
			LastTransitionTime: metav1.NewTime(h.clock),
		})
		// The harness's client has no status subresource, so an update writes the status too.
		if err := h.kube.Update(ctx, &live); err != nil {
			t.Fatal(err)
		}
	}
	setVMs(metav1.ConditionTrue)

	h.server.notifyOnce(ctx)
	if got := target.taken(); len(got) != 0 {
		t.Fatalf("told %v before the problem had stood %v", titles(got), notifyHold)
	}
	h.clock = h.clock.Add(notifyHold)
	h.server.notifyOnce(ctx)
	got := target.taken()
	if len(got) != 1 || got[0].Title != "one: VM paused" || got[0].Severity != notify.Warning ||
		got[0].Text != "one-md-0-abc is paused." || got[0].Link != "https://kubehenge.example/clusters/default/one/health" {
		t.Fatalf("told %+v, want the paused VM once", got)
	}
	h.clock = h.clock.Add(time.Minute)
	h.server.notifyOnce(ctx)
	if got := target.taken(); len(got) != 0 {
		t.Fatalf("told %v again", titles(got))
	}

	setVMs(metav1.ConditionFalse)
	h.clock = h.clock.Add(time.Minute)
	h.server.notifyOnce(ctx)
	if got := titles(target.taken()); len(got) != 1 || got[0] != "resolved Resolved: one: VM paused" {
		t.Fatalf("told %v, want it resolved", got)
	}
}

func TestFailingManagementBackupsAreToldOncePerStreakAndWhenTheySucceed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := &appliance.Appliance{Dir: t.TempDir()}
	h.server.Appliance = a
	target := newHook(t)
	notifyTarget(t, h, notify.PurposeWebhook, map[string]string{"url": target.URL})
	ctx := t.Context()
	record := func(body string) {
		t.Helper()
		dir := filepath.Join(a.Dir, "etcd-backup")
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		for name, content := range map[string]string{"settings.json": `{"target":"s3"}`, "status.json": body} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	failed := func(at time.Time) string {
		return `{"error":"the target refuses the key","failed":"` + at.UTC().Format(time.RFC3339) + `"}`
	}
	look := func() []notify.Notice {
		t.Helper()
		h.clock = h.clock.Add(notifyHold)
		h.server.notifyOnce(ctx)
		return target.taken()
	}
	record(failed(h.clock))
	h.server.notifyOnce(ctx)
	got := look()
	if len(got) != 1 || got[0].Title != "Management cluster's etcd backups are failing" || got[0].Severity != notify.Error ||
		!strings.Contains(got[0].Text, "the target refuses the key") {
		t.Fatalf("told %+v, want the failing backups once", got)
	}
	record(failed(h.clock))
	if got := look(); len(got) != 0 {
		t.Fatalf("told %v again on a retry", titles(got))
	}
	record(`{"last":{"name":"snap"}}`)
	if got := titles(look()); len(got) != 1 || got[0] != "resolved Resolved: Management cluster's etcd backups are failing" {
		t.Fatalf("told %v, want the recovery", got)
	}
	record(`{"last":{"name":"snap"},"error":"deleting older snapshots: full"}`)
	if got := look(); len(got) != 0 {
		t.Fatalf("told %v for a prune that failed alone", titles(got))
	}
}

func TestAFailingProxmoxTokenIsToldWithItsPrivilegeAndPathAndResolved(t *testing.T) {
	t.Parallel()
	h := newHarness(t, reachMap(failingTokenReach))
	target := newHook(t)
	notifyTarget(t, h, notify.PurposeWebhook, map[string]string{"url": target.URL})
	ctx := t.Context()
	h.server.notifyOnce(ctx)
	h.clock = h.clock.Add(notifyHold)
	h.server.notifyOnce(ctx)
	got := target.taken()
	if len(got) != 1 || got[0].Title != "Controller token cannot use Proxmox VE" || got[0].Severity != notify.Error ||
		!strings.Contains(got[0].Text, "Realm.AllocateUser on /access/realm/pve") {
		t.Fatalf("told %+v, want the controller token with its missing privilege", got)
	}
	cm := reachMap(`{"ok":true,"checked":"2026-01-02T12:05:00Z","tokens":[{"name":"Controller","ok":true}]}`)
	live := &corev1.ConfigMap{}
	if err := h.kube.Get(ctx, client.ObjectKeyFromObject(cm), live); err != nil {
		t.Fatal(err)
	}
	live.Data = cm.Data
	if err := h.kube.Update(ctx, live); err != nil {
		t.Fatal(err)
	}
	h.clock = h.clock.Add(time.Minute)
	h.server.notifyOnce(ctx)
	if got := titles(target.taken()); len(got) != 1 || got[0] != "resolved Resolved: Controller token cannot use Proxmox VE" {
		t.Fatalf("told %v, want it resolved", got)
	}
}

func TestATestNotificationGoesToEveryTargetAndSaysHowEachWent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := h.browser()
	a.signIn("admin@pve")
	expect(t, a.do("POST", "/api/notifications/test", ""), http.StatusConflict)

	good, bad := newHook(t), newHook(t)
	bad.fail = true
	notifyTarget(t, h, notify.PurposeWebhook, map[string]string{"url": good.URL})
	notifyTarget(t, h, notify.PurposeNtfy, map[string]string{"url": bad.URL})
	rec := a.do("POST", "/api/notifications/test", "")
	expect(t, rec, http.StatusOK)
	var views []notificationView
	if err := json.Unmarshal(rec.Body.Bytes(), &views); err != nil {
		t.Fatal(err)
	}
	if len(views) != 2 || views[0].Kind != notify.PurposeWebhook || views[0].Error != "" ||
		views[1].Kind != notify.PurposeNtfy || !strings.Contains(views[1].Error, "503") {
		t.Fatalf("answered %+v", views)
	}
	if got := good.taken(); len(got) != 1 || got[0].Severity != notify.Info || !strings.Contains(got[0].Text, "admin@pve") {
		t.Fatalf("the webhook got %+v", got)
	}

	dev := h.browser()
	dev.signIn("dev@pve")
	expect(t, dev.do("POST", "/api/notifications/test", ""), http.StatusForbidden)
	expect(t, dev.do("GET", "/api/notifications", ""), http.StatusForbidden)
}

func problemNotice(cluster, what string, since time.Time) notify.Notice {
	return notify.Notice{Key: cluster + "/" + what, Severity: notify.Error, Title: cluster + ": " + what, Cluster: cluster, At: since}
}

func TestTheStateKeepsWhatWasNotReadAndDropsWhatIsGone(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	var st notifyState
	both := &notifyFound{
		problems: []notify.Notice{problemNotice("default/a", "Unreachable", start), problemNotice("default/b", "VM paused", start)},
		read:     map[string]bool{"default/a": true, "default/b": true}, listed: true,
	}
	if got := st.step(start, both); len(got) != 0 {
		t.Fatalf("told %v at once", titles(got))
	}
	if got := st.step(start.Add(notifyHold), both); len(got) != 2 {
		t.Fatalf("told %v, want both", titles(got))
	}
	// a is read only in part and b's list failed: neither problem is taken for resolved.
	partial := &notifyFound{read: map[string]bool{"default/a": false}}
	if got := st.step(start.Add(notifyHold+time.Minute), partial); len(got) != 0 || len(st.Problems) != 2 {
		t.Fatalf("told %v, kept %d problems", titles(got), len(st.Problems))
	}
	// b is gone from a list that was read: dropped without a word. a was read and is fine.
	fine := &notifyFound{read: map[string]bool{"default/a": true}, listed: true}
	got := st.step(start.Add(notifyHold+2*time.Minute), fine)
	if len(got) != 1 || got[0].Title != "Resolved: default/a: Unreachable" || len(st.Problems) != 0 {
		t.Fatalf("told %v, kept %v", titles(got), st.Problems)
	}
}

func TestAFailedRunIsToldOnceAndOnlyIfItFailedAfterTheFirstLook(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	old := notify.Notice{Key: "run/backup/old", Title: "Back up failed", At: start.Add(-time.Hour)}
	st := notifyState{}
	if got := st.step(start, &notifyFound{runs: []notify.Notice{old}}); len(got) != 0 {
		t.Fatalf("told %v, a run that failed before the first look", titles(got))
	}
	fresh := notify.Notice{Key: "run/backup/new", Title: "Back up failed", At: start.Add(time.Minute)}
	found := &notifyFound{runs: []notify.Notice{old, fresh}}
	if got := st.step(start.Add(2*time.Minute), found); len(got) != 1 || got[0].Key != fresh.Key {
		t.Fatalf("told %v, want the new failure", titles(got))
	}
	if got := st.step(start.Add(3*time.Minute), found); len(got) != 0 {
		t.Fatalf("told %v again", titles(got))
	}
	st.step(start.Add(notifyRunsKept+2*time.Hour), &notifyFound{})
	if len(st.Runs) != 0 {
		t.Errorf("kept %v past %v", st.Runs, notifyRunsKept)
	}
}

func TestANoticeNoTargetTookIsToldAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	target := newHook(t)
	target.fail = true
	n := &h.server.notifier
	n.targets = []notify.Target{&notify.Webhook{URL: target.URL}}
	start := h.clock
	run := notify.Notice{Key: "run/template/x", Severity: notify.Error, Title: "Build template failed", At: start.Add(time.Minute)}
	n.state.Since = start
	tell := n.state.step(start.Add(2*time.Minute), &notifyFound{runs: []notify.Notice{run}})
	h.server.send(t.Context(), n, tell)
	if _, told := n.state.Runs[run.Key]; told || n.state.Sent[notify.PurposeWebhook].Error == "" {
		t.Fatalf("runs %v, sent %v: want the run kept to tell and the failure noted", n.state.Runs, n.state.Sent)
	}
	target.mu.Lock()
	target.fail = false
	target.mu.Unlock()
	tell = n.state.step(start.Add(3*time.Minute), &notifyFound{runs: []notify.Notice{run}})
	h.server.send(t.Context(), n, tell)
	if got := target.taken(); len(got) != 1 || got[0].Key != run.Key {
		t.Fatalf("told %v, want the run again", titles(got))
	}
}

func TestManyNoticesGoAsOneWithTheWorstFirst(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	target := newHook(t)
	n := &h.server.notifier
	n.targets = []notify.Target{&notify.Webhook{URL: target.URL}}
	tell := make([]notify.Notice, 0, notifyBatch+1)
	for i := range notifyBatch + 1 {
		severity := notify.Warning
		if i == notifyBatch {
			severity = notify.Error
		}
		tell = append(tell, notify.Notice{Key: string(rune('a' + i)), Severity: severity, Title: "cluster " + string(rune('a'+i))})
	}
	h.server.send(t.Context(), n, tell)
	got := target.taken()
	if len(got) != 1 || got[0].Severity != notify.Error || !strings.HasPrefix(got[0].Text, "cluster f\n") {
		t.Fatalf("told %+v, want one notice, the error first", got)
	}
}

func expiryAppliance(t *testing.T, h *harness, expires time.Time) {
	t.Helper()
	if h.server.Appliance == nil {
		h.server.Appliance = &appliance.Appliance{Dir: t.TempDir()}
	}
	dir := filepath.Join(h.server.Appliance.Dir, "management")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(appliance.Applied{CredentialsExpire: expires})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "applied.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func expiryKeys(h *harness) []string {
	var found notifyFound
	h.server.findExpiries(&found)
	keys := make([]string, 0, len(found.problems))
	for i := range found.problems {
		keys = append(keys, found.problems[i].Key)
	}
	return keys
}

func TestAdminCredentialsAreToldInTheirLastMonthRepeatedWeeklyAndResolvedOnRenewal(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	day := 24 * time.Hour
	expiryAppliance(t, h, h.clock.Add(31*day))
	if got := expiryKeys(h); len(got) != 0 {
		t.Fatalf("31 days ahead told %v", got)
	}
	expiryAppliance(t, h, h.clock.Add(29*day))
	if got := expiryKeys(h); len(got) != 1 || got[0] != notifyCredentialsKey {
		t.Fatalf("29 days ahead told %v", got)
	}
	var found notifyFound
	h.server.findExpiries(&found)
	st := notifyState{}
	st.step(h.clock, &found)
	if got := st.step(h.clock.Add(notifyHold), &found); len(got) != 1 || got[0].Severity != notify.Warning || !strings.Contains(got[0].Text, "apply") {
		t.Fatalf("told %+v, want the warning", got)
	}
	if got := st.step(h.clock.Add(notifyHold+6*day), &found); len(got) != 0 {
		t.Fatalf("told %v inside the week", titles(got))
	}
	if got := st.step(h.clock.Add(notifyHold+7*day), &found); len(got) != 1 {
		t.Fatalf("told %v after the week, want it again", titles(got))
	}
	expiryAppliance(t, h, h.clock.Add(365*day))
	found = notifyFound{read: map[string]bool{"": true}}
	h.server.findExpiries(&found)
	got := st.step(h.clock.Add(notifyHold+8*day), &found)
	if len(got) != 1 || got[0].Severity != notify.Resolved {
		t.Fatalf("told %+v after the apply, want it resolved", got)
	}
}

func TestAnInstallerCertificateIsToldInItsLastMonthAndOthersAreNot(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	day := 24 * time.Hour
	h.serveCertificate(h.clock.Add(31*day), []string{certificateHost}, certificateAddress.String())
	if got := expiryKeys(h); len(got) != 0 {
		t.Fatalf("31 days ahead told %v", got)
	}
	c := h.serveCertificate(h.clock.Add(10*day), []string{certificateHost}, certificateAddress.String())
	if got := expiryKeys(h); len(got) != 1 || got[0] != notifyInterfaceCertificateKey {
		t.Fatalf("10 days ahead told %v", got)
	}
	var found notifyFound
	h.server.findExpiries(&found)
	st := notifyState{}
	st.step(h.clock, &found)
	if got := st.step(h.clock.Add(notifyHold), &found); len(got) != 1 || !strings.Contains(got[0].Text, "install.sh --certificate") {
		t.Fatalf("told %+v, want the warning", got)
	}
	for _, source := range []string{certificateACME, certificateApplianceCA, certificateSelfSigned, certificateUploaded} {
		c.live.Store(&servedCertificate{pair: c.served().pair, source: source})
		if got := expiryKeys(h); len(got) != 0 {
			t.Errorf("a %s certificate told %v", source, got)
		}
	}
	h.serveCertificate(h.clock.Add(800*day), []string{certificateHost}, certificateAddress.String())
	found = notifyFound{read: map[string]bool{"": true}}
	h.server.findExpiries(&found)
	got := st.step(h.clock.Add(2*notifyHold), &found)
	if len(got) != 1 || got[0].Severity != notify.Resolved {
		t.Fatalf("told %+v after renewal, want it resolved", got)
	}
}
