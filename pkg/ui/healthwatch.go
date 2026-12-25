package ui

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// watchAttention adds what Kubehenge's controller found watching the cluster, as conditions on the
// Cluster, so that the page says what kubectl does.
func watchAttention(c *clusterv1.Cluster, a *attention) {
	if cond := trueCondition(c, provisioner.RollStalledCondition); cond != nil {
		severity := severityWarning
		if cond.Reason == provisioner.RollStalledUnreachable {
			severity = severityError
		}
		a.add(severity, sectionControlPlane, "Control-plane roll stalled", provisioner.RollStallHead(cond.Message), cond.LastTransitionTime.Time)
	}
	if cond := trueCondition(c, provisioner.QuorumLostCondition); cond != nil {
		a.add(severityError, sectionControlPlane, "Control-plane quorum lost", provisioner.QuorumLostHead(cond.Message), cond.LastTransitionTime.Time)
	}
	if cond := trueCondition(c, provisioner.DeletionStalledCondition); cond != nil && !provisioner.Abandoned(c) {
		a.add(severityWarning, sectionClusterAPI, "Deletion stalled", provisioner.DeletionStallHead(cond.Message), cond.LastTransitionTime.Time)
	}
	if cond := trueCondition(c, provisioner.UpgradeHeldCondition); cond != nil {
		severity, what := severityWarning, "Upgrade held"
		switch cond.Reason {
		case provisioner.UpgradeHeldRancherKubernetes, provisioner.UpgradeHeldRancherElsewhere:
			what = "Upgrade held for Rancher"
		case provisioner.UpgradeHeldTalosUpgrade:
			severity, what = severityProgress, "Upgrade waits for Talos"
		}
		a.add(severity, sectionClusterAPI, what, cond.Message, cond.LastTransitionTime.Time)
	}
	templateAttention(c, a)
	talosFailedAttention(c, a)
	addonWaitAttention(c, a)
	if cond := trueCondition(c, provisioner.NodeCustomisationCondition); cond != nil {
		a.add(severityWarning, sectionClusterAPI, "Node customisation misses a reference", cond.Message, cond.LastTransitionTime.Time)
	}
	versionAttention(c, a)
	if cond := trueCondition(c, provisioner.CertificatesCondition); cond != nil {
		if cond.Reason == provisioner.CertificatesRenewing {
			a.add(severityProgress, sectionNodes, "Renewing certificates", provisioner.CertificatesHead(cond.Message), cond.LastTransitionTime.Time)
		} else {
			a.add(severityWarning, sectionNodes, "Certificates expire", provisioner.CertificatesSummary(cond.Message), cond.LastTransitionTime.Time)
		}
	}
	if cond := trueCondition(c, provisioner.EtcdLatencyCondition); cond != nil {
		a.add(severityWarning, sectionControlPlane, "etcd disk slow", provisioner.EtcdLatencySummary(cond.Message), cond.LastTransitionTime.Time)
	}
	vmAttention(c, a)
	if cond := trueCondition(c, provisioner.StorageCondition); cond != nil {
		severity, what := severityWarning, "Storage nearly full"
		if cond.Reason == provisioner.StorageFull {
			severity, what = severityError, "Storage full"
		}
		a.add(severity, sectionVolumes, what, provisioner.StorageSummary(cond.Message), cond.LastTransitionTime.Time)
	}
}

// ingressCertificateDocs is the troubleshooting entry for a default certificate cert-manager does not issue.
const ingressCertificateDocs = "https://kubehenge.dev/troubleshooting#the-default-certificate-is-not-issued"

// gitOpsDocs is the troubleshooting entry for a repository that does not sync.
const gitOpsDocs = "https://kubehenge.dev/troubleshooting#gitops"

// addonWaitAttention adds the add-ons the controller holds back: those another install of their
// software blocks, and those that wait, with every line of what they wait for.
func addonWaitAttention(c *clusterv1.Cluster, a *attention) {
	if cond := trueCondition(c, provisioner.AddonConflictCondition); cond != nil {
		a.add(severityWarning, sectionAddons, "Add-on conflict", cond.Message, cond.LastTransitionTime.Time)
	}
	if cond := trueCondition(c, provisioner.AddonsWaitingCondition); cond != nil {
		severity, what := severityProgress, "Add-ons wait"
		switch cond.Reason {
		case provisioner.AddonsWaitingForCertManager:
			what = "Add-ons wait for cert-manager"
		case provisioner.AddonsWaitingGatewayAPIMissing:
			severity, what = severityWarning, "Add-ons wait for cert-manager"
		case provisioner.AddonsWaitingVolumeMissing:
			severity, what = severityWarning, "Add-ons wait for a volume"
		case provisioner.AddonsWaitingCredentialMissing:
			severity, what = severityWarning, "Add-ons wait for a credential"
		}
		a.add(severity, sectionAddons, what, cond.Message, cond.LastTransitionTime.Time)
	}
	if cond := trueCondition(c, provisioner.IngressCertificateNotReadyCondition); cond != nil {
		a.add(severityWarning, sectionAddons, "Certificate not issued", cond.Message, cond.LastTransitionTime.Time)
		(*a)[len(*a)-1].Docs = ingressCertificateDocs
	}
	if cond := trueCondition(c, provisioner.GitOpsNotSyncedCondition); cond != nil {
		a.add(severityWarning, sectionAddons, "Repository not synced", cond.Message, cond.LastTransitionTime.Time)
		(*a)[len(*a)-1].Docs = gitOpsDocs
	}
	stepAttention(c, a, provisioner.GatewayAPIReadyCondition, "Gateway API")
	stepAttention(c, a, provisioner.RancherRegisteredCondition, "Rancher registration")
}

// stepAttention adds a step of the cluster's add-ons whose condition is False, as waiting or
// failed. A True or absent condition adds nothing.
func stepAttention(c *clusterv1.Cluster, a *attention, kind, step string) {
	cond := meta.FindStatusCondition(c.Status.Conditions, kind)
	if cond == nil || cond.Status != metav1.ConditionFalse {
		return
	}
	severity, what := severityProgress, step+" waits"
	if cond.Reason == provisioner.GatewayAPIFailedReason || cond.Reason == provisioner.RancherFailedReason {
		severity, what = severityWarning, step+" failed"
	}
	a.add(severity, sectionAddons, what, cond.Message, cond.LastTransitionTime.Time)
}

// vmAttention adds what the machines' VMs and their Proxmox VE hosts say.
func vmAttention(c *clusterv1.Cluster, a *attention) {
	if cond := trueCondition(c, provisioner.VMsCondition); cond != nil {
		severity := severityWarning
		if cond.Reason == provisioner.VMsIOError || cond.Reason == provisioner.VMsPanicked {
			severity = severityError
		}
		a.add(severity, sectionNodes, vmTitles[cond.Reason], cond.Message, cond.LastTransitionTime.Time)
	}
	hostAttention(c, a)
	upgradeAttention(c, a)
	if cond := trueCondition(c, provisioner.VMsMissingCondition); cond != nil {
		a.add(severityError, sectionNodes, "VMs missing", cond.Message, cond.LastTransitionTime.Time)
	}
}

// templateAttention adds what a template on a down node means for the cluster.
func templateAttention(c *clusterv1.Cluster, a *attention) {
	if cond := trueCondition(c, provisioner.TemplateNodeDownCondition); cond != nil {
		a.add(severityWarning, sectionNodes, "Template node down", cond.Message, cond.LastTransitionTime.Time)
	}
	if cond := trueCondition(c, provisioner.TemplateMissingCondition); cond != nil {
		severity, what := severityProgress, "Template building"
		switch cond.Reason {
		case provisioner.HealWaiting:
			what = "Template waits to build"
		case provisioner.HealFailed:
			severity, what = severityWarning, "Template build failed"
		case provisioner.HealOff:
			severity, what = severityWarning, "Template refresh off"
		}
		a.add(severity, sectionNodes, what, cond.Message, cond.LastTransitionTime.Time)
	}
	if cond := trueCondition(c, provisioner.NodeImageHeldCondition); cond != nil {
		a.add(severityWarning, sectionNodes, "Node image refresh held", cond.Message, cond.LastTransitionTime.Time)
	}
}

// hostAttention adds what the Proxmox VE hosts and storage under the cluster do to it: machines
// whose replacement waits for a host, and storage that is gone.
func hostAttention(c *clusterv1.Cluster, a *attention) {
	if cond := trueCondition(c, provisioner.RemediationHeldCondition); cond != nil {
		a.add(severityWarning, sectionNodes, "Replacement waits", cond.Message, cond.LastTransitionTime.Time)
	}
	if cond := trueCondition(c, provisioner.StorageUnavailableCondition); cond != nil {
		a.add(severityError, sectionVolumes, "Storage unavailable", provisioner.MessageHead(cond.Message), cond.LastTransitionTime.Time)
	}
}

// versionAttention adds what the controller found about the cluster's Kubernetes version: that it
// is out of support, and that an automatic upgrade waits.
func versionAttention(c *clusterv1.Cluster, a *attention) {
	if cond := trueCondition(c, provisioner.KubernetesOutOfSupportCondition); cond != nil {
		a.add(severityWarning, sectionControlPlane, outOfSupportWhat, cond.Message, cond.LastTransitionTime.Time)
	}
	if cond := trueCondition(c, provisioner.AutoUpgradeSkippedCondition); cond != nil {
		a.add(severityWarning, sectionClusterAPI, "Automatic upgrade waiting", reasonFirst(cond.Message), cond.LastTransitionTime.Time)
		(*a)[len(*a)-1].Accept = provisioner.SkippedTarget(cond.Message)
	}
}

func reasonFirst(message string) string {
	head, rest, waits := strings.Cut(message, " waits. ")
	if !waits {
		return message
	}
	reason, after, more := strings.Cut(rest, ". ")
	if !more {
		return rest + " " + head + " waits."
	}
	return reason + ". " + head + " waits. " + after
}

// pausedNoteAfter is how long a cluster stays paused before its Health page says so: a pause for a
// maintenance is no problem, a forgotten one holds back upgrades, renewals and replacements.
const pausedNoteAfter = 7 * 24 * time.Hour

// outOfSupportWhat is the Health item of a cluster on a Kubernetes minor older than any offered.
const outOfSupportWhat = "Kubernetes out of support"

// pausedAttention notes a cluster paused for pausedNoteAfter. Cluster API records when its Paused
// condition last changed.
func pausedAttention(c *clusterv1.Cluster, now time.Time, a *attention) {
	cond := trueCondition(c, clusterv1.PausedCondition)
	if cond == nil || !ptr.Deref(c.Spec.Paused, false) || now.Sub(cond.LastTransitionTime.Time) < pausedNoteAfter {
		return
	}
	since := cond.LastTransitionTime.UTC().Format(time.DateOnly)
	a.add(severityWarning, sectionClusterAPI, "Paused",
		"Paused since "+since+". Nothing upgrades, renews certificates or replaces machines while the cluster is paused.", cond.LastTransitionTime.Time)
}

// vmTitles name the worst state a cluster's VMs are in.
var vmTitles = map[string]string{
	provisioner.VMsIOError:  "VM disk error",
	provisioner.VMsPanicked: "VM crashed",
	provisioner.VMsStopped:  "VM stopped",
	provisioner.VMsPaused:   "VM paused",
}

// trueCondition is the cluster's condition of that type while it is true, else nil.
func trueCondition(c *clusterv1.Cluster, kind string) *metav1.Condition {
	cond := meta.FindStatusCondition(c.Status.Conditions, kind)
	if cond == nil || cond.Status != metav1.ConditionTrue {
		return nil
	}
	return cond
}

// talosFailedFormat reads the annotation of a failed Talos node upgrade: "<node> to <release> at
// <time>: <why>".
var talosFailedFormat = regexp.MustCompile(`(?s)^(\S+) to (\S+) at (\S+): (.*)$`)

// talosFailedAttention adds a failed Talos node upgrade, which holds the cluster's other nodes.
func talosFailedAttention(c *clusterv1.Cluster, a *attention) {
	text, failed := c.Annotations[provisioner.TalosUpgradeFailedAnnotation]
	if !failed {
		return
	}
	var since time.Time
	message := text
	if g := talosFailedFormat.FindStringSubmatch(text); g != nil {
		since, _ = time.Parse(time.RFC3339, g[3])
		message = fmt.Sprintf("Node %s did not take Talos %s: %s.", g[1], g[2], strings.TrimSuffix(g[4], "."))
	}
	a.add(severityWarning, sectionNodes, "Talos upgrade failed",
		message+" No node upgrades until Try again on the cluster's Summary, or until kubectl removes the annotation "+provisioner.TalosUpgradeFailedAnnotation+".", since)
}
