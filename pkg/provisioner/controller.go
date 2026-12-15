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

// Finalizer holds a Cluster until its Proxmox VE objects are removed.
const Finalizer = "kubehenge.dev/proxmox"

// ClassPrefix starts the name of every Kubehenge ClusterClass.
const ClassPrefix = "kubehenge-"

const (
	// concurrentReconciles bounds how many clusters reconcile at once.
	concurrentReconciles = 4
	// reconcileTimeout bounds one reconcile, so that one cluster whose Proxmox VE calls hang holds
	// up no other for long.
	reconcileTimeout = 30 * time.Minute
	// waitInterval is how often what waits for something looks again.
	waitInterval = 10 * time.Second
	// resync is how often a cluster's objects are checked, so that one removed behind the
	// controller's back comes back.
	resync = 10 * time.Minute
	// StorageWait is how long a delete waits for a shared storage that is active on no node, before
	// it goes on and leaves that storage's volumes.
	StorageWait = 24 * time.Hour
	// StorageWaitAnnotation holds when the wait began.
	StorageWaitAnnotation = "kubehenge.dev/storage-wait-since"
)

// Cloud creates and removes a cluster's Proxmox VE objects; *Proxmox is the real one.
type Cloud interface {
	Ensure(ctx context.Context, n Names, access Access, held Credentials, record func(Credentials) error) (Credentials, error)
	// EnsureVolumeHolders gives the cluster a holder VM with room for volume copies on each node.
	EnsureVolumeHolders(ctx context.Context, n Names, nodes []string) error
	// RemoveEmptyVolumeHolders removes the cluster's holder VMs that hold no copy.
	RemoveEmptyVolumeHolders(ctx context.Context, n Names) error
	// Remove deletes the cluster's objects. storages are those the cluster's volumes are made on.
	// It returns a *StorageInactiveError, having destroyed nothing, while a shared storage is active
	// on no node, unless force is set. It returns what it leaves behind.
	Remove(ctx context.Context, n Names, held Credentials, storages []string, force bool) ([]string, error)
}

// Reconciler provisions the Proxmox VE side of Clusters built from Kubehenge's ClusterClasses.
type Reconciler struct {
	Client client.Client
	// DeployKeyProbes keeps the answers of ProbeDeployKey, and ProbeDeployKey asks a repository's host
	// whether it takes a deploy key. Nil connects to the host.
	DeployKeyProbes DeployKeyProbes
	ProbeDeployKey  func(ctx context.Context, g *GitOps, identity []byte) (bool, error)
	// Reader reads a cluster past the cache, after a write to it conflicted.
	Reader client.Reader
	Cloud  Cloud
	// WorkloadPool is the pool the clusters' pools nest under.
	WorkloadPool string
	// ClassNamespace holds Kubehenge's ClusterClasses.
	ClassNamespace string
	Endpoint       Endpoint
	Charts         Charts
	// Egress is the management side's proxy, which the add-ons of clusters that set none of their
	// own go through.
	Egress Egress
	// SiteCA is the PEM authority every cluster without trustedCAs of its own trusts. Empty when
	// the site sets none, or when the one it sets is damaged.
	SiteCA string
	// SiteCAProblem is why the site CA the controller was given is no PEM certificate bundle. Each
	// cluster reports it, and keeps the site CA it holds until the authority is fixed.
	SiteCAProblem string
	// SiteTimeZoneProblem is why the site time zone the controller was given is no time zone, which
	// leaves schedules that name none in UTC. Each cluster reports it.
	SiteTimeZoneProblem string
	// ReleaseMirrorProblem is why the release mirror's authority the controller was given is no
	// certificate valid now, which fails the nodes' downloads from the mirror. Each cluster reports it.
	ReleaseMirrorProblem string
	// Registrar removes clusters from Rancher before Rancher itself is switched off.
	Registrar *Registrar
	// Remotes reaches the workload clusters, to take their workloads out of the mesh before Istio
	// is switched off and to do what their load balancers need there.
	Remotes *Remotes
	// Events reports on a Cluster what the controller refuses to do for it. It may be nil.
	Events events.EventRecorder
	// RancherKubernetes is what the Rancher release Kubehenge installs runs on. Unset allows any.
	RancherKubernetes KubernetesMinors
	// DatastoreAllocate is what lets a cluster hold Datastore.Allocate on its storage.
	DatastoreAllocate DatastoreAllocate
	// SysAuditGroup is the Proxmox VE group holding Sys.Audit on / that a cluster's user joins for
	// the cloud controller manager's HA group labels. It is empty when no cluster may.
	SysAuditGroup string
	// VolumeSnapshots is what lets a cluster's CSI plugin take volume snapshots.
	VolumeSnapshots VolumeSnapshots
	// StallAfter is how long a deletion may wait before it counts as stalled. It is DefaultStallAfter when 0.
	StallAfter time.Duration
	Now        func() time.Time

	ids ciliumIDs
}

// distributionOf is the distribution of a Cluster built from one of Kubehenge's ClusterClasses.
func distributionOf(c *clusterv1.Cluster) templates.Distribution {
	return templates.Distribution(strings.TrimPrefix(c.Spec.Topology.ClassRef.Name, ClassPrefix))
}

// Owns reports whether a Cluster is built from one of Kubehenge's ClusterClasses.
func Owns(c *clusterv1.Cluster, classNamespace string) bool {
	ref := c.Spec.Topology.ClassRef
	ns := ref.Namespace
	if ns == "" {
		ns = c.Namespace
	}
	return strings.HasPrefix(ref.Name, ClassPrefix) && ns == classNamespace
}

// ownedAndLive is Owns for a Cluster that is not being deleted, the only kind a background loop
// works on.
func ownedAndLive(c *clusterv1.Cluster, classNamespace string) bool {
	return Owns(c, classNamespace) && c.DeletionTimestamp.IsZero()
}

// SetupWithManager registers the reconciler. Status updates do not trigger it: only a new
// generation, deletion, or the requeue every resync. Several clusters reconcile at once and each
// reconcile is bounded, so one cluster whose Proxmox VE calls hang holds up no other.
// Concurrent reconciles may race for the same VMID. The loser's creation fails and is retried,
// and an owner is only ever taken by its name and pool.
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
		Complete(r)
	if err != nil {
		return fmt.Errorf("setting up the provisioner: %w", err)
	}
	return nil
}

// Reconcile implements reconcile.Reconciler. A peer that is not there yet is looked at again, quietly.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	result, err := r.reconcileOnce(ctx, req)
	return quietWait(ctx, result, err)
}

// reconcileOnce is Reconcile without the quiet wait. It records on the Cluster how each reconcile ended.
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
	if !cluster.DeletionTimestamp.IsZero() {
		if cluster.Annotations[meshWrittenAnnotation] != "" {
			if err := r.dropMeshCA(ctx, cluster.Namespace); err != nil {
				return ctrl.Result{}, err
			}
		}
		return r.reconcileDelete(ctx, cluster)
	}
	// A restore stops the cluster's API server and pauses it. The cluster is looked at again after.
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
	// The site CA's rollout reads other objects and waits on other clusters, so a failure there
	// stops none of the cluster's own steps. It is returned once they have run.
	siteCAAgain, siteErr := r.rollSiteCA(ctx, cluster)
	result, err := r.reconcileAddons(ctx, cluster, access, creds, siteCAAgain)
	return result, errors.Join(err, siteErr)
}

// reconcileAddons applies the cluster's add-ons and what comes after them, and marks the cluster
// ready.
func (r *Reconciler) reconcileAddons(ctx context.Context, cluster *clusterv1.Cluster, access Access, creds Credentials, siteCAAgain time.Duration) (ctrl.Result, error) {
	addons, rancherRefused, err := r.addons(ctx, cluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	addons.CSINewest = len(access.DatastoreAllocate) > 0
	if addons.VolumeSnapshots, err = r.volumeSnapshotsOn(ctx, cluster); err != nil {
		return ctrl.Result{}, err
	}
	if addons.copyProxy, err = r.copyProxyFor(ctx, cluster, creds, &addons); err != nil {
		return ctrl.Result{}, err
	}
	// A holder VM that cannot be made stops none of the add-ons. It is returned once they have run.
	holderErr := r.ensureHolders(ctx, cluster, &addons)
	result, err := r.applyAndMark(ctx, cluster, creds, &addons, rancherRefused, siteCAAgain)
	return result, errors.Join(err, holderErr)
}

// applyAndMark is what reconcileAddons does once the add-ons and their copy proxy are settled.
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
	// Marked ready last: BeforeClusterCreate lets the cluster be built once it is.
	if err = r.keep(ctx, cluster, creds, true); err != nil {
		return ctrl.Result{}, err
	}
	othersWaiting, err := r.afterTheRest(ctx, cluster, addons, rancherRefused)
	if err != nil {
		return ctrl.Result{}, err
	}
	// Nothing the waits are on changes the Cluster, so only a requeue looks again.
	if addonWaiting || othersWaiting || len(volumeWaits) > 0 {
		return ctrl.Result{RequeueAfter: waitInterval}, nil
	}
	again := r.lookAgainIn(addons, siteCAAgain)
	if addons.gitOpsFound.keyPending {
		again = min(again, pendingKeyLook)
	}
	return ctrl.Result{RequeueAfter: again}, nil
}

// lookAgainIn is the sooner of the resync, the next add-on window and the site CA's wait.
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

// afterTheRest does what waits on other clusters or on the workload cluster's own API, however long
// that takes, so that nothing else of this cluster waits with it: removing Rancher, which waits on
// every cluster registered with it, removing Istio, which waits on the cluster's workloads,
// removing volume snapshots, which deletes their classes and controller in the cluster, linking the
// cluster's Cluster Mesh peers, what its certificates and its load balancer need in the cluster,
// its GitOps engine's repository and removal, and the target its RKE2 or k3s servers upload their
// own etcd snapshots to. It reports whether any of it waits.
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
	// A mesh error is returned once the cluster's other steps have run.
	meshWaiting, meshErr := r.meshCluster(ctx, cluster, addons)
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
		classWaiting || monitoringWaiting || uploadWaiting, errors.Join(meshErr, err)
}

// removeRancherWhenFree removes Rancher from a cluster that switched it off, or reports that it
// waits for Rancher to let go of the clusters registered with it first.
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

// addFinalizer holds the cluster until its Proxmox VE objects are removed.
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

// cloudObjects names the cluster's Proxmox VE objects and reads what was recorded of them.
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

// access is what the cluster's user gets beyond its pool, as its variables ask and where nothing
// stands in the way: Datastore.Allocate on its storage (csi), and Sys.Audit on / (ccm). When
// something does, it says why on the Cluster, and the cluster goes without: it keeps the CSI plugin
// that needs no more than its group's rights, and its nodes the labels they have.
func (r *Reconciler) access(ctx context.Context, cluster *clusterv1.Cluster) (Access, error) {
	storages, err := r.datastoreAllocate(ctx, cluster)
	if err != nil {
		return Access{}, err
	}
	audit, refused, err := sysAudit(cluster, r.SysAuditGroup)
	if err != nil {
		return Access{}, err
	}
	if refused != "" {
		r.refuse(ctx, cluster, "SysAudit", refused)
	}
	return Access{DatastoreAllocate: storages, SysAudit: audit}, nil
}

// datastoreAllocate are the storages the cluster's user is to hold Datastore.Allocate on: its own,
// when its csi variable asks for it and nothing stands in the way.
func (r *Reconciler) datastoreAllocate(ctx context.Context, cluster *clusterv1.Cluster) ([]string, error) {
	csi, err := csiOf(cluster)
	if err != nil || !csi.DatastoreAllocate {
		return nil, err
	}
	class := &clusterv1.ClusterClass{}
	if err = r.Client.Get(ctx, client.ObjectKey{Namespace: r.ClassNamespace, Name: cluster.Spec.Topology.ClassRef.Name}, class); err != nil {
		return nil, fmt.Errorf("reading the cluster's ClusterClass: %w", err)
	}
	clusters := &clusterv1.ClusterList{}
	if err = r.Client.List(ctx, clusters); err != nil {
		return nil, fmt.Errorf("listing clusters: %w", err)
	}
	refused, err := r.DatastoreAllocate.Refusal(cluster, class, clusters.Items, r.ClassNamespace)
	if err != nil {
		return nil, err
	}
	if refused != "" {
		r.refuse(ctx, cluster, "DatastoreAllocate", refused)
		return nil, nil
	}
	storage, err := variable[string](cluster, "storage")
	if err != nil {
		return nil, err
	}
	return []string{storage}, nil
}

// refuse logs and records on the Cluster why its user does not get privilege, as the event
// <privilege>Refused.
func (r *Reconciler) refuse(ctx context.Context, cluster *clusterv1.Cluster, privilege, why string) {
	ctrl.LoggerFrom(ctx).Info("privilege refused", "privilege", privilege, "reason", why)
	if r.Events != nil {
		r.Events.Eventf(cluster, nil, corev1.EventTypeWarning, privilege+"Refused", "Grant"+privilege, "%s", why)
	}
}

// ensureCloud creates the cluster's Proxmox VE objects. It keeps what it creates as it goes.
func (r *Reconciler) ensureCloud(ctx context.Context, cluster *clusterv1.Cluster, access Access) (Credentials, error) {
	names, held, err := r.cloudObjects(ctx, cluster)
	if err != nil {
		return held, err
	}
	// Read before Ensure, whose record callback writes the flag as not ready.
	wasReady, err := r.recordedReady(ctx, cluster)
	if err != nil {
		return held, err
	}
	record := func(c Credentials) error { return r.keep(ctx, cluster, c, false) }
	ensureCtx, tokenReplaced := withTokenReplaced(ctx)
	ensureCtx, remakeRefused := withTokenRemakeRefused(ensureCtx)
	ensureCtx, ownerRestored := withOwnerRestored(ensureCtx)
	creds, err := r.Cloud.Ensure(ensureCtx, names, access, held, record)
	// Reported before the error is, as the next try finds the new owner recorded and stays silent.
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

// reconcileDelete removes a deleted cluster's Proxmox VE objects once its machines are gone, then
// lets the Cluster go. While the Cluster is there, it records what the deletion waits on, reports a
// deletion that stalls, and carries out one that was abandoned.
func (r *Reconciler) reconcileDelete(ctx context.Context, cluster *clusterv1.Cluster) (ctrl.Result, error) {
	objects, err := clusterObjects(ctx, r.Client, cluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	if Abandoned(cluster) {
		return r.abandon(ctx, cluster, objects)
	}
	waiting, removeErr := r.removeProxmox(ctx, cluster)
	st := r.deletionStatus(cluster, objects, removeErr)
	if err := errors.Join(r.recordDeletion(ctx, cluster, &st), r.reportStall(ctx, cluster, &st)); err != nil {
		return ctrl.Result{}, errors.Join(removeErr, err)
	}
	if removeErr != nil {
		return ctrl.Result{}, removeErr
	}
	if waiting {
		return ctrl.Result{RequeueAfter: waitInterval}, nil
	}
	// The Cluster may still wait for Cluster API or another controller. Once it is gone, the next
	// look finds nothing.
	return ctrl.Result{RequeueAfter: deletionLook}, nil
}

// removeProxmox removes a deleted cluster's Proxmox VE objects once its machines are gone, and takes
// Finalizer off it. It reports whether it waits for the machines or for a fresh read of the cluster.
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
	left, err := r.Cloud.Remove(ctx, names, held, storages, r.storageWaitOver(cluster))
	if inactive, ok := errors.AsType[*StorageInactiveError](err); ok {
		return true, r.waitForStorage(ctx, cluster, inactive)
	}
	if err != nil {
		return false, fmt.Errorf("removing the cluster's Proxmox VE objects: %w", err)
	}
	r.leftBehind(cluster, left)
	log.Info("removed the cluster's Proxmox VE objects", "pool", names.Pool)
	// Another controller may have taken its own finalizer off since the read. Then the patch is
	// refused as a conflict and the next round reads the cluster again.
	patch := client.MergeFromWithOptions(cluster.DeepCopy(), client.MergeFromWithOptimisticLock{})
	controllerutil.RemoveFinalizer(cluster, Finalizer)
	if err := r.Client.Patch(ctx, cluster, patch); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		controllerutil.AddFinalizer(cluster, Finalizer)
		if apierrors.IsConflict(err) {
			return true, nil
		}
		return false, fmt.Errorf("removing the finalizer: %w", err)
	}
	return false, nil
}

// storageWaitOver tells whether a delete has waited StorageWait for a storage.
func (r *Reconciler) storageWaitOver(cluster *clusterv1.Cluster) bool {
	since, err := time.Parse(time.RFC3339, cluster.Annotations[StorageWaitAnnotation])
	return err == nil && !r.now().Before(since.Add(StorageWait))
}

// waitForStorage starts the count of the wait on the first try, and tells the user what the delete
// waits for. The count is an annotation, so that a restart keeps it.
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

// leftBehind tells the user what a delete left in Proxmox VE, for them to clean up by hand.
func (r *Reconciler) leftBehind(cluster *clusterv1.Cluster, left []string) {
	for _, l := range left {
		r.event(cluster, "LeftBehind", "left behind by the delete, which could not reach its storage: %s", l)
	}
}

// addons reads the add-ons the cluster switches on, with Rancher switched off when it is refused,
// and why it is refused, or "". A Rancher refused here is neither installed nor removed: what the
// cluster already runs stays. So do backups whose target is not one of the class's, or whose
// schedule Velero would not take.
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
		}
	}
	refused, err := r.refuseRancher(ctx, cluster, addons.Rancher)
	if err != nil {
		return addons, "", err
	}
	if refused != "" {
		ctrl.LoggerFrom(ctx).Info("not installing Rancher: " + refused)
		if r.Events != nil {
			r.Events.Eventf(cluster, nil, corev1.EventTypeWarning, "RancherRefused", "InstallRancher", "%s", refused)
		}
		addons.Rancher.Install = false
	}
	if addons.gitOpsFound, err = r.gitOpsState(ctx, cluster, &addons.GitOps); err != nil {
		return addons, "", err
	}
	addons.viaProxy = r.resolveEgress(ctx, cluster, &addons.Egress)
	addons.gitOpsFound.egress = addons.viaProxy
	if addons.monitoringFound, err = r.monitoringCredentials(ctx, cluster, &addons.Monitoring); err != nil {
		return addons, "", err
	}
	return addons, refused, nil
}

// removeSwitchedOff removes the proxies of Headlamp, monitoring, logs, the load balancer and Kyverno
// when the cluster switches them off, the nodes' Alloy when the API collects the logs, kube-vip's
// cloud provider when the load balancer is MetalLB, and Velero with what it leaves. Rancher's and
// Istio's removals wait on other clusters, apart from these. It reports whether a removal waits on
// another.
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
		// The Secret of the outputs' credentials goes with the Alloys it was for. A cluster that
		// cannot be reached yet keeps its annotation, so this runs again.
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

// applyAddons applies what the cluster gets installed: the Secrets of its ClusterResourceSet, the
// set itself and the HelmChartProxies of its charts, and removes those switched off. It reports
// whether an add-on's installation or removal waits on another.
func (r *Reconciler) applyAddons(ctx context.Context, cluster *clusterv1.Cluster, creds Credentials, addons *Addons) (bool, error) {
	storage, err := variable[string](cluster, "storage")
	if err != nil {
		return false, err
	}
	resources, err := resourceSetSecret(cluster, r.Endpoint, creds, addons)
	if err != nil {
		return false, err
	}
	addons.proxmoxTrust = proxmoxTrustOf(resources)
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

// resourceSetSecrets are the Secrets of the cluster's ClusterResourceSet: its Proxmox VE Secret,
// the values of RKE2's or k3s's own Traefik, Calico's resources when Kubehenge installs Calico, and
// the configuration of the distribution's own Cilium or Calico when it runs that.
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

// applyProxies applies the cluster's HelmChartProxies, in order, and reports whether one waits on
// another or on what it needs in the cluster.
func (r *Reconciler) applyProxies(ctx context.Context, cluster *clusterv1.Cluster, proxies []*unstructured.Unstructured, addons *Addons) (bool, error) {
	gate, err := r.rolloutGate(cluster)
	if err != nil {
		return false, err
	}
	addons.rollout, addons.pending, addons.conflicts = gate, nil, nil
	addons.certManagerConflict, addons.certManagerWaiting = addonConflict{}, nil
	addons.clusterCertManager, addons.certManagerUnread, addons.waits = false, false, nil
	labels := proxyNamespaces(proxies)
	labelsWait, err := r.applyNamespaceLabels(ctx, cluster, labels, addons.NamespaceLabels)
	if err != nil {
		return false, err
	}
	waiting := labelsWait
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

// namespaceLabelWaits is the waiting line of the add-ons whose namespaces wait to be labelled.
func namespaceLabelWaits(labels []string) []addonWait {
	if len(labels) == 0 {
		return nil
	}
	return []addonWait{{reason: AddonsWaitingReason, line: "the add-ons in " + andJoined(labels) + " wait for " + clusterAPIWait + " to label their namespaces"}}
}

// proxyStates are what a proxy does in a reconcile: it is applied, it waits for what its chart needs
// or for the cluster to answer, or the cluster holds an install of its software already.
type proxyStates int

const (
	proxyReady proxyStates = iota
	proxyWaits
	proxyConflicts
)

// proxyState decides what the proxy does. A conflict is recorded in addons.conflicts, cert-manager's
// in addons.certManagerConflict. cert-manager is left out too where the cluster's own works.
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
		// The add-ons that wait for cert-manager are said in one line of their own.
		addons.waits = append(addons.waits, chartWait(addonOf(cluster, p.GetName()), what))
	}
	return proxyWaits, nil
}

// chartWaits says what the proxy named waits for before its chart is applied, or "" where it waits
// for nothing.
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
			return r.backupsWait(ctx, c, &addons.Backups, addons.backupSources)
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

// held reads what was recorded for the cluster. It reads nothing yet, or no longer once a foreground
// deletion has removed the cluster's dependents.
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

// recordedReady reports whether the cluster's credentials were marked ready, that is whether all of
// its objects were once in place.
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

// keep stores the cluster's credentials, ready once everything they are for exists.
func (r *Reconciler) keep(ctx context.Context, cluster *clusterv1.Cluster, c Credentials, ready bool) error {
	s := credentialsSecret(cluster, c, ready)
	data := maps.Clone(s.Data)
	return applyOwned(ctx, r.Client, cluster, s, func(got *corev1.Secret) { got.Data = data })
}

// applyOwned creates or updates obj, owned by the cluster so that it goes when the cluster does.
// obj is first overwritten with the stored object, so mutate must not take what is wanted from obj.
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

// removeProxies deletes HelmChartProxies of add-ons switched off. The Add-on Provider for Helm
// uninstalls a proxy's releases when the proxy goes.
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

// proxyReady reports whether the cluster's HelmChartProxy named is there with its releases
// deployed for its current spec.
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

// anyProxy reports whether any of the cluster's HelmChartProxies named is still there.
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

// refuseRancher says why Rancher may not be installed into the cluster, or "": another cluster runs
// it, or the cluster's Kubernetes is one Rancher does not run on. The hooks and the interface refuse
// both up front. This holds for any client that set the variable past them. One already installed
// stays where it is.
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

// removeRancher uninstalls Rancher from a cluster that switched it off, once every cluster
// registered with it is removed from it, so that Rancher cleans up inside them first, and the
// proxies named in with along with it, or at once when Rancher was never there. It reports
// whether it is still waiting.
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

// addonCNI is the CNI Kubehenge installs into the cluster, or none when its distribution brings
// the one chosen.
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

// variable reads a topology variable of the Cluster.
func variable[T any](c *clusterv1.Cluster, name string) (T, error) {
	v, set, err := optionalVariable[T](c, name)
	if err == nil && !set {
		err = fmt.Errorf("cluster %s/%s: variable %s is not set", c.Namespace, c.Name, name)
	}
	return v, err
}

// optionalVariable reads a topology variable of the Cluster, and whether it is set.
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
