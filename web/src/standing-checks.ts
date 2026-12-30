import { useEffect, useState } from "react";

import { api } from "./api";
import { backupsOf } from "./Backups";
import { etcdSnapshotsOf } from "./EtcdSnapshots";
import { offlineOf, silentNodes, silentWord, unreachable } from "./offline-nodes";
import { admissionLevels, enforced, podSecurityOf, useAdmissionDefault, type AdmissionLevel } from "./PodSecurity";
import type { Cluster, ClusterHealth, PodSecurityCheck, PveNode } from "./types";
import { age, errorMessage } from "./ui";
import type { Check, NodesRead } from "./Upgrade";

// The checks of the cluster as it stands: its pods, backups, health and nodes.

export const counted = (n: number, what: string): string => `${n} ${what}${n === 1 ? "" : "s"}`;

/** Said of a line whose node list failed, its cause behind Detail. */
export const notChecked = "Could not be checked";

const admissionOf = (c: Cluster, unset: AdmissionLevel): AdmissionLevel =>
  enforced(podSecurityOf(c.variables["podSecurity"], unset), c.variables["cis"] === true).admission;

/** useTightensTo is the level the change has Pod Security Admission start to enforce, if stricter. */
export function useTightensTo(before: Cluster, after: Cluster): AdmissionLevel | undefined {
  const unset = useAdmissionDefault(before.class);
  const to = admissionOf(after, unset);
  return admissionLevels.indexOf(to) > admissionLevels.indexOf(admissionOf(before, unset)) ? to : undefined;
}

const shownPods = 10;

export function podsCheck(read: PodSecurityCheck | string | undefined): Check {
  // It only informs: the change neither waits for it nor asks to accept what it finds.
  const line = { what: "Pods", informs: true } as const;
  if (read === undefined) {
    return { ...line, state: "progress", text: "Checking" };
  }
  const unknown = (why: string): Check => ({ ...line, state: "warning", text: "Not checked", detail: [why] });
  if (typeof read === "string") {
    return unknown(read);
  }
  if (read.skipped !== undefined && read.skipped !== "") {
    return unknown(read.skipped);
  }
  if (read.refused.length === 0) {
    return read.truncated
      ? unknown(`Only ${read.checked} pods checked, more exist`)
      : { ...line, state: "ok", text: "None refused" };
  }
  const more = read.refused.length - shownPods;
  return {
    ...line,
    state: "warning",
    text: `${read.refused.length}${read.truncated ? " or more" : ""} would be refused`,
    open: true,
    detail: [
      ...read.refused.slice(0, shownPods).map((p) => `${p.namespace}/${p.name}`),
      ...(more > 0 ? [`and ${more} more`] : []),
    ],
  };
}

interface Sources {
  namespace: string;
  name: string;
  velero: boolean;
  etcd: boolean;
}

// The newest backup of each kind the cluster takes: undefined while reading, and a kind that is off says nothing.
export interface LastBackups {
  found: string[];
  unread: string[];
}

async function lastBackups(c: Sources): Promise<LastBackups> {
  const { namespace: ns, name, velero, etcd } = c;
  const read: LastBackups = { found: [], unread: [] };
  if (velero) {
    try {
      const b = await api.backups(ns, name);
      if (b.lastBackup !== undefined) {
        read.found.push(`${age(b.lastBackup)} ago`);
      } else if (!b.reachable) {
        read.unread.push(b.message ?? "Velero could not be read");
      }
    } catch (err) {
      read.unread.push(errorMessage(err));
    }
  }
  if (etcd) {
    try {
      const s = await api.etcdSnapshots(ns, name);
      if (s.last !== undefined) {
        read.found.push(`etcd snapshot ${age(s.last.time)} ago`);
      } else if (s.message !== undefined && s.message !== "") {
        read.unread.push(s.message);
      }
    } catch (err) {
      read.unread.push(errorMessage(err));
    }
  }
  return read;
}

// It only informs: an upgrade goes ahead without a backup.
export function backupCheck(read: LastBackups | undefined): Check {
  const what = "Backup";
  if (read === undefined) {
    return { what, state: "progress", text: "Checking" };
  }
  if (read.found.length > 0) {
    return { what, state: "ok", text: read.found.join(", "), ...(read.unread.length > 0 && { detail: read.unread }) };
  }
  return read.unread.length > 0
    ? { what, state: "warning", text: "Not checked", detail: read.unread, informs: true }
    : { what, state: "warning", text: "None", informs: true };
}

/** usePods reads the running pods the level would refuse, or why it could not. */
export function usePods(
  c: Cluster,
  level: AdmissionLevel | undefined,
  tries: number,
): PodSecurityCheck | string | undefined {
  const [result, setResult] = useState<{ of: string; pods: PodSecurityCheck | string }>();
  const of = `${level ?? ""} ${tries}`;
  const { namespace, name } = c;
  useEffect(() => {
    let current = true;
    async function load(): Promise<void> {
      try {
        const pods = await api.podSecurityCheck(namespace, name, level);
        if (current) {
          setResult({ of, pods });
        }
      } catch (err) {
        if (current) {
          setResult({ of, pods: errorMessage(err) });
        }
      }
    }
    if (level !== undefined) {
      void load();
    }
    return () => {
      current = false;
    };
  }, [namespace, name, level, of]);
  return result?.of === of ? result.pods : undefined;
}

/** useBackups reads the newest backup of each kind the cluster takes. */
export function useBackups(c: Cluster, wanted: boolean, tries: number): LastBackups | undefined {
  const [result, setResult] = useState<{ tries: number; backups: LastBackups }>();
  const { namespace, name } = c;
  const velero = backupsOf(c.variables["backups"]).enabled;
  const etcd = etcdSnapshotsOf(c.variables["etcdSnapshots"]).enabled;
  useEffect(() => {
    let current = true;
    async function load(): Promise<void> {
      const backups = await lastBackups({ namespace, name, velero, etcd });
      if (current) {
        setResult({ tries, backups });
      }
    }
    if (wanted) {
      void load();
    }
    return () => {
      current = false;
    };
  }, [namespace, name, velero, etcd, wanted, tries]);
  return result?.tries === tries ? result.backups : undefined;
}

export function healthCheck(health: ClusterHealth | string | undefined): Check {
  if (health === undefined) {
    return { what: "Health", state: "progress", text: "Checking" };
  }
  if (typeof health === "string") {
    return { what: "Health", state: "warning", text: health, accept: "health is not checked" };
  }
  if (health.verdict === "unreachable") {
    return { what: "Health", state: "error", text: "Unreachable", accept: "the cluster is unreachable" };
  }
  const found = problemsOf(health);
  if (found.length === 0) {
    return { what: "Health", state: "ok", text: "No problems" };
  }
  return {
    what: "Health",
    state: found.some((a) => a.severity === "error") ? "error" : "warning",
    text: `${found.length} ${found.length === 1 ? "problem" : "problems"}`,
    accept: found.length === 1 ? `Health shows ${found[0]?.what}` : `Health shows ${found.length} problems`,
    open: true,
    detail: found.map((a) => a.what),
  };
}

// Counted as the fleet counts them: silenced items count for nothing, and pods have their own list.
const problemsOf = (health: ClusterHealth): ClusterHealth["attention"] =>
  health.attention.filter(
    (a) => (a.severity === "error" || a.severity === "warning") && a.silenced === undefined && a.section !== "pods",
  );

// awayClause is what an accept box says of the nodes that do not answer.
function awayClause(away: PveNode[]): string {
  const [first] = away;
  if (away.length > 1) {
    return `${away.length} nodes are not answering`;
  }
  return silentWord(first?.fault) === "certificate not trusted"
    ? `${first?.node} certificate is not trusted`
    : `${first?.node} is not answering`;
}

// nodesCheck names the Proxmox VE nodes that run the cluster's machines and are offline, or are up
// and out of the appliance's reach, which a change that deletes or makes a VM there runs into.
export function nodesCheck(
  c: Cluster,
  nodes: NodesRead,
  health: ClusterHealth | string | undefined,
): Check | undefined {
  if (nodes === undefined) {
    return { what: "Nodes", state: "progress", text: "Checking" };
  }
  if (typeof nodes === "string") {
    return { what: "Nodes", state: "warning", text: notChecked, accept: "nodes are not checked", detail: [nodes] };
  }
  if (nodes.length === 0) {
    return undefined;
  }
  const placed = c.machines ?? [];
  const used = nodes.filter((n) => placed.some((m) => m.proxmoxNode === n.node));
  const offline = offlineOf(used);
  const down = used.filter((n) => offline.has(n.node));
  if (down.length > 0) {
    const machines = placed.filter((m) => offline.has(m.proxmoxNode ?? "")).length;
    return {
      what: "Nodes",
      state: "error",
      text: `${down.map((n) => n.node).join(", ")} offline, ${counted(machines, "machine")}`,
      accept: down.length === 1 ? `${down[0]?.node} is offline` : `${down.length} nodes are offline`,
    };
  }
  const lost = used.filter((n) => unreachable(n));
  // A node the Health line already names is not said twice.
  const named =
    typeof health === "object" && health.verdict !== "unreachable" ? problemsOf(health).map((a) => a.what) : [];
  const away = lost.filter((n) => !named.includes(`${n.node} ${silentWord(n.fault)}`));
  if (away.length > 0) {
    return {
      what: "Nodes",
      state: "warning",
      text: silentNodes(away),
      accept: awayClause(away),
      detail: away.map((n) => `${n.node}: ${n.fault ?? ""}`),
    };
  }
  return used.length === 0 || lost.length > 0
    ? undefined
    : { what: "Nodes", state: "ok", text: `${used.map((n) => n.node).join(", ")} online` };
}
