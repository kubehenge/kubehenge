package provisioner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// ClusterValidator answers the API server for Kubehenge's clusters as they are created and changed,
// so that what BeforeClusterCreate would refuse later is refused at once, and a change made after
// creation is held to the same: a name, version or size the interface would not offer, a node OS that cannot be built or whose CPU type no node it may
// use offers, control planes too small for the cluster's workers, nodes without
// the memory its add-ons use, logs without monitoring, backups to a target the class lacks or on
// a schedule Velero cannot read or reading the backups of a cluster that has none in that target, Rancher switched on beside another, or on nodes too small for it,
// a Rancher cluster's nodes made smaller than it needs, load-balancer addresses that clash with the
// nodes' network or another cluster's, Datastore.Allocate on a storage that is not the cluster's
// alone, volume snapshots where they cannot be taken, Sys.Audit on / where no cluster may hold it,
// autoscaled pools whose bounds the autoscaler cannot work with or whose nodes would run out of
// addresses, and a Talos release that does not run the Kubernetes version or that Talos cannot
// upgrade to from the one before, a firewall security group Proxmox VE lacks, and an interface MTU
// or queue count out of bounds, or an MTU above the
// bridge's. A cluster that already fell short before a change is not held to it for unrelated
// edits.
type ClusterValidator struct {
	Hooks *Hooks
}

var _ admission.Validator[*clusterv1.Cluster] = &ClusterValidator{}

// validationBudget is one deadline for all of a validation, under the webhook's timeout of 5 s.
const validationBudget = 4500 * time.Millisecond

// ValidateCreate implements admission.Validator.
func (v *ClusterValidator) ValidateCreate(ctx context.Context, c *clusterv1.Cluster) (admission.Warnings, error) {
	return v.validate(ctx, nil, c)
}

// ValidateUpdate implements admission.Validator.
func (v *ClusterValidator) ValidateUpdate(ctx context.Context, old, c *clusterv1.Cluster) (admission.Warnings, error) {
	return v.validate(ctx, old, c)
}

// ValidateDelete implements admission.Validator. A cluster that is busy is not deleted, whatever
// kubehenge.dev/allow-deletion says. The chart's webhook asks only for clusters that carry a note
// of what keeps them busy, so a deletion needs no controller otherwise.
func (v *ClusterValidator) ValidateDelete(_ context.Context, c *clusterv1.Cluster) (admission.Warnings, error) {
	if !Owns(c, v.Hooks.ClassNamespace) || !c.DeletionTimestamp.IsZero() {
		return nil, nil
	}
	if why := Busy(c); why != "" {
		return nil, apierrors.NewForbidden(clusterv1.GroupVersion.WithResource("clusters").GroupResource(), c.Name, errors.New(BusyRefusal(why))) //nolint:wrapcheck // made here, not passed on
	}
	return nil, nil
}

func (v *ClusterValidator) validate(ctx context.Context, old, c *clusterv1.Cluster) (admission.Warnings, error) {
	ctx, cancel := context.WithTimeout(ctx, validationBudget)
	defer cancel()
	return v.validateOf(ctx, old, c, v.Hooks.classOf(c))
}

func (v *ClusterValidator) validateOf(ctx context.Context, old, c *clusterv1.Cluster, classOf classReader) (admission.Warnings, error) {
	if !Owns(c, v.Hooks.ClassNamespace) {
		return nil, nil
	}
	if err := validateAbandon(old, c); err != nil {
		return nil, err
	}
	if errs := introduced(old, c, validateDeleteSnapshots); len(errs) > 0 {
		return nil, invalid(c, errs)
	}
	if errs := validateClusterSilence(old, c, v.Hooks.now()); len(errs) > 0 {
		return nil, invalid(c, errs)
	}
	if errs := validateRestoreOverRestore(old, c); len(errs) > 0 {
		return nil, invalid(c, errs)
	}
	if !c.DeletionTimestamp.IsZero() {
		return nil, validateDeleting(ctx, old, c, classOf)
	}
	if err := validateRestoring(ctx, old, c, v.Hooks.ClassNamespace); err != nil {
		return nil, err
	}
	if err := validateRestoreRequest(old, c); err != nil {
		return nil, err
	}
	if err := validateRolloutRequest(ctx, old, c, classOf); err != nil {
		return nil, err
	}
	// The spec checks read the clock, Proxmox VE and the class, so a cluster can fall short of them
	// without a change. Annotations, labels and finalizers must still go through: deleting a cluster
	// starts with an annotation. Pausing or unpausing is no change to check either, and it must work
	// when Proxmox VE does not answer: the rest of the spec is compared with paused set equal.
	if old != nil && equality.Semantic.DeepEqual(specWithPaused(&old.Spec, c.Spec.Paused), c.Spec) {
		return nil, invalid(c, append(validateCiliumClusterID(old, c), v.validateCiliumClusterIDFree(ctx, old, c)...))
	}
	r, err := rancherOf(c)
	if err != nil {
		return nil, err
	}
	class, err := classOf(ctx)
	if err != nil || class == nil {
		return nil, err
	}
	var warnings admission.Warnings
	if rollsOnlyControlPlane(old, c, class) {
		warnings = append(warnings, SingleControlPlaneRoll)
	}
	if RemovesEveryWorker(old, c) {
		warnings = append(warnings, NoWorkersLeft)
	}
	warnings = append(warnings, upgradeWarnings(old, c)...)
	warnings = append(warnings, v.Hooks.mirrorProxyWarnings(old, c)...)
	warnings = append(warnings, v.Hooks.sshSkipsProxy(c)...)
	more, err := v.check(ctx, old, c, class, r)
	if err == nil {
		more = append(more, v.Hooks.tighteningWarnings(ctx, old, c)...)
	}
	return append(warnings, more...), err
}

// introduced is what validate refuses of c and not of old, so that a value an earlier release
// stored does not refuse every later write.
func introduced(old, c *clusterv1.Cluster, validate func(*clusterv1.Cluster) field.ErrorList) field.ErrorList {
	errs := validate(c)
	if old == nil || len(errs) == 0 {
		return errs
	}
	had := validate(old)
	return slices.DeleteFunc(errs, func(e *field.Error) bool {
		return slices.ContainsFunc(had, func(h *field.Error) bool { return h.Error() == e.Error() })
	})
}

// validateRestoreOverRestore refuses a different etcd restore request while one is unfinished, as the
// interface does: the controller would start the new one with a fresh status and lose what the
// first one paused. Taking the request away, as the controller does at the end, is no new request.
func validateRestoreOverRestore(old, c *clusterv1.Cluster) field.ErrorList {
	next := c.Annotations[EtcdRestoreAnnotation]
	if old == nil || next == "" || next == old.Annotations[EtcdRestoreAnnotation] || !RestoreInProgress(old) {
		return nil
	}
	return field.ErrorList{field.Forbidden(field.NewPath("metadata", "annotations").Key(EtcdRestoreAnnotation), "an etcd restore is already running")}
}

// specWithPaused is spec with its paused field set to paused.
func specWithPaused(spec *clusterv1.ClusterSpec, paused *bool) clusterv1.ClusterSpec {
	out := *spec.DeepCopy()
	out.Paused = paused
	return out
}

const uncheckedChange = "Proxmox VE did not answer, so this change was not fully checked against it"

// check holds a cluster to every rule it can be checked against at admission.
// It returns, as warnings, what it judges without refusing.
func (v *ClusterValidator) check(ctx context.Context, old, c *clusterv1.Cluster, class *clusterv1.ClusterClass, r Rancher) (admission.Warnings, error) {
	errs := validateTopology(old, c)
	topology := field.NewPath("spec", "topology")
	pinned := v.validatePinned(ctx, old, c)
	// One budget and one set of reads for every check of Proxmox VE, inside the webhook's timeout.
	pveCtx, cancel := v.Hooks.admissionContext(ctx)
	defer cancel()
	reads := v.Hooks.reads()
	errs = append(errs, v.validateNodeNIC(pveCtx, old, c)...)
	firewallErrs, firewallWarnings := v.validateFirewall(pveCtx, reads, old, c)
	errs = append(errs, firewallErrs...)
	errs = append(errs, v.validateNodeOSTemplatesAndFits(pveCtx, reads, old, c, class)...)
	errs = append(errs, v.validateNUMA(pveCtx, reads, old, c, class)...)
	warnings := slices.Concat(firewallWarnings, v.Hooks.memoryShort(pveCtx, reads, old, c, class))
	errs = append(errs, v.validateSettings(pveCtx, reads, old, c, class)...)
	if err := checkControlPlaneSize(old, c, class); err != nil {
		errs = append(errs, field.Forbidden(topology, err.Error()))
	}
	if err := checkAddonRoom(old, c, class); err != nil {
		errs = append(errs, field.Forbidden(topology, err.Error()))
	}
	if r.Install {
		errs = append(errs, v.validateRancher(ctx, old, c, class)...)
	}
	errs = append(errs, append(validateClusterMesh(old, c), v.validateCiliumClusterIDFree(ctx, old, c)...)...)
	errs = append(errs, slices.Concat(validateFamilies(old, c), validateRanges(old, c, class))...)
	errs = append(errs, v.validateVMIDRange(pveCtx, reads, old, c, class)...)
	errs = append(errs, validateTimeServers(c)...)
	if err := checkLogs(c); err != nil {
		errs = append(errs, field.Forbidden(topology.Child("variables").Key(logsAddon), err.Error()))
	}
	if err := checkBackups(old, c, class); err != nil {
		errs = append(errs, field.Invalid(topology.Child("variables").Key(backupsVariable), backupsVariable, err.Error()))
	} else if err := checkBackupSources(ctx, v.Hooks.Reader, old, c); err != nil {
		errs = append(errs, field.Invalid(topology.Child("variables").Key(backupsVariable), backupsVariable, err.Error()))
	}
	errs = append(errs, slices.Concat(introduced(old, c, validateCertificates), validateMonitoring(c))...)
	errs = append(errs, slices.Concat(validateOIDC(c), introduced(old, c, validateGitOps), v.validateGitOpsRight(ctx, old, c))...)
	errs = append(errs, validateEgress(c)...)
	errs = append(errs, validateNodeSite(old, c, time.Now())...)
	errs = append(errs, validateUpgradeWindow(old, c)...)
	errs = append(errs, validateAddonSettings(c)...)
	errs = append(errs, v.validateNodeCustomisation(ctx, old, c)...)
	errs = append(errs, validateAutoscaling(old, c, v.Hooks.ManagementAPI)...)
	errs = append(errs, validateHostOutageGrace(c)...)
	errs = append(errs, validateEtcd(old, c, class, v.Hooks.now())...)
	errs = append(errs, v.validateAddressesAndTalos(ctx, old, c)...)
	errs = append(errs, v.validateGrants(old, c, class)...)
	if len(errs) == 0 {
		errs = pinned()
	}
	// The creation hook judges a new cluster again, but nothing judges a change.
	if old != nil && reads.skipped {
		warnings = append(warnings, uncheckedChange)
	}
	return warnings, invalid(c, errs)
}

// validateAddressesAndTalos holds a cluster to its node addresses, Talos release and BGP settings.
func (v *ClusterValidator) validateAddressesAndTalos(ctx context.Context, old, c *clusterv1.Cluster) field.ErrorList {
	var errs field.ErrorList
	topology := field.NewPath("spec", "topology")
	if err := checkNodeAddresses(old, c); err != nil {
		errs = append(errs, field.Forbidden(topology.Child("variables").Key(networkVariable), err.Error()))
	}
	if err := checkTalos(old, c); err != nil {
		errs = append(errs, field.Forbidden(topology.Child("variables").Key(TalosVersionVariable), err.Error()))
	}
	if err := checkBGP(c); err != nil {
		errs = append(errs, field.Invalid(topology.Child("variables").Key(loadBalancerVariable), loadBalancerVariable, err.Error()))
	}
	if addressesChanged(old, c) {
		if err := v.Hooks.checkAddresses(ctx, c); err != nil {
			errs = append(errs, field.Forbidden(topology.Child("variables").Key(networkVariable), err.Error()))
		}
	}
	return errs
}

// invalid is Invalid, not the plain denial a validator's error becomes, so that the interface shows
// the reason as it does the API server's own validation.
func invalid(c *clusterv1.Cluster, errs field.ErrorList) error {
	if len(errs) == 0 {
		return nil
	}
	return apierrors.NewInvalid(clusterv1.GroupVersion.WithKind("Cluster").GroupKind(), c.Name, errs) //nolint:wrapcheck // made here, not passed on
}

// rangesFixed is the refusal of a change to a cluster's pod or service ranges.
const rangesFixed = "set when the cluster is created, and cannot change"

// validateRanges holds a new cluster's pod and service ranges to checkRanges, and refuses any change
// to them later: the distributions take them as the nodes start, so new ranges would replace every
// node and leave the running pods on the old ones. Unset, the network is the class's schema's to
// refuse.
func validateRanges(old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) field.ErrorList {
	if old != nil {
		var errs field.ErrorList
		network := field.NewPath("spec", "clusterNetwork")
		if !slices.Equal(old.Spec.ClusterNetwork.Pods.CIDRBlocks, c.Spec.ClusterNetwork.Pods.CIDRBlocks) {
			errs = append(errs, field.Forbidden(network.Child("pods", "cidrBlocks"), rangesFixed))
		}
		if !slices.Equal(old.Spec.ClusterNetwork.Services.CIDRBlocks, c.Spec.ClusterNetwork.Services.CIDRBlocks) {
			errs = append(errs, field.Forbidden(network.Child("services", "cidrBlocks"), rangesFixed))
		}
		return errs
	}
	if _, set, _ := optionalVariable[nodeNetwork](c, networkVariable); !set {
		return nil
	}
	if err := checkRanges(c, class); err != nil {
		return field.ErrorList{field.Invalid(field.NewPath("spec", "clusterNetwork"), c.Spec.ClusterNetwork, err.Error())}
	}
	return nil
}

// validatePinned holds an RKE2 or k3s cluster to a release that is pinned or whose checksums read,
// when it is created or its version changes. The checksums are kept, so that its nodes need no second
// read, except on a dry run. The read starts at once and what it returns gives the verdict.
func (v *ClusterValidator) validatePinned(ctx context.Context, old, c *clusterv1.Cluster) func() field.ErrorList {
	version := c.Spec.Topology.Version
	if v.Hooks.Releases == nil || (old != nil && old.Spec.Topology.Version == version) || distributionReleaseOf(version) == nil {
		return func() field.ErrorList { return nil }
	}
	pinned := v.Hooks.Releases.pinning(ctx, version)
	return func() field.ErrorList {
		if _, err := pinned(); err != nil {
			return field.ErrorList{field.Invalid(field.NewPath("spec", "topology", "version"), version, err.Error())}
		}
		return nil
	}
}

// validateNodeOS checks the node OS when it changes, and when the nodes the cluster may use do, which
// may leave none whose CPU runs it.
func (v *ClusterValidator) validateNodeOS(ctx context.Context, reads *pveReads, old, c *clusterv1.Cluster) field.ErrorList {
	if old != nil && !variableChanged(old, c, NodeOSVariable) && !variableChanged(old, c, allowedNodesVariable) {
		return nil
	}
	if err := reads.admit(ctx, v.Hooks.checkNodeOS(ctx, reads, c)); err != nil {
		return field.ErrorList{field.Forbidden(field.NewPath("spec", "topology", "variables").Key(NodeOSVariable), err.Error())}
	}
	return nil
}

// validateSettings holds a cluster's placement, and the settings that say where its VMs and API
// address are, to the rules the interface holds them to.
func (v *ClusterValidator) validateSettings(ctx context.Context, reads *pveReads, old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) field.ErrorList {
	errs := validateFixed(old, c, class)
	errs = append(errs, v.validatePlacement(ctx, reads, old, c, class)...)
	errs = append(errs, v.validateAllowedNodes(ctx, reads, old, c)...)
	return append(errs, v.validateVLAN(ctx, reads, old, c)...)
}

// validatePlacement holds a cluster to a storage the management cluster gives rights on, and to
// storage, bridge and templates that reach some node it may use, when it is created or the storage,
// the network, the nodes or the node OS change.
func (v *ClusterValidator) validatePlacement(ctx context.Context, reads *pveReads, old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) field.ErrorList {
	variables := field.NewPath("spec", "topology", "variables")
	var errs field.ErrorList
	if old == nil || variableChanged(old, c, "storage") || variableChanged(old, c, StorageClassesVariable) {
		if err := checkStorageListed(c, class); err != nil {
			errs = append(errs, field.Forbidden(variables.Key("storage"), err.Error()))
		}
	}
	if old == nil || variableChanged(old, c, StorageClassesVariable) {
		if err := checkStorageClasses(c); err != nil {
			errs = append(errs, field.Forbidden(variables.Key(StorageClassesVariable), err.Error()))
		}
	}
	if old != nil && !slices.ContainsFunc([]string{"storage", StorageClassesVariable, allowedNodesVariable, NodeOSVariable, networkVariable}, func(name string) bool { return variableChanged(old, c, name) }) {
		return errs
	}
	if err := reads.admit(ctx, v.Hooks.checkPlacement(ctx, reads, c)); err != nil {
		errs = append(errs, field.Forbidden(variables.Key(allowedNodesVariable), err.Error()))
	}
	return errs
}

// validateNUMA checks the machines' cores against the templates' NUMA when a cluster is created and
// when what sizes its machines or picks their templates changes.
func (v *ClusterValidator) validateNUMA(ctx context.Context, reads *pveReads, old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) field.ErrorList {
	if old != nil && !machinesChanged(old, c) {
		return nil
	}
	if err := reads.admit(ctx, v.Hooks.checkNUMA(ctx, reads, c, class)); err != nil {
		return field.ErrorList{field.Forbidden(field.NewPath("spec", "topology"), err.Error())}
	}
	return nil
}

// machinesChanged tells whether the update changes what sizes the machines or which templates they
// are cloned from.
func machinesChanged(old, c *clusterv1.Cluster) bool {
	return variableChanged(old, c, "controlPlaneMachine") || variableChanged(old, c, "workerMachine") ||
		variableChanged(old, c, NodeOSVariable) || !reflect.DeepEqual(old.Spec.Topology.ControlPlane.Variables, c.Spec.Topology.ControlPlane.Variables) ||
		!reflect.DeepEqual(old.Spec.Topology.Workers, c.Spec.Topology.Workers)
}

// validateGrants holds the privileges a cluster asks for beyond its pool to what the management
// cluster allows, when the variables that ask for them change.
func (v *ClusterValidator) validateGrants(old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) field.ErrorList {
	var errs field.ErrorList
	variables := field.NewPath("spec", "topology", "variables")
	if old == nil || variableChanged(old, c, csiVariable) || variableChanged(old, c, "storage") {
		if err := v.Hooks.checkVolumeSnapshots(c, class); err != nil {
			errs = append(errs, field.Forbidden(variables.Key(csiVariable), err.Error()))
		}
	}
	if old == nil || variableChanged(old, c, ccmVariable) {
		if err := v.Hooks.checkSysAudit(c); err != nil {
			errs = append(errs, field.Forbidden(variables.Key(ccmVariable), err.Error()))
		}
	}
	return errs
}

// validateRancher holds a cluster that installs Rancher to what Rancher needs.
func (v *ClusterValidator) validateRancher(ctx context.Context, old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) field.ErrorList {
	switchedOn := old == nil
	if old != nil {
		was, err := rancherOf(old)
		switchedOn = err == nil && !was.Install
	}
	var errs field.ErrorList
	topology := field.NewPath("spec", "topology")
	if switchedOn {
		if err := v.Hooks.checkRancher(ctx, c, c.Spec.Topology.Version); err != nil {
			errs = append(errs, field.Forbidden(topology.Child("variables"), err.Error()))
		}
	}
	if err := checkRancherNodes(c, class); err != nil && (switchedOn || checkRancherNodes(old, class) == nil) {
		errs = append(errs, field.Forbidden(topology, err.Error()))
	}
	return errs
}

// validateClusterMesh holds a cluster to what Cilium takes: a name of at most 32 characters for a
// new cluster that runs it, Cluster Mesh only beside it, peers other than the cluster itself, and a
// Cilium cluster id that stays once given.
func validateClusterMesh(old, c *clusterv1.Cluster) field.ErrorList {
	var errs field.ErrorList
	cni, _, err := optionalVariable[string](c, "cni")
	if err != nil {
		return field.ErrorList{field.Invalid(field.NewPath("spec", "topology", "variables"), "cni", err.Error())}
	}
	if old == nil && cni == cniCilium && len(c.Name) > MaxCiliumClusterName {
		errs = append(errs, field.TooLong(field.NewPath("metadata", "name"), c.Name, MaxCiliumClusterName))
	}
	mesh, _, err := optionalVariable[ClusterMesh](c, clusterMeshVariable)
	variables := field.NewPath("spec", "topology", "variables").Key(clusterMeshVariable)
	switch {
	case err != nil:
		errs = append(errs, field.Invalid(variables, clusterMeshVariable, err.Error()))
	case mesh.Enabled && cni != cniCilium:
		errs = append(errs, field.Forbidden(variables, "Cluster Mesh needs Cilium, and this cluster runs "+cmp.Or(cni, "its distribution's own CNI")))
	case slices.Contains(mesh.Peers, c.Name):
		errs = append(errs, field.Invalid(variables.Child("peers"), c.Name, "a cluster cannot list itself"))
	}
	return append(errs, validateCiliumClusterID(old, c)...)
}

// validateCiliumClusterID keeps a Cilium cluster id once given, since Cluster Mesh peers know the
// cluster by it.
func validateCiliumClusterID(old, c *clusterv1.Cluster) field.ErrorList {
	if old == nil {
		return nil
	}
	if was, ok := old.Annotations[CiliumClusterIDAnnotation]; ok && c.Annotations[CiliumClusterIDAnnotation] != was {
		return field.ErrorList{field.Forbidden(field.NewPath("metadata", "annotations").Key(CiliumClusterIDAnnotation),
			"the Cilium cluster id cannot change once set")}
	}
	return nil
}

// validateCiliumClusterIDFree refuses a Cilium cluster id, given on creation or added later, that
// another cluster of the namespace holds, since Cluster Mesh would refuse the pair for good.
func (v *ClusterValidator) validateCiliumClusterIDFree(ctx context.Context, old, c *clusterv1.Cluster) field.ErrorList {
	id, ok := c.Annotations[CiliumClusterIDAnnotation]
	if !ok || old != nil && old.Annotations[CiliumClusterIDAnnotation] == id {
		return nil
	}
	path := field.NewPath("metadata", "annotations").Key(CiliumClusterIDAnnotation)
	list := &clusterv1.ClusterList{}
	if err := v.Hooks.Reader.List(ctx, list, client.InNamespace(c.Namespace)); err != nil {
		return field.ErrorList{field.InternalError(path, fmt.Errorf("listing the clusters of namespace %s: %w", c.Namespace, err))}
	}
	for i := range list.Items {
		if other := &list.Items[i]; other.Name != c.Name && other.Annotations[CiliumClusterIDAnnotation] == id {
			return field.ErrorList{field.Forbidden(path, fmt.Sprintf("cluster %s already has Cilium cluster id %s", other.Name, id))}
		}
	}
	return nil
}

// validateEgress holds a cluster's egressProxy to checkEgress.
func validateEgress(c *clusterv1.Cluster) field.ErrorList {
	path := field.NewPath("spec", "topology", "variables").Key(egressVariable)
	v, _, err := optionalVariable[EgressProxy](c, egressVariable)
	if err != nil {
		return field.ErrorList{field.Invalid(path, nil, err.Error())}
	}
	if err := checkEgress(&v); err != nil {
		return field.ErrorList{field.Invalid(path, nil, err.Error())}
	}
	return nil
}

// SSHSkipsProxy warns that Git over SSH goes direct, as an HTTP proxy does not carry it.
const SSHSkipsProxy = "SSH does not go through the proxy. The GitOps repository's server must be reachable directly."

// sshSkipsProxy warns, without refusing, when a proxy applies to the cluster and its GitOps
// repository is an ssh:// one.
func (h *Hooks) sshSkipsProxy(c *clusterv1.Cluster) admission.Warnings {
	g, _, err := optionalVariable[GitOps](c, gitopsVariable)
	if err != nil || !g.Enabled || !g.sshURL() {
		return nil
	}
	proxy, _, err := optionalVariable[EgressProxy](c, egressVariable)
	if err != nil {
		return nil
	}
	if !h.Egress.resolve(c, &proxy).on() {
		return nil
	}
	return admission.Warnings{SSHSkipsProxy}
}

// validateGitOps holds a cluster's GitOps to the host keys of its repository, which a repository
// reached over SSH has to give, and to the identity provider its web interface signs in with:
// Flux's, and Argo CD's administrators, need the cluster's first OIDC provider.
func validateGitOps(c *clusterv1.Cluster) field.ErrorList {
	path := field.NewPath("spec", "topology", "variables").Key(gitopsVariable)
	g, _, err := optionalVariable[GitOps](c, gitopsVariable)
	if err != nil {
		return field.ErrorList{field.Invalid(path, nil, err.Error())}
	}
	var errs field.ErrorList
	if g.Enabled && g.sshURL() && g.KnownHosts != "" {
		if hostsErr := checkKnownHosts(g.KnownHosts, g.Repository.URL); hostsErr != nil {
			errs = append(errs, field.Invalid(path.Child("knownHosts"), nil, hostsErr.Error()))
		}
	}
	if g.Enabled && g.knownHostsNeeded() && g.KnownHosts == "" {
		errs = append(errs, field.Required(path.Child("knownHosts"),
			"a repository reached over SSH needs its host's keys as known_hosts lines; Kubehenge does not read them from the network"))
	}
	if g.Enabled && g.Repository.CABundle != "" {
		if caErr := g.checkRepositoryCA(); caErr != nil {
			errs = append(errs, field.Invalid(path.Child("repository", "caBundle"), nil, caErr.Error()))
		}
	}
	if g.Enabled {
		errs = append(errs, g.checkSecretNames(path)...)
	}
	if !g.Enabled || (!g.UI && len(g.Admins) == 0) {
		return errs
	}
	provider, err := signInProvider(c)
	if err != nil {
		return append(errs, field.Invalid(field.NewPath("spec", "topology", "variables").Key("oidc"), nil, err.Error()))
	}
	if provider != nil {
		return errs
	}
	if g.UI {
		return append(errs, field.Forbidden(path.Child("ui"), "Flux's web interface needs an OIDC provider. Add one to the cluster"))
	}
	return append(errs, field.Forbidden(path.Child("admins"), "Argo CD administrators need an OIDC provider. Add one to the cluster"))
}
