package ui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"

	"github.com/kubehenge/kubehenge/pkg/provisioner"
)

// proxmoxAccessDocs is the troubleshooting entry for a Proxmox VE token that is refused or lacks a privilege.
const proxmoxAccessDocs = "https://kubehenge.dev/troubleshooting#a-proxmox-ve-token-is-refused-or-lacks-a-privilege"

// notReachableCommand cures a node's own certificate error. The interface words the same command
// wherever it names this fault.
const notReachableCommand = "pvecm updatecerts --force && systemctl restart pveproxy"

// notReachableDocs is the troubleshooting entry for a node that is online and does not answer.
const notReachableDocs = "https://kubehenge.dev/troubleshooting#a-node-is-online-but-not-reachable"

// upgradeAttention adds what the controller found of a Proxmox VE upgrade under way, which it
// records on the Cluster: nodes on different major versions, VMs with different interface sizes
// and HA rules that wait.
func upgradeAttention(c *clusterv1.Cluster, a *attention) {
	if groups := provisioner.ParseVersionNote(c.Annotations[provisioner.ProxmoxVersionsAnnotation]); len(groups) > 1 {
		majors := make([]string, len(groups))
		parts := make([]string, len(groups))
		for i, g := range groups {
			majors[i] = strconv.Itoa(g.Major)
			parts[i] = fmt.Sprintf("Proxmox VE %d: %s", g.Major, strings.Join(g.Nodes, ", "))
		}
		what := "Proxmox VE " + strings.Join(majors[:len(majors)-1], ", ") + " and " + majors[len(majors)-1] + " nodes in one cluster"
		a.add(severityWarning, sectionNodes, what,
			strings.Join(parts, ". ")+". New VMs prefer the oldest version.", time.Time{})
	}
	if sizes := provisioner.ParseNodeMTUs(c.Annotations[provisioner.NodeMTUsAnnotation]); len(sizes) > 1 {
		parts := make([]string, len(sizes))
		for i, s := range sizes {
			parts[i] = fmt.Sprintf("%s: %d", s.Node, s.MTU)
		}
		a.add(severityWarning, sectionNodes, "VMs differ in interface MTU",
			strings.Join(parts, ", ")+". Set the network's MTU so every node gets the same.", time.Time{})
	}
	if cond := trueCondition(c, provisioner.NodesSkippedCondition); cond != nil {
		for _, f := range provisioner.SkippedNodes(cond.Message) {
			*a = append(*a, nodeNotAnswering(f, cond.LastTransitionTime.Time))
		}
	}
	if cond := trueCondition(c, provisioner.ProxmoxAccessRefusedCondition); cond != nil {
		*a = append(*a, attentionView{
			Severity: severityError, Section: sectionNodes, What: tokenTitle(cond.Reason),
			Message: cond.Message, Since: cond.LastTransitionTime.Time, Docs: proxmoxAccessDocs,
		})
	}
	if cond := trueCondition(c, provisioner.HARulesPendingCondition); cond != nil {
		title := "HA rules wait for the Proxmox VE upgrade"
		if cond.Reason == provisioner.HAWriteRefusedReason {
			title = "Proxmox VE HA could not be set"
		}
		a.add(severityWarning, sectionNodes, title, cond.Message, cond.LastTransitionTime.Time)
	}
}

func nodeNotAnswering(f provisioner.NodeFault, since time.Time) attentionView {
	v := attentionView{
		Severity: severityError, Section: sectionNodes, What: f.Title(),
		Message: f.Reason + ".", Since: since, Docs: notReachableDocs,
	}
	if f.CertificateFailed() {
		v.Message, v.Command = "Proxmox VE cannot verify its certificate.", notReachableCommand
	}
	return v
}
