package provisioner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	runtimehooksv1 "sigs.k8s.io/cluster-api/api/runtime/hooks/v1alpha1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Announcer has Cluster API rediscover the Runtime Extension's hooks once this controller serves
// them: Cluster API asks an extension which hooks it serves only when its ExtensionConfig changes,
// so hooks a newer controller adds would go unasked until then.
type Announcer struct {
	Client client.Client
	// ExtensionConfig names the extension's ExtensionConfig.
	ExtensionConfig string
	// Serving reports whether the extension server is up.
	Serving func() error
	// Version tells this controller apart from earlier ones, such as its pod's name.
	Version string
}

// NeedLeaderElection implements manager.LeaderElectionRunnable.
func (*Announcer) NeedLeaderElection() bool { return false }

// Start implements manager.Runnable.
func (a *Announcer) Start(ctx context.Context) error {
	for a.Serving() != nil {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
	ec := &unstructured.Unstructured{}
	ec.SetAPIVersion("runtime.cluster.x-k8s.io/v1beta2")
	ec.SetKind("ExtensionConfig")
	ec.SetName(a.ExtensionConfig)
	patch := fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}}}`, "kubehenge.dev/served-by", a.Version)
	for {
		err := a.Client.Patch(ctx, ec, client.RawPatch(types.MergePatchType, []byte(patch)))
		if err == nil {
			return nil
		}
		ctrl.LoggerFrom(ctx).Error(err, "announcing the extension's hooks")
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(waitInterval):
		}
	}
}

// Hooks are Cluster API lifecycle hooks, served as a Runtime Extension.
type Hooks struct {
	// Reader should read past any cache: the hook must see the Secret the moment it is written.
	Reader client.Reader
	// Classes reads ClusterClasses for the admission webhooks from the controller's cache, so that
	// they make no request to the API server that is waiting for their answer. Empty, they use Reader.
	Classes        client.Reader
	ClassNamespace string
	// CredentialNamespace is the interface's, which holds the targets' keys.
	CredentialNamespace string
	Registrar           *Registrar
	// RancherKubernetes is what the Rancher release Kubehenge installs runs on.
	RancherKubernetes KubernetesMinors
	// Nodes is asked which Proxmox VE nodes are online for a cluster the Placer has not marked yet.
	Nodes Nodes
	// Sites is asked where the storages and templates can be used: a cluster whose storage or
	// templates reach none of its nodes is refused. Nil judges by the nodes alone.
	Sites SiteSource
	// AdmissionBudget bounds admission's reads of Proxmox VE. Zero means 2 s.
	AdmissionBudget time.Duration
	// Bridges is asked for a bridge's MTU, which the validator holds a cluster's interface MTU to.
	// Nil, no bridge is looked at.
	Bridges BridgeMTUs
	// SecurityGroups lists Proxmox VE's security groups, which the validator holds a cluster's
	// firewall to. Nil, no group is looked up.
	SecurityGroups SecurityGroups
	// APIReach reads who the Proxmox VE firewalls let in on the API port, and Management names the
	// addresses of the appliance and the management cluster's nodes. Together they have the validator
	// refuse security groups that would cut those off. Either nil, no such check is made.
	APIReach   APIReach
	Management ManagementAddresses
	// ManagementAPI is the management cluster's API as workload clusters reach it. Empty, an
	// autoscaler cannot run on a cluster's own control planes.
	ManagementAPI string
	// Endpoint is the Proxmox VE API address, which says which of the addresses reach it.
	Endpoint string
	// Egress is the management side's proxy, which the nodes of clusters that set none go through.
	Egress Egress
	// Releases has RKE2 and k3s nodes install their release from files checked against its pins,
	// and the validator refuses a release that has none and cannot be read.
	Releases *ReleaseChecksums
	// Client moves a cluster's node image time before an upgrade.
	Client client.Client
	// Soak is how long a template build waits before clusters are offered it.
	Soak time.Duration
	Now  func() time.Time
	// SysAuditGroup is the Proxmox VE group holding Sys.Audit on /; empty when no cluster may join it.
	SysAuditGroup string
	// VolumeSnapshots is what lets a cluster's CSI plugin take volume snapshots.
	VolumeSnapshots VolumeSnapshots
	// SiteCA is the site CA a new cluster is given. Nil, a new cluster gets none.
	SiteCA func() string
	// PodSecurityExempt are the namespaces Pod Security Admission leaves alone.
	PodSecurityExempt PodSecurityExempt
}

// BeforeClusterUpgrade holds Rancher's cluster at the Kubernetes versions Rancher runs on, holds
// any cluster while one of its nodes moves to another Talos release, and has
// every upgrade clone its machines from the newest template builds offered: the upgrade replaces
// every machine anyway, and a refresh after it would replace them all again. What holds the
// upgrade is set on the Cluster as its UpgradeHeld condition, for the interface and kubectl alike.
func (h *Hooks) BeforeClusterUpgrade(ctx context.Context, req *runtimehooksv1.BeforeClusterUpgradeRequest, resp *runtimehooksv1.BeforeClusterUpgradeResponse) {
	resp.Status = runtimehooksv1.ResponseStatusSuccess
	if !Owns(&req.Cluster, h.ClassNamespace) {
		return
	}
	cluster, err := h.storedCluster(ctx, &req.Cluster)
	if err != nil {
		resp.RetryAfterSeconds = 10
		resp.Message = err.Error()
		return
	}
	if !Owns(cluster, h.ClassNamespace) {
		return
	}
	// Cluster API asks with the version the Cluster names. One it does not name is a request
	// from someone else, or from before the version changed again, and moves nothing.
	if cluster.Spec.Topology.Version != req.ToKubernetesVersion {
		resp.RetryAfterSeconds = 10
		resp.Message = fmt.Sprintf("the cluster is at %s, not %s", cluster.Spec.Topology.Version, req.ToKubernetesVersion)
		return
	}
	// Held rather than failed: a later Kubehenge release with a newer Rancher lets it through, and
	// a node rebooting into another Talos release would leave the rollout one machine short.
	hold, held, err := h.upgradeHolds().hold(ctx, cluster, cluster.Spec.Topology.Version)
	if err != nil {
		resp.RetryAfterSeconds = rancherHoldRetry
		resp.Message = err.Error()
		return
	}
	if held {
		h.markUpgradeHeld(ctx, cluster, &hold)
		resp.RetryAfterSeconds = upgradeHoldRetry[hold.Reason]
		resp.Message = hold.Message
		return
	}
	h.markUpgradeHeld(ctx, cluster, nil)
	moved, err := h.newestNodeImages(ctx, cluster, cluster.Spec.Topology.Version)
	switch {
	case err != nil:
		resp.RetryAfterSeconds = 10
		resp.Message = "taking the newest node images: " + err.Error()
	case moved:
		// Held for a moment, so that the rollout starts from the templates of the new time rather
		// than rotating them again once it is under way.
		resp.RetryAfterSeconds = 5
		resp.Message = "taking the newest node images"
	}
}

// BeforeClusterDelete removes the cluster from Rancher while its VMs still run, so that Rancher can
// clean up inside it. For Rancher's own cluster, it removes every cluster registered with it first. It acts
// only on a Cluster the API holds as being deleted, so that no request can deregister a cluster
// that stays.
func (h *Hooks) BeforeClusterDelete(ctx context.Context, req *runtimehooksv1.BeforeClusterDeleteRequest, resp *runtimehooksv1.BeforeClusterDeleteResponse) {
	resp.Status = runtimehooksv1.ResponseStatusSuccess
	// An abandoned deletion waits for Rancher no longer, and leaves the registration behind.
	if !Owns(&req.Cluster, h.ClassNamespace) || h.Registrar == nil || Abandoned(&req.Cluster) {
		return
	}
	cluster, err := h.storedCluster(ctx, &req.Cluster)
	switch {
	case apierrors.IsNotFound(err):
		return
	case err != nil:
		resp.RetryAfterSeconds = 10
		resp.Message = err.Error()
		return
	case cluster.DeletionTimestamp.IsZero() || !Owns(cluster, h.ClassNamespace):
		return
	}
	done, err := h.Registrar.BeforeDelete(ctx, cluster)
	switch {
	case err != nil:
		ctrl.LoggerFrom(ctx).Error(err, "removing the cluster from Rancher", "cluster", client.ObjectKeyFromObject(cluster))
		resp.RetryAfterSeconds = 10
		resp.Message = "removing the cluster from Rancher: " + err.Error()
	case !done:
		resp.RetryAfterSeconds = 10
		resp.Message = "removing the cluster from Rancher"
	}
}

// BeforeClusterCreate holds a new cluster back until the Reconciler has created its Proxmox VE
// objects, because capmox would otherwise clone its first VMs into a pool that does not exist yet. It
// refuses a cluster on a node OS Kubehenge builds no templates of, or one no Proxmox VE node it may
// use has the CPU for, one whose machines would clone from a template on a node that is down, a cluster whose pod or service range overlaps its nodes' network, load-balancer
// addresses that clash with that network or another cluster's, logs without monitoring, backups
// Velero cannot take, volume
// snapshots where they cannot be taken, and Sys.Audit on / where no cluster may hold it.
func (h *Hooks) BeforeClusterCreate(ctx context.Context, req *runtimehooksv1.BeforeClusterCreateRequest, resp *runtimehooksv1.BeforeClusterCreateResponse) {
	resp.Status = runtimehooksv1.ResponseStatusSuccess
	if !Owns(&req.Cluster, h.ClassNamespace) {
		return
	}
	cluster, err := h.storedCluster(ctx, &req.Cluster)
	if err != nil {
		resp.Status, resp.Message = runtimehooksv1.ResponseStatusFailure, err.Error()
		return
	}
	if !Owns(cluster, h.ClassNamespace) {
		return
	}
	class := &clusterv1.ClusterClass{}
	if err = h.Reader.Get(ctx, client.ObjectKey{Namespace: h.ClassNamespace, Name: cluster.Spec.Topology.ClassRef.Name}, class); err != nil {
		resp.Status, resp.Message = runtimehooksv1.ResponseStatusFailure, err.Error()
		return
	}
	if err = h.refusal(ctx, cluster, class); err != nil {
		resp.Status, resp.Message = runtimehooksv1.ResponseStatusFailure, err.Error()
		return
	}
	if errs := validateAutoscaling(nil, cluster, h.ManagementAPI); len(errs) > 0 {
		resp.Status, resp.Message = runtimehooksv1.ResponseStatusFailure, errs.ToAggregate().Error()
		return
	}
	if err = checkNodeAddresses(nil, cluster); err != nil {
		resp.Status, resp.Message = runtimehooksv1.ResponseStatusFailure, err.Error()
		return
	}
	if err = checkEtcdSnapshots(nil, cluster, class); err != nil {
		resp.Status, resp.Message = runtimehooksv1.ResponseStatusFailure, err.Error()
		return
	}
	if isTalos(cluster) {
		var waiting string
		var retry int32
		waiting, retry, err = h.talosImageReady(ctx, cluster, class)
		if err != nil {
			resp.Status, resp.Message = runtimehooksv1.ResponseStatusFailure, err.Error()
			return
		}
		if waiting != "" {
			resp.RetryAfterSeconds = retry
			resp.Message = waiting
			return
		}
	}
	s := &corev1.Secret{}
	err = h.Reader.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: credentialsSecretName(cluster)}, s)
	switch {
	case apierrors.IsNotFound(err) || err == nil && !isReady(s):
		resp.RetryAfterSeconds = 5
		resp.Message = heldBecause(cluster)
	case err != nil:
		ctrl.LoggerFrom(ctx).Error(err, "reading the cluster's Proxmox VE credentials", "cluster", client.ObjectKeyFromObject(cluster))
		resp.Status = runtimehooksv1.ResponseStatusFailure
		resp.Message = err.Error()
	}
}

// storedCluster is the Cluster a hook request names, as the API holds it. Cluster API does not
// authenticate itself to the extension server, so a hook takes nothing from a request's Cluster
// but its name.
func (h *Hooks) storedCluster(ctx context.Context, sent *clusterv1.Cluster) (*clusterv1.Cluster, error) {
	c := &clusterv1.Cluster{}
	if err := h.Reader.Get(ctx, client.ObjectKeyFromObject(sent), c); err != nil {
		return nil, fmt.Errorf("reading cluster %s/%s: %w", sent.Namespace, sent.Name, err)
	}
	return c, nil
}

// heldBecause says why BeforeClusterCreate holds the cluster: what the controller last said of it,
// a failure of its Proxmox VE objects first, or else that they are being made.
func heldBecause(c *clusterv1.Cluster) string {
	if failed := cloudFailure(c); failed != "" {
		return "Proxmox VE objects: " + failed
	}
	if cond := meta.FindStatusCondition(c.Status.Conditions, KubehengeReadyCondition); cond != nil && cond.Status == metav1.ConditionFalse && cond.Message != "" {
		return cond.Message
	}
	if cond := meta.FindStatusCondition(c.Status.Conditions, AddonsWaitingCondition); cond != nil && cond.Status == metav1.ConditionTrue && cond.Message != "" {
		return cond.Message
	}
	return "waiting for the cluster's Proxmox VE pool, user and token"
}

// refusal is the first reason BeforeClusterCreate refuses the cluster for, or nil.
func (h *Hooks) refusal(ctx context.Context, cluster *clusterv1.Cluster, class *clusterv1.ClusterClass) error {
	reads := h.reads()
	for _, check := range []func() error{
		func() error { return h.checkNodeOS(ctx, reads, cluster) },
		func() error { return h.checkNUMA(ctx, reads, cluster, class) },
		func() error { return h.checkTemplateNode(cluster, class) },
		func() error { return h.checkPlacement(ctx, reads, nil, cluster) },
		func() error {
			v := &ClusterValidator{Hooks: h}
			firewall, _ := v.validateFirewall(ctx, reads, nil, cluster)
			err := slices.Concat(v.validateNodeNIC(ctx, nil, cluster), firewall, v.validateAllowedNodes(ctx, reads, nil, cluster),
				v.validateVLAN(ctx, reads, nil, cluster), v.validateFits(ctx, reads, nil, cluster, class)).ToAggregate()
			if err == nil && reads.skipped {
				return errors.New("waits for Proxmox VE to answer before it checks the cluster")
			}
			return err //nolint:wrapcheck // the fields' own refusals, shown as admission words them
		},
		func() error { return checkStorageListed(cluster, class) },
		func() error { return checkRanges(cluster, class) },
		func() error { return checkVMIDRange(cluster) },
		func() error { return h.checkAddresses(ctx, cluster) },
		func() error { return h.checkRancher(ctx, cluster, cluster.Spec.Topology.Version) },
		func() error { return checkRancherNodes(cluster, class) },
		func() error { return checkControlPlaneSize(nil, cluster, class) },
		func() error { return checkAddonRoom(nil, cluster, class) },
		func() error { return checkLogs(cluster) },
		func() error { return checkBackups(nil, cluster, class) },
		func() error { return checkBackupSources(ctx, h.Reader, nil, cluster) },
		func() error { return h.checkVolumeSnapshots(cluster, class) },
		func() error { return h.checkSysAudit(cluster) },
		func() error { return checkTalos(nil, cluster) },
	} {
		if err := check(); err != nil {
			return err
		}
	}
	return nil
}

// newestNodeImages moves a cluster's node image time to now when that changes the build its
// machines at the version are cloned from, and tells whether it did.
func (h *Hooks) newestNodeImages(ctx context.Context, c *clusterv1.Cluster, version string) (bool, error) {
	if h.Client != nil && isTalos(c) {
		return h.newestTalosImage(ctx, c)
	}
	if h.Client == nil || !RefreshesNodes(c) {
		return false, nil
	}
	builds, down, err := classBuildsAndDown(ctx, h.Reader, c)
	if err != nil {
		return false, err
	}
	t, err := NodeImageTime(c)
	if err != nil {
		return false, err
	}
	nodeOS, err := ClusterNodeOS(c)
	if err != nil {
		return false, err
	}
	line, err := MachineLine(strings.TrimPrefix(c.Spec.Topology.ClassRef.Name, ClassPrefix), version, nodeOS)
	if err != nil {
		return false, err
	}
	now := h.now()
	// A newer build on a down node is not moved to, since clones of it fail.
	move, moves := nextBuild(builds, down, line, t, now, h.Soak)
	if !moves {
		return false, nil
	}
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:%q}}}`, NodeImageAnnotation, refreshTime(builds, line, move.to, now, h.Soak).Format(time.RFC3339))
	target := &clusterv1.Cluster{}
	target.Namespace, target.Name = c.Namespace, c.Name
	if err := h.Client.Patch(ctx, target, client.RawPatch(types.MergePatchType, patch)); err != nil {
		return false, fmt.Errorf("moving the node image time: %w", err)
	}
	return true, nil
}

func (h *Hooks) now() time.Time {
	if h.Now == nil {
		return time.Now().UTC().Truncate(time.Second)
	}
	return h.Now().UTC().Truncate(time.Second)
}

// checkRancher refuses Rancher on a Kubernetes version its release does not run on, and a second
// cluster with Rancher: every cluster registers with the one.
func (h *Hooks) checkRancher(ctx context.Context, cluster *clusterv1.Cluster, version string) error {
	reason, message, err := h.RancherKubernetes.hold(ctx, h.Reader, h.ClassNamespace, cluster, version)
	if err != nil || reason == "" {
		return err
	}
	return errors.New(message)
}

func (h *Hooks) upgradeHolds() upgradeHolds {
	return upgradeHolds{reader: h.Reader, classNamespace: h.ClassNamespace, rancher: h.RancherKubernetes}
}

// markUpgradeHeld records on the cluster what holds its upgrade, or that nothing does. Cluster
// API asks again, so a write that fails is logged and tried on the next ask.
func (h *Hooks) markUpgradeHeld(ctx context.Context, cluster *clusterv1.Cluster, cond *metav1.Condition) {
	if h.Client == nil {
		return
	}
	if err := markUpgradeHeld(ctx, h.Client, h.Reader, cluster, cond); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "recording the held upgrade", "cluster", client.ObjectKeyFromObject(cluster))
	}
}
