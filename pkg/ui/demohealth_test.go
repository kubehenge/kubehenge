package ui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// machineNames reads the names of a demo cluster's machines, as its Machines tab lists them.
func machineNames(t *testing.T, b *demoBrowser, cluster string) []string {
	t.Helper()
	var detail struct {
		Machines []machineView `json:"machines"`
	}
	decodeDemo(t, b.do("GET", "/api/clusters/"+demoNamespace+"/"+cluster, ""), &detail)
	names := make([]string, 0, len(detail.Machines))
	for i := range detail.Machines {
		names = append(names, detail.Machines[i].Name)
	}
	return names
}

type demoHealth struct {
	Attention    []attentionView          `json:"attention"`
	HealthChecks section[healthCheckView] `json:"healthChecks"`
}

func demoHealthOf(t *testing.T, b *demoBrowser, cluster string) demoHealth {
	t.Helper()
	var h demoHealth
	decodeDemo(t, b.do("GET", "/api/clusters/"+demoNamespace+"/"+cluster+"/health", ""), &h)
	return h
}

// The warnings of the demo agree with the machines the Machines tab lists, and give a date still to come.
func TestDemoWarningsNameListedMachinesAndFutureDates(t *testing.T) {
	t.Parallel()
	_, b := newDemo(t)
	b.signIn()
	message := func(cluster, what string) string {
		rows := demoHealthOf(t, b, cluster).Attention
		i := slices.IndexFunc(rows, func(a attentionView) bool { return a.What == what })
		if i < 0 {
			t.Fatalf("%s shows no %q", cluster, what)
		}
		return rows[i].Message
	}
	names := machineNames(t, b, "legacy")
	if got := message("legacy", "Certificates expire"); !slices.ContainsFunc(names, func(n string) bool { return strings.Contains(got, n) }) {
		t.Errorf("legacy: %q names none of the machines %v", got, names)
	}
	planes := 0
	for _, n := range machineNames(t, b, "payments") {
		if strings.Contains(n, "-"+controlPlaneRole+"-") {
			planes++
		}
	}
	if got, want := message("payments", "etcd disk slow"), fmt.Sprintf(" on %d of %d nodes.", planes, planes); !strings.Contains(got, want) {
		t.Errorf("payments: %q, want%s", got, want)
	}
	legacy := demoHealthOf(t, b, "legacy").Attention
	i := slices.IndexFunc(legacy, func(a attentionView) bool { return a.What == "Certificates expire" })
	if date := demoAt.AddDate(0, 0, demoCertificateDays).Format(time.DateOnly); !strings.Contains(legacy[i].Message, " on "+date+".") {
		t.Errorf("legacy's certificates note %q, want the date %s that is yet to come", legacy[i].Message, date)
	}
}

// A cluster whose Proxmox VE token is refused says so on its own Health, as the management page does.
func TestDemoHealthShowsARefusedToken(t *testing.T) {
	t.Parallel()
	_, b := newDemo(t)
	b.signIn()
	rows := demoHealthOf(t, b, "legacy").Attention
	if !slices.ContainsFunc(rows, func(a attentionView) bool {
		return a.What == "Proxmox VE certificate not trusted" && a.Severity == severityError && strings.Contains(a.Message, "--proxmox-ca")
	}) {
		t.Errorf("legacy's health: %+v", rows)
	}
}

// Each machine health check counts its own machines, so that Workers agrees with the pool's size.
func TestDemoHealthChecksCountTheirOwnMachines(t *testing.T) {
	t.Parallel()
	_, b := newDemo(t)
	b.signIn()
	want := map[string]int32{"md-0": 2, "control-plane": 1}
	got := map[string]int32{}
	for _, c := range demoHealthOf(t, b, "staging").HealthChecks.Items {
		got[c.Name] = c.Expected
	}
	for name, n := range want {
		if got[name] != n {
			t.Errorf("staging's check %s expects %d machines, want %d (all: %v)", name, got[name], n, got)
		}
	}
}

// The demo's controller keeps looking at etcd, so a host reboot does not wait for a check that never comes.
func TestDemoKeepsTheEtcdRecordFresh(t *testing.T) {
	t.Parallel()
	s := &Server{}
	now := demoAt
	cleanup, err := SetUpDemo(t.Context(), s, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	// The reader ages the record from when it first saw it.
	if _, err = s.rebootReadiness(t.Context(), s.Kube, nil); err != nil {
		t.Fatal(err)
	}
	now = demoAt.Add(time.Hour)
	before, err := s.rebootReadiness(t.Context(), s.Kube, nil)
	if err != nil || !strings.Contains(before.Blocker, "Waiting for a fresh check") {
		t.Fatalf("an hour on, readiness %+v (%v), want the record to be late", before, err)
	}
	if err = refreshEtcdHealth(t.Context(), s.Kube, now); err != nil {
		t.Fatal(err)
	}
	after, err := s.rebootReadiness(t.Context(), s.Kube, nil)
	if err != nil || strings.Contains(after.Blocker, "Waiting for a fresh check") || !after.Checked.Equal(now) {
		t.Errorf("readiness %+v (%v), want a record made now", after, err)
	}
	_ = provisioner.EtcdHealthName
}
