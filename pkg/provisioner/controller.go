package provisioner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/events"
	addonsv1 "sigs.k8s.io/cluster-api/api/addons/v1beta2"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/kubehenge/kubehenge/pkg/templates"
)

const Finalizer = "kubehenge.dev/proxmox"

const ClassPrefix = "kubehenge-"

const (
	concurrentReconciles  = 4
	reconcileTimeout      = 30 * time.Minute
	waitInterval          = 10 * time.Second
	resync                = 10 * time.Minute
	StorageWait           = 24 * time.Hour
	StorageWaitAnnotation = "kubehenge.dev/storage-wait-since"
)

type Cloud interface {
	Ensure(ctx context.Context, n Names, access Access, held Credentials, record func(Credentials) error) (Credentials, error)
	EnsureVolumeHolders(ctx context.Context, n Names, nodes []string) error
	RemoveEmptyVolumeHolders(ctx context.Context, n Names) (bool, error)
	Remove(ctx context.Context, n Names, held Credentials, storages []string, force bool) ([]string, error)
}

type Reconciler struct {
	Client               client.Client
	CredentialNamespace  string
	DeployKeyProbes      DeployKeyProbes
	ProbeDeployKey       func(ctx context.Context, g *GitOps, identity []byte) (bool, error)
	hostKeys             hostKeyReads
	Reader               client.Reader
	Cloud                Cloud
	WorkloadPool         string
	ClassNamespace       string
	Endpoint             Endpoint
	Charts               Charts
	Egress               Egress
	SiteCA               string
	SiteCAProblem        string
	SiteTimeZoneProblem  string
	ReleaseMirrorProblem string
	Registrar            *Registrar
	Remotes              *Remotes
	Events               events.EventRecorder
	RancherKubernetes    KubernetesMinors
	SysAuditGroup        string
	VolumeSnapshots      VolumeSnapshots
	StallAfter           time.Duration
	Now                  func() time.Time

	ids       ciliumIDs
	sharedIDs *ciliumIDs

	Locations *Installations
	Pools     *LocationPools
	PoolsOf   string
}

func (r *Reconciler) AtLocation(cloud Cloud, workloadPool string, endpoint Endpoint) *Reconciler {
	return &Reconciler{
		Client: r.Client, Reader: r.Reader, Cloud: cloud, WorkloadPool: workloadPool, Endpoint: endpoint, sharedIDs: r.meshIDs(),
		CredentialNamespace: r.CredentialNamespace, ProbeDeployKey: r.ProbeDeployKey,
		ClassNamespace: r.ClassNamespace, Charts: r.Charts, Egress: r.Egress, SiteCA: r.SiteCA, SiteCAProblem: r.SiteCAProblem,
		SiteTimeZoneProblem: r.SiteTimeZoneProblem, ReleaseMirrorProblem: r.ReleaseMirrorProblem, Registrar: r.Registrar,
		Remotes: r.Remotes, Events: r.Events, RancherKubernetes: r.RancherKubernetes, SysAuditGroup: r.SysAuditGroup,
		VolumeSnapshots: r.VolumeSnapshots, StallAfter: r.StallAfter, Now: r.Now,
	}
}

func distributionOf(c *clusterv1.Cluster) templates.Distribution {
	return templates.Distribution(strings.TrimPrefix(c.Spec.Topology.ClassRef.Name, ClassPrefix))
}

func Owns(c *clusterv1.Cluster, classNamespace string) bool {
	ref := c.Spec.Topology.ClassRef
	ns := ref.Namespace
	if ns == "" {
		ns = c.Namespace
	}
	return strings.HasPrefix(ref.Name, ClassPrefix) && ns == classNamespace
}

func ownedAndLive(c *clusterv1.Cluster, classNamespace string) bool {
	return Owns(c, classNamespace) && c.DeletionTimestamp.IsZero()
}

func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	err := ctrl.NewControllerManagedBy(mgr).
		For(&clusterv1.Cluster{}, builder.WithPredicates(predicate.Or(
			predicate.GenerationChangedPredicate{},
			predicate.AnnotationChangedPredicate{},
		))).
		Watches(&clusterv1.Cluster{}, handler.EnqueueRequestsFromMapFunc(r.meshPeersOf), builder.WithPredicates(predicate.Or(
			predicate.GenerationChangedPredicate{},
			predicate.AnnotationChangedPredicate{},
		))).
		Named("proxmox-provisioner").
		WithOptions(controller.Options{MaxConcurrentReconciles: concurrentReconciles, ReconciliationTimeout: reconcileTimeout}).
		Complete(r.Locations.Route(r, ClusterKey(mgr.GetClient()), ofCluster))
	if err != nil {
		return fmt.Errorf("setting up the provisioner: %w", err)
	}
	return nil
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	result, err := r.reconcileOnce(ctx, req)
	return quietWait(ctx, result, err)
}

func (r *Reconciler) reconcileOnce(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	cluster := &clusterv1.Cluster{}
	if err := r.Client.Get(ctx, req.NamespacedName, cluster); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, fmt.Errorf("reading cluster %s: %w", req.NamespacedName, err)
	}
	if !Owns(cluster, r.ClassNamespace) {
		return ctrl.Result{}, nil
	}
	result, err := r.reconcileCluster(ctx, cluster)
	r.report(ctx, cluster, err)
	return result, err
}

func (r *Reconciler) reconcileCluster(ctx context.Context, cluster *clusterv1.Cluster) (ctrl.Result, error) {
	if err := r.dropRetiredVariables(ctx, cluster); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.labelLocation(ctx, cluster); err != nil {
		return ctrl.Result{}, err
	}
	if !cluster.DeletionTimestamp.IsZero() {
		if cluster.Annotations[meshWrittenAnnotation] != "" {
			if err := r.dropMeshCA(ctx, cluster.Namespace); err != nil {
				return ctrl.Result{}, err
			}
		}
		return r.reconcileDelete(ctx, cluster)
	}
	if RestoreInProgress(cluster) {
		return ctrl.Result{RequeueAfter: etcdSnapshotWait}, nil
	}
	if err := r.addFinalizer(ctx, cluster); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.clearUpgradeHeld(ctx, cluster); err != nil {
		return ctrl.Result{}, err
	}
	access, err := r.access(ctx, cluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	creds, err := r.ensureCloud(ctx, cluster, access)
	if err != nil {
		return ctrl.Result{}, err
	}
	if err = r.ensureEncryption(ctx, cluster); err != nil {
		return ctrl.Result{}, err
	}
	if err = r.ensureNodeCustomisation(ctx, cluster); err != nil {
		return ctrl.Result{}, err
	}
	siteCAAgain, siteErr := r.rollSiteCA(ctx, cluster)
	result, err := r.reconcileAddons(ctx, cluster, creds, siteCAAgain)
	return result, errors.Join(err, siteErr)
}

func (r *Reconciler) reconcileAddons(ctx context.Context, cluster *clusterv1.Cluster, creds Credentials, siteCAAgain time.Duration) (ctrl.Result, error) {
	addons, rancherRefused, err := r.addons(ctx, cluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	if addons.VolumeSnapshots, err = r.volumeSnapshotsOn(ctx, cluster); err != nil {
		return ctrl.Result{}, err
	}
	if addons.copyProxy, err = r.copyProxyFor(ctx, cluster, creds, &addons); err != nil {
		return ctrl.Result{}, err
	}
	holderErr := r.ensureHolders(ctx, cluster, &addons)
	result, err := r.applyAndMark(ctx, cluster, creds, &addons, rancherRefused, siteCAAgain)
	return result, errors.Join(err, holderErr)
}

func (r *Reconciler) applyAndMark(ctx context.Context, cluster *clusterv1.Cluster, creds Credentials, addons *Addons, rancherRefused string, siteCAAgain time.Duration) (ctrl.Result, error) {
	addonWaiting, err := r.applyAddons(ctx, cluster, creds, addons)
	if err != nil {
		return ctrl.Result{}, err
	}
	certificateWaits, err := r.certificateWaits(ctx, cluster, &addons.Certificates)
	if err != nil {
		return ctrl.Result{}, err
	}
	addons.waits = append(addons.waits, certificateWaits...)
	volumeWaits := r.addonVolumeWaits(ctx, cluster, addons)
	conflicts, err := r.recordAddonsWaiting(ctx, cluster, addons, volumeWaits)
	if err != nil {
		return ctrl.Result{}, err
	}
	if err = errors.Join(r.recordAddonChanges(ctx, cluster, addons), r.recordAddonConflicts(ctx, cluster, conflicts)); err != nil {
		return ctrl.Result{}, err
	}
	bgpHeld, err := r.reconcileKubeVip(ctx, cluster, addons.LoadBalancer)
	if err != nil {
		return ctrl.Result{}, err
	}
	if bgpHeld {
		return ctrl.Result{RequeueAfter: waitInterval}, nil
	}
	if err = r.keep(ctx, cluster, creds, true); err != nil {
		return ctrl.Result{}, err
	}
	othersWaiting, err := r.afterTheRest(ctx, cluster, addons, rancherRefused)
	if err != nil {
		return ctrl.Result{}, err
	}
	if addonWaiting || othersWaiting || len(volumeWaits) > 0 {
		return ctrl.Result{RequeueAfter: waitInterval}, nil
	}
	again := r.lookAgainIn(addons, siteCAAgain)
	if addons.gitOpsFound.keyPending || addons.gitOpsFound.hostKeysMissing {
		again = min(again, pendingKeyLook)
	}
	return ctrl.Result{RequeueAfter: again}, nil
}

func (r *Reconciler) lookAgainIn(addons *Addons, siteCAAgain time.Duration) time.Duration {
	again := resync
	if until, sooner := addons.untilWindow(r.now()); sooner {
		again = until
	}
	if siteCAAgain > 0 {
		again = min(again, siteCAAgain)
	}
	return again
}

func (r *Reconciler) afterTheRest(ctx context.Context, cluster *clusterv1.Cluster, addons *Addons, rancherRefused string) (bool, error) {
	certificatesWaiting, err := r.reconcileCertificates(ctx, cluster, &addons.Certificates)
	if err != nil {
		return false, err
	}
	rancherWaiting := false
	if !addons.Rancher.Install && rancherRefused == "" {
		var with []string
		if !addons.certManager() {
			with = append(with, certManagerProxy(cluster))
		}
		if rancherWaiting, err = r.removeRancherWhenFree(ctx, cluster, with...); err != nil {
			return false, err
		}
	}
	istioWaiting := false
	if !addons.Istio.Enabled {
		if istioWaiting, err = r.removeIstio(ctx, cluster); err != nil {
			return false, err
		}
	}
	snapshotsWaiting := false
	if !addons.VolumeSnapshots {
		if snapshotsWaiting, err = r.removeVolumeSnapshots(ctx, cluster); err != nil {
			return false, err
		}
	}
	cisErr := r.removeCISLeftovers(ctx, cluster, addons)
	meshWaiting, meshErr := r.meshCluster(ctx, cluster, addons)
	servicesWaiting, servicesErr := r.reconcileServices(ctx, cluster, addons)
	lbWaiting, err := r.reconcileLoadBalancer(ctx, cluster, addons.LoadBalancer)
	if err != nil {
		return false, err
	}
	gitOpsWaiting, err := r.reconcileGitOps(ctx, cluster, addons)
	if err != nil {
		return false, err
	}
	classWaiting, err := r.retireStaleStorageClass(ctx, cluster)
	if err != nil {
		return false, err
	}
	monitoringWaiting, err := r.reconcileMonitoringSecrets(ctx, cluster, addons)
	if err != nil {
		return false, err
	}
	uploadWaiting, err := r.reconcileEtcdUpload(ctx, cluster)
	return certificatesWaiting || rancherWaiting || istioWaiting || snapshotsWaiting || meshWaiting || lbWaiting || gitOpsWaiting ||
		classWaiting || monitoringWaiting || uploadWaiting || servicesWaiting, errors.Join(cisErr, meshErr, servicesErr, err)
}

func (r *Reconciler) removeRancherWhenFree(ctx context.Context, cluster *clusterv1.Cluster, with ...string) (bool, error) {
	waiting, err := r.removeRancher(ctx, cluster, with...)
	if err != nil || !waiting {
		return false, err
	}
	ctrl.LoggerFrom(ctx).Info("waiting for Rancher to let go of the clusters registered with it before removing it")
	if r.Events != nil {
		r.Events.Eventf(cluster, nil, corev1.EventTypeNormal, "RemovingRancher", "RemoveRancher",
			"waiting for Rancher to let go of the clusters registered with it")
	}
	return true, nil
}

func (r *Reconciler) addFinalizer(ctx context.Context, cluster *clusterv1.Cluster) error {
	if controllerutil.ContainsFinalizer(cluster, Finalizer) {
		return nil
	}
	patch := client.MergeFromWithOptions(cluster.DeepCopy(), client.MergeFromWithOptimisticLock{})
	controllerutil.AddFinalizer(cluster, Finalizer)
	if err := r.Client.Patch(ctx, cluster, patch); err != nil {
		return fmt.Errorf("adding the finalizer: %w", err)
	}
	return nil
}

func (r *Reconciler) cloudObjects(ctx context.Context, cluster *clusterv1.Cluster) (Names, Credentials, error) {
	names, err := NamesFor(r.WorkloadPool, cluster.Namespace, cluster.Name)
	if err != nil {
		return Names{}, Credentials{}, err
	}
	held, err := r.held(ctx, cluster)
	if err != nil {
		return names, Credentials{}, err
	}
	return names, held, nil
}

// Sharing only: a failure here never holds the cluster back.
func (r *Reconciler) ensureSharingPools(ctx context.Context, names Names) {
	if p := r.Pools; p != nil {
		logFailure(ctrl.LoggerFrom(ctx), p.ensure(ctx, p.location(r.PoolsOf), p.cluster(r.PoolsOf, names.Pool)), "making the cluster's pools for sharing")
	}
}

func (r *Reconciler) removeCloud(ctx context.Context, names Names, held Credentials, storages []string, force bool) ([]string, error) {
	left, err := r.Cloud.Remove(ctx, names, held, storages, force)
	if err != nil || r.Pools == nil {
		return left, err //nolint:wrapcheck // the cloud's own error
	}
	return left, r.Pools.drop(ctx, r.Pools.cluster(r.PoolsOf, names.Pool))
}

func (r *Reconciler) access(ctx context.Context, cluster *clusterv1.Cluster) (Access, error) {
	audit, refused, err := sysAudit(cluster, r.SysAuditGroup)
	if err != nil {
		return Access{}, err
	}
	if refused != "" {
		r.refuse(ctx, cluster, "SysAudit", refused)
	}
	return Access{SysAudit: audit}, nil
}

func (r *Reconciler) refuse(ctx context.Context, cluster *clusterv1.Cluster, what, why string) {
	ctrl.LoggerFrom(ctx).V(1).Info("privilege refused", "privilege", what, "reason", why)
	if r.Events != nil {
		r.Events.Eventf(cluster, nil, corev1.EventTypeWarning, what+"Refused", "Grant"+what, "%s", why)
	}
}

func (r *Reconciler) ensureCloud(ctx context.Context, cluster *clusterv1.Cluster, access Access) (Credentials, error) {
	names, held, err := r.cloudObjects(ctx, cluster)
	if err != nil {
		return held, err
	}
	wasReady, err := r.recordedReady(ctx, cluster)
	if err != nil {
		return held, err
	}
	record := func(c Credentials) error { return r.keep(ctx, cluster, c, false) }
	ensureCtx, tokenReplaced := withTokenReplaced(ctx)
	ensureCtx, remakeRefused := withTokenRemakeRefused(ensureCtx)
	ensureCtx, ownerRestored := withOwnerRestored(ensureCtx)
	r.ensureSharingPools(ctx, names)
	creds, err := r.Cloud.Ensure(ensureCtx, names, access, held, record)
	if wasReady && held.VolumeOwner != 0 && creds.VolumeOwner != held.VolumeOwner && r.Events != nil {
		r.Events.Eventf(cluster, nil, corev1.EventTypeWarning, "VolumeOwnerMissing", "CreateVolumeOwner",
			"volume owner VM %d is gone, so the volumes named vm-%d-* have no owner: restore a VM with that VMID from a backup, or they are lost. A new owner VM %d was created",
			held.VolumeOwner, held.VolumeOwner, creds.VolumeOwner)
	}
	if *ownerRestored != "" && r.Events != nil {
		r.Events.Eventf(cluster, nil, corev1.EventTypeNormal, "VolumeOwnerRestored", "RestoreVolumeOwner",
			"volume owner VM %d was %s by hand. It is put back, so its volumes keep their owner", creds.VolumeOwner, *ownerRestored)
	}
	if *tokenReplaced && r.Events != nil {
		r.Events.Eventf(cluster, nil, corev1.EventTypeWarning, "TokenReplaced", "CreateToken",
			"the Proxmox VE token was replaced because its Secret %s was gone or Proxmox VE refused it. The next replacement waits at least an hour", credentialsSecretName(cluster))
	}
	if *remakeRefused != "" && r.Events != nil {
		r.Events.Eventf(cluster, nil, corev1.EventTypeWarning, "TokenRemakeRefused", "CreateToken", "%s", *remakeRefused)
	}
	if err != nil {
		return creds, &cloudError{err: err}
	}
	return creds, nil
}

func (r *Reconciler) reconcileDelete(ctx context.Context, cluster *clusterv1.Cluster) (ctrl.Result, error) {
	objects, err := clusterObjects(ctx, r.Client, cluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	if Abandoned(cluster) {
		return r.abandon(ctx, cluster, objects)
	}
	waiting, removeErr := r.removeUnlessAway(ctx, cluster)
	st := r.deletionStatus(cluster, objects, removeErr)
	if err := errors.Join(r.recordDeletion(ctx, cluster, &st), r.reportStall(ctx, cluster, &st)); err != nil {
		return ctrl.Result{}, errors.Join(removeErr, err)
	}
	if removeErr != nil && !errors.Is(removeErr, errLocationAway) {
		return ctrl.Result{}, removeErr
	}
	if waiting {
		return ctrl.Result{RequeueAfter: waitInterval}, nil
	}
	return ctrl.Result{RequeueAfter: deletionLook}, nil
}

func (r *Reconciler) removeUnlessAway(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	if why := LocationAway(cluster); why != "" && controllerutil.ContainsFinalizer(cluster, Finalizer) {
		return true, fmt.Errorf("%s: %w", why, errLocationAway)
	}
	return r.removeProxmox(ctx, cluster)
}

func (r *Reconciler) removeProxmox(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	if !controllerutil.ContainsFinalizer(cluster, Finalizer) {
		return false, nil
	}
	log := ctrl.LoggerFrom(ctx)
	machines := &clusterv1.MachineList{}
	err := r.Client.List(ctx, machines, client.InNamespace(cluster.Namespace), client.MatchingLabels{clusterv1.ClusterNameLabel: cluster.Name})
	if err != nil {
		return false, fmt.Errorf("listing the cluster's machines: %w", err)
	}
	if len(machines.Items) > 0 {
		log.Info("waiting for the cluster's machines to be deleted", "machines", len(machines.Items))
		return true, nil
	}
	names, held, err := r.cloudObjects(ctx, cluster)
	if err != nil {
		return false, err
	}
	storages, err := clusterStorages(cluster)
	if err != nil {
		return false, err
	}
	left, err := r.removeCloud(ctx, names, held, storages, r.storageWaitOver(cluster))
	if inactive, ok := errors.AsType[*StorageInactiveError](err); ok {
		return true, r.waitForStorage(ctx, cluster, inactive)
	}
	if err != nil {
		return false, fmt.Errorf("removing the cluster's Proxmox VE objects: %w", err)
	}
	r.leftBehind(cluster, left)
	log.Info("removed the cluster's Proxmox VE objects", "pool", names.Pool)
	if err := removeClusterFinalizer(ctx, r.Client, r.Reader, cluster, Finalizer); err != nil {
		return false, fmt.Errorf("removing the finalizer: %w", err)
	}
	return false, nil
}

func (r *Reconciler) storageWaitOver(cluster *clusterv1.Cluster) bool {
	since, err := time.Parse(time.RFC3339, cluster.Annotations[StorageWaitAnnotation])
	return err == nil && !r.now().Before(since.Add(StorageWait))
}

func (r *Reconciler) waitForStorage(ctx context.Context, cluster *clusterv1.Cluster, inactive *StorageInactiveError) error {
	if _, counting := cluster.Annotations[StorageWaitAnnotation]; !counting {
		patch := client.MergeFrom(cluster.DeepCopy())
		metav1.SetMetaDataAnnotation(&cluster.ObjectMeta, StorageWaitAnnotation, r.now().UTC().Format(time.RFC3339))
		if err := r.Client.Patch(ctx, cluster, patch); err != nil {
			return fmt.Errorf("recording the wait for storage %s: %w", inactive.Storage, err)
		}
	}
	r.event(cluster, "StorageInactive", "%s", inactive.Error())
	return nil
}

func (r *Reconciler) leftBehind(cluster *clusterv1.Cluster, left []string) {
	for _, l := range left {
		r.event(cluster, "LeftBehind", "left behind by the delete, which could not reach its storage: %s", l)
	}
}

func (r *Reconciler) addons(ctx context.Context, cluster *clusterv1.Cluster) (Addons, string, error) {
	addons, err := addonsOf(cluster)
	if err != nil {
		return addons, "", err
	}
	if addons.Backups.Enabled {
		target, found, terr := r.backupTarget(ctx, cluster, addons.Backups.Target)
		invalid := addons.Backups.valid()
		switch {
		case terr != nil:
			return addons, "", terr
		case !found:
			r.holdBackups(ctx, cluster, "BackupTargetMissing", fmt.Sprintf("backup target %q does not exist", addons.Backups.Target))
		case invalid != nil:
			r.holdBackups(ctx, cluster, "BackupsInvalid", invalid.Error())
		default:
			addons.backupTarget = &target
			if addons.backupSources, err = r.backupSources(ctx, cluster, &addons.Backups); err != nil {
				return addons, "", err
			}
			keys, kerr := r.backupKeys(ctx, cluster, false)
			if kerr != nil {
				return addons, "", kerr
			}
			addons.backupModes = usedModes(keys)
		}
	}
	refused, err := r.refuseRancher(ctx, cluster, addons.Rancher)
	if err != nil {
		return addons, "", err
	}
	if refused != "" {
		ctrl.LoggerFrom(ctx).V(1).Info("not installing Rancher: " + refused)
		if r.Events != nil {
			r.Events.Eventf(cluster, nil, corev1.EventTypeWarning, "RancherRefused", "InstallRancher", "%s", refused)
		}
		addons.Rancher.Install = false
	}
	if addons.gitOpsFound, err = r.gitOpsState(ctx, cluster, &addons.GitOps); err != nil {
		return addons, "", err
	}
	addons.viaProxy = r.Egress.resolve(cluster, &addons.Egress)
	addons.gitOpsFound.egress = addons.viaProxy
	if addons.monitoringFound, err = r.monitoringCredentials(ctx, cluster, &addons.Monitoring); err != nil {
		return addons, "", err
	}
	return addons, refused, nil
}

func (r *Reconciler) removeSwitchedOff(ctx context.Context, cluster *clusterv1.Cluster, addons *Addons) (bool, error) {
	var off []string
	if !addons.Headlamp.Enabled {
		off = append(off, headlampProxy(cluster))
	}
	monitoringWaiting := false
	if !addons.Monitoring.Enabled {
		var err error
		if monitoringWaiting, err = r.keepMonitoringCRDs(ctx, cluster); err != nil {
			return false, err
		}
		if !monitoringWaiting {
			off = append(off, monitoringProxy(cluster))
		}
	}
	off = append(off, logsOff(cluster, addons)...)
	if !addons.LoadBalancer.Enabled {
		off = append(off, loadBalancerProxy(cluster))
	}
	if !addons.LoadBalancer.Enabled || addons.LoadBalancer.implementation() != kubeVip {
		off = append(off, kubeVipProviderProxy(cluster))
	}
	if err := r.removeProxies(ctx, cluster, off...); err != nil {
		return false, err
	}
	if !addons.logsOn() {
		if _, _, err := r.logOutputsWait(ctx, cluster, Logs{}); err != nil {
			return false, err
		}
	}
	waiting := monitoringWaiting
	if !addons.Backups.Enabled {
		backupsWaiting, err := r.removeBackups(ctx, cluster)
		if err != nil {
			return false, err
		}
		waiting = waiting || backupsWaiting
	}
	if !addons.PodSecurity.kyvernoOn() {
		kyvernoWaiting, err := r.removeKyverno(ctx, cluster)
		return waiting || kyvernoWaiting, err
	}
	return waiting, nil
}

func (r *Reconciler) applyAddons(ctx context.Context, cluster *clusterv1.Cluster, creds Credentials, addons *Addons) (bool, error) {
	storage, err := variable[string](cluster, "storage")
	if err != nil {
		return false, err
	}
	resources, err := resourceSetSecret(cluster, r.Endpoint, creds, addons)
	if err != nil {
		return false, err
	}
	addons.proxmoxTrust, addons.publicTrust = proxmoxTrustOf(resources), r.Endpoint.CA == ""
	cni, err := r.addonCNI(ctx, cluster)
	if err != nil {
		return false, err
	}
	if runsCilium(cluster) {
		if cni.ClusterID, err = r.ciliumClusterID(ctx, cluster); err != nil {
			return false, err
		}
	}
	if isTalos(cluster) && addons.Monitoring.Enabled {
		addons.talosServing = r.talosServesControlPlaneMetrics(ctx, cluster)
	}
	proxies, err := helmChartProxies(cluster, &r.Charts, distributionOf(cluster), storage, cni, addons)
	if err != nil {
		return false, err
	}
	waiting, err := r.removeSwitchedOff(ctx, cluster, addons)
	if err != nil {
		return false, err
	}
	secrets, err := resourceSetSecrets(cluster, resources, cni, addons, r.Charts.CalicoImages)
	if err != nil {
		return false, err
	}
	for _, s := range secrets {
		desired := s.DeepCopy()
		mutate := func(got *corev1.Secret) { got.Type, got.Data = desired.Type, desired.Data }
		if err := applyOwned(ctx, r.Client, cluster, s, mutate); err != nil {
			return false, err
		}
	}
	crs := clusterResourceSet(cluster, secrets)
	desired := crs.Spec.DeepCopy()
	if err := applyOwned(ctx, r.Client, cluster, crs, func(got *addonsv1.ClusterResourceSet) { got.Spec = *desired }); err != nil {
		return false, err
	}
	if installing, err := r.applyProxies(ctx, cluster, proxies, addons); err != nil || installing {
		return installing, err
	}
	return waiting, nil
}

func resourceSetSecrets(cluster *clusterv1.Cluster, resources *corev1.Secret, cni CNI, addons *Addons, calicoImages []Image) ([]*corev1.Secret, error) {
	secrets := []*corev1.Secret{resources}
	d := distributionOf(cluster)
	if d == templates.RKE2 || d == templates.K3s {
		traefik, err := traefikConfig(cluster, &addons.Certificates)
		if err != nil {
			return nil, err
		}
		secrets = append(secrets, traefik)
	}
	switch {
	case cni.Name == cniCalico:
		calico, err := calicoResources(cluster, cni, calicoImages)
		if err != nil {
			return nil, err
		}
		secrets = append(secrets, calico)
	case cni.Name == "" && runsCilium(cluster):
		cilium, err := rke2CiliumConfig(cluster, cni.ClusterID, addons)
		if err != nil {
			return nil, err
		}
		secrets = append(secrets, cilium)
	case cni.Name == "" && d == templates.RKE2 && runsCNI(cluster, cniCalico):
		calico, err := rke2CalicoConfig(cluster)
		if err != nil {
			return nil, err
		}
		secrets = append(secrets, calico)
	}
	return secrets, nil
}

func (r *Reconciler) applyProxies(ctx context.Context, cluster *clusterv1.Cluster, proxies []*unstructured.Unstructured, addons *Addons) (bool, error) {
	gate, err := r.rolloutGate(cluster)
	if err != nil {
		return false, err
	}
	addons.rollout, addons.pending, addons.conflicts = gate, nil, nil
	addons.certManagerConflict, addons.certManagerWaiting = addonConflict{}, nil
	addons.clusterCertManager, addons.certManagerUnread, addons.waits = false, false, nil
	labels := proxyNamespaces(proxies)
	labelsWait, secretsWait, err := r.prepareNamespaces(ctx, cluster, proxies, addons)
	if err != nil {
		return false, err
	}
	waiting := labelsWait || secretsWait
	if labelsWait {
		addons.waits = namespaceLabelWaits(labels)
	}
	for _, p := range proxies {
		if labelsWait && slices.Contains(labels, specText(p.Object["spec"], "namespace")) {
			continue
		}
		state, err := r.proxyState(ctx, cluster, p, addons)
		if err != nil {
			return false, err
		}
		if state == proxyWaits {
			waiting = true
		}
		if state != proxyReady {
			continue
		}
		if addons.clusterCertManager && slices.Contains(certManagerUsers(cluster), p.GetName()) {
			servedByClusterCertManager(p)
		}
		removing, err := r.applyProxy(ctx, cluster, p, addons)
		if err != nil {
			return false, err
		}
		waiting = waiting || removing
	}
	return waiting, nil
}

func namespaceLabelWaits(labels []string) []addonWait {
	if len(labels) == 0 {
		return nil
	}
	return []addonWait{{reason: AddonsWaitingReason, line: "the add-ons in " + andJoined(labels) + " wait for " + clusterAPIWait + " to label their namespaces"}}
}

type proxyStates int

const (
	proxyReady proxyStates = iota
	proxyWaits
	proxyConflicts
)

func (r *Reconciler) proxyState(ctx context.Context, cluster *clusterv1.Cluster, p *unstructured.Unstructured, addons *Addons) (proxyStates, error) {
	conflict, err := r.conflictOf(ctx, cluster, p)
	switch {
	case err != nil:
		return proxyReady, err
	case conflict.unread:
		addons.certManagerUnread = true
		return proxyWaits, nil
	case conflict.clusterOwn:
		addons.clusterCertManager = true
		if settings := certificatesSettings(addons); settings != "" {
			addons.conflicts = append(addons.conflicts, addonConflict{reason: AddonConflictSettingsReason, message: settings})
		}
		return proxyConflicts, nil
	case conflict.message != "" && p.GetName() == certManagerProxy(cluster):
		addons.certManagerConflict = conflict
		return proxyConflicts, nil
	case conflict.message != "":
		addons.conflicts = append(addons.conflicts, conflict)
		return proxyConflicts, nil
	}
	what, err := r.chartWaits(ctx, cluster, p.GetName(), addons)
	switch {
	case err != nil:
		return proxyReady, err
	case what == "":
		return proxyReady, nil
	case what != certManagerAddon:
		addons.waits = append(addons.waits, chartWait(addonOf(cluster, p.GetName()), what))
	}
	return proxyWaits, nil
}

func (r *Reconciler) chartWaits(ctx context.Context, cluster *clusterv1.Cluster, name string, addons *Addons) (string, error) {
	if slices.Contains(certManagerUsers(cluster), name) {
		waits, err := r.certManagerWaits(ctx, cluster, name, addons)
		if waits {
			return certManagerAddon, err
		}
		if err != nil {
			return "", err
		}
	}
	var wait func(context.Context, *clusterv1.Cluster) (string, error)
	switch name {
	case kyvernoPoliciesProxy(cluster):
		wait = r.policiesWait
	case rancherProxy(cluster):
		wait = r.rancherConfigWaits
	case traefikProxy(cluster), certManagerProxy(cluster):
		wait = gatewayAPIWaits
	case veleroProxy(cluster):
		wait = func(ctx context.Context, c *clusterv1.Cluster) (string, error) {
			return r.backupsWait(ctx, c, &addons.Backups, addons.backupTarget, addons.backupSources)
		}
	case alloyProxy(cluster):
		wait = func(ctx context.Context, c *clusterv1.Cluster) (string, error) {
			what, missing, err := r.logOutputsWait(ctx, c, addons.Logs)
			if missing != "" {
				addons.waits = append(addons.waits, addonWait{addon: logsAddon, reason: AddonsWaitingCredentialMissing, line: missing})
			}
			return what, err
		}
	case snapshotClassProxy(cluster):
		wait = r.snapshotClassWaits
	default:
		return "", nil
	}
	return wait(ctx, cluster)
}

func (r *Reconciler) held(ctx context.Context, cluster *clusterv1.Cluster) (Credentials, error) {
	stored := &corev1.Secret{}
	err := r.Client.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: credentialsSecretName(cluster)}, stored)
	if apierrors.IsNotFound(err) {
		return Credentials{}, nil
	}
	if err != nil {
		return Credentials{}, fmt.Errorf("reading the cluster's credentials: %w", err)
	}
	return credentialsFrom(stored)
}

func (r *Reconciler) recordedReady(ctx context.Context, cluster *clusterv1.Cluster) (bool, error) {
	stored := &corev1.Secret{}
	err := r.Client.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: credentialsSecretName(cluster)}, stored)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading the cluster's credentials: %w", err)
	}
	return isReady(stored), nil
}

func (r *Reconciler) keep(ctx context.Context, cluster *clusterv1.Cluster, c Credentials, ready bool) error {
	s := credentialsSecret(cluster, c, ready)
	data := maps.Clone(s.Data)
	return applyOwned(ctx, r.Client, cluster, s, func(got *corev1.Secret) { got.Data = data })
}

func applyOwned[T client.Object](ctx context.Context, c client.Client, cluster *clusterv1.Cluster, obj T, mutate func(T)) error {
	_, err := controllerutil.CreateOrUpdate(ctx, c, obj, func() error {
		mutate(obj)
		return controllerutil.SetOwnerReference(cluster, obj, c.Scheme())
	})
	if err != nil {
		return fmt.Errorf("applying %T %s: %w", obj, obj.GetName(), err)
	}
	return nil
}

func (r *Reconciler) removeProxies(ctx context.Context, cluster *clusterv1.Cluster, names ...string) error {
	for _, name := range names {
		p := &unstructured.Unstructured{}
		p.SetGroupVersionKind(helmChartProxyGVK)
		p.SetNamespace(cluster.Namespace)
		p.SetName(name)
		if err := client.IgnoreNotFound(r.Client.Delete(ctx, p)); err != nil {
			return fmt.Errorf("removing add-on %s: %w", name, err)
		}
	}
	return nil
}

func (r *Reconciler) proxyReady(ctx context.Context, cluster *clusterv1.Cluster, name string) (bool, error) {
	p := &unstructured.Unstructured{}
	p.SetGroupVersionKind(helmChartProxyGVK)
	err := r.Client.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: name}, p)
	switch {
	case apierrors.IsNotFound(err):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("reading add-on %s: %w", name, err)
	}
	conditions, _, err := unstructured.NestedSlice(p.Object, "status", "conditions")
	if err != nil {
		return false, fmt.Errorf("reading add-on %s's conditions: %w", name, err)
	}
	for _, c := range conditions {
		ready, ok := c.(map[string]any)
		if !ok || ready["type"] != readyConditionType {
			continue
		}
		generation, _, err := unstructured.NestedInt64(ready, "observedGeneration")
		if err != nil {
			return false, fmt.Errorf("reading add-on %s's conditions: %w", name, err)
		}
		return ready["status"] == "True" && generation == p.GetGeneration(), nil
	}
	return false, nil
}

func (r *Reconciler) anyProxy(ctx context.Context, cluster *clusterv1.Cluster, names ...string) (bool, error) {
	for _, name := range names {
		p := &unstructured.Unstructured{}
		p.SetGroupVersionKind(helmChartProxyGVK)
		err := r.Client.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: name}, p)
		if err == nil {
			return true, nil
		}
		if !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("reading add-on %s: %w", name, err)
		}
	}
	return false, nil
}

func (r *Reconciler) refuseRancher(ctx context.Context, cluster *clusterv1.Cluster, rancher Rancher) (string, error) {
	if !rancher.Install {
		return "", nil
	}
	clusters := &clusterv1.ClusterList{}
	if err := r.Client.List(ctx, clusters, client.UnsafeDisableDeepCopy); err != nil {
		return "", fmt.Errorf("listing clusters: %w", err)
	}
	if rc := RancherCluster(clusters.Items, r.ClassNamespace); rc != nil && (rc.Namespace != cluster.Namespace || rc.Name != cluster.Name) {
		return fmt.Sprintf("cluster %s/%s already runs Rancher. Only one cluster may run it", rc.Namespace, rc.Name), nil
	}
	if r.RancherKubernetes == (KubernetesMinors{}) || r.RancherKubernetes.Allows(cluster.Spec.Topology.Version) {
		return "", nil
	}
	installed := &unstructured.Unstructured{}
	installed.SetGroupVersionKind(helmChartProxyGVK)
	err := r.Client.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: rancherProxy(cluster)}, installed)
	if err == nil {
		return "", nil
	}
	if !apierrors.IsNotFound(err) {
		return "", fmt.Errorf("reading the Rancher proxy: %w", err)
	}
	return r.RancherKubernetes.refusal(cluster.Spec.Topology.Version), nil
}

func (r *Reconciler) removeRancher(ctx context.Context, cluster *clusterv1.Cluster, with ...string) (bool, error) {
	proxies := append([]string{rancherProxy(cluster)}, with...)
	p := &unstructured.Unstructured{}
	p.SetGroupVersionKind(helmChartProxyGVK)
	err := r.Client.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: proxies[0]}, p)
	if apierrors.IsNotFound(err) {
		return false, r.removeProxies(ctx, cluster, proxies[1:]...)
	}
	if err != nil {
		return false, fmt.Errorf("reading the Rancher proxy: %w", err)
	}
	if r.Registrar != nil {
		rs, reached, err := r.Registrar.connect(ctx, cluster)
		if err != nil {
			return true, err
		}
		if reached {
			done, err := rs.deregisterAll(ctx)
			if err != nil || !done {
				return true, err
			}
		}
	}
	return false, r.removeProxies(ctx, cluster, proxies...)
}

func (r *Reconciler) addonCNI(ctx context.Context, cluster *clusterv1.Cluster) (CNI, error) {
	class := &clusterv1.ClusterClass{}
	if err := r.Client.Get(ctx, client.ObjectKey{Namespace: r.ClassNamespace, Name: cluster.Spec.Topology.ClassRef.Name}, class); err != nil {
		return CNI{}, fmt.Errorf("reading the cluster's ClusterClass: %w", err)
	}
	name, _, err := optionalVariable[string](cluster, "cni")
	if err != nil || name == "" || !slices.Contains(strings.Split(class.Annotations[CNIAnnotation], ","), name) {
		return CNI{}, err
	}
	pods := class.Annotations[DefaultPodsAnnotation]
	if pods == "" {
		return CNI{}, fmt.Errorf("ClusterClass %s names no default pod range (%s)", class.Name, DefaultPodsAnnotation)
	}
	return CNI{Name: name, Pods: pods, ContainerForwarding: class.Annotations[CNIForwardingAnnotation] == strconv.FormatBool(true)}, nil
}

func variable[T any](c *clusterv1.Cluster, name string) (T, error) {
	v, set, err := optionalVariable[T](c, name)
	if err == nil && !set {
		err = fmt.Errorf("cluster %s/%s: variable %s is not set", c.Namespace, c.Name, name)
	}
	return v, err
}

func optionalVariable[T any](c *clusterv1.Cluster, name string) (T, bool, error) {
	var v T
	for _, cv := range c.Spec.Topology.Variables {
		if cv.Name == name {
			if err := json.Unmarshal(cv.Value.Raw, &v); err != nil {
				return v, true, fmt.Errorf("cluster %s/%s: variable %s: %w", c.Namespace, c.Name, name, err)
			}
			return v, true, nil
		}
	}
	return v, false, nil
}

func (r *Reconciler) meshIDs() *ciliumIDs {
	if r.sharedIDs != nil {
		return r.sharedIDs
	}
	return &r.ids
}
