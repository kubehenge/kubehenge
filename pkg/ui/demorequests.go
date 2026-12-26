package ui

import (
	"fmt"

	"github.com/kubehenge/kubehenge/pkg/assist"
)

const (
	demoOpsGrant       = "Ops terminal"
	demoDeskGrant      = "Desk editor"
	demoColleagueGrant = "Dana's terminal"

	demoWeb      = "web"
	demoPayments = "payments"
	demoLegacy   = "legacy"
	demoCI       = "ci"
)

func demoPreview(kind, name string) preview {
	p := preview{Read: []previewObject{{Kind: kind, Name: name, ResourceVersion: "1"}}}
	p.touch(kind, name)
	return p
}

func demoArgs(cluster string) assist.Args {
	return assist.Args{Namespace: demoNamespace, Cluster: cluster}
}

func demoRequests() []demoRequest {
	return append(demoFinishedRequests(), demoWaitingRequests()...)
}

func demoFinishedRequests() []demoRequest {
	worker := func(cluster string) string {
		return fmt.Sprintf("%s-%s-%s", cluster, workerPool, demoSuffix(cluster, workerPool, 0))
	}
	reboot := demoArgs(demoCI)
	reboot.Machine = worker(demoCI)
	remove := demoArgs(demoWeb)
	remove.Backup = "before-ingress-change"
	return []demoRequest{
		{
			grant: demoOpsGrant, action: "add_nodes", args: demoArgs("staging"), ago: demoExpiredAgo,
			reason:  "The load test on Friday needs a third worker.",
			preview: demoPreview(kindCluster, clusterKey(demoNamespace, "staging")),
		},
		{
			grant: demoOpsGrant, action: "back_up_cluster", args: demoArgs(demoWeb), ago: demoDoneAgo, end: assist.Done,
			reason:  "Backup before the certificate work this afternoon.",
			preview: demoPreview(kindCluster, clusterKey(demoNamespace, demoWeb)),
		},
		{
			grant: demoColleagueGrant, action: "reboot_machine", args: reboot, ago: demoFailedAgo, end: assist.Failed,
			reason:  "The node reports a kernel warning since this morning.",
			outcome: "The drain timed out: a disruption budget allowed no eviction.",
			preview: demoPreview(kindMachine, reboot.Machine),
		},
		{
			grant: demoDeskGrant, action: "delete_backup", args: remove, ago: demoRefusedAgo, end: assist.Refused,
			reason:  "The ingress change is in, so this backup can go.",
			note:    "Keep it until the change has run for a week.",
			preview: demoPreview("Backup", remove.Backup),
		},
		{
			grant: demoOpsGrant, action: "defragment_etcd", args: demoArgs(demoPayments), ago: demoUnknownAgo, end: assist.Unknown,
			reason:  "The etcd database is mostly free space.",
			outcome: "cut off by a restart",
			preview: demoPreview(kindCluster, clusterKey(demoNamespace, demoPayments)),
		},
	}
}

// demoWaitingRequests carry no preview where the demo can ask for them as an assistant does, which
// keeps what they show true of the sample clusters. The one that takes a secret is written out.
func demoWaitingRequests() []demoRequest {
	settings := demoArgs(demoPayments)
	settings.Body = fmt.Appendf(nil, `{"pools":{%q:{"machine":{"cores":4,"memoryMiB":32768,"diskGiB":80}}}}`, workerPool)

	rotate := demoPreview(kindSetting, "management cluster")
	rotate.change("proxmox.token", "kubehenge@pve!capmox", "kubehenge@pve!capmox-2")

	upgrade := demoArgs(demoWeb)
	upgrade.Version = "v1.37.2+rke2r1"

	return []demoRequest{
		{
			grant: demoDeskGrant, action: "change_settings", args: settings, ago: demoSettingsAgo,
			reason: "The payment workers ran out of memory twice last night.",
		},
		{
			grant: demoOpsGrant, action: "change_management_cluster", ago: demoSecretAgo, secret: true,
			args:   assist.Args{Body: []byte(`{"tokenId":"kubehenge@pve!capmox-2"}`)},
			reason: "The Proxmox VE token is due for rotation this week.", preview: rotate,
		},
		{
			grant: demoColleagueGrant, action: "delete_cluster", args: demoArgs(demoLegacy), ago: demoDeleteAgo,
			reason: "The last service moved off it on Monday.",
		},
		{
			grant: demoOpsGrant, action: "upgrade_cluster", args: upgrade, ago: demoUpgradeAgo,
			reason: "Patch release with a fix for the kubelet restarts.",
		},
	}
}
