import { backupDeleted } from "./backup-runs";
import { blockOf } from "./blocked";
import { effects, scaledText } from "./plan-rows";
import { reverseOf } from "./request-words";
import type { AssistantRequest, Preview } from "./requests-api";
import type { Cluster } from "./types";

// What a confirmed change does, as its dialog and the approval card both say it.
export const undone = "This can't be undone.";
export function clusterDeleted(c: Cluster | undefined): string {
  const registered = c?.conditions.some((x) => x.type === "RancherRegistered") === true;
  const rancher = registered ? ", and removes it from Rancher" : "";
  return `Deletes its machines and persistent volumes${rancher}. ${undone}`;
}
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
export const interfaceRestarts =
  "The interface restarts for about a minute, then reloads itself. Clusters keep running.";
export const settingsApplied = "Applies the settings and brings the management cluster to them. Clusters keep running.";
export const memberSilent = "A member answers nothing while it is defragmented.";
export const etcdWiped = "Wipes etcd and reboots every control-plane node.";
export const controlPlanesButOne = "Replaces all control-plane nodes but one.";
export const apiDown = "The API is down until the first one is back.";
export const etcdResetToKept = "Resets etcd to the kept control plane and replaces the others.";
export const restoreKeeps = "What the cluster already has stays.";

/** rebootText says what a reboot does, and warns while the cluster is changing under it. */
export function rebootText(c: Cluster | undefined): string {
  const moving = c !== undefined && blockOf(c.blocked, "scale") !== undefined && !c.deleting;
  return moving
    ? "Shuts the VM down and starts it again. Its pods stop, and the change under way may stall."
    : "Shuts the VM down and starts it again. Its pods stop until the node is back.";
}

const counted: Partial<Record<string, (n: number) => string>> = {
  "control-plane": (n) => `Replaces ${n} control plane${n === 1 ? "" : "s"} one by one`,
  workers: (n) => `Replaces ${n} worker${n === 1 ? "" : "s"} one by one`,
  all: (n) => `Replaces all ${n} machines one by one`,
};

// What the plan says a change does to the machines, in the words of the plan's page.
function machinesConsequence({ effect, replaced = 0, added = 0, removed = 0 }: Preview): string | undefined {
  if (effect === undefined) {
    return undefined;
  }
  const scaled = scaledText(added, removed);
  if (effect === "none" || effect === "scales") {
    return `${scaled ?? effects[effect]}.`;
  }
  const replaces = `${(replaced > 0 ? counted[effect]?.(replaced) : undefined) ?? effects[effect]}.`;
  return scaled === undefined ? replaces : `${replaces} ${scaled}.`;
}

// An etcd restore says how it restores by the cluster's distribution.
function etcdRestoreConsequence(cluster: Cluster | undefined): string {
  if (cluster === undefined) {
    return etcdRestored;
  }
  return `${etcdRestored} ${cluster.distribution === "talos" ? etcdWiped : controlPlanesButOne} ${apiDown}`;
}

// Continuing a held upgrade upgrades the nodes. Waiting add-on changes leave them as they are.
function continueConsequence(q: AssistantRequest, cluster: Cluster | undefined): string | undefined {
  if (q.preview.touched?.some((t) => t.kind === "Add-on") === true) {
    return undefined;
  }
  return cluster === undefined || cluster.distribution === "talos" ? upgradedInPlace : `${effects.all}.`;
}

// The assistant's requests carry no expiry, so a token takes the default of a year.
function tokenConsequence({ changes, warnings }: Preview): string | undefined {
  if (changes?.some((c) => c.name === "API token") !== true) {
    return undefined;
  }
  const rights = warnings?.some((w) => w.code === "all-rights") === true ? "all your rights" : "no rights yet";
  return `Makes an API token with ${rights}, for a year. Only you see it, once.`;
}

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
  if (q.preview.read?.some((r) => r.kind === "Appliance part" && r.name === "settings") === true) {
    return settingsApplied;
  }
  return change("state") === "imported" ? "Loads the exported state into this appliance." : undefined;
}

const fixed: Partial<Record<string, string>> = {
  recover_management_cluster: `Restores etcd from a snapshot. ${changesSinceLost}`,
  remove_management_cluster: managementRemoved,
  delete_backup: backupDeleted,
  delete_template: undone,
  forget_machine: machineForgotten,
  remove_nodes: machineRemoved,
  defragment_etcd: memberSilent,
  recover_control_plane: etcdResetToKept,
  restore_backup: restoreKeeps,
  upgrade_appliance: interfaceRestarts,
};

/** consequenceOf is what approving a request does, where its dialog has a sentence for it. */
export function consequenceOf(q: AssistantRequest, clusters: Cluster[]): string | undefined {
  const cluster = clusters.find((c) => q.clusters?.includes(`${c.namespace}/${c.name}`) === true);
  if (reverseOf(q) !== undefined) {
    return applianceConsequence(q);
  }
  switch (q.action ?? "") {
    case "upgrade_cluster": {
      return cluster?.distribution === "talos" ? upgradedInPlace : machinesConsequence(q.preview);
    }
    case "continue_upgrade": {
      return continueConsequence(q, cluster);
    }
    case "replace_machine": {
      return q.preview.controlPlane === true ? controlPlaneReplaced : workerReplaced;
    }
    case "delete_cluster": {
      return clusterDeleted(cluster);
    }
    case "change_access": {
      return tokenConsequence(q.preview);
    }
    case "reboot_machine": {
      return rebootText(cluster);
    }
    case "restore_etcd": {
      return etcdRestoreConsequence(cluster);
    }
    default: {
      return fixed[q.action ?? ""] ?? machinesConsequence(q.preview) ?? applianceConsequence(q);
    }
  }
}
