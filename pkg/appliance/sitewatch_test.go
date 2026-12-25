package appliance

import (
	"context"
	"crypto/x509"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func refusedAt(second int64) string {
	return fmt.Sprintf(`user: warning: [2026-12-24T10:00:%02dZ]: [talos] controller failed {"error": "Get \"https://tuf-repo-cdn.sigstore.dev/root.json\": tls: failed to verify certificate: x509: certificate signed by unknown authority"}`, second)
}

func TestARefusalIsRepeatedOnlyWithANewLineAndSaidOnce(t *testing.T) {
	t.Parallel()
	seen := &refusals{last: map[string]string{}, said: map[string]bool{}}
	for i, look := range []struct {
		lines []string
		want  bool
	}{
		{[]string{"[talos] booted"}, false},
		{[]string{refusedAt(1)}, false},
		{[]string{refusedAt(1), "[talos] trusted root fetched"}, false},
		{[]string{refusedAt(1), refusedAt(2)}, true},
		{[]string{refusedAt(3)}, false},
	} {
		if r, got := seen.repeated("10.0.0.11", look.lines); got != look.want || got && r.host != "tuf-repo-cdn.sigstore.dev" {
			t.Errorf("look %d: %+v %v, want %v", i, r, got, look.want)
		}
	}
	if _, got := seen.repeated("10.0.0.12", []string{refusedAt(4)}); got {
		t.Error("a node's first refusal counts as repeated")
	}
}

// The run names the node while the apply still waits, and reads no log once it has ended.
func TestAWaitingApplyNamesTheNodeThatKeepsRefusingACertificate(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	a.certificatePoll = time.Millisecond
	a.SiteChains = fakeChains(map[string][]*x509.Certificate{})
	var looks atomic.Int64
	a.TalosLogs = func(context.Context, []byte, string) (provisioner.TalosLogs, error) {
		return fakeNodeLogs{lines: []string{refusedAt(looks.Add(1))}}, nil
	}
	s := settings("pve1")
	s.ControllerImage = "held"
	writePlan(t, a)
	if err := a.Apply(s, nil, passphrase, ticket(), func(context.Context, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	said := func(line string) bool {
		return strings.Contains(line, "Node 10.0.0.11 refused tuf-repo-cdn.sigstore.dev's certificate")
	}
	eventually(t, "named the node", func() bool { return slices.ContainsFunc(a.Current().Log, said) })
	if j := a.Current(); j.State != "running" {
		t.Errorf("job %s while the apply waits", j.State)
	}
	releaseApply(t, a)
	if j := waitFor(t, a); j.State != StateSucceeded {
		t.Errorf("job %+v", j)
	}
	ended := looks.Load()
	time.Sleep(100 * time.Millisecond)
	if after := looks.Load(); after != ended {
		t.Errorf("%d more looks after the apply", after-ended)
	}
}
