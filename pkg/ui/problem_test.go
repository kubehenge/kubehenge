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

// A node address another machine holds is named, with its fix, in place of a report.
func TestProblemNamesAnAddressAnotherMachineHolds(t *testing.T) {
	t.Parallel()
	h := newHarness(t, addressedCluster("one"))
	h.server.Probe = func(_ context.Context, addrs []netip.Addr) map[netip.Addr]bool {
		out := map[netip.Addr]bool{}
		for _, a := range addrs {
			if a.String() == "10.0.0.22" {
				out[a] = true
			}
		}
		return out
	}
	dev := h.browser()
	dev.signIn("dev@pve")
	out := reportOutcome(t, dev, "/api/clusters/default/one/problem")
	if out.URL != "" || out.Cause == nil || !strings.Contains(out.Cause.What, "10.0.0.22") || out.Cause.Fix == "" {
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
