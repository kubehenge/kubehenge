package ui

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

func etcdStatused(t *testing.T, h *etcdHarness, status provisioner.EtcdStatus) {
	t.Helper()
	c := h.cluster()
	raw, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	if c.Annotations == nil {
		c.Annotations = map[string]string{}
	}
	c.Annotations[provisioner.EtcdStatusAnnotation] = string(raw)
	if err := h.kube.Update(t.Context(), c); err != nil {
		t.Fatal(err)
	}
}

func TestDefragEtcdAsksTheController(t *testing.T) {
	t.Parallel()
	h := etcdSnapshotting(t)
	b := h.browser()
	b.signIn("dev@pve")
	expect(t, b.do("POST", "/api/clusters/default/one/etcd-defrag", ""), http.StatusAccepted)
	raw := h.cluster().Annotations[provisioner.EtcdDefragRequestAnnotation]
	var req provisioner.EtcdDefragRequest
	if err := json.Unmarshal([]byte(raw), &req); err != nil || req.By != "dev@pve" {
		t.Errorf("request %q: %v", raw, err)
	}
	viewer := h.browser()
	viewer.signIn("viewer@pve")
	expect(t, viewer.do("POST", "/api/clusters/default/one/etcd-defrag", ""), http.StatusForbidden)
}

func TestClusterShowsItsEtcdSizesAndWarning(t *testing.T) {
	t.Parallel()
	h := etcdSnapshotting(t)
	etcdStatused(t, h, provisioner.EtcdStatus{
		At: time.Now().UTC(), QuotaBytes: 2 << 30,
		Members: []provisioner.EtcdMember{{Name: "etcd-cp-0", Leader: true, DBSize: 3 << 29, DBSizeInUse: 1 << 29}},
	})
	b := h.browser()
	b.signIn("dev@pve")
	rec := b.do("GET", "/api/clusters/default/one", "")
	expect(t, rec, http.StatusOK)
	var v clusterView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.Etcd == nil || v.Etcd.QuotaBytes != 2<<30 || len(v.Etcd.Members) != 1 || v.Etcd.Members[0].DBSizeInUse != 1<<29 || v.Etcd.Members[0].QuotaPercent != 75 ||
		!strings.Contains(v.Etcd.Warning, "etcd member etcd-cp-0 is at 75% of its limit") {
		t.Fatalf("etcd %+v", v.Etcd)
	}
}

func TestClusterWithoutAnEtcdReadShowsNone(t *testing.T) {
	t.Parallel()
	h := etcdSnapshotting(t)
	b := h.browser()
	b.signIn("dev@pve")
	rec := b.do("GET", "/api/clusters/default/one", "")
	var v clusterView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || v.Etcd != nil {
		t.Fatalf("etcd %+v: %v", v.Etcd, err)
	}
}

func TestHealthWarnsOfAFillingEtcdDatabase(t *testing.T) {
	t.Parallel()
	h := etcdSnapshotting(t)
	for _, c := range []struct {
		name   string
		member provisioner.EtcdMember
		warns  string
	}{
		{"small", provisioner.EtcdMember{Name: "cp-0", DBSize: 100 << 20}, ""},
		{"above 60 percent", provisioner.EtcdMember{Name: "cp-0", DBSize: 7 << 29}, "etcd member cp-0 is at 88% of its limit"},
		{"alarm", provisioner.EtcdMember{Name: "cp-0", DBSize: 1 << 30, Alarms: []string{"NOSPACE"}}, "etcd member cp-0 refuses writes"},
	} {
		etcdStatused(t, h, provisioner.EtcdStatus{At: time.Now().UTC(), QuotaBytes: 4 << 30, Members: []provisioner.EtcdMember{c.member}})
		var a attention
		etcdAttention(h.cluster(), &a)
		got := a.sorted()
		if c.warns == "" {
			if len(got) != 0 {
				t.Errorf("%s: %+v", c.name, got)
			}
			continue
		}
		if len(got) != 1 || got[0].Severity != severityWarning || got[0].Section != sectionControlPlane || !strings.Contains(got[0].Message, c.warns) {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
}

func TestEtcdSnapshotsAndVMIDRangeChangeAfterCreation(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"etcdSnapshots", "vmIDRange"} {
		if !changeableVariables[name] || provisioner.VariableFixed(name) {
			t.Errorf("%s cannot change on a cluster", name)
		}
	}
}

func TestEtcdQuotaChangesAfterCreation(t *testing.T) {
	t.Parallel()
	if !changeableVariables[etcdVariable] {
		t.Error("the etcd quota cannot be raised on a cluster")
	}
}

func TestHealthShowsEtcdSnapshotsFailingAfterOneInterval(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 1, 1, 6, 0, 0, 0, time.UTC)
	cluster := func(status metav1.ConditionStatus, vars ...clusterv1.ClusterVariable) *clusterv1.Cluster {
		c := &clusterv1.Cluster{}
		c.Spec.Topology.Variables = vars
		c.Status.Conditions = []metav1.Condition{{
			Type: provisioner.EtcdSnapshotCondition, Status: status, Reason: "Failed", Message: "the volume is offline",
			LastTransitionTime: metav1.NewTime(since),
		}}
		return c
	}
	off := clusterv1.ClusterVariable{Name: "etcdSnapshots", Value: apiextensionsv1.JSON{Raw: []byte(`{"enabled":false}`)}}
	for _, c := range []struct {
		name    string
		cluster *clusterv1.Cluster
		now     time.Time
		shown   bool
	}{
		{"within the interval", cluster(metav1.ConditionFalse), since.Add(11 * time.Hour), false},
		{"after the interval", cluster(metav1.ConditionFalse), since.Add(13 * time.Hour), true},
		{"taken again", cluster(metav1.ConditionTrue), since.Add(13 * time.Hour), false},
		{"switched off", cluster(metav1.ConditionFalse, off), since.Add(13 * time.Hour), false},
		{"no condition yet", &clusterv1.Cluster{}, since.Add(13 * time.Hour), false},
	} {
		var a attention
		etcdSnapshotAttention(c.cluster, c.now, &a)
		got := a.sorted()
		if !c.shown {
			if len(got) != 0 {
				t.Errorf("%s: %+v", c.name, got)
			}
			continue
		}
		if len(got) != 1 || got[0].What != "etcd snapshots failing" || got[0].Message != "the volume is offline" || got[0].Severity != severityWarning || got[0].Section != sectionBackups {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
}
