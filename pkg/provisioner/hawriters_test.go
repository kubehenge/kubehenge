package provisioner

import (
	"strings"
	"testing"

	"k8s.io/client-go/tools/events"
)

func TestHALeavesAForeignResourceAlone(t *testing.T) {
	t.Parallel()
	f := newHAFixture(t, shared(), "pve1", "pve2", "pve3")
	recorder := events.NewFakeRecorder(10)
	f.r.Events = recorder
	f.pve.mu.Lock()
	f.pve.resources["vm:101"] = "an admin's"
	f.pve.mu.Unlock()
	f.reconcile()
	if got := f.pve.haResources()["vm:101"]; got != "an admin's" {
		t.Errorf("the foreign resource is now %q", got)
	}
	if got := f.pve.rule(haRuleID(webPool, apartRule)); len(got) != 2 || got[0] == "vm:101" {
		t.Errorf("the rule keeping VMs apart names %v, not only the cluster's own", got)
	}
	select {
	case e := <-recorder.Events:
		if !strings.Contains(e, "Warning") || !strings.Contains(e, "VM 101") || !strings.Contains(e, "outside Kubehenge") {
			t.Errorf("event %q", e)
		}
	default:
		t.Error("no event names the foreign resource")
	}
	f.remove("web-cp-0")
	f.reconcile()
	if _, ok := f.pve.haResources()["vm:101"]; !ok {
		t.Error("the foreign resource was removed")
	}
}

func TestHAKeepsAnExistingNodeRuleWhenNoNodeIsUsable(t *testing.T) {
	t.Parallel()
	c := cluster(variableOf("storage", `"ceph"`), variableOf("allowedNodes", `["pve1","pve2"]`))
	f := newHAFixture(t, c, "pve1", "pve2", "pve3")
	f.reconcile()
	nodes := haRuleID(webPool, nodesRule)
	f.pve.mu.Lock()
	f.pve.nodes = []string{"pve3"}
	f.pve.mu.Unlock()
	f.reconcile()
	f.pve.mu.Lock()
	kept := f.pve.rules[nodes]
	f.pve.mu.Unlock()
	if kept == nil || len(kept.Nodes) != 2 {
		t.Errorf("the node rule is %+v, want it kept on pve1 and pve2", kept)
	}
	if cond := f.pending(); cond == nil || cond.Reason != haNoUsableNode {
		t.Errorf("condition %+v, want %s", cond, haNoUsableNode)
	}
}

func TestHAWritesNoNodeRuleWhenNoNodeIsUsable(t *testing.T) {
	t.Parallel()
	c := cluster(variableOf("storage", `"ceph"`), variableOf("allowedNodes", `["pve9"]`))
	f := newHAFixture(t, c, "pve1", "pve2", "pve3")
	res := f.reconcile()
	if cond := f.pending(); cond == nil || cond.Status != "True" || cond.Reason != haNoUsableNode {
		t.Errorf("condition %+v, want HARulesPending true with %s", cond, haNoUsableNode)
	}
	if f.pve.rule(haRuleID(webPool, nodesRule)) != nil {
		t.Error("a node rule was written")
	}
	if res.RequeueAfter != haRulesRetry {
		t.Errorf("requeue after %v, want %v", res.RequeueAfter, haRulesRetry)
	}
}
