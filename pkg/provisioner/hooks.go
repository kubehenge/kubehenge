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

type Announcer struct {
	Client          client.Client
	ExtensionConfig string
	Serving         func() error
	Version         string
}

func (*Announcer) NeedLeaderElection() bool { return false }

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

type Hooks struct {
	Reader              client.Reader
	Classes             client.Reader
	ClassNamespace      string
	CredentialNamespace string
	Registrar           *Registrar
	RancherKubernetes   KubernetesMinors
	Nodes               Nodes
	Sites               SiteSource
	AdmissionBudget     time.Duration
	Bridges             BridgeMTUs
	SecurityGroups      SecurityGroups
	APIReach            APIReach
	Management          ManagementAddresses
	ManagementAPI       string
	Endpoint            string
	Egress              Egress
	Releases            *ReleaseChecksums
	Client              client.Client
	Soak                time.Duration
	Now                 func() time.Time
	SysAuditGroup       string
	VolumeSnapshots     VolumeSnapshots
	SiteCA              func() string
	PodSecurityExempt   PodSecurityExempt
	Locations           *Installations
}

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
	if cluster.Spec.Topology.Version != req.ToKubernetesVersion {
		resp.RetryAfterSeconds = 10
		resp.Message = fmt.Sprintf("the cluster is at %s, not %s", cluster.Spec.Topology.Version, req.ToKubernetesVersion)
		return
	}
	if why := LocationAway(cluster); why != "" {
		resp.RetryAfterSeconds = 60
		resp.Message = why
		return
	}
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
		resp.RetryAfterSeconds = 5
		resp.Message = "taking the newest node images"
	}
}

func (h *Hooks) BeforeClusterDelete(ctx context.Context, req *runtimehooksv1.BeforeClusterDeleteRequest, resp *runtimehooksv1.BeforeClusterDeleteResponse) {
	resp.Status = runtimehooksv1.ResponseStatusSuccess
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
	if h, err = h.at(ctx, cluster); err != nil {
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

func (h *Hooks) storedCluster(ctx context.Context, sent *clusterv1.Cluster) (*clusterv1.Cluster, error) {
	c := &clusterv1.Cluster{}
	if err := h.Reader.Get(ctx, client.ObjectKeyFromObject(sent), c); err != nil {
		return nil, fmt.Errorf("reading cluster %s/%s: %w", sent.Namespace, sent.Name, err)
	}
	return c, nil
}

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

func (h *Hooks) refusal(ctx context.Context, cluster *clusterv1.Cluster, class *clusterv1.ClusterClass) error {
	class, err := classAt(ctx, h.Reader, class, cluster)
	if err != nil {
		return err
	}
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
		func() error { return h.checkLocationStorage(ctx, cluster) },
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

func (h *Hooks) markUpgradeHeld(ctx context.Context, cluster *clusterv1.Cluster, cond *metav1.Condition) {
	if h.Client == nil {
		return
	}
	if err := markUpgradeHeld(ctx, h.Client, h.Reader, cluster, cond); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "recording the held upgrade", "cluster", client.ObjectKeyFromObject(cluster))
	}
}

func (h *Hooks) at(ctx context.Context, c *clusterv1.Cluster) (*Hooks, error) {
	id, err := locationID(c)
	if err != nil || id == FirstLocation || h.Locations == nil {
		return h, err
	}
	inst, err := h.Locations.Of(ctx, id)
	if err != nil {
		return h, err
	}
	return inst.Hooks, nil
}

func (h *Hooks) withoutProxmox() *Hooks {
	without := *h
	without.Nodes, without.Sites, without.Bridges, without.SecurityGroups, without.APIReach = nil, nil, nil, nil, nil
	return &without
}
