package provisioner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/util/validation/field"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

type ClusterValidator struct {
	Hooks *Hooks
}

var _ admission.Validator[*clusterv1.Cluster] = &ClusterValidator{}

const validationBudget = 4500 * time.Millisecond

func (v *ClusterValidator) ValidateCreate(ctx context.Context, c *clusterv1.Cluster) (admission.Warnings, error) {
	return v.validate(ctx, nil, c)
}

func (v *ClusterValidator) ValidateUpdate(ctx context.Context, old, c *clusterv1.Cluster) (admission.Warnings, error) {
	return v.validate(ctx, old, c)
}

func (v *ClusterValidator) ValidateDelete(ctx context.Context, c *clusterv1.Cluster) (admission.Warnings, error) {
	if !Owns(c, v.Hooks.ClassNamespace) || !c.DeletionTimestamp.IsZero() {
		return nil, nil
	}
	if why := Busy(c); why != "" {
		return nil, apierrors.NewForbidden(clusterv1.GroupVersion.WithResource("clusters").GroupResource(), c.Name, errors.New(BusyRefusal(why))) //nolint:wrapcheck // made here, not passed on
	}
	if loss := ServicesDeletionLoss(c); loss != "" {
		return admission.Warnings{loss + v.Hooks.onlyInStore(ctx, c)}, nil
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
	if SwitchesCISOff(old, c) {
		warnings = append(warnings, CISSwitchedOff)
	}
	warnings = append(warnings, upgradeWarnings(old, c)...)
	warnings = append(warnings, v.Hooks.mirrorProxyWarnings(old, c)...)
	warnings = append(warnings, v.Hooks.sshSkipsProxy(c)...)
	warnings = append(warnings, v.Hooks.sharedArgoCDWarnings(ctx, c)...)
	more, err := v.check(ctx, old, c, class, r)
	if err == nil {
		more = append(more, v.Hooks.tighteningWarnings(ctx, old, c)...)
	}
	return append(warnings, more...), err
}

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

func validateRestoreOverRestore(old, c *clusterv1.Cluster) field.ErrorList {
	next := c.Annotations[EtcdRestoreAnnotation]
	if old == nil || next == "" || next == old.Annotations[EtcdRestoreAnnotation] || !RestoreInProgress(old) {
		return nil
	}
	return field.ErrorList{field.Forbidden(field.NewPath("metadata", "annotations").Key(EtcdRestoreAnnotation), "an etcd restore is already running")}
}

func specWithPaused(spec *clusterv1.ClusterSpec, paused *bool) clusterv1.ClusterSpec {
	out := *spec.DeepCopy()
	out.Paused = paused
	return out
}

const uncheckedChange = "Proxmox VE did not answer, so this change was not fully checked against it"

func (v *ClusterValidator) check(ctx context.Context, old, c *clusterv1.Cluster, class *clusterv1.ClusterClass, r Rancher) (admission.Warnings, error) {
	errs := validateTopology(old, c)
	topology := field.NewPath("spec", "topology")
	pinned := v.validatePinned(ctx, old, c)
	pveCtx, cancel := v.Hooks.admissionContext(ctx)
	defer cancel()
	reads := v.Hooks.reads()
	errs = append(errs, v.validateNodeNIC(pveCtx, old, c)...)
	firewallErrs, firewallWarnings := v.validateFirewall(pveCtx, reads, old, c)
	errs = append(errs, firewallErrs...)
	errs = append(errs, v.validateNodeOSTemplatesAndFits(pveCtx, reads, old, c, class)...)
	errs = append(errs, v.validateNUMA(pveCtx, reads, old, c, class)...)
	warnings := slices.Concat(firewallWarnings, v.Hooks.memoryShort(pveCtx, reads, old, c, class), cniMemoryWarnings(old, c, class))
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
	if err := v.Hooks.checkClusterBackups(ctx, old, c, class); err != nil {
		errs = append(errs, field.Invalid(topology.Child("variables").Key(backupsVariable), backupsVariable, err.Error()))
	} else if err := checkBackupSources(ctx, v.Hooks.Reader, old, c); err != nil {
		errs = append(errs, field.Invalid(topology.Child("variables").Key(backupsVariable), backupsVariable, err.Error()))
	}
	errs = append(errs, slices.Concat(introduced(old, c, validateCertificates), validateMonitoring(c))...)
	errs = append(errs, slices.Concat(validateOIDC(c), introduced(old, c, validateGitOps), introduced(old, c, validateSharedArgoCD), validateLeavingOwnArgoCD(old, c), v.validateGitOpsRight(ctx, old, c), v.validateTargetKeyRight(ctx, old, c))...)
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
	warnings = append(warnings, storeOnlyWarnings(old, c)...)
	replaced, err := v.Hooks.checkServices(ctx, old, c)
	if err != nil {
		errs = append(errs, field.Forbidden(field.NewPath("spec", "topology", "variables").Key(ServicesHostVariable), err.Error()))
	}
	if replaced != "" {
		warnings = append(warnings, replaced)
	}
	if len(errs) == 0 {
		errs = pinned()
	}
	if old != nil && reads.skipped {
		warnings = append(warnings, uncheckedChange)
	}
	return warnings, invalid(c, errs)
}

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

func invalid(c *clusterv1.Cluster, errs field.ErrorList) error {
	if len(errs) == 0 {
		return nil
	}
	return apierrors.NewInvalid(clusterv1.GroupVersion.WithKind("Cluster").GroupKind(), c.Name, errs) //nolint:wrapcheck // made here, not passed on
}

const rangesFixed = "set when the cluster is created, and cannot change"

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

func (v *ClusterValidator) validateNodeOS(ctx context.Context, reads *pveReads, old, c *clusterv1.Cluster) field.ErrorList {
	if old != nil && !variableChanged(old, c, NodeOSVariable) && !variableChanged(old, c, allowedNodesVariable) {
		return nil
	}
	if err := reads.admit(ctx, v.Hooks.checkNodeOS(ctx, reads, c)); err != nil {
		return field.ErrorList{field.Forbidden(field.NewPath("spec", "topology", "variables").Key(NodeOSVariable), err.Error())}
	}
	return nil
}

func (v *ClusterValidator) validateSettings(ctx context.Context, reads *pveReads, old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) field.ErrorList {
	errs := validateFixed(old, c, class)
	errs = append(errs, v.validatePlacement(ctx, reads, old, c, class)...)
	errs = append(errs, v.validateAllowedNodes(ctx, reads, old, c)...)
	return append(errs, v.validateVLAN(ctx, reads, old, c)...)
}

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
	if err := reads.admit(ctx, v.Hooks.checkPlacement(ctx, reads, old, c)); err != nil {
		errs = append(errs, field.Forbidden(variables.Key(allowedNodesVariable), err.Error()))
	}
	return errs
}

func (v *ClusterValidator) validateNUMA(ctx context.Context, reads *pveReads, old, c *clusterv1.Cluster, class *clusterv1.ClusterClass) field.ErrorList {
	if old != nil && !machinesChanged(old, c) {
		return nil
	}
	if err := reads.admit(ctx, v.Hooks.checkNUMA(ctx, reads, c, class)); err != nil {
		return field.ErrorList{field.Forbidden(field.NewPath("spec", "topology"), err.Error())}
	}
	return nil
}

func machinesChanged(old, c *clusterv1.Cluster) bool {
	return variableChanged(old, c, "controlPlaneMachine") || variableChanged(old, c, "workerMachine") ||
		variableChanged(old, c, NodeOSVariable) || !reflect.DeepEqual(old.Spec.Topology.ControlPlane.Variables, c.Spec.Topology.ControlPlane.Variables) ||
		!reflect.DeepEqual(old.Spec.Topology.Workers, c.Spec.Topology.Workers)
}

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

const SSHSkipsProxy = "SSH does not go through the proxy. The GitOps repository's server must be reachable directly."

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

const SharedArgoCDNotOffered = "The shared Argo CD waits for a services cluster that offers it. Until then an engine the cluster already runs stays."

func (h *Hooks) sharedArgoCDWarnings(ctx context.Context, c *clusterv1.Cluster) admission.Warnings {
	g, _, err := optionalVariable[GitOps](c, gitopsVariable)
	if err != nil || !g.on(sharedEngine) {
		return nil
	}
	var warnings admission.Warnings
	var ignored []string
	for _, setting := range []struct {
		name string
		set  bool
	}{
		{hostnameKey, g.Hostname != ""},
		{"tlsSecret", g.TLSSecret != ""},
		{"ui", g.UI},
		{"admins", len(g.Admins) > 0},
		{"signIn", g.SignIn.ClientID != "" || g.SignIn.ExistingSecret != "" || g.clientSecret() != gitAuthNone},
	} {
		if setting.set {
			ignored = append(ignored, "gitops."+setting.name)
		}
	}
	if len(ignored) > 0 {
		warnings = append(warnings, "The shared Argo CD ignores "+strings.Join(ignored, ", ")+": they set up an engine of the cluster's own.")
	}
	clusters := &clusterv1.ClusterList{}
	if err := h.Reader.List(ctx, clusters); err == nil && !OffersSharedArgoCD(ServicesHolder(clusters.Items, h.ClassNamespace)) {
		warnings = append(warnings, SharedArgoCDNotOffered)
	}
	return warnings
}

func validateSharedArgoCD(c *clusterv1.Cluster) field.ErrorList {
	variables := field.NewPath("spec", "topology", "variables")
	host, set, err := ServicesOf(c)
	if err != nil || !set {
		return nil
	}
	g, _, err := optionalVariable[GitOps](c, gitopsVariable)
	switch {
	case err != nil:
		return nil
	case g.on(sharedEngine):
		return field.ErrorList{field.Forbidden(variables.Key(gitopsVariable).Child("engine"), "the services cluster runs its own GitOps engine, not the shared Argo CD")}
	case host.GitOps && !g.on(argoCD):
		return field.ErrorList{field.Forbidden(variables.Key(ServicesHostVariable).Child("gitops"), "the shared Argo CD is the services cluster's own. Switch GitOps on with Argo CD")}
	}
	return nil
}

func validateLeavingOwnArgoCD(old, c *clusterv1.Cluster) field.ErrorList {
	if old == nil || !ChoosesShared(c) || ChoosesShared(old) ||
		!meta.IsStatusConditionTrue(old.Status.Conditions, OwnApplicationsCondition) {
		return nil
	}
	path := field.NewPath("spec", "topology", "variables").Key(gitopsVariable).Child("engine")
	return field.ErrorList{field.Forbidden(path, OwnApplications+". Remove them to move to the shared Argo CD")}
}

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
	if g.Enabled && g.Repository.CABundle != "" {
		if caErr := g.checkRepositoryCA(); caErr != nil {
			errs = append(errs, field.Invalid(path.Child("repository", "caBundle"), nil, caErr.Error()))
		}
	}
	if g.Enabled {
		errs = append(errs, g.checkSecretNames(path)...)
	}
	if !g.Enabled || g.on(sharedEngine) || (!g.UI && len(g.Admins) == 0) {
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
