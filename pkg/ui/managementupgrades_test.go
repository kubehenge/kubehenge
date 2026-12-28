package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/assist"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

// fakeTofu is the appliance package's stand-in for OpenTofu, built once for these tests: the state
// opens only with the passphrase below.
var fakeTofu string

const statePassphrase = "correct horse battery staple"

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "kubehenge-ui")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	fakeTofu = filepath.Join(dir, "tofu")
	if runtime.GOOS == "windows" {
		fakeTofu += ".exe"
	}
	build := exec.CommandContext(context.Background(), "go", "build", "-o", fakeTofu, "../appliance/testdata/tofu") //nolint:gosec // into the tests' own temporary directory
	// The race detector's flags would make the fake as slow to start as the test binary.
	build.Env = append(os.Environ(), "GOFLAGS=", "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building the fake tofu: %v\n%s", err, out)
		return 1
	}
	return m.Run()
}

func moduleVersions(t *testing.T, module, talos string) {
	t.Helper()
	tf := "locals {\n  tested_versions = {\n    talos = \"" + talos + "\"\n    kubernetes = \"v1.37.1\"\n  }\n}\n"
	if err := os.WriteFile(filepath.Join(module, "versions.tf"), []byte(tf), 0o600); err != nil {
		t.Fatal(err)
	}
}

// withManagementCluster gives the harness an appliance whose management cluster 0.1.0 applied,
// with Talos v1.14.4.
func withManagementCluster(t *testing.T, h *harness) *appliance.Appliance {
	t.Helper()
	module := filepath.Join(t.TempDir(), "management-cluster")
	if err := os.Mkdir(module, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(module, ".terraform.lock.hcl"), []byte("provider \"registry.opentofu.org/bpg/proxmox\" {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	moduleVersions(t, module, "v1.14.4")
	a := &appliance.Appliance{
		Dir: t.TempDir(), KeyDir: t.TempDir(), Module: module, Tofu: fakeTofu, Release: "0.1.0",
		ProxmoxURL: "https://pve.example:8006", ProxmoxCA: "-----BEGIN CERTIFICATE-----\n", Log: slog.New(slog.DiscardHandler),
		InterfaceKubeconfig: func(_ context.Context, admin []byte, _, _ string) ([]byte, error) { return admin, nil },
		// age's default work factor costs about a second of CPU per seal or open, which the race
		// detector and a busy machine stretch past the wait for a job.
		KeyWorkFactor: 10,
	}
	s := &appliance.Settings{
		Nodes: []string{"pve1"}, ImageDatastore: "local", VMDatastore: "local-lvm", Bridge: "vmbr0",
		NodeAddresses: []string{"10.0.0.11/24"}, APIAddress: "10.0.0.10", Gateway: "10.0.0.1",
		DNSServers: []string{"10.0.0.1"}, WorkloadDatastores: []string{"local-lvm"}, WorkloadBridges: []string{"vmbr0"},
		BootstrapDatastore: "local",
	}
	ticket := &pve.Ticket{Username: "admin@pve", Ticket: "PVE:admin@pve:1", CSRF: "csrf", Issued: time.Now()}
	if err := a.Apply(s, nil, statePassphrase, ticket, func(context.Context, []byte) error { return a.UpgradesSettled() }); err != nil {
		t.Fatal(err)
	}
	if j := jobEnded(t, a); j.State != "succeeded" {
		t.Fatalf("the first apply: %+v", j)
	}
	// The fake tofu writes no state. The real one does.
	if err := os.WriteFile(filepath.Join(a.Dir, "management", "terraform.tfstate"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	management := k8sfake.NewClientset()
	a.ManagementClient = func([]byte) (kubernetes.Interface, error) { return management, nil }
	controlPlane(t, h.kube, "")
	h.server.Appliance = a
	h.server.NewKube = func([]byte) (client.Client, error) { return h.kube, nil }
	// Registered after the directories, so it runs before they are removed.
	t.Cleanup(h.server.finishing.Wait)
	return a
}

// controlPlane puts three control-plane nodes in the management cluster, each with a ready
// kube-apiserver pod, except that the node named down is not ready.
func controlPlane(t *testing.T, kube client.Client, down string) {
	t.Helper()
	for _, name := range []string{"kubehenge-cp-0", "kubehenge-cp-1", "kubehenge-cp-2"} {
		ready := corev1.ConditionTrue
		if name == down {
			ready = corev1.ConditionFalse
		}
		node := &corev1.Node{Name: name, Labels: map[string]string{"node-role.kubernetes.io/control-plane": ""}}
		pod := &corev1.Pod{
			Name: "kube-apiserver-" + name, Namespace: "kube-system", Spec: corev1.PodSpec{NodeName: name},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
		}
		ctx := context.Background()
		if err := kube.Create(ctx, node); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatal(err)
		}
		node.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: ready}}
		if err := kube.Status().Update(ctx, node); err != nil {
			t.Fatal(err)
		}
		if err := kube.Create(ctx, pod); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatal(err)
		}
	}
}

// A node of the management cluster that does not answer holds the automatic run back, without
// recording the release as followed. Once every node answers, the same release starts.
func TestAutomaticManagementUpgradeWaitsForNodes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	released(t, a)
	if err := a.KeepUnattended(appliance.Unattended{Passphrase: statePassphrase, Token: upgraderUser + "!apply=5ec2e7", By: "admin@pve"}); err != nil {
		t.Fatal(err)
	}
	manual := a.Current().Started
	controlPlane(t, h.kube, "kubehenge-cp-1")
	h.server.applyDueManagement()
	if j := a.Current(); j.Automatic || !j.Started.Equal(manual) || a.Followed() == a.Release || !h.server.followPending() {
		t.Fatalf("started with a node down: %+v, followed %q", j, a.Followed())
	}
	if got, want := h.server.managementAutomatic(t.Context()).Waiting, "Waits until every management node answers: kubehenge-cp-1 does not."; got != want {
		t.Fatalf("waiting = %q, want %q", got, want)
	}

	controlPlane(t, h.kube, "")
	h.server.applyDueManagement()
	if j := jobEnded(t, a); !j.Automatic || j.State != "succeeded" || a.Followed() != "0.2.0" {
		t.Fatalf("the automatic run: %+v, followed %q", j, a.Followed())
	}
	if got := h.server.managementAutomatic(t.Context()).Waiting; got != "" {
		t.Fatalf("still waiting: %q", got)
	}
}

// A node whose VM is gone does not hold the run, which makes it again. A VM that is still listed, a
// listing that lacks the others and one Proxmox VE refuses do.
func TestAutomaticManagementUpgradeGoesAheadOnlyForAGoneVM(t *testing.T) {
	t.Parallel()
	all := []pve.Member{{Name: "kubehenge-cp-0"}, {Name: "kubehenge-cp-1"}, {Name: "kubehenge-cp-2"}}
	without := []pve.Member{all[0], all[2]}
	for name, c := range map[string]struct {
		listed  []pve.Member
		refused error
		runs    bool
	}{
		"gone":            {without, nil, true},
		"stopped":         {all, nil, false},
		"partial listing": {all[:1], nil, false},
		"listing refused": {without, pve.ErrForbidden, false},
		// An offline host's VM stays listed, without its name.
		"offline host": {append(slices.Clone(without), pve.Member{VMID: 101}), nil, false},
	} {
		h := newHarness(t)
		withUpgrades(t, h)
		a := withManagementCluster(t, h)
		released(t, a)
		if err := a.KeepUnattended(appliance.Unattended{Passphrase: statePassphrase, Token: upgraderUser + "!apply=5ec2e7", By: "admin@pve"}); err != nil {
			t.Fatal(err)
		}
		controlPlane(t, h.kube, "kubehenge-cp-1")
		h.accounts.members = c.listed
		if c.refused != nil {
			refusing(h).poolMembers = c.refused
		}
		h.server.applyDueManagement()
		if ran := h.server.upgradeWait.Load() == nil; ran != c.runs {
			t.Errorf("%s: ran %v, waiting %+v", name, ran, h.server.upgradeWait.Load())
		}
		if c.runs {
			jobEnded(t, a)
		}
	}
}

// A wait shown for an earlier minute does not outlive a minute that returns before the wait check.
func TestManagementWaitClearsOnEarlyReturn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	released(t, a)
	h.server.upgradeWait.Store(&upgradeWait{nodes: "Waits until every management node answers: kubehenge-cp-1 does not."})
	h.server.applyDueManagement()
	if got := h.server.upgradeWait.Load(); got != nil {
		t.Fatalf("stale wait kept: %+v", got)
	}
}

func jobEnded(t *testing.T, a *appliance.Appliance) *appliance.JobView {
	t.Helper()
	for ; ; time.Sleep(10 * time.Millisecond) {
		if j := a.Current(); j != nil && j.State != "running" {
			return j
		}
	}
}

// upgraded has the appliance run a newer release, 0.2.0, which carries Talos v1.15.0, as one whose
// management cluster the interface has already tried to follow.
func upgraded(t *testing.T, a *appliance.Appliance) {
	t.Helper()
	released(t, a)
	if err := a.RecordFollowed("0.2.0"); err != nil {
		t.Fatal(err)
	}
}

// released is upgraded for a release no start has been tried for.
func released(t *testing.T, a *appliance.Appliance) {
	t.Helper()
	a.Release = "0.2.0"
	moduleVersions(t, a.Module, "v1.15.0")
}

func setupUpgrade(t *testing.T, b *browser) *managementUpgrade {
	t.Helper()
	rec := b.do("GET", "/api/setup", "")
	expect(t, rec, http.StatusOK)
	var v setupView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return v.Upgrade
}

func TestManagementClusterBehindTheAppliance(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	b := h.browser()
	b.signIn("admin@pve")
	if got := setupUpgrade(t, b); got == nil || got.Behind || got.Applied != "0.1.0" || got.Carried != "0.1.0" || got.Changes != nil {
		t.Fatalf("before an upgrade: %+v", got)
	}

	upgraded(t, a)
	got := setupUpgrade(t, b)
	want := []versionChange{{Component: "talos", From: "v1.14.4", To: "v1.15.0"}}
	if got == nil || !got.Behind || got.Applied != "0.1.0" || got.Carried != "0.2.0" || !reflect.DeepEqual(got.Changes, want) {
		t.Fatalf("after an upgrade: %+v", got)
	}

	// Those who may not set it up see nothing of it.
	d := h.browser()
	d.signIn("dev@pve")
	if got := setupUpgrade(t, d); got != nil {
		t.Fatalf("seen by a user without privileges: %+v", got)
	}
}

func TestNewerRelease(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		applied, carried string
		newer            bool
	}{
		{"0.1.0", "0.1.1", true},
		{"0.1.9", "0.2.0", true},
		{"0.9.0", "1.0.0", true},
		{"0.2.0", "0.2.0", false},
		{"0.2.0", "0.1.9", false},
		{"dev", "0.2.0", false},
		{"0.2.0", "dev", false},
		{"", "0.2.0", false},
	} {
		if got := newerRelease(c.applied, c.carried); got != c.newer {
			t.Errorf("newerRelease(%q, %q) = %v", c.applied, c.carried, got)
		}
	}
}

func TestVersionChangesKeepTheModulesOrder(t *testing.T) {
	t.Parallel()
	from := map[string]string{"kubehenge": "0.14.0", "talos": "v1.14.4", "capmox": "v0.9.1", "gone": "v1"}
	to := map[string]string{"kubehenge": "0.15.0", "talos": "v1.14.4", "capmox": "v0.10.0", "new": "v2"}
	want := []versionChange{
		{Component: "capmox", From: "v0.9.1", To: "v0.10.0"},
		{Component: "kubehenge", From: "0.14.0", To: "0.15.0"},
		{Component: "gone", From: "v1"},
		{Component: "new", To: "v2"},
	}
	if got := versionChanges(from, to); !reflect.DeepEqual(got, want) {
		t.Fatalf("changes = %+v", got)
	}
}

func managementView(t *testing.T, b *browser) *managementAutomatic {
	t.Helper()
	rec := b.do("GET", "/api/appliance/upgrades", "")
	expect(t, rec, http.StatusOK)
	var v upgradesView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return v.Management
}

// applyAs applies the saved settings again as an apply from the interface does, as admin@pve.
func applyAs(t *testing.T, a *appliance.Appliance, s *Server) *appliance.JobView {
	t.Helper()
	return applyWith(t, a, s, "admin@pve", a.SavedSettings())
}

func applyWith(t *testing.T, a *appliance.Appliance, s *Server, user string, settings *appliance.Settings) *appliance.JobView {
	t.Helper()
	ticket := &pve.Ticket{Username: user, Ticket: "PVE:" + user + ":1", CSRF: "csrf", Issued: time.Now()}
	if err := a.Apply(settings, nil, "", ticket, s.applied(ticket, "")); err != nil {
		t.Fatal(err)
	}
	return jobEnded(t, a)
}

// The first apply by an administrator switches automatic upgrades on: a user of their own with the
// upgrader's roles, never Administrator, and its token kept. An apply whose session may not make
// the user leaves them off, saying why, and the next apply tries again.
func TestAnApplySwitchesAutomaticUpgradesOn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	b := h.browser()
	b.signIn("admin@pve")
	if got := managementView(t, b); got == nil || !got.Possible || got.On || got.User != upgraderUser {
		t.Fatalf("before an apply from the interface: %+v", got)
	}
	good := *a.SavedSettings()
	failing := good
	failing.SearchDomains = []string{"fail"}
	if j := applyWith(t, a, h.server, "admin@pve", &failing); j.State != "failed" || a.UnattendedOn() != nil || len(h.accounts.users) != 0 {
		t.Fatalf("a failed apply: %+v, users %v", j, h.accounts.users)
	}

	if j := applyWith(t, a, h.server, "dev@pve", &good); j.State != "succeeded" {
		t.Fatalf("an apply whose session may not make the user: %+v", j)
	}
	if got := managementView(t, b); got.On || !strings.Contains(got.Failed, "Apply again as a Proxmox VE administrator") {
		t.Fatalf("after it: %+v", got)
	}

	if j := applyAs(t, a, h.server); j.State != "succeeded" {
		t.Fatalf("the apply: %+v", j)
	}
	got := managementView(t, b)
	if !got.On || got.By != "admin@pve" || got.Failed != "" || got.ImageStorage != "local" {
		t.Fatalf("after an administrator's apply: %+v", got)
	}
	if kept := a.UnattendedOn(); kept == nil || !kept.Narrow || kept.Roles != appliance.UpgraderRolesDigest() || h.accounts.users[upgraderUser] == "" {
		t.Fatalf("kept %+v, users %v", kept, h.accounts.users)
	}
	u := h.accounts.upgrader
	if u.Group != upgraderGroup || !reflect.DeepEqual(u.Roles, provisioner.UpgraderRoles) {
		t.Fatalf("the upgrader = %+v", u)
	}
	for _, g := range u.Grants {
		if g.Role == "Administrator" {
			t.Fatalf("granted %+v", g)
		}
	}
	if !slices.Contains(u.Grants, pve.Grant{Path: "/pool/kubehenge-management", Role: provisioner.UpgraderRole, Propagate: true}) ||
		!slices.Contains(u.Grants, pve.Grant{Path: "/sdn/zones/localnetwork/vmbr0", Role: provisioner.UpgraderRole, Propagate: true}) {
		t.Fatalf("grants = %+v", u.Grants)
	}
	if rec := b.do("GET", "/api/appliance/upgrades", ""); strings.Contains(rec.Body.String(), "5ec2e7") {
		t.Fatalf("the view shows a secret: %s", rec.Body)
	}
}

// Replacing the token makes a new one beside the old, keeps it and deletes the old only then. A new
// token that does not sign in leaves the old one kept and in use.
func TestReplacingTheUpgradeToken(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	onContainer(h, 150)
	a := withManagementCluster(t, h)
	applyAs(t, a, h.server)
	b := h.browser()
	b.signIn("admin@pve")
	d := h.browser()
	d.signIn("dev@pve")
	expect(t, d.do("POST", "/api/appliance/upgrades/management/token", ""), http.StatusForbidden)

	h.accounts.refuseReplace = true
	expect(t, b.do("POST", "/api/appliance/upgrades/management/token", ""), http.StatusBadGateway)
	if got, err := a.UnattendedToken(); err != nil || got != upgraderUser+"!apply-150=5ec2e7" || len(h.accounts.deletedUpgraderTokens) != 0 {
		t.Fatalf("after a refused replacement: %q, %v, deleted %v", got, err, h.accounts.deletedUpgraderTokens)
	}

	h.accounts.refuseReplace = false
	h.accounts.upgraderTokens = []string{"apply-150"}
	expect(t, b.do("POST", "/api/appliance/upgrades/management/token", ""), http.StatusOK)
	if got, err := a.UnattendedToken(); err != nil || got != upgraderUser+"!apply-150-2=7ab1c9" {
		t.Fatalf("the kept token = %q, %v", got, err)
	}
	if !slices.Equal(h.accounts.deletedUpgraderTokens, []string{"apply-150"}) {
		t.Fatalf("deleted %v", h.accounts.deletedUpgraderTokens)
	}
	if got := managementView(t, b); !got.On {
		t.Fatalf("after replacing: %+v", got)
	}
}

// A token that may be another appliance's is left, and the answer names it.
func TestReplacingTheUpgradeTokenNamesTheOneLeft(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	onContainer(h, 150)
	a := withManagementCluster(t, h)
	applyAs(t, a, h.server)
	h.server.ApplianceMACs = nil
	b := h.browser()
	b.signIn("admin@pve")
	h.accounts.upgraderTokens = []string{"apply-150"}
	rec := b.do("POST", "/api/appliance/upgrades/management/token", "")
	expect(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"left":"`+upgraderUser+`!apply-150"`) || len(h.accounts.deletedUpgraderTokens) != 0 {
		t.Fatalf("answered %s, deleted %v", rec.Body, h.accounts.deletedUpgraderTokens)
	}
}

func TestAnAssistantThatRenewsTheTokenIsToldTheOneLeft(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.clock = time.Now()
	withUpgrades(t, h)
	onContainer(h, 150)
	a := withManagementCluster(t, h)
	applyAs(t, a, h.server)
	h.server.ApplianceMACs = nil
	h.accounts.upgraderTokens = []string{"apply-150"}
	asks := askingOn(t, h, assist.Allowed, "set_appliance_upgrades")
	q := asks.ask(t, "set_appliance_upgrades", &assist.Args{Step: "management_token"})
	if want := "Old token " + upgraderUser + "!apply-150 is left. Delete it in Proxmox VE."; q.State != assist.Done || q.Outcome != want {
		t.Fatalf("%s %q", q.State, q.Outcome)
	}
}

// An apply or upgrade may use the old token, so a replacement waits until it has ended, and the
// view says why.
func TestReplacingTheUpgradeTokenWaitsForARun(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	onContainer(h, 150)
	a := withManagementCluster(t, h)
	applyAs(t, a, h.server)
	b := h.browser()
	b.signIn("admin@pve")
	h.accounts.upgraderTokens = []string{"apply-150"}
	ticket := &pve.Ticket{Username: "admin@pve", Ticket: "PVE:admin@pve:1", CSRF: "csrf", Issued: time.Now()}
	waiting := make(chan struct{})
	err := a.Apply(a.SavedSettings(), nil, statePassphrase, ticket, func(ctx context.Context, _ []byte) error {
		if err := a.UpgradesSettled(); err != nil {
			return err
		}
		close(waiting)
		<-ctx.Done()
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	<-waiting
	if got := managementView(t, b); got.TokenBlocked == "" {
		t.Errorf("the view of a running apply: %+v", got)
	}
	expect(t, b.do("POST", "/api/appliance/upgrades/management/token", ""), http.StatusConflict)
	if got, err := a.UnattendedToken(); err != nil || got != upgraderUser+"!apply-150=5ec2e7" || len(h.accounts.deletedUpgraderTokens) != 0 {
		t.Fatalf("after a refusal: %q, %v, deleted %v", got, err, h.accounts.deletedUpgraderTokens)
	}
	expect(t, b.do("POST", "/api/setup/cancel", ""), http.StatusNoContent)
	jobEnded(t, a)
	if got := managementView(t, b); got.TokenBlocked != "" {
		t.Errorf("the view of an idle appliance: %+v", got)
	}
	expect(t, b.do("POST", "/api/appliance/upgrades/management/token", ""), http.StatusOK)
}

// A token of the new name left by a replacement whose deletion failed is unused, so it is deleted
// and does not block the next one.
func TestAnUpgradeTokenLeftOverDoesNotBlockTheNext(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	onContainer(h, 150)
	a := withManagementCluster(t, h)
	applyAs(t, a, h.server)
	b := h.browser()
	b.signIn("admin@pve")
	h.accounts.upgraderTokens = []string{"apply-150", "apply-150-2"}
	expect(t, b.do("POST", "/api/appliance/upgrades/management/token", ""), http.StatusOK)
	if got, err := a.UnattendedToken(); err != nil || got != upgraderUser+"!apply-150-2=7ab1c9" {
		t.Fatalf("the kept token = %q, %v", got, err)
	}
	if !slices.Equal(h.accounts.deletedUpgraderTokens, []string{"apply-150-2", "apply-150"}) {
		t.Fatalf("deleted %v", h.accounts.deletedUpgraderTokens)
	}
}

// A host whose libpve-access-control is too old keeps automatic upgrades off, with the update
// named and no user made. The next apply after the hosts are updated switches them on, and an
// explicit off stays off.
func TestAnOldHostKeepsAutomaticUpgradesOff(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	b := h.browser()
	b.signIn("admin@pve")
	old := "libpve-access-control is too old: pve2 has 9.2.0. Update it to 9.2.1 or newer"
	h.accounts.accessControlErr = fmt.Errorf("%w: pve2 has 9.2.0. Update it to 9.2.1 or newer", pve.ErrAccessControlOld)
	if j := applyAs(t, a, h.server); j.State != "succeeded" {
		t.Fatalf("the apply: %+v", j)
	}
	if got := managementView(t, b); got.On || got.Failed != "Off: "+old+". Then apply again." || len(h.accounts.users) != 0 || a.UnattendedOn() != nil {
		t.Fatalf("an old host: %+v, users %v", got, h.accounts.users)
	}
	expect(t, b.do("PUT", "/api/appliance/upgrades/management", "{}"), http.StatusBadGateway)
	if len(h.accounts.users) != 0 {
		t.Fatalf("a user made by hand on an old host: %v", h.accounts.users)
	}

	h.accounts.accessControlErr = nil
	if j := applyAs(t, a, h.server); j.State != "succeeded" {
		t.Fatalf("the apply after the update: %+v", j)
	}
	if got := managementView(t, b); !got.On || got.Failed != "" {
		t.Fatalf("after the hosts are updated: %+v", got)
	}

	expect(t, b.do("DELETE", "/api/appliance/upgrades/management", ""), http.StatusOK)
	if j := applyAs(t, a, h.server); j.State != "succeeded" {
		t.Fatalf("the apply: %+v", j)
	}
	if got := managementView(t, b); got.On {
		t.Fatalf("an explicit off switched on again: %+v", got)
	}
}

// Switched off, automatic upgrades stay off across applies. Switching off deletes the passphrase,
// the user with its token, then the key.
func TestSwitchedOffStaysOff(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	applyAs(t, a, h.server)
	b := h.browser()
	b.signIn("admin@pve")
	d := h.browser()
	d.signIn("dev@pve")
	expect(t, d.do("DELETE", "/api/appliance/upgrades/management", ""), http.StatusForbidden)
	expect(t, b.do("DELETE", "/api/appliance/upgrades/management", ""), http.StatusOK)
	if got := managementView(t, b); got.On {
		t.Fatalf("after switching off: %+v", got)
	}
	for _, p := range []string{filepath.Join(a.Dir, "unattended.json"), filepath.Join(a.KeyDir, "unattended.key")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s kept after switching off: %v", p, err)
		}
	}
	if len(h.accounts.users) != 0 || len(h.accounts.roles) != 0 {
		t.Fatalf("the Proxmox VE user or its roles stayed: %v, %v", h.accounts.users, h.accounts.roles)
	}
	if j := applyAs(t, a, h.server); j.State != "succeeded" {
		t.Fatalf("the apply: %+v", j)
	}
	if got := managementView(t, b); got.On || len(h.accounts.users) != 0 {
		t.Fatalf("switched on again by an apply: %+v, %v", got, h.accounts.users)
	}

	// Switched on again by hand, with no passphrase where none is required.
	expect(t, d.do("PUT", "/api/appliance/upgrades/management", "{}"), http.StatusForbidden)
	expect(t, b.do("PUT", "/api/appliance/upgrades/management", "{}"), http.StatusOK)
	if got := managementView(t, b); !got.On || a.UnattendedChoice().Off {
		t.Fatalf("after switching on: %+v", got)
	}
}

// Where the state requires a passphrase, switching on by hand checks it and keeps it.
func TestSwitchingOnWithARequiredPassphrase(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	requireStatePassphrase(t, a)
	b := h.browser()
	b.signIn("admin@pve")
	expect(t, b.do("PUT", "/api/appliance/upgrades/management", `{"passphrase":"the wrong passphrase entirely"}`), http.StatusForbidden)
	if len(h.accounts.users) != 0 {
		t.Fatalf("a user made for a wrong passphrase: %v", h.accounts.users)
	}
	expect(t, b.do("PUT", "/api/appliance/upgrades/management", `{"passphrase":"`+statePassphrase+`"}`), http.StatusOK)
	kept, err := os.ReadFile(filepath.Join(a.Dir, "unattended.json"))
	if err != nil || strings.Contains(string(kept), statePassphrase) || strings.Contains(string(kept), "5ec2e7") {
		t.Fatalf("kept in the open: %s, %v", kept, err)
	}
	if got := managementView(t, b); !got.On {
		t.Fatalf("after switching on: %+v", got)
	}
}

// A switch-off cut short after the passphrase went leaves a token that the next minute's check
// revokes with itself. A session that may not delete the user has the token revoke itself too.
func TestSwitchOffLeavesNoLiveToken(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	token := upgraderUser + "!apply=5ec2e7"
	if err := a.KeepUnattended(appliance.Unattended{Token: token, Narrow: true, Roles: appliance.UpgraderRolesDigest()}); err != nil {
		t.Fatal(err)
	}
	if err := a.ChooseUnattended(appliance.UnattendedChoice{Off: true}); err != nil {
		t.Fatal(err)
	}
	h.server.applyDueManagement()
	if a.UnattendedOn() != nil || !slices.Equal(h.accounts.revokedTokens, []string{token}) {
		t.Fatalf("kept %+v, revoked %v", a.UnattendedOn(), h.accounts.revokedTokens)
	}

	if err := a.ChooseUnattended(appliance.UnattendedChoice{}); err != nil {
		t.Fatal(err)
	}
	applyAs(t, a, h.server)
	h.accounts.mu.Lock()
	h.accounts.refuseDelete, h.accounts.revokedTokens = true, nil
	h.accounts.mu.Unlock()
	b := h.browser()
	b.signIn("admin@pve")
	rec := b.do("DELETE", "/api/appliance/upgrades/management", "")
	expect(t, rec, http.StatusBadGateway)
	if !strings.Contains(rec.Body.String(), "is left") || a.UnattendedOn() != nil || len(h.accounts.revokedTokens) != 1 {
		t.Fatalf("answer %s, kept %+v, revoked %v", rec.Body, a.UnattendedOn(), h.accounts.revokedTokens)
	}
}

// A switch-off whose roles Proxmox VE refuses to delete names them in the answer.
func TestSwitchOffNamesTheRolesLeft(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	applyAs(t, a, h.server)
	h.accounts.mu.Lock()
	h.accounts.refuseRoles = true
	h.accounts.mu.Unlock()
	b := h.browser()
	b.signIn("admin@pve")
	rec := b.do("DELETE", "/api/appliance/upgrades/management", "")
	expect(t, rec, http.StatusBadGateway)
	if body := rec.Body.String(); !strings.Contains(body, "KubehengeUpgraderTokens") || strings.Contains(body, "user "+upgraderUser+" is") {
		t.Fatalf("answer %s", body)
	}
}

// A grant that fails for another reason than a missing user leaves the user and its token as they
// are. A user that is gone is made anew.
func TestAFailedGrantKeepsTheUpgraderUser(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	onContainer(h, 150)
	a := withManagementCluster(t, h)
	if err := a.KeepUnattended(appliance.Unattended{Token: upgraderUser + "!apply=old", By: "admin@pve", Narrow: true, Roles: appliance.UpgraderRolesDigest()}); err != nil {
		t.Fatal(err)
	}
	h.accounts.users = map[string]string{upgraderUser: upgraderUser + "!apply=old"}
	dev := &pve.Ticket{Username: "dev@pve", Ticket: "PVE:dev@pve:1", CSRF: "csrf", Issued: time.Now()}
	if err := h.server.switchOnUpgrades(t.Context(), dev, ""); !errors.Is(err, pve.ErrForbidden) {
		t.Fatalf("err = %v, want ErrForbidden", err)
	}
	if got := h.accounts.users[upgraderUser]; got != upgraderUser+"!apply=old" {
		t.Fatalf("the user's token = %q", got)
	}
	if token, err := a.UnattendedToken(); err != nil || token != upgraderUser+"!apply=old" {
		t.Fatalf("kept token %q, %v", token, err)
	}

	h.accounts.users = nil
	admin := &pve.Ticket{Username: "admin@pve", Ticket: "PVE:admin@pve:1", CSRF: "csrf", Issued: time.Now()}
	if err := h.server.switchOnUpgrades(t.Context(), admin, ""); err != nil {
		t.Fatal(err)
	}
	if got := h.accounts.users[upgraderUser]; got != upgraderUser+"!apply-150=5ec2e7" {
		t.Fatalf("the user's token = %q", got)
	}
}

// A restore without the key is mended by the next sign-in of a user who may set the appliance up,
// and the upgrade it held back then starts.
func TestSigningInRenewsAfterTheKeyIsLost(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	applyAs(t, a, h.server)
	if err := os.Remove(filepath.Join(a.KeyDir, "unattended.key")); err != nil {
		t.Fatal(err)
	}
	released(t, a)
	h.server.applyDueManagement()
	viewer := h.browser()
	viewer.signIn("viewer@pve")
	expect(t, viewer.do("GET", "/api/setup", ""), http.StatusOK)
	h.server.finishing.Wait()
	if got := a.UnattendedOn(); !got.KeyLost || a.Followed() != "" || h.server.followPending() {
		t.Fatalf("without the rights: %+v, followed %q", got, a.Followed())
	}

	b := h.browser()
	b.signIn("admin@pve")
	expect(t, b.do("GET", "/api/setup", ""), http.StatusOK)
	h.server.finishing.Wait()
	if got := managementView(t, b); !got.On || got.KeyLost || !h.server.followPending() {
		t.Fatalf("after signing in: %+v", got)
	}
}

// onContainer has the appliance run in container 150 of one installed in the container installed.
func onContainer(h *harness, installed int) {
	h.server.ApplianceVMID, h.server.ApplianceMACs = installed, []string{"bc:24:11:00:01:50"}
}

// A renewal replaces the appliance's own token alone: a copy in another container leaves the
// original's, the older releases' one too, and one restored in place replaces that.
func TestARenewalLeavesAnotherAppliancesToken(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		installed int
		deleted   []string
	}{
		"a copy":            {100, nil},
		"restored in place": {150, []string{"apply"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			withUpgrades(t, h)
			onContainer(h, tc.installed)
			a := withManagementCluster(t, h)
			applyAs(t, a, h.server)
			if err := os.Remove(filepath.Join(a.KeyDir, "unattended.key")); err != nil {
				t.Fatal(err)
			}
			h.accounts.upgraderTokens = []string{"apply", "apply-100"}
			made := h.accounts.upgradersMade
			b := h.browser()
			b.signIn("admin@pve")
			expect(t, b.do("GET", "/api/setup", ""), http.StatusOK)
			h.server.finishing.Wait()
			got, err := a.UnattendedToken()
			if err != nil || got != upgraderUser+"!apply-150=7ab1c9" || h.accounts.upgradersMade != made {
				t.Fatalf("the kept token = %q, %v", got, err)
			}
			if !slices.Equal(h.accounts.deletedUpgraderTokens, tc.deleted) {
				t.Fatalf("deleted %v, want %v", h.accounts.deletedUpgraderTokens, tc.deleted)
			}
		})
	}
}

func TestAFailedRenewalIsTriedAgainAnHourLater(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	applyAs(t, a, h.server)
	if err := os.Remove(filepath.Join(a.KeyDir, "unattended.key")); err != nil {
		t.Fatal(err)
	}
	h.accounts.refuseReplace = true
	b := h.browser()
	b.signIn("admin@pve")
	signedIn := func() *managementAutomatic {
		expect(t, b.do("GET", "/api/setup", ""), http.StatusOK)
		h.server.finishing.Wait()
		return managementView(t, b)
	}
	if got := signedIn(); !got.KeyLost || !strings.Contains(got.Failed, "does not sign in") {
		t.Fatalf("after a failed renewal: %+v", got)
	}
	h.accounts.refuseReplace = false
	if got := signedIn(); !got.KeyLost {
		t.Fatalf("tried again at once: %+v", got)
	}
	h.clock = h.clock.Add(renewRetry)
	if got := signedIn(); got.KeyLost || got.Failed != "" {
		t.Fatalf("an hour later: %+v", got)
	}
}

func TestSwitchingOffDuringARenewalWins(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	applyAs(t, a, h.server)
	if err := os.Remove(filepath.Join(a.KeyDir, "unattended.key")); err != nil {
		t.Fatal(err)
	}
	b := h.browser()
	b.signIn("admin@pve")
	var off sync.WaitGroup
	h.accounts.onReplace = func() {
		off.Go(func() { expect(t, b.do("DELETE", "/api/appliance/upgrades/management", ""), http.StatusOK) })
		time.Sleep(200 * time.Millisecond)
	}
	expect(t, b.do("GET", "/api/setup", ""), http.StatusOK)
	h.server.finishing.Wait()
	off.Wait()
	if got := a.UnattendedOn(); got != nil || !a.UnattendedChoice().Off {
		t.Fatalf("kept after switching off: %+v", got)
	}
}

// A token an administrator deleted or disabled shows as refused, with the Renew path open, and
// switching on again makes a new one. A failure that is no refusal replaces nothing.
func TestRefusedUpgraderTokenIsRenewed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	withUpgrades(t, h)
	onContainer(h, 150)
	a := withManagementCluster(t, h)
	applyAs(t, a, h.server)
	b := h.browser()
	b.signIn("admin@pve")
	if got := managementView(t, b); !got.On || got.Refused {
		t.Fatalf("before: %+v", got)
	}
	made := h.accounts.upgradersMade
	h.accounts.tokenUserErr = errors.New("connection refused")
	if got := h.server.upgraderTokenRefused(t.Context(), true); got {
		t.Fatal("a failure that is no refusal counted as lost")
	}
	expect(t, b.do("PUT", "/api/appliance/upgrades/management", "{}"), http.StatusOK)
	if h.accounts.upgradersMade != made {
		t.Fatal("a failure that is no refusal replaced the user")
	}
	h.accounts.tokenUserErr = nil
	h.accounts.revoked = map[string]bool{upgraderUser + "!apply-150": true}
	h.clock = h.clock.Add(provisioner.TokenCheckInterval + time.Minute)
	if got := managementView(t, b); !got.On || !got.Refused || !strings.Contains(got.Failed, "refused by Proxmox VE") {
		t.Fatalf("refused: %+v", got)
	}
	expect(t, b.do("PUT", "/api/appliance/upgrades/management", "{}"), http.StatusOK)
	// The fake makes the same secret again, which a read kept for the interval still holds refused.
	h.clock = h.clock.Add(provisioner.TokenCheckInterval + time.Minute)
	if got := managementView(t, b); !got.On || got.Refused || h.accounts.upgradersMade != made+1 {
		t.Fatalf("after renewing: %+v, made %d", got, h.accounts.upgradersMade)
	}
}

// A user made before, with Administrator on /, holds the upgrader's roles alone after the next
// apply, by hand or automatic.
func TestTheUpgraderMadeBeforeIsNarrowed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	a := withManagementCluster(t, h)
	token := upgraderUser + "!apply=5ec2e7"
	h.accounts.users = map[string]string{upgraderUser: token}
	if err := a.KeepUnattended(appliance.Unattended{Token: token, By: "admin@pve"}); err != nil {
		t.Fatal(err)
	}
	upgradeHour(t, up)
	h.clock = time.Date(2026, 10, 14, 4, 0, 0, 0, time.UTC)
	upgraded(t, a)
	h.server.applyDueManagement()
	if j := jobEnded(t, a); !j.Automatic || j.State != "succeeded" {
		t.Fatalf("the automatic run: %+v", j)
	}
	if kept := a.UnattendedOn(); kept == nil || !kept.Narrow || h.accounts.upgrader == nil {
		t.Fatalf("after the automatic run: %+v", kept)
	}

	if err := a.KeepUnattended(appliance.Unattended{Token: token, By: "admin@pve"}); err != nil {
		t.Fatal(err)
	}
	h.accounts.upgrader = nil
	applyAs(t, a, h.server)
	if kept := a.UnattendedOn(); kept == nil || !kept.Narrow || h.accounts.upgrader == nil {
		t.Fatalf("after an apply by hand: %+v", kept)
	}
	if got, err := a.UnattendedToken(); err != nil || got != token {
		t.Fatalf("the token was made anew: %q, %v", got, err)
	}
}

// upgradeHour sets the appliance's upgrade hour to 04:00 UTC, with its own automatic upgrades off.
func upgradeHour(t *testing.T, up *Upgrades) {
	t.Helper()
	if err := os.WriteFile(up.SettingsPath, []byte(`{"policy":"off","hour":4,"timeZone":"UTC"}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAutomaticManagementUpgrade(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	a := withManagementCluster(t, h)
	manual := a.Current().Started
	upgradeHour(t, up)
	h.clock = time.Date(2026, 10, 14, 4, 0, 0, 0, time.UTC)

	// Behind, in its hour, but not switched on.
	upgraded(t, a)
	h.server.applyDueManagement()
	if j := a.Current(); j.Automatic || !j.Started.Equal(manual) {
		t.Fatalf("an automatic run without the opt-in: %+v", j)
	}

	if err := a.KeepUnattended(appliance.Unattended{Passphrase: statePassphrase, Token: upgraderUser + "!apply=5ec2e7", By: "admin@pve"}); err != nil {
		t.Fatal(err)
	}
	if !h.server.unattendedOn() {
		t.Fatal("not on once kept")
	}
	// An upgrade of the appliance asked for and not yet begun goes first.
	pending := filepath.Join(string(up.Spool), "requests", "upgrade.json")
	if err := os.WriteFile(pending, []byte(`{"policy":"patch"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h.server.applyDueManagement()
	if a.Current().Automatic {
		t.Fatal("ran before the appliance's own upgrade")
	}
	if err := os.Remove(pending); err != nil {
		t.Fatal(err)
	}
	h.clock = time.Date(2026, 10, 14, 3, 30, 0, 0, time.UTC)
	h.server.applyDueManagement()
	if a.Current().Automatic {
		t.Fatal("ran outside its hour")
	}

	h.clock = time.Date(2026, 10, 14, 4, 1, 0, 0, time.UTC)
	h.server.applyDueManagement()
	j := jobEnded(t, a)
	if !j.Automatic || j.State != "succeeded" || j.User != upgraderUser {
		t.Fatalf("the automatic run: %+v", j)
	}
	b := h.browser()
	b.signIn("admin@pve")
	if got := setupUpgrade(t, b); got == nil || got.Behind || got.Applied != "0.2.0" {
		t.Fatalf("after the automatic run: %+v", got)
	}

	// Once up to date, nothing more runs, in this hour or the next day's.
	h.clock = time.Date(2026, 10, 15, 4, 1, 0, 0, time.UTC)
	h.server.applyDueManagement()
	if got := a.Current(); !got.Started.Equal(j.Started) {
		t.Fatalf("ran again with nothing to upgrade: %+v", got)
	}
}

// A failed automatic run leaves its record, and is tried again in the next day's hour, not before.
func TestFailedAutomaticManagementUpgradeWaitsADay(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	up := withUpgrades(t, h)
	a := withManagementCluster(t, h)
	upgradeHour(t, up)
	upgraded(t, a)
	// The state no longer opens with what was kept, as after the passphrase was changed.
	requireStatePassphrase(t, a)
	if err := a.KeepUnattended(appliance.Unattended{Passphrase: "a passphrase of the past", Token: upgraderUser + "!apply=5ec2e7"}); err != nil {
		t.Fatal(err)
	}
	h.clock = time.Date(2026, 10, 14, 4, 0, 0, 0, time.UTC)
	h.server.applyDueManagement()
	failed := jobEnded(t, a)
	if !failed.Automatic || failed.State != "failed" {
		t.Fatalf("the automatic run: %+v", failed)
	}
	b := h.browser()
	b.signIn("admin@pve")
	rec := b.do("GET", "/api/setup", "")
	if !strings.Contains(rec.Body.String(), `"automatic":true`) || !strings.Contains(rec.Body.String(), `"state":"failed"`) || !strings.Contains(rec.Body.String(), `"behind":true`) {
		t.Fatalf("setup = %s", rec.Body)
	}

	for _, at := range []time.Time{
		time.Date(2026, 10, 14, 4, 10, 0, 0, time.UTC),
		time.Date(2026, 10, 14, 4, 59, 0, 0, time.UTC),
	} {
		h.clock = at
		h.server.applyDueManagement()
		if got := a.Current(); !got.Started.Equal(failed.Started) {
			t.Fatalf("tried again at %s: %+v", at, got)
		}
	}
	// A restart remembers the attempt.
	restarted := &Upgrades{SettingsPath: up.SettingsPath, Now: up.Now}
	if restarted.managementDue(false) {
		t.Fatal("due again after a restart")
	}

	h.clock = time.Date(2026, 10, 15, 4, 0, 0, 0, time.UTC)
	h.server.applyDueManagement()
	if got := jobEnded(t, a); got.Started.Equal(failed.Started) || !got.Automatic {
		t.Fatalf("not tried the next day: %+v", got)
	}
}

// An apply on a state older than the management cluster's is refused. An administrator with the
// passphrase takes the cluster over, and the next apply goes ahead.
func TestTakingTheManagementClusterOver(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := withManagementCluster(t, h)
	management := k8sfake.NewClientset(&corev1.ConfigMap{
		Name: "kubehenge-appliance-lease", Namespace: "kubehenge-system",
		Data: map[string]string{"generation": "5"},
	})
	a.ManagementClient = func([]byte) (kubernetes.Interface, error) { return management, nil }
	ticket := &pve.Ticket{Username: "admin@pve", Ticket: "PVE:admin@pve:1", CSRF: "csrf", Issued: time.Now()}
	apply := func() *appliance.JobView {
		t.Helper()
		if err := a.Apply(a.SavedSettings(), nil, statePassphrase, ticket, func(context.Context, []byte) error { return nil }); err != nil {
			t.Fatal(err)
		}
		return jobEnded(t, a)
	}
	if j := apply(); j.State != "failed" || j.Stale == nil {
		t.Fatalf("apply on an older state = %+v", j)
	}
	b := h.browser()
	b.signIn("admin@pve")
	if got := b.do("GET", "/api/setup", "").Body.String(); !strings.Contains(got, `"stale":{"local":0,"cluster":5}`) {
		t.Errorf("setup = %s", got)
	}
	d := h.browser()
	d.signIn("dev@pve")
	expect(t, d.do("POST", "/api/setup/take-over", `{"passphrase":"`+statePassphrase+`"}`), http.StatusForbidden)
	requireStatePassphrase(t, a)
	expect(t, b.do("POST", "/api/setup/take-over", `{"passphrase":"not the passphrase of this state"}`), http.StatusForbidden)
	expect(t, b.do("POST", "/api/setup/take-over", `{"passphrase":"`+statePassphrase+`"}`), http.StatusNoContent)
	if got := b.do("GET", "/api/setup", "").Body.String(); strings.Contains(got, "stale") {
		t.Errorf("still stale once taken over: %s", got)
	}
	if j := apply(); j.State != "succeeded" {
		t.Fatalf("apply once taken over = %+v", j)
	}
}

// A build still running in the template pool, as one whose refresh was cut off leaves, is stopped
// before the removal deletes it, as Proxmox VE destroys no running VM.
func TestRemovalStopsAnUnfinishedBuild(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.clock = time.Now()
	a := withManagementCluster(t, h)
	h.accounts.mu.Lock()
	h.accounts.members = []pve.Member{
		{VMID: 100, Node: "pve1", Type: "qemu", Name: "kubehenge-rke2-almalinux-10-build-202611290100", Status: "running"},
		{VMID: 101, Node: "pve1", Type: "qemu", Name: "kubehenge-rke2-almalinux-10", Template: 1, Status: "stopped"},
	}
	h.accounts.mu.Unlock()
	b := h.browser()
	b.signIn("admin@pve")
	expect(t, b.do("POST", "/api/setup/remove", `{"passphrase":"`+statePassphrase+`","confirm":"remove"}`), http.StatusAccepted)
	if j := jobEnded(t, a); j.State != "succeeded" {
		t.Fatalf("removal = %+v", j)
	}
	h.accounts.mu.Lock()
	defer h.accounts.mu.Unlock()
	if !slices.Equal(h.accounts.stopped, []int{100}) || !slices.Equal(h.accounts.deleted, []int{100, 101}) {
		t.Fatalf("stopped %v, deleted %v", h.accounts.stopped, h.accounts.deleted)
	}
}

// Removing the management cluster takes automatic upgrades with it, the Proxmox VE user included.
func TestRemovalSwitchesAutomaticUpgradesOff(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// The removal runs on a renewed ticket, which lasts two hours from the harness's clock.
	h.clock = time.Now()
	withUpgrades(t, h)
	a := withManagementCluster(t, h)
	if err := a.KeepUnattended(appliance.Unattended{Passphrase: statePassphrase, Token: upgraderUser + "!apply=5ec2e7"}); err != nil {
		t.Fatal(err)
	}
	h.accounts.users = map[string]string{upgraderUser: upgraderUser + "!apply=5ec2e7"}
	h.accounts.roles = map[string]bool{"KubehengeUpgrader": true}
	b := h.browser()
	b.signIn("admin@pve")
	expect(t, b.do("POST", "/api/setup/remove", `{"passphrase":"`+statePassphrase+`","confirm":"remove"}`), http.StatusAccepted)
	if j := jobEnded(t, a); j.State != "succeeded" || !strings.Contains(strings.Join(j.Log, "\n"), "Switching automatic upgrades off") {
		t.Fatalf("removal = %+v", j)
	}
	if a.UnattendedOn() != nil {
		t.Fatal("still on after the removal")
	}
	if len(h.accounts.users) != 0 || len(h.accounts.roles) != 0 {
		t.Fatalf("the Proxmox VE user or its roles stayed: %v, %v", h.accounts.users, h.accounts.roles)
	}
	if a.LastApplied() != nil {
		t.Fatal("a removed management cluster is still recorded as applied")
	}
}
