package appliance

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

func dialFailure(errno syscall.Errno) error {
	return &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", errno)}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return false }

func TestClassifyDial(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err  error
		want reached
	}{
		"connected":     {nil, reachedUp},
		"refused":       {dialFailure(syscall.ECONNREFUSED), reachedRefused},
		"no route":      {dialFailure(syscall.EHOSTUNREACH), reachedNoRoute},
		"no network":    {dialFailure(syscall.ENETUNREACH), reachedNoRoute},
		"timeout":       {&net.OpError{Op: "dial", Err: timeoutError{}}, reachedTimeout},
		"deadline":      {context.DeadlineExceeded, reachedTimeout},
		"anything else": {errors.New("boom"), reachedOther},
	} {
		if got := classifyDial(c.err); got != c.want {
			t.Errorf("%s: got %d, want %d", name, got, c.want)
		}
	}
}

func TestBlockedLine(t *testing.T) {
	t.Parallel()
	const isolated = "Check the switch or firewall for isolation between VMs."
	for name, c := range map[string]struct {
		how    reached
		arp    neighbour
		status string
		want   []string
		not    []string
	}{
		"up":                     {how: reachedUp, want: nil},
		"refused":                {how: reachedRefused, arp: neighbourSilent, status: "running", want: []string{"10.0.0.11 answers, but port 50000 is closed"}, not: []string{"ARP", isolated, "cannot be reached"}},
		"no route, no ARP, runs": {how: reachedNoRoute, arp: neighbourSilent, status: "running", want: []string{"cannot be reached at all (no route to host", "Nothing answers ARP", "reports its VM running", isolated}},
		"no route, VM unknown":   {how: reachedNoRoute, arp: neighbourSilent, want: []string{"Nothing answers ARP"}, not: []string{"VM running", isolated}},
		"no route, ARP unknown":  {how: reachedNoRoute, status: "running", want: []string{"no route to host"}, not: []string{"ARP", isolated}},
		"no route, ARP answered": {how: reachedNoRoute, arp: neighbourAnswered, status: "running", want: []string{"no route to host"}, not: []string{"ARP", isolated}},
		"timeout":                {how: reachedTimeout, want: []string{"cannot be reached at all (no answer on port 50000 within 3 seconds"}, not: []string{isolated}},
		"other":                  {how: reachedOther, want: []string{"could not connect on port 50000: boom"}, not: []string{isolated}},
	} {
		got := blockedLine("10.0.0.11", c.how, errors.New("boom"), c.arp, c.status)
		if c.want == nil && got != "" {
			t.Errorf("%s: got %q, want none", name, got)
		}
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q lacks %q", name, got, w)
			}
		}
		for _, n := range c.not {
			if strings.Contains(got, n) {
				t.Errorf("%s: %q holds %q", name, got, n)
			}
		}
	}
}

func TestFailedToReachNode(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err  string
		log  []string
		want bool
	}{
		"timeout in the error": {"dial tcp 10.0.0.11:50000: i/o timeout", nil, true},
		"no route in the log":  {"apply failed", []string{"dial tcp 10.0.0.11:50000: connect: no route to host"}, true},
		"refused":              {"dial tcp 10.0.0.11:50000: connect: connection refused", nil, true},
		"a webhook":            {"failed calling webhook: dial tcp 10.1.0.4:9443: no route to host", nil, false},
		"another failure":      {"x509: certificate signed by unknown authority", nil, false},
	} {
		if got := failedToReachNode(errors.New(c.err), c.log); got != c.want {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}

func explained(t *testing.T, a *Appliance, failure string) []string {
	t.Helper()
	s := settings("pve1")
	s.NodeAddresses = []string{"10.0.0.11/24", "10.0.0.12/24", "10.0.0.13/24"}
	j := &Job{}
	a.explainBlockedNetwork(t.Context(), j, s, ticket(), errors.New(failure))
	return j.Log()
}

func TestAFailedRunNamesEachNodeThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	a.dial = func(_ context.Context, _, address string) (net.Conn, error) {
		switch address {
		case "10.0.0.11:50000":
			c, _ := net.Pipe()
			return c, nil
		case "10.0.0.12:50000":
			return nil, dialFailure(syscall.EHOSTUNREACH)
		}
		return nil, dialFailure(syscall.ECONNREFUSED)
	}
	a.neighbours = func(netip.Addr) neighbour { return neighbourSilent }
	a.vmStatus = func(context.Context, *pve.Ticket) map[string]string {
		return map[string]string{"kubehenge-cp-1": "running"}
	}
	lines := explained(t, a, "dial tcp 10.0.0.12:50000: connect: no route to host")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "Node 10.0.0.12: cannot be reached at all") || !strings.Contains(lines[0], "isolation between VMs") ||
		!strings.HasPrefix(lines[1], "Node 10.0.0.13 answers, but port 50000 is closed") {
		t.Errorf("lines %q", lines)
	}
}

func TestABlockedNetworkIsNotExplainedWhenTheFailureIsAnother(t *testing.T) {
	t.Parallel()
	a, _ := newAppliance(t)
	a.dial = func(context.Context, string, string) (net.Conn, error) {
		t.Error("probed")
		return nil, errors.New("no")
	}
	if lines := explained(t, a, "x509: certificate signed by unknown authority"); len(lines) != 0 {
		t.Errorf("lines %q", lines)
	}
}

// TestTheProbeSeesALoopbackListenerAndARefusedPort uses the real dialer on 127.0.0.1.
// Not parallel: a parallel test's listener can take the port between its close and the second dial.
func TestTheProbeSeesALoopbackListenerAndARefusedPort(t *testing.T) { //nolint:paralleltest // see above
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a, _ := newAppliance(t)
	conn, err := a.dialNode(t.Context(), l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	_ = l.Close()
	_, err = a.dialNode(t.Context(), l.Addr().String())
	// Windows words a refusal as its own errno, and the appliance runs on Linux.
	if err == nil || runtime.GOOS == "linux" && classifyDial(err) != reachedRefused {
		t.Errorf("closed port: %v", err)
	}
}
