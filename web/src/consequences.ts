import { backupDeleted } from "./backup-runs";
import { effects } from "./plan-rows";
import type { AssistantRequest } from "./requests-api";
import type { Cluster } from "./types";

// What a confirmed change does, as its dialog and the approval card both say it.
export const undone = "This can't be undone.";
export const clusterDeleted = `Deletes its machines and persistent volumes, and removes it from Rancher. ${undone}`;
export const etcdRestored = "Restores the cluster's state, not its volumes.";
export const upgradedInPlace = "Upgrades the nodes in place, one at a time.";
export const controlPlaneReplaced =
  "Deletes the VM and its disks, then adds a new control-plane node. Waits while etcd would lose its majority.";
export const workerReplaced = "Drains the node, deletes the VM and its disks, then adds a new worker.";
export const machineRemoved = "Drains the node and deletes the VM and its disks.";
export const machineForgotten = "Forgets the machine, not its VM. Delete the VM in Proxmox VE yourself if it remains.";

export const installerCertificate = "Goes back to the certificate the installer made, which replaces the current one.";
export const selfSignedCertificate = "Makes a certificate the appliance signs itself. Browsers warn about it.";
export const certificateReplaced = "Replaces the certificate in use.";
export const credentialDeleted = "What uses it stops working.";
export const changesSinceLost = "Changes to clusters since then are lost.";
export const managementRemoved = "Deletes the management cluster, templates, pools, users and roles.";
export const newerUndone = "The next apply undoes the newer changes.";

const certificates: Partial<Record<string, string>> = {
  installer: installerCertificate,
  "self-signed": selfSignedCertificate,
};

// A change of the appliance says what it does by the value the preview names.
function applianceConsequence(q: AssistantRequest): string | undefined {
  const change = (name: string): string | undefined => q.preview.changes?.find((c) => c.name === name)?.new;
  const certificate = change("certificate");
  if (certificate !== undefined) {
    return certificates[certificate] ?? certificateReplaced;
  }
  if (q.action === "change_credential") {
    return q.preview.changes?.some((c) => c.new === "removed") === true ? credentialDeleted : undefined;
  }
  if (change("managed by") !== undefined) {
    return newerUndone;
  }
  return change("state") === "imported" ? "Loads the exported state into this appliance." : undefined;
}

const fixed: Partial<Record<string, string>> = {
  recover_management_cluster: `Restores etcd from a snapshot. ${changesSinceLost}`,
  remove_management_cluster: managementRemoved,
  continue_upgrade: upgradedInPlace,
  delete_backup: backupDeleted,
  delete_cluster: clusterDeleted,
  delete_template: undone,
  forget_machine: machineForgotten,
  remove_nodes: machineRemoved,
  restore_etcd: etcdRestored,
};

/** consequenceOf is what approving a request does, where its dialog has a sentence for it. */
export function consequenceOf(q: AssistantRequest, clusters: Cluster[]): string | undefined {
  const cluster = clusters.find((c) => q.clusters?.includes(`${c.namespace}/${c.name}`) === true);
  if (q.action === "upgrade_cluster" && cluster !== undefined) {
    return cluster.distribution === "talos" ? upgradedInPlace : `${effects.all}.`;
  }
  if (q.action === "replace_machine") {
    return q.preview.controlPlane === true ? controlPlaneReplaced : workerReplaced;
  }
  return fixed[q.action ?? ""] ?? applianceConsequence(q);
}
