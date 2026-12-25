package ui

import (
	"testing"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/pve"
)

// machineHealthCheckOf is a cluster's one health check, so that the page does not warn of none.
func machineHealthCheckOf(c *clusterv1.Cluster) *clusterv1.MachineHealthCheck {
	return &clusterv1.MachineHealthCheck{
		Namespace: c.Namespace, Name: c.Name + "-md-0", Labels: map[string]string{clusterv1.ClusterNameLabel: c.Name},
		Status: clusterv1.MachineHealthCheckStatus{ExpectedMachines: new(int32(1)), CurrentHealthy: new(int32(1))},
	}
}

func TestEveryListedRowCountsInTheVerdict(t *testing.T) {
	t.Parallel()
	pod := attentionView{Severity: severityError, Section: sectionPods, What: "Pod web/api: CrashLoopBackOff"}
	node := attentionView{Severity: severityError, Section: sectionNodes, What: "Worker a not ready"}
	c := &clusterv1.Cluster{}
	if got := verdict(c, false, []attentionView{pod}); got != verdictDegraded {
		t.Errorf("a crash-looping pod: verdict %s, want %s", got, verdictDegraded)
	}
	if got := verdict(c, false, []attentionView{pod, node}); got != verdictDegraded {
		t.Errorf("a crash-looping pod and a node down: verdict %s, want %s", got, verdictDegraded)
	}
}

func TestNoMachineHealthChecksIsAWarning(t *testing.T) {
	t.Parallel()
	c := cluster("default", "one")
	var a attention
	healthChecksSection(c, &managementRead{}, &a)
	if len(a) != 1 || a[0].Severity != severityWarning || a[0].What != "No machine health checks" {
		t.Errorf("without checks: %+v, want the warning", a)
	}
	a = nil
	healthChecksSection(c, &managementRead{checks: []clusterv1.MachineHealthCheck{*machineHealthCheckOf(c)}}, &a)
	if len(a) != 0 {
		t.Errorf("with a check: %+v, want nothing", a)
	}
}

func TestACrowdedControlPlaneNodeIsAWarning(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		replicas int32
		hosts    []string
		want     string
	}{
		{"all on one node", 3, []string{"pve1", "pve1", "pve1"}, "Proxmox VE node pve1 runs 3 of 3 control-plane machines"},
		{"most on one node", 3, []string{"pve1", "pve1", "pve2"}, "Proxmox VE node pve1 runs 2 of 3 control-plane machines"},
		{"half on one node", 4, []string{"pve1", "pve1", "pve2", "pve2"}, ""},
		{"spread", 3, []string{"pve1", "pve2", "pve3"}, ""},
		{"one machine", 1, []string{"pve1"}, ""},
		{"a roll of one", 1, []string{"pve1", "pve1"}, ""},
		{"a roll of three", 3, []string{"pve1", "pve1", "pve2", "pve3"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			v := healthView{Verdict: verdictHealthy}
			h.accounts.members = nil
			for i, host := range tc.hosts {
				name := "cp-" + string(rune('a'+i))
				h.accounts.members = append(h.accounts.members, pve.Member{VMID: 100 + i, Node: host, Type: "qemu", Name: name})
				v.Nodes.Items = append(v.Nodes.Items, nodeView{Role: controlPlaneRole, vmName: name})
			}
			c := cluster("default", "one")
			c.Spec.Topology.ControlPlane.Replicas = &tc.replicas
			h.server.addCrowding(t.Context(), user{ticket: &pve.Ticket{}}, c, "/pool/one", &v)
			if tc.want == "" {
				if len(v.Attention) != 0 || v.Verdict != verdictHealthy {
					t.Errorf("%+v, verdict %s, want none", v.Attention, v.Verdict)
				}
				return
			}
			if len(v.Attention) != 1 || v.Attention[0].What != tc.want || v.Attention[0].Severity != severityWarning || v.Verdict != verdictDegraded {
				t.Errorf("%+v, verdict %s, want the warning %q", v.Attention, v.Verdict, tc.want)
			}
		})
	}
}

// An alert is listed by its name even where the pod it names has a row of its own.
func TestAlertAboutAListedPodIsListedByName(t *testing.T) {
	t.Parallel()
	wl := &workloadRead{alerts: []alertmanagerAlert{{
		Labels:      map[string]string{"alertname": "KubePodCrashLooping", "severity": "warning"},
		Annotations: map[string]string{"summary": "Pod billing/invoice-worker-x7 is crash looping."},
	}}}
	a := attention{{What: "Pod invoice-worker-x7: CrashLoopBackOff", Pod: &podRef{Namespace: "billing", Name: "invoice-worker-x7"}}}
	alertsSection(wl, &a)
	if len(a) != 2 || a[1].What != "Pod crash looping" {
		t.Errorf("needing attention %+v", a)
	}
}
