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

const fixed: Partial<Record<string, string>> = {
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
  return fixed[q.action ?? ""];
}
