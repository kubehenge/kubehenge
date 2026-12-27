package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

const week = 7 * 24 * time.Hour

// onAppliance is an appliance with a key volume, whose interface keeps the CLI's sessions.
func onAppliance(t *testing.T) *appliance.Appliance {
	t.Helper()
	return &appliance.Appliance{Dir: t.TempDir(), KeyDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)}
}

// restart starts h's interface anew on a, as an upgrade or a certificate renewal does, and returns
// what it logs.
func (h *harness) restart(a *appliance.Appliance) *bytes.Buffer {
	h.t.Helper()
	var logged bytes.Buffer
	old := h.server
	h.server = &Server{
		Accounts: old.Accounts, Kube: old.Kube, WorkloadPool: old.WorkloadPool, ClassNamespace: old.ClassNamespace,
		Namespace: old.Namespace, SessionMaxAge: old.SessionMaxAge, SessionIdleTimeout: old.SessionIdleTimeout, CLISessionMaxAge: old.CLISessionMaxAge, Assets: old.Assets,
		Appliance: a, Log: slog.New(slog.NewTextHandler(&logged, nil)),
	}
	h.handler = h.server.Handler()
	h.server.clock = func() time.Time { return h.clock }
	h.server.sessions.now = func() time.Time { return h.clock }
	h.server.limiter.now = func() time.Time { return h.clock }
	return &logged
}

// keptOn is what a keeps of the interface's sessions.
func keptOn(t *testing.T, a *appliance.Appliance) []keptSession {
	t.Helper()
	raw, err := a.KeptSessions()
	if err != nil {
		t.Fatal(err)
	}
	var kept []keptSession
	if raw != nil {
		if err := json.Unmarshal(raw, &kept); err != nil {
			t.Fatal(err)
		}
	}
	return kept
}

// A password sign-in by the CLI lasts a week however active, while a browser's keeps its own time.
func TestACLIPasswordSignInLastsAWeek(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock
	cli := h.browser()
	cli.cli = true
	cli.signIn("admin@pve")
	web := h.browser()
	web.signIn("admin@pve")
	for h.clock.Sub(start) < week-2*time.Hour {
		h.clock = h.clock.Add(time.Hour + time.Minute)
		expect(t, cli.do("GET", "/api/session", ""), http.StatusOK)
		want := http.StatusOK
		if h.clock.Sub(start) >= h.server.SessionMaxAge {
			want = http.StatusUnauthorized
		}
		expect(t, web.do("GET", "/api/session", ""), want)
	}
	h.clock = start.Add(week)
	expect(t, cli.do("GET", "/api/session", ""), http.StatusUnauthorized)
}

// A token sign-in keeps a browser's time, whoever makes it.
func TestATokenSignInFromTheCLIKeepsTheBrowsersRules(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := onAppliance(t)
	h.restart(a)
	start := h.clock
	b := h.browser()
	b.cli = true
	expect(t, b.do("POST", "/api/session/token", tokenSignIn), http.StatusOK)
	if kept := keptOn(t, a); len(kept) != 1 || !kept[0].Browser {
		t.Fatalf("a token session is kept as %+v", kept)
	}
	for h.clock.Sub(start) < h.server.SessionMaxAge-time.Hour {
		h.clock = h.clock.Add(time.Hour + time.Minute)
		expect(t, b.do("GET", "/api/session", ""), http.StatusOK)
	}
	h.clock = start.Add(h.server.SessionMaxAge)
	expect(t, b.do("GET", "/api/session", ""), http.StatusUnauthorized)
}

// Sessions outlive a restart, sealed in a file of the appliance's user alone.
func TestSessionsOutliveARestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := onAppliance(t)
	h.restart(a)
	cli := h.browser()
	cli.cli = true
	cli.signIn("admin@pve")
	web := h.browser()
	web.signIn("dev@pve")

	file := filepath.Join(a.Dir, "sessions-v2.sealed")
	raw, err := os.ReadFile(file) //nolint:gosec // the test's own file
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"ticket:admin@pve", cli.csrf, cli.cookie, "admin@pve"} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Errorf("the kept sessions hold %q in the clear", secret)
		}
	}
	if info, err := os.Stat(file); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("the kept sessions: %v, %v", info, err)
	}

	logged := h.restart(a)
	expect(t, cli.do("GET", "/api/session", ""), http.StatusOK)
	expect(t, web.do("GET", "/api/session", ""), http.StatusOK)
	if strings.Contains(logged.String(), "ticket:") || strings.Contains(logged.String(), cli.csrf) {
		t.Errorf("the log holds a secret: %s", logged)
	}

	// The CSRF token comes back with the session and is still asked for.
	csrf := cli.csrf
	cli.csrf = "guess"
	expect(t, cli.do("DELETE", "/api/session", ""), http.StatusForbidden)
	cli.csrf = csrf
	expect(t, cli.do("DELETE", "/api/session", ""), http.StatusNoContent)
}

type fullDisk struct {
	sessionStore

	full bool
}

func (d *fullDisk) KeepSessions(plain []byte) error {
	if d.full {
		return errors.New("no space left on device")
	}
	return d.sessionStore.KeepSessions(plain)
}

// A sign-out that cannot be saved ends the session, says so and is saved once there is space.
func TestASignOutOnAFullDiskIsSavedLater(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := onAppliance(t)
	h.restart(a)
	web := h.browser()
	web.signIn("dev@pve")
	id := web.cookie
	disk := &fullDisk{sessionStore: h.server.sessions.store, full: true}
	h.server.sessions.store = disk

	rec := web.do("DELETE", "/api/session", "")
	expect(t, rec, http.StatusInternalServerError)
	if !strings.Contains(rec.Body.String(), signOutUnsaved) {
		t.Errorf("sign-out = %s", rec.Body)
	}
	web.cookie = id
	expect(t, web.do("GET", "/api/session", ""), http.StatusUnauthorized)

	disk.full = false
	h.server.sessions.tend(context.Background())
	h.restart(a)
	web.cookie = id
	expect(t, web.do("GET", "/api/session", ""), http.StatusUnauthorized)
}

// An older release reads sessions.sealed and takes every session in it for the CLI's, so this one
// writes another file, and takes over what the older one kept.
func TestTheSessionsFileIsNotOneAnOlderReleaseReads(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := onAppliance(t)
	h.restart(a)
	cli := h.browser()
	cli.cli = true
	cli.signIn("admin@pve")
	old, current := filepath.Join(a.Dir, "sessions.sealed"), filepath.Join(a.Dir, "sessions-v2.sealed")
	if _, err := os.Stat(old); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("an older release would read %s: %v", old, err)
	}
	if err := os.Rename(current, old); err != nil {
		t.Fatal(err)
	}
	h.restart(a)
	expect(t, cli.do("GET", "/api/session", ""), http.StatusOK)
	h.browser().signIn("dev@pve")
	if _, err := os.Stat(old); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s is left behind: %v", old, err)
	}
	h.restart(a)
	expect(t, cli.do("GET", "/api/session", ""), http.StatusOK)
}

// A wrong session time in the environment shows to the appliance's administrators.
func TestAdministratorsSeeAWrongSessionTime(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.restart(onAppliance(t))
	h.server.SettingWarnings = []string{"KUBEHENGE_SESSION_MAX_AGE is wrong"}
	b := h.browser()
	b.signIn("admin@pve")
	rec := b.do("GET", "/api/setup", "")
	expect(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), "KUBEHENGE_SESSION_MAX_AGE is wrong") {
		t.Errorf("setup = %s", rec.Body)
	}
}

// What no longer opens or parses is discarded with one line, and the interface starts without it.
func TestUnreadableKeptSessionsAreDiscarded(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(a *appliance.Appliance) error{
		"damaged": func(a *appliance.Appliance) error {
			return os.WriteFile(filepath.Join(a.Dir, "sessions-v2.sealed"), []byte("not sealed"), 0o600)
		},
		"key lost": func(a *appliance.Appliance) error { return os.Remove(filepath.Join(a.KeyDir, "sessions.key")) },
		"not JSON": func(a *appliance.Appliance) error { return a.KeepSessions([]byte("{")) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			a := onAppliance(t)
			h.restart(a)
			cli := h.browser()
			cli.cli = true
			cli.signIn("admin@pve")
			if err := spoil(a); err != nil {
				t.Fatal(err)
			}
			logged := h.restart(a)
			if lines := strings.Count(logged.String(), "\n"); lines != 1 || !strings.Contains(logged.String(), "the kept sessions are discarded") {
				t.Errorf("logged %d lines: %s", lines, logged)
			}
			expect(t, cli.do("GET", "/api/session", ""), http.StatusUnauthorized)
			if kept := keptOn(t, a); len(kept) != 0 {
				t.Errorf("%d sessions still kept", len(kept))
			}
			cli.signIn("admin@pve")
			if kept := keptOn(t, a); len(kept) != 1 {
				t.Errorf("%d sessions kept after a new sign-in", len(kept))
			}
		})
	}
}

// After a restart a kept session works only while its ticket is valid or renews. The renewed ticket
// is what the next restart reads.
func TestAKeptSessionNeedsALiveTicket(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := onAppliance(t)
	h.restart(a)
	start := h.clock
	cli := h.browser()
	cli.cli = true
	cli.signIn("admin@pve")

	h.clock = start.Add(renewAfter + time.Minute)
	h.restart(a)
	expect(t, cli.do("GET", "/api/session", ""), http.StatusOK)
	// Past the first ticket's life, the renewed one holds.
	h.clock = start.Add(pve.TicketLifetime + time.Minute)
	h.restart(a)
	rec := cli.do("GET", "/api/session", "")
	expect(t, rec, http.StatusOK)

	// A ticket that ran out while the interface was down ends the session at its first use. The
	// answer carries no version, which tells the CLI to log in again.
	h.clock = h.clock.Add(pve.TicketLifetime)
	h.restart(a)
	rec = cli.do("GET", "/api/session", "")
	expect(t, rec, http.StatusUnauthorized)
	if rec.Header().Get(versionHeader) != "" {
		t.Error("an ended session's answer carries the version")
	}
	if kept := keptOn(t, a); len(kept) != 0 {
		t.Errorf("%d ended sessions still kept", len(kept))
	}

	// One whose renewal Proxmox VE refuses ends too.
	cli.signIn("admin@pve")
	h.clock = h.clock.Add(renewAfter + time.Minute)
	h.restart(a)
	h.accounts.mu.Lock()
	delete(h.accounts.passwords, "admin@pve")
	h.accounts.mu.Unlock()
	expect(t, cli.do("GET", "/api/session", ""), http.StatusUnauthorized)
	if kept := keptOn(t, a); len(kept) != 0 {
		t.Errorf("%d refused sessions still kept", len(kept))
	}
}

// Signing out takes a kept session off the disk at once, and so does pruning an ended one.
func TestEndedSessionsLeaveTheDisk(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := onAppliance(t)
	h.restart(a)
	cli := h.browser()
	cli.cli = true
	cli.signIn("admin@pve")
	if kept := keptOn(t, a); len(kept) != 1 {
		t.Fatalf("%d sessions kept", len(kept))
	}
	expect(t, cli.do("DELETE", "/api/session", ""), http.StatusNoContent)
	if kept := keptOn(t, a); len(kept) != 0 {
		t.Fatalf("%d sessions kept after signing out", len(kept))
	}

	cli.signIn("admin@pve")
	h.clock = h.clock.Add(pve.TicketLifetime)
	h.tend()
	if kept := keptOn(t, a); len(kept) != 0 {
		t.Fatalf("%d sessions kept after pruning", len(kept))
	}
}

// tend runs one round of what the interface does every minute.
func (h *harness) tend() {
	h.t.Helper()
	h.server.sessions.tend(h.t.Context())
}

// held counts the sessions in memory.
func (h *harness) held() int {
	s := h.server.sessions
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.byID)
}

// cliOnAppliance signs the CLI in to an interface that keeps its sessions on a.
func cliOnAppliance(t *testing.T) (*harness, *appliance.Appliance, *browser) {
	t.Helper()
	h := newHarness(t)
	a := onAppliance(t)
	h.restart(a)
	cli := h.browser()
	cli.cli = true
	cli.signIn("admin@pve")
	return h, a, cli
}

// keptIssued is when the ticket of the one session a keeps was issued.
func keptIssued(t *testing.T, a *appliance.Appliance) time.Time {
	t.Helper()
	kept := keptOn(t, a)
	if len(kept) != 1 {
		t.Fatalf("%d sessions kept, want 1", len(kept))
	}
	return kept[0].Issued
}

// unansweredRenewals counts the renewals and fails them with err while it is set, as a Proxmox VE
// that cannot be reached.
type unansweredRenewals struct {
	Accounts

	mu    sync.Mutex
	err   error
	calls int
}

func (f *unansweredRenewals) Renew(ctx context.Context, t *pve.Ticket) (*pve.Ticket, error) {
	f.mu.Lock()
	f.calls++
	err := f.err
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return f.Accounts.Renew(ctx, t)
}

func (f *unansweredRenewals) answer(err error) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
	return f.calls
}

// A CLI session nobody uses has its ticket renewed before it runs out, and the renewed ticket is
// what is kept.
func TestAnUnusedCLISessionIsRenewed(t *testing.T) {
	t.Parallel()
	h, a, cli := cliOnAppliance(t)
	for range 5 {
		h.clock = h.clock.Add(renewAfter + time.Minute)
		h.tend()
		if issued := keptIssued(t, a); !issued.Equal(h.clock) {
			t.Fatalf("the kept ticket is of %s, want %s", issued, h.clock)
		}
	}
	expect(t, cli.do("GET", "/api/session", ""), http.StatusOK)
}

// After a restart a kept session is renewed when its ticket is as old as before the restart. One
// whose ticket ran out while the interface was down ends without a renewal.
func TestKeptSessionsAreRenewedAfterARestart(t *testing.T) {
	t.Parallel()
	h, a, cli := cliOnAppliance(t)
	renewals := func() int {
		h.accounts.mu.Lock()
		defer h.accounts.mu.Unlock()
		return h.accounts.renewals
	}
	h.clock = h.clock.Add(renewUnusedAfter - time.Minute)
	h.restart(a)
	h.tend()
	if n := renewals(); n != 0 {
		t.Fatalf("%d renewals of a young ticket", n)
	}
	h.clock = h.clock.Add(time.Minute)
	h.tend()
	if issued := keptIssued(t, a); renewals() != 1 || !issued.Equal(h.clock) {
		t.Fatalf("%d renewals, the kept ticket is of %s", renewals(), issued)
	}

	h.clock = h.clock.Add(pve.TicketLifetime)
	h.restart(a)
	h.tend()
	if n := renewals(); n != 1 {
		t.Errorf("%d renewals, a ticket that ran out was renewed", n)
	}
	if kept := keptOn(t, a); len(kept) != 0 || h.held() != 0 {
		t.Errorf("%d kept, %d held after the ticket ran out", len(kept), h.held())
	}
	expect(t, cli.do("GET", "/api/session", ""), http.StatusUnauthorized)
}

// A renewal Proxmox VE refuses ends the session at once, in memory and on the disk.
func TestARefusedRenewalEndsAnUnusedCLISession(t *testing.T) {
	t.Parallel()
	h, a, cli := cliOnAppliance(t)
	h.clock = h.clock.Add(renewAfter + time.Minute)
	h.accounts.mu.Lock()
	delete(h.accounts.passwords, "admin@pve")
	h.accounts.mu.Unlock()
	h.tend()
	if kept := keptOn(t, a); len(kept) != 0 || h.held() != 0 {
		t.Fatalf("%d kept, %d held after the refusal", len(kept), h.held())
	}
	expect(t, cli.do("GET", "/api/session", ""), http.StatusUnauthorized)
}

// A renewal Proxmox VE does not answer keeps the session and is tried again every round, until the
// ticket runs out.
func TestAnUnansweredRenewalIsTriedAgain(t *testing.T) {
	t.Parallel()
	h, a, cli := cliOnAppliance(t)
	down := &unansweredRenewals{Accounts: h.accounts, err: errors.New("no route to host")}
	h.server.sessions.accounts = down
	issued := h.clock
	h.clock = h.clock.Add(renewAfter + time.Minute)
	h.tend()
	h.clock = h.clock.Add(time.Minute)
	h.tend()
	if calls, kept := down.answer(nil), keptIssued(t, a); calls != 2 || !kept.Equal(issued) {
		t.Fatalf("%d renewals tried, the kept ticket is of %s", calls, kept)
	}
	h.clock = h.clock.Add(time.Minute)
	h.tend()
	if kept := keptIssued(t, a); !kept.Equal(h.clock) {
		t.Fatalf("the kept ticket is of %s once Proxmox VE answers, want %s", kept, h.clock)
	}

	down.answer(errors.New("no route to host"))
	h.clock = h.clock.Add(pve.TicketLifetime - time.Minute)
	h.tend()
	keptIssued(t, a)
	h.clock = h.clock.Add(time.Minute)
	h.tend()
	if kept := keptOn(t, a); len(kept) != 0 || h.held() != 0 {
		t.Fatalf("%d kept, %d held after the ticket ran out", len(kept), h.held())
	}
	expect(t, cli.do("GET", "/api/session", ""), http.StatusUnauthorized)
}

// A browser sign-in holds through a sleep and a restart, renews while used and ends when left
// unused or at its hard limit.
func TestABrowserSignInRenewsWhileUsedUpToItsLimit(t *testing.T) {
	t.Parallel()
	const idle, limit = 8 * time.Hour, 30 * 24 * time.Hour
	h := newHarness(t)
	a := onAppliance(t)
	h.server.SessionIdleTimeout, h.server.SessionMaxAge = idle, limit
	h.restart(a)
	start := h.clock
	web, left := h.browser(), h.browser()
	web.signIn("admin@pve")
	left.signIn("dev@pve")
	sleep := func(d time.Duration) {
		for end := h.clock.Add(d); h.clock.Before(end); {
			h.clock = h.clock.Add(renewUnusedAfter)
			h.tend()
		}
	}
	sleep(idle - time.Hour)
	h.restart(a)
	expect(t, web.do("GET", "/api/session", ""), http.StatusOK)
	sleep(time.Hour)
	expect(t, left.do("GET", "/api/session", ""), http.StatusUnauthorized)
	for h.clock.Sub(start) < limit-idle {
		sleep(idle - 2*time.Hour)
		expect(t, web.do("GET", "/api/session", ""), http.StatusOK)
	}
	sleep(start.Add(limit).Sub(h.clock))
	expect(t, web.do("GET", "/api/session", ""), http.StatusUnauthorized)
}

// Renewals never carry a CLI session past its week.
func TestAnUnusedCLISessionEndsAfterAWeek(t *testing.T) {
	t.Parallel()
	h, a, cli := cliOnAppliance(t)
	start := h.clock
	for h.clock.Sub(start) < week-renewAfter {
		h.clock = h.clock.Add(renewAfter)
		h.tend()
	}
	keptIssued(t, a)
	h.clock = start.Add(week)
	h.tend()
	if kept := keptOn(t, a); len(kept) != 0 || h.held() != 0 {
		t.Fatalf("%d kept, %d held after a week", len(kept), h.held())
	}
	expect(t, cli.do("GET", "/api/session", ""), http.StatusUnauthorized)
}

// A sign-out while the ticket is renewed unused leaves the session ended, in memory and on the disk.
func TestSignOutDuringAnUnusedRenewal(t *testing.T) {
	t.Parallel()
	h, a, cli := cliOnAppliance(t)
	slow := &slowRenewals{fakeAccounts: h.accounts, started: make(chan struct{}, 1), release: make(chan struct{})}
	h.server.sessions.accounts = slow
	h.clock = h.clock.Add(renewAfter + time.Minute)
	tended := make(chan struct{})
	go func() {
		defer close(tended)
		h.server.sessions.tend(t.Context())
	}()
	<-slow.started
	expect(t, cli.do("DELETE", "/api/session", ""), http.StatusNoContent)
	close(slow.release)
	<-tended
	if kept := keptOn(t, a); len(kept) != 0 || h.held() != 0 {
		t.Fatalf("%d kept, %d held after signing out", len(kept), h.held())
	}
	expect(t, cli.do("GET", "/api/session", ""), http.StatusUnauthorized)
}

// The interface's loop renews unused CLI sessions and returns once its context ends.
func TestTheSessionLoopRenewsAndStops(t *testing.T) {
	t.Parallel()
	h, a, _ := cliOnAppliance(t)
	slow := &slowRenewals{fakeAccounts: h.accounts, started: make(chan struct{}, 1), release: make(chan struct{})}
	h.server.sessions.accounts = slow
	h.clock = h.clock.Add(renewAfter + time.Minute)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		h.server.sessions.pruneEvery(ctx, time.Millisecond)
	}()
	<-slow.started
	cancel()
	close(slow.release)
	<-stopped
	if issued := keptIssued(t, a); !issued.Equal(h.clock) {
		t.Fatalf("the kept ticket is of %s, want %s", issued, h.clock)
	}
}

// A CLI session outlasts a break of an hour and a half, whenever in its ticket's life the break
// starts.
func TestAnUnusedCLISessionOutlastsALongBreak(t *testing.T) {
	t.Parallel()
	h, a, cli := cliOnAppliance(t)
	for range 59 {
		h.clock = h.clock.Add(time.Minute)
		h.tend()
	}
	h.clock = h.clock.Add(100 * time.Minute)
	h.restart(a)
	h.tend()
	expect(t, cli.do("GET", "/api/session", ""), http.StatusOK)
}

// unused adds n signed-in CLI sessions of username that nobody uses.
func (h *harness) unused(n int, username string) {
	s := h.server.sessions
	s.mu.Lock()
	defer s.mu.Unlock()
	for range n {
		sess := &session{id: randomToken(), csrf: randomToken(), created: h.clock, cli: true}
		sess.ticket = &pve.Ticket{Username: username, Ticket: "ticket:" + username, Issued: h.clock}
		s.byID[sess.id] = sess
	}
}

// countedStore counts how often the sessions are kept.
type countedStore struct {
	sessionStore

	saves atomic.Int32
}

func (c *countedStore) KeepSessions(plain []byte) error {
	c.saves.Add(1)
	return c.sessionStore.KeepSessions(plain)
}

// A round writes the kept sessions once, however many it renewed and ended.
func TestARoundKeepsTheSessionsOnce(t *testing.T) {
	t.Parallel()
	h, a, _ := cliOnAppliance(t)
	h.unused(20, "admin@pve")
	h.clock = h.clock.Add(pve.TicketLifetime)
	h.unused(5, "admin@pve")
	store := &countedStore{sessionStore: h.server.sessions.store}
	h.server.sessions.store = store
	h.tend()
	if saves, kept := store.saves.Swap(0), keptOn(t, a); saves != 1 || len(kept) != 5 {
		t.Fatalf("%d writes for the sessions that ran out, %d kept", saves, len(kept))
	}

	// gone@pve is a user Proxmox VE refuses.
	h.unused(20, "admin@pve")
	h.unused(5, "gone@pve")
	h.clock = h.clock.Add(renewUnusedAfter)
	h.tend()
	if saves, kept := store.saves.Swap(0), keptOn(t, a); saves != 1 || len(kept) != 25 {
		t.Fatalf("%d writes for the renewals and refusals, %d kept", saves, len(kept))
	}
	h.tend()
	if saves := store.saves.Load(); saves != 0 {
		t.Fatalf("%d writes in a round that changed nothing", saves)
	}
}

// hangingRenewals leaves the renewals of hang@pve unanswered until released or given up, and
// answers the others.
type hangingRenewals struct {
	*fakeAccounts

	hanging  chan struct{}
	answered chan struct{}
	release  chan struct{}
	// unbounded counts the renewals that came without a time limit.
	unbounded atomic.Int32
}

func (f *hangingRenewals) Renew(ctx context.Context, t *pve.Ticket) (*pve.Ticket, error) {
	if t.Username != "hang@pve" {
		renewed, err := f.fakeAccounts.Renew(ctx, t)
		f.answered <- struct{}{}
		return renewed, err
	}
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > renewalTimeout {
		f.unbounded.Add(1)
	}
	f.hanging <- struct{}{}
	select {
	case <-f.release:
	case <-ctx.Done():
	}
	return nil, context.DeadlineExceeded
}

// Renewals that Proxmox VE leaves unanswered hold up no other session's, and each has a time limit.
// The sessions left unanswered stay.
func TestHangingRenewalsHoldUpNoOthers(t *testing.T) {
	t.Parallel()
	h, a, _ := cliOnAppliance(t)
	const hang, others = renewalsAtOnce - 1, 6
	h.unused(hang, "hang@pve")
	h.unused(others-1, "admin@pve")
	h.server.sessions.save()
	slow := &hangingRenewals{fakeAccounts: h.accounts, hanging: make(chan struct{}, hang), answered: make(chan struct{}, others), release: make(chan struct{})}
	h.server.sessions.accounts = slow
	h.clock = h.clock.Add(renewUnusedAfter)
	tended := make(chan struct{})
	go func() {
		defer close(tended)
		h.server.sessions.tend(t.Context())
	}()
	for range others {
		<-slow.answered
	}
	for range hang {
		<-slow.hanging
	}
	close(slow.release)
	<-tended
	if n := slow.unbounded.Load(); n != 0 {
		t.Errorf("%d renewals without a time limit of %s", n, renewalTimeout)
	}
	renewed := 0
	for _, k := range keptOn(t, a) {
		if k.Issued.Equal(h.clock) {
			renewed++
		}
	}
	if h.held() != hang+others || renewed != others {
		t.Fatalf("%d held, want %d, %d renewed, want %d", h.held(), hang+others, renewed, others)
	}
}

// stuckRenewals answers no renewal until released, and counts the ones that reached it.
type stuckRenewals struct {
	Accounts

	release chan struct{}
	reached atomic.Int32
}

func (f *stuckRenewals) Renew(ctx context.Context, _ *pve.Ticket) (*pve.Ticket, error) {
	f.reached.Add(1)
	select {
	case <-f.release:
	case <-ctx.Done():
	}
	return nil, context.DeadlineExceeded
}

// No more renewals wait on Proxmox VE at once than a round allows. The others wait for their turn.
func TestARoundBoundsItsRenewals(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const due = 3 * renewalsAtOnce
		stuck := &stuckRenewals{release: make(chan struct{})}
		s := newSessions(stuck, 8*time.Hour, week, nil, slog.New(slog.DiscardHandler))
		now := time.Now()
		for range due {
			sess := &session{id: randomToken(), created: now, cli: true}
			sess.ticket = &pve.Ticket{Username: "admin@pve", Issued: now.Add(-renewUnusedAfter)}
			s.byID[sess.id] = sess
		}
		go s.tend(t.Context())
		// Wait returns once the round can do no more: every renewal it started waits on Proxmox
		// VE, and the round waits to start the next.
		synctest.Wait()
		if n := stuck.reached.Load(); n != renewalsAtOnce {
			t.Errorf("%d renewals wait on Proxmox VE at once, want %d", n, renewalsAtOnce)
		}
		close(stuck.release)
		synctest.Wait()
		if n := stuck.reached.Load(); n != due {
			t.Errorf("%d of %d renewals reached Proxmox VE", n, due)
		}
	})
}

// A sign-in waiting for its second factor is never kept. The session the code starts is the CLI's.
func TestAPendingSecondFactorIsNeverKept(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := onAppliance(t)
	h.restart(a)
	cli := h.browser()
	cli.cli = true
	expect(t, cli.do("POST", "/api/session", `{"username":"otp@pve","password":"secret"}`), http.StatusOK)
	if kept := keptOn(t, a); len(kept) != 0 {
		t.Fatalf("a pending second factor is kept: %d", len(kept))
	}
	h.restart(a)
	expect(t, cli.do("POST", "/api/session/second-factor", `{"kind":"totp","code":"123456"}`), http.StatusUnauthorized)

	expect(t, cli.do("POST", "/api/session", `{"username":"otp@pve","password":"secret"}`), http.StatusOK)
	expect(t, cli.do("POST", "/api/session/second-factor", `{"kind":"totp","code":"123456"}`), http.StatusOK)
	if kept := keptOn(t, a); len(kept) != 1 || kept[0].ID != cli.cookie || kept[0].User != "otp@pve" {
		t.Fatalf("kept after the second factor: %+v", kept)
	}
}
