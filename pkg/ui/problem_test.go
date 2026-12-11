package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/diagnose"
	"github.com/kubehenge/kubehenge/pkg/pve"
	"github.com/kubehenge/kubehenge/pkg/release"
)

func addressedCluster(name string) *clusterv1.Cluster {
	c := cluster("default", name)
	c.Spec.Topology.Variables = append(c.Spec.Topology.Variables,
		clusterv1.ClusterVariable{Name: "controlPlaneEndpoint", Value: apiextensionsv1.JSON{Raw: []byte(`"10.0.0.20"`)}},
		clusterv1.ClusterVariable{Name: "network", Value: apiextensionsv1.JSON{Raw: []byte(`{"bridge":"vmbr0","addresses":["10.0.0.21-10.0.0.23"],"prefix":24,"gateway":"10.0.0.1","dnsServers":["10.0.0.1"]}`)}},
	)
	return c
}

func reportOutcome(t *testing.T, b *browser, path string) diagnose.Outcome {
	t.Helper()
	rec := b.do("POST", path, `{"step":"Waiting for the providers","error":"timed out"}`)
	expect(t, rec, http.StatusOK)
	var out diagnose.Outcome
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// answeringProblem asks for the report of a cluster whose node address 10.0.0.22 answers, as the
// neighbour table says for the MAC given (empty is none), while the cluster's one VM has ownMAC.
func answeringProblem(t *testing.T, neighbour string) diagnose.Outcome {
	t.Helper()
	h := newHarness(t, addressedCluster("one"))
	h.accounts.members = []pve.Member{{VMID: 301, Node: "pve1", Type: "qemu", Name: "one-cp-0"}}
	h.accounts.macs = map[int][]string{301: {"BC:24:11:00:00:01"}}
	h.server.Probe = func(_ context.Context, addrs []netip.Addr) map[netip.Addr]bool {
		out := map[netip.Addr]bool{}
		for _, a := range addrs {
			if a.String() == "10.0.0.22" {
				out[a] = true
			}
		}
		return out
	}
	h.server.Neighbour = func(netip.Addr) string { return neighbour }
	dev := h.browser()
	dev.signIn("dev@pve")
	return reportOutcome(t, dev, "/api/clusters/default/one/problem")
}

// An address that answers with another machine's MAC is named, with its fix, in place of a report.
func TestProblemNamesAnAddressAnotherMachineHolds(t *testing.T) {
	t.Parallel()
	out := answeringProblem(t, "bc:24:11:ff:ff:ff")
	if out.URL != "" || out.Cause == nil || !strings.Contains(out.Cause.What, "10.0.0.22") || out.Cause.Fix == "" {
		t.Fatalf("outcome = %+v", out)
	}
}

// An address that answers with the MAC of one of the cluster's own VMs is a node that booted and did
// not join. It is never named as another machine's.
func TestProblemNamesNoConflictForTheClustersOwnVM(t *testing.T) {
	t.Parallel()
	out := answeringProblem(t, "bc:24:11:00:00:01")
	if out.Cause != nil || out.URL == "" {
		t.Fatalf("outcome = %+v", out)
	}
}

// An address whose MAC is not known, off the appliance's layer 2, names no conflict.
func TestProblemNamesNoConflictWithoutAMAC(t *testing.T) {
	t.Parallel()
	out := answeringProblem(t, "")
	if out.Cause != nil || out.URL == "" {
		t.Fatalf("outcome = %+v", out)
	}
}

// With no known cause the answer is the bug form, with the versions and the failure.
func TestProblemOpensTheBugFormWithoutACause(t *testing.T) {
	t.Parallel()
	h := newHarness(t, addressedCluster("one"))
	h.server.Probe = func(context.Context, []netip.Addr) map[netip.Addr]bool { return nil }
	dev := h.browser()
	dev.signIn("dev@pve")
	out := reportOutcome(t, dev, "/api/clusters/default/one/problem")
	if out.Cause != nil {
		t.Fatalf("cause = %+v", out.Cause)
	}
	u, err := url.Parse(out.URL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("kubehenge") != release.Version || q.Get("proxmox") != "9.0.3" || q.Get("distribution") != "RKE2" || !strings.Contains(q.Get("what"), "timed out") {
		t.Errorf("query = %v", q)
	}
	viewer := h.browser()
	viewer.signIn("viewer@pve")
	expect(t, viewer.do("POST", "/api/clusters/default/one/problem", `{"step":"s","error":"e"}`), http.StatusOK)
	expect(t, dev.do("POST", "/api/clusters/default/nope/problem", `{"step":"s","error":"e"}`), http.StatusNotFound)
}

// A saved-settings finding is the run's cause only when its error holds it. Otherwise it stands
// beside the report.
func TestNamedCauseNeedsTheRunsErrorToHoldIt(t *testing.T) {
	t.Parallel()
	findings := []string{"10.0.0.5 is taken", "storage tank is full"}
	got, named := namedCause(findings, "apply: storage tank is full on pve1")
	if !named || got.What != "storage tank is full" {
		t.Errorf("cause = %+v, named %v", got, named)
	}
	got, named = namedCause(findings, "tofu apply: timed out waiting for the VM")
	if named || got == nil || !strings.Contains(got.What, "10.0.0.5 is taken") {
		t.Errorf("an unrelated failure: cause = %+v, named %v", got, named)
	}
	if got, _ = namedCause(nil, "anything"); got != nil {
		t.Errorf("no findings gave %+v", got)
	}
}
