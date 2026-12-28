package ui

import (
	"cmp"
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"slices"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

// managementHealthTimeout keeps the Administration page from waiting on a management cluster
// that does not answer. Its card then says so.
const managementHealthTimeout = 10 * time.Second

// managementHealthView is how the management cluster itself is doing: its nodes and the
// controllers that run on it, Cluster API's providers and Kubehenge's own among them.
type managementHealthView struct {
	Answers     bool                   `json:"answers"`
	Error       string                 `json:"error,omitempty"`
	Nodes       []managementNode       `json:"nodes,omitempty"`
	Controllers []managementController `json:"controllers,omitempty"`
	// Proxmox tells whether the controller reaches the Proxmox VE API from inside the cluster.
	Proxmox *proxmoxReachView `json:"proxmox,omitempty"`
	// Etcd is how many of the control-plane nodes' etcd members are healthy.
	Etcd *etcdMembersView `json:"etcd,omitempty"`
	// Unowned are the VMs in Kubehenge's pools that no Cluster owns. They are never deleted
	// automatically.
	Unowned *provisioner.UnownedVMs `json:"unowned,omitempty"`
	// BackupWarning stands while the management cluster's etcd is not backed up.
	BackupWarning *appliance.EtcdBackupWarning `json:"backupWarning,omitempty"`
	// Backups is where the management backups are, when the last ran, and why one failed.
	Backups *appliance.BackupSummary `json:"backups,omitempty"`
	// SpecsUnstored are the clusters whose specs could not be stored in the backup target.
	SpecsUnstored *unstoredSpecs `json:"specsUnstored,omitempty"`
	// SlowStorage stands while etcd's requests on the management cluster are often slower than a second.
	SlowStorage *slowStorageView `json:"slowStorage,omitempty"`
	// ProxmoxNote is information, never a fault: the saved Proxmox VE CA is the API's own certificate, so
	// a renewal breaks the connection.
	ProxmoxNote string `json:"proxmoxNote,omitempty"`
	// Verdict is the one word for the whole: Healthy, Degraded, Down or Not answering. The interface
	// and the CLI both show it, so they never disagree.
	Verdict string `json:"verdict"`
	// Usage is what the management cluster's VMs use, as the signed-in user sees them.
	Usage *usageView `json:"usage,omitempty"`
}

// Management cluster verdicts.
const (
	managementHealthy      = "Healthy"
	managementDegraded     = "Degraded"
	managementDown         = "Down"
	managementNotAnswering = "Not answering"
)

// verdictOf is the management cluster's overall health. Anything short, a node, a controller, the
// Proxmox VE link, an etcd member or the backups, is Degraded.
func (v *managementHealthView) verdictOf() string {
	if !v.Answers {
		return managementNotAnswering
	}
	if len(v.Nodes) > 0 && !slices.ContainsFunc(v.Nodes, func(n managementNode) bool { return n.Ready }) {
		return managementDown
	}
	short := slices.ContainsFunc(v.Nodes, func(n managementNode) bool { return !n.Ready }) ||
		slices.ContainsFunc(v.Controllers, func(c managementController) bool { return c.Ready < c.Wanted }) ||
		v.Proxmox.short() ||
		(v.Etcd != nil && v.Etcd.Healthy < v.Etcd.Members) ||
		(v.Backups != nil && v.Backups.Error != "") ||
		v.SpecsUnstored != nil ||
		v.SlowStorage != nil
	if short {
		return managementDegraded
	}
	return managementHealthy
}

type etcdMembersView struct {
	Healthy int `json:"healthy"`
	Members int `json:"members"`
}

type managementNode struct {
	Name    string `json:"name"`
	Ready   bool   `json:"ready"`
	Message string `json:"message,omitempty"`
	Kubelet string `json:"kubelet,omitempty"`
	OS      string `json:"os,omitempty"`
}

type managementController struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Ready     int32  `json:"ready"`
	Wanted    int32  `json:"wanted"`
}

// managementUsage is what the management cluster's VMs use, or nil where Proxmox VE does not tell.
func (s *Server) managementUsage(ctx context.Context, u user) *usageView {
	vms, err := s.Accounts.VMs(ctx, u.ticket)
	if err != nil {
		s.Log.WarnContext(ctx, "listing the management cluster's VMs", "error", err)
		return nil
	}
	return usageOf(slices.DeleteFunc(vms, func(m pve.Member) bool { return m.Pool != managementPool }))
}

// managementHealth answers those who may set Kubehenge up, also while the management cluster is
// down: that is when the Administration page is needed most.
func (s *Server) managementHealth(w http.ResponseWriter, r *http.Request, u user) {
	if !s.require(w, r, u, "/", setupPrivileges...) {
		return
	}
	kube := s.currentKube()
	if kube == nil {
		writeError(w, http.StatusServiceUnavailable, "the management cluster is not set up yet")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), managementHealthTimeout)
	defer cancel()
	v, err := readManagementHealth(ctx, kube)
	if err != nil {
		s.Log.Warn("reading the management cluster's health", "error", err)
		v = managementHealthView{Error: err.Error()}
	}
	if v.Answers {
		v.Proxmox = s.proxmoxReach(ctx, kube)
		v.Etcd = s.managementMembers(ctx, kube)
		v.Unowned = s.unownedVMs(ctx, kube)
		v.SlowStorage = s.slowStorage(ctx)
		v.Usage = s.managementUsage(ctx, u)
	}
	if s.Appliance != nil {
		v.ProxmoxNote = pinnedLeafNote(s.Appliance.ProxmoxCA)
		st := s.Appliance.EtcdBackups()
		v.BackupWarning = st.Warning
		v.SpecsUnstored = s.specFailures.shown()
		if sum := st.Summary(); len(sum.Where) > 0 {
			v.Backups = sum
		}
	}
	v.Verdict = v.verdictOf()
	writeJSON(w, http.StatusOK, v)
}

// pinnedLeafNote is the note for a saved CA whose first certificate is not a CA, so the connection
// trusts the one certificate the API served. It is empty for a CA, which survives a renewal.
func pinnedLeafNote(caPEM string) string {
	block, _ := pem.Decode([]byte(caPEM))
	if block == nil {
		return ""
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil || cert.IsCA {
		return ""
	}
	return "Proxmox VE certificate pinned: renewal breaks the connection. Run install.sh --upgrade --proxmox-ca."
}

// managementMembers counts the management cluster's healthy etcd members. It is nil where they
// cannot be read, so the card shows nothing rather than a wrong figure.
func (s *Server) managementMembers(ctx context.Context, kube client.Client) *etcdMembersView {
	set, err := provisioner.ManagementEtcd(ctx, kube, nil)
	if err != nil {
		s.Log.WarnContext(ctx, "reading the management cluster's etcd members", "error", err)
		return nil
	}
	if len(set.Members) == 0 {
		return nil
	}
	return &etcdMembersView{Healthy: set.Healthy(), Members: len(set.Members)}
}

// proxmoxReachView is whether the controller reaches the Proxmox VE API from inside the management
// cluster, as of its last ask.
type proxmoxReachView struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	// Blind is the privilege the controller's token lacks to see hosts in maintenance.
	Blind string `json:"blind,omitempty"`
	// Tokens are the tokens that fail their test, each with what is wrong. Working ones are not listed.
	Tokens []tokenProblemView `json:"tokens,omitempty"`
	// Unreachable are the nodes that are online in the cluster and do not answer calls forwarded to
	// them, each with Proxmox VE's reason.
	Unreachable []provisioner.NodeFault `json:"unreachable,omitempty"`
	// NoQuorum is set while the node the controller talks to is in a cluster without quorum.
	NoQuorum bool      `json:"noQuorum,omitempty"`
	Checked  time.Time `json:"checked"`
}

// short says whether the management cluster's view of Proxmox VE is missing anything.
func (p *proxmoxReachView) short() bool {
	return p != nil && (!p.OK || p.Blind != "" || len(p.Tokens) > 0 || len(p.Unreachable) > 0 || p.NoQuorum)
}

// tokenProblemView is a Proxmox VE token that is refused, cannot verify the API or lacks privileges.
type tokenProblemView struct {
	Name string `json:"name"`
	// Problem is Refused, Certificate, Unreachable or Privileges.
	Problem string `json:"problem"`
	Title   string `json:"title"`
	// Message says what is wrong. Each missing privilege is named with its path.
	Message string `json:"message"`
}

// tokenTitle names a failing token's cause, the same on a cluster's health and the management cluster's.
func tokenTitle(problem string) string {
	switch problem {
	case provisioner.TokenCertificate:
		return "Proxmox VE certificate not trusted"
	case provisioner.TokenPrivileges:
		return "Proxmox VE privileges missing"
	case provisioner.TokenUnreachable:
		return "Proxmox VE not answering"
	default:
		return "Proxmox VE token refused"
	}
}

// tokenProblems lists the tokens that failed their last test.
func tokenProblems(states []provisioner.TokenState) []tokenProblemView {
	var out []tokenProblemView
	for i := range states {
		if s := &states[i]; !s.OK {
			out = append(out, tokenProblemView{Name: s.Name, Problem: s.Problem, Title: tokenTitle(s.Problem), Message: s.Message()})
		}
	}
	return out
}

// proxmoxReach reads the controller's record of its last ask. It is nil where there is none yet, as
// right after an apply, or where it cannot be read.
func (s *Server) proxmoxReach(ctx context.Context, kube client.Client) *proxmoxReachView {
	cm := &corev1.ConfigMap{}
	err := kube.Get(ctx, client.ObjectKey{Namespace: s.ClassNamespace, Name: provisioner.ProxmoxReachName}, cm)
	if err != nil {
		if !apierrors.IsNotFound(err) {
			s.Log.WarnContext(ctx, "reading whether the controller reaches Proxmox VE", "error", err)
		}
		return nil
	}
	r, err := provisioner.ParseReachability(cm)
	if err != nil {
		s.Log.WarnContext(ctx, "reading whether the controller reaches Proxmox VE", "error", err)
		return nil
	}
	// The appliance holds the upgrader's token, so the controller cannot test it.
	if s.upgraderTokenRefused(ctx, false) {
		r.Tokens = append(r.Tokens, *upgraderTokenState())
	}
	return &proxmoxReachView{OK: r.OK, Error: r.Error, Blind: r.Blind, Tokens: tokenProblems(r.Tokens), Unreachable: r.Unreachable, NoQuorum: r.NoQuorum, Checked: r.Checked}
}

func readManagementHealth(ctx context.Context, kube client.Client) (managementHealthView, error) {
	var nodes corev1.NodeList
	if err := kube.List(ctx, &nodes); err != nil {
		return managementHealthView{}, fmt.Errorf("listing the nodes: %w", err)
	}
	var deployments appsv1.DeploymentList
	if err := kube.List(ctx, &deployments); err != nil {
		return managementHealthView{}, fmt.Errorf("listing the deployments: %w", err)
	}
	v := managementHealthView{Answers: true}
	for i := range nodes.Items {
		n := &nodes.Items[i]
		mn := managementNode{Name: n.Name, Kubelet: n.Status.NodeInfo.KubeletVersion, OS: n.Status.NodeInfo.OSImage}
		for _, c := range n.Status.Conditions {
			if c.Type == corev1.NodeReady {
				mn.Ready = c.Status == corev1.ConditionTrue
				if !mn.Ready {
					mn.Message = cmp.Or(c.Message, c.Reason)
				}
			}
		}
		v.Nodes = append(v.Nodes, mn)
	}
	for i := range deployments.Items {
		d := &deployments.Items[i]
		v.Controllers = append(v.Controllers, managementController{
			Namespace: d.Namespace,
			Name:      d.Name,
			Ready:     d.Status.ReadyReplicas,
			Wanted:    deref(d.Spec.Replicas),
		})
	}
	slices.SortFunc(v.Nodes, func(a, b managementNode) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(v.Controllers, func(a, b managementController) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	})
	return v, nil
}
