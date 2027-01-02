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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubehenge/kubehenge/pkg/appliance"
	"github.com/kubehenge/kubehenge/pkg/provisioner"
	"github.com/kubehenge/kubehenge/pkg/pve"
)

const managementHealthTimeout = 10 * time.Second

type managementHealthView struct {
	Answers       bool                         `json:"answers"`
	Error         string                       `json:"error,omitempty"`
	Nodes         []managementNode             `json:"nodes,omitempty"`
	Controllers   []managementController       `json:"controllers,omitempty"`
	Proxmox       *proxmoxReachView            `json:"proxmox,omitempty"`
	Etcd          *etcdMembersView             `json:"etcd,omitempty"`
	Unowned       *provisioner.UnownedVMs      `json:"unowned,omitempty"`
	BackupWarning *appliance.EtcdBackupWarning `json:"backupWarning,omitempty"`
	Backups       *appliance.BackupSummary     `json:"backups,omitempty"`
	SpecsUnstored *unstoredSpecs               `json:"specsUnstored,omitempty"`
	SlowStorage   *slowStorageView             `json:"slowStorage,omitempty"`
	ProxmoxNote   string                       `json:"proxmoxNote,omitempty"`
	Verdict       string                       `json:"verdict"`
	Usage         *usageView                   `json:"usage,omitempty"`
	ApplianceNode string                       `json:"applianceNode,omitempty"`
}

const (
	managementHealthy      = "Healthy"
	managementDegraded     = "Degraded"
	managementDown         = "Down"
	managementNotAnswering = "Not answering"
)

func (v *managementHealthView) verdictOf() string {
	if !v.Answers {
		return managementNotAnswering
	}
	if len(v.Nodes) > 0 && !slices.ContainsFunc(v.Nodes, func(n managementNode) bool { return n.Ready }) {
		return managementDown
	}
	short := slices.ContainsFunc(v.Nodes, func(n managementNode) bool { return !n.Ready }) ||
		slices.ContainsFunc(v.Controllers, managementController.short) ||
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
	Starting  bool   `json:"starting,omitempty"`
}

func (s *Server) managementUsage(ctx context.Context, u user) *usageView {
	vms, err := s.Accounts.VMs(ctx, u.ticket)
	if err != nil {
		s.Log.WarnContext(ctx, "listing the management cluster's VMs", "error", err)
		return nil
	}
	return usageOf(slices.DeleteFunc(vms, func(m pve.Member) bool { return m.Pool != managementPool }))
}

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
	v, err := readManagementHealth(ctx, kube, s.now())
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
		if v.Proxmox != nil && slices.ContainsFunc(v.Proxmox.Tokens, func(t tokenProblemView) bool { return t.Problem == provisioner.TokenCertificate }) {
			v.ApplianceNode = s.applianceNode(ctx, u)
		}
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

type proxmoxReachView struct {
	OK          bool                    `json:"ok"`
	Error       string                  `json:"error,omitempty"`
	Blind       string                  `json:"blind,omitempty"`
	Tokens      []tokenProblemView      `json:"tokens,omitempty"`
	Unreachable []provisioner.NodeFault `json:"unreachable,omitempty"`
	NoQuorum    bool                    `json:"noQuorum,omitempty"`
	Checked     time.Time               `json:"checked"`
}

func (p *proxmoxReachView) short() bool {
	return p != nil && (!p.OK || p.Blind != "" || len(p.Tokens) > 0 || len(p.Unreachable) > 0 || p.NoQuorum)
}

type tokenProblemView struct {
	Name    string `json:"name"`
	Problem string `json:"problem"`
	Title   string `json:"title"`
	Message string `json:"message"`
}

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

func tokenProblems(states []provisioner.TokenState) []tokenProblemView {
	var out []tokenProblemView
	for i := range states {
		if s := &states[i]; !s.OK {
			out = append(out, tokenProblemView{Name: s.Name, Problem: s.Problem, Title: tokenTitle(s.Problem), Message: s.Message()})
		}
	}
	return out
}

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
	if s.upgraderTokenRefused(ctx, false) {
		r.Tokens = append(r.Tokens, *upgraderTokenState())
	}
	return &proxmoxReachView{OK: r.OK, Error: r.Error, Blind: r.Blind, Tokens: tokenProblems(r.Tokens), Unreachable: r.Unreachable, NoQuorum: r.NoQuorum, Checked: r.Checked}
}

func (c managementController) short() bool { return c.Ready < c.Wanted && !c.Starting }

func deploymentStarting(d *appsv1.Deployment, pods []corev1.Pod, now time.Time) bool {
	young := func(t metav1.Time) bool { return now.Sub(t.Time) < startupGrace }
	rolling := young(d.CreationTimestamp)
	for _, c := range d.Status.Conditions {
		switch {
		case c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionFalse:
			return false
		case c.Type == appsv1.DeploymentProgressing && c.Reason != "NewReplicaSetAvailable":
			rolling = rolling || young(c.LastUpdateTime)
		case c.Type == appsv1.DeploymentAvailable && c.Status == corev1.ConditionFalse:
			rolling = rolling || young(c.LastTransitionTime)
		}
	}
	selector, err := metav1.LabelSelectorAsSelector(d.Spec.Selector)
	if err != nil {
		return false
	}
	made, waiting := int32(0), 0
	for i := range pods {
		p := &pods[i]
		over := p.Status.Phase == corev1.PodFailed || p.Status.Phase == corev1.PodSucceeded
		if over || p.Namespace != d.Namespace || !selector.Matches(labels.Set(p.Labels)) || !p.DeletionTimestamp.IsZero() {
			continue
		}
		made++
		restarted := slices.ContainsFunc(slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses),
			func(cs corev1.ContainerStatus) bool { return cs.RestartCount > 0 })
		switch {
		case restarted:
			return false
		case podReady(p):
		case !young(p.CreationTimestamp):
			return false
		default:
			waiting++
		}
	}
	if made < deref(d.Spec.Replicas) {
		return rolling
	}
	return waiting > 0
}

func readManagementHealth(ctx context.Context, kube client.Client, now time.Time) (managementHealthView, error) {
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
		c := managementController{
			Namespace: d.Namespace,
			Name:      d.Name,
			Ready:     d.Status.ReadyReplicas,
			Wanted:    deref(d.Spec.Replicas),
		}
		v.Controllers = append(v.Controllers, c)
	}
	if slices.ContainsFunc(v.Controllers, managementController.short) {
		var pods corev1.PodList
		if err := kube.List(ctx, &pods); err == nil {
			for i := range v.Controllers {
				c := &v.Controllers[i]
				c.Starting = c.short() && deploymentStarting(&deployments.Items[i], pods.Items, now)
			}
		}
	}
	slices.SortFunc(v.Nodes, func(a, b managementNode) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(v.Controllers, func(a, b managementController) int {
		return cmp.Or(cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	})
	return v, nil
}
