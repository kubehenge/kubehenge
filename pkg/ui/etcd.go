package ui

import (
	"encoding/json"
	"net/http"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

const etcdVariable = "etcd"

type etcdView struct {
	Read       time.Time                `json:"read"`
	QuotaBytes int64                    `json:"quotaBytes"`
	Members    []provisioner.EtcdMember `json:"members"`
	Error      string                   `json:"error,omitempty"`
	Warning    string                   `json:"warning,omitempty"`
	Defrag     *provisioner.EtcdDefrag  `json:"defrag,omitempty"`
	Requested  bool                     `json:"requested,omitempty"`
}

func etcdStatusView(c *clusterv1.Cluster) *etcdView {
	status, ok := provisioner.LastEtcdStatus(c)
	if !ok {
		return nil
	}
	v := &etcdView{
		Read: status.At, QuotaBytes: status.QuotaBytes, Members: status.Members, Error: status.Error, Warning: status.Warning(),
	}
	if v.Members == nil {
		v.Members = []provisioner.EtcdMember{}
	}
	for i := range v.Members {
		v.Members[i].QuotaPercent = status.Percent(&v.Members[i])
	}
	_, v.Requested = c.Annotations[provisioner.EtcdDefragRequestAnnotation]
	var last provisioner.EtcdDefrag
	if raw, ok := c.Annotations[provisioner.EtcdDefragAnnotation]; ok && json.Unmarshal([]byte(raw), &last) == nil {
		v.Defrag = &last
	}
	return v
}

func etcdAttention(c *clusterv1.Cluster, a *attention) {
	status, ok := provisioner.LastEtcdStatus(c)
	if !ok {
		return
	}
	if w := status.Warning(); w != "" {
		a.add(severityWarning, sectionControlPlane, "etcd database filling", w, status.At)
	}
}

func etcdSnapshotAttention(c *clusterv1.Cluster, now time.Time, a *attention) {
	settings, err := provisioner.EtcdSnapshotsOf(c)
	cond := meta.FindStatusCondition(c.Status.Conditions, provisioner.EtcdSnapshotCondition)
	if err != nil || !settings.Enabled || cond == nil || cond.Status != metav1.ConditionFalse {
		return
	}
	interval, err := provisioner.EtcdSnapshotInterval(&settings, cond.LastTransitionTime.Time)
	if err != nil || now.Sub(cond.LastTransitionTime.Time) <= interval {
		return
	}
	a.add(severityWarning, sectionVolumes, "etcd snapshots failing", cond.Message, cond.LastTransitionTime.Time)
}

func defragRefusal(c *clusterv1.Cluster) string {
	if provisioner.RestoreInProgress(c) {
		return "an etcd restore is running"
	}
	return ""
}

func (s *Server) defragEtcd(w http.ResponseWriter, r *http.Request, u user) {
	c, ok := s.liveCluster(w, r, u, privChange)
	if !ok {
		return
	}
	req := provisioner.EtcdDefragRequest{By: u.ticket.Username, At: time.Now().UTC()}
	if !s.annotate(w, r, u, c, provisioner.EtcdDefragRequestAnnotation, req, defragRefusal) {
		return
	}
	s.Log.InfoContext(r.Context(), "asked for an etcd defragmentation", "user", u.ticket.Username, "cluster", c.Namespace+"/"+c.Name)
	writeJSON(w, http.StatusAccepted, req)
}
