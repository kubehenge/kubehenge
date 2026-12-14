package cli

import (
	"bytes"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/ui"
)

func runUpgrade(t *testing.T, fake *fakeClusterAPI, stdin string, args ...string) (string, error) {
	t.Helper()
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	cmd := newClusterCommand()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetArgs(append([]string{"upgrade", "web", "--no-wait"}, args...))
	err := cmd.ExecuteContext(loggedIn(t, srv.URL, "dev@pve!ci=secret"))
	return errOut.String() + out.String(), err
}

func (f *fakeClusterAPI) patches() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, s := range f.sent {
		if strings.HasPrefix(s, "PATCH ") {
			out = append(out, s)
		}
	}
	return out
}

// accept-upgrade posts the version, prints what was accepted and upgrades nothing.
func TestClusterAcceptUpgrade(t *testing.T) {
	t.Parallel()
	fake := &fakeClusterAPI{}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	cmd := newClusterCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"accept-upgrade", "web", "--version", "v1.35.1"})
	if err := cmd.ExecuteContext(loggedIn(t, srv.URL, "dev@pve!ci=secret")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "podsecuritypolicies") || !strings.Contains(out.String(), "accepted for the automatic upgrade of web to v1.35.1") {
		t.Errorf("out %q", out.String())
	}
	if len(fake.patches()) != 0 {
		t.Errorf("sent %v", fake.patches())
	}
}

// With nothing in the way the upgrade goes ahead without a question.
func TestClusterUpgradeWithNothingInTheWay(t *testing.T) {
	t.Parallel()
	fake := &fakeClusterAPI{}
	out, err := runUpgrade(t, fake, "", "--version", "v1.34.9")
	if err != nil || strings.Contains(out, "Upgrade anyway") || !strings.Contains(out, "cluster web upgrading to v1.34.9") {
		t.Errorf("out %q, err %v", out, err)
	}
	if got := fake.patches(); len(got) != 1 || got[0] != `PATCH /api/clusters/clusters/web {"version":"v1.34.9"}` {
		t.Errorf("sent %v", got)
	}
}

// The removed APIs and webhooks print before the question, and only a yes upgrades.
func TestClusterUpgradeListsWhatItMeetsBeforeAsking(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, stdin string
		args        []string
		upgrades    bool
	}{
		{"yes", "y\n", nil, true},
		{"no", "n\n", nil, false},
		{"no answer", "", nil, false},
		{"--yes", "", []string{"--yes"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeClusterAPI{}
			out, err := runUpgrade(t, fake, tc.stdin, append([]string{"--version", "v1.35.1"}, tc.args...)...)
			list := "Upgrading web to v1.35.1 would run into:\n" +
				"  - Removed APIs still in use: policy/v1beta1 podsecuritypolicies (removed in 1.35, last requested 12 Oct 2026).\n" +
				"  - The validating webhook guard fails closed and its Service apps/guard has 1 ready endpoint.\n"
			if !strings.HasPrefix(out, list) {
				t.Errorf("out %q does not open with the list", out)
			}
			if sent := len(fake.patches()) == 1; sent != tc.upgrades || (err == nil) != tc.upgrades {
				t.Errorf("upgraded %v, err %v, want upgrade %v", sent, err, tc.upgrades)
			}
			if strings.Contains(out, "Upgrade anyway") == (len(tc.args) > 0) {
				t.Errorf("asked: %v with %v", strings.Contains(out, "Upgrade anyway"), tc.args)
			}
		})
	}
}

// The list and the question go to standard error, so a script's standard output holds only the result.
func TestClusterUpgradeKeepsTheQuestionOffStandardOutput(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(&fakeClusterAPI{})
	t.Cleanup(srv.Close)
	cmd := newClusterCommand()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetIn(strings.NewReader("y\n"))
	cmd.SetArgs([]string{"upgrade", "web", "--version", "v1.35.1", "--no-wait"})
	if err := cmd.ExecuteContext(loggedIn(t, srv.URL, "dev@pve!ci=secret")); err != nil {
		t.Fatal(err)
	}
	if out.String() != "cluster web upgrading to v1.35.1\n" || !strings.Contains(errOut.String(), "Upgrade anyway? [y/N] ") {
		t.Errorf("stdout %q, stderr %q", out.String(), errOut.String())
	}
}

// With a standard input that is no terminal the question is not asked: it would hang a CI job.
func TestConfirmedRefusesAtOnceWithoutATerminal(t *testing.T) {
	t.Parallel()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	var out bytes.Buffer
	if confirmed(r, &out) || out.Len() != 0 {
		t.Errorf("confirmed on a pipe: asked %q", out.String())
	}
}

// Running an upgrade again, or to the version the cluster is set to, is done already and no failure.
func TestClusterUpgradeToTheVersionItRunsSaysSoAndChangesNothing(t *testing.T) {
	t.Parallel()
	fake := &fakeClusterAPI{version: "v1.34.9"}
	out, err := runUpgrade(t, fake, "", "--version", "v1.34.9")
	if err != nil || out != "cluster web is already set to v1.34.9\n" || len(fake.patches()) != 0 {
		t.Errorf("out %q, err %v, sent %v", out, err, fake.patches())
	}
}

// A version that is no version is an error, never a risk to accept.
func TestClusterUpgradeRefusesAMalformedVersion(t *testing.T) {
	t.Parallel()
	fake := &fakeClusterAPI{}
	_, err := runUpgrade(t, fake, "y\n", "--version", "1.38", "--yes")
	if err == nil || !strings.Contains(err.Error(), "is no Kubernetes version") || len(fake.patches()) != 0 {
		t.Errorf("err %v, sent %v", err, fake.patches())
	}
}

func TestClusterUpgradeNeedsAVersion(t *testing.T) {
	t.Parallel()
	_, err := runUpgrade(t, &fakeClusterAPI{}, "")
	if err == nil || !strings.Contains(err.Error(), "no version given. Run kubehenge cluster upgrade web --version") {
		t.Errorf("an upgrade without --version: %v", err)
	}
}

// A paused cluster is told so, as in the interface, and the upgrade is still asked for.
func TestClusterUpgradeSaysTheClusterIsPaused(t *testing.T) {
	t.Parallel()
	fake := &fakeClusterAPI{paused: true}
	out, err := runUpgrade(t, fake, "", "--version", "v1.34.9")
	if err != nil || !strings.Contains(out, ui.PausedWarning) || !strings.Contains(out, "kubehenge cluster resume web") {
		t.Errorf("out %q, err %v", out, err)
	}
	if len(fake.patches()) != 1 {
		t.Errorf("sent %v", fake.patches())
	}
	if out, _ = runUpgrade(t, &fakeClusterAPI{}, "", "--version", "v1.34.9"); strings.Contains(out, "paused") {
		t.Errorf("a running cluster: %q", out)
	}
}
