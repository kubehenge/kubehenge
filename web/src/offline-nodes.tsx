import type { JSX } from "react";

import { api } from "./api";
import { clusterPath } from "./cluster-paths";
import { Link } from "./router";
import type { Cluster, PveNode } from "./types";
import { filled, pollCache, pollIdle, usePoll, type Poll, type Problem } from "./ui";

/** nodesKept keeps the Proxmox VE nodes for every view of every cluster that places machines on them. */
export const nodesKept = { cache: pollCache<PveNode[]>(), key: "nodes" };

/** useProxmoxNodesRead reads the Proxmox VE nodes, as every cluster view shares them, with how the read went. */
export const useProxmoxNodesRead = (): Poll<PveNode[]> => usePoll(api.nodes, pollIdle, nodesKept);

/** useProxmoxNodes is the Proxmox VE nodes as read. */
export const useProxmoxNodes = (): PveNode[] | undefined => useProxmoxNodesRead().data;

/**
 * unreachable is whether Proxmox VE lists a node as online while a call the appliance forwards to it
 * fails. Its VMs keep running.
 */
export const unreachable = (n: PveNode): boolean => !n.online && filled(n.fault);

/** offlineOf are the names of the Proxmox VE nodes that Proxmox VE itself lists as down. */
export const offlineOf = (nodes: PveNode[] | undefined): Set<string> =>
  new Set((nodes ?? []).filter((n) => !n.online && !unreachable(n)).map((n) => n.node));

const certificateFailed = "certificate verify failed";

/** silentWord says why a node that is up does not answer: its certificate, or nothing. */
export const silentWord = (reason: string | undefined): string =>
  reason?.includes(certificateFailed) === true ? "certificate not trusted" : "not answering";

/** silentState is silentWord as a state's first words. */
export const silentState = (reason: string | undefined): string => {
  const word = silentWord(reason);
  return word.charAt(0).toUpperCase() + word.slice(1);
};

/** silentNodes names the nodes that are up and do not answer, those of one cause together. */
export function silentNodes(nodes: readonly Pick<PveNode, "node" | "fault">[]): string {
  const by = new Map<string, string[]>();
  for (const n of nodes) {
    const word = silentWord(n.fault);
    by.set(word, [...(by.get(word) ?? []), n.node]);
  }
  return [...by].map(([word, names]) => `${names.join(", ")} ${word}`).join(", ");
}

/** certificateCause tells whether a node's reason is its own certificate, which is cured on the node. */
export const certificateCause = (reason: string): boolean => reason.includes(certificateFailed);

/** nodeCommand renews a Proxmox VE node's own certificates. Every place that names the fault gives this one. */
export const nodeCommand = "pvecm updatecerts --force && systemctl restart pveproxy";

const shownClusters = 3;

/** HostClusters names the clusters with machines on a Proxmox VE node, each a link, or links to the filtered list past a few. */
export function HostClusters({
  node,
  clusters,
}: {
  node: string;
  clusters: readonly Cluster[] | undefined;
}): JSX.Element | null {
  const on = (clusters ?? []).filter((c) => (c.hosts ?? []).includes(node));
  if (on.length === 0) {
    return null;
  }
  return (
    <span className="fault-scope muted">
      Machines of{" "}
      {on.length > shownClusters ? (
        <Link to={`/?q=${encodeURIComponent(node)}`}>{on.length} clusters</Link>
      ) : (
        on.map((c, i) => (
          <span key={`${c.namespace}/${c.name}`}>
            {i > 0 && ", "}
            <Link to={clusterPath(c.namespace, c.name)}>{c.name}</Link>
          </span>
        ))
      )}
    </span>
  );
}

/** unreachableProblem is a Proxmox VE node that is up but does not answer the appliance, with the cure for its reason. */
export function unreachableProblem(node: string, reason: string, clusters?: readonly Cluster[]): Problem {
  const cert = certificateCause(reason);
  return {
    key: `unreachable/${node}`,
    severity: "error",
    title: `${node} ${silentWord(reason)}`,
    subject: node,
    detail: cert ? "Proxmox VE cannot verify its certificate." : reason,
    remedy: cert ? `Run this on ${node}:` : `Check that ${node} answers the other nodes.`,
    ...(cert ? { command: nodeCommand } : {}),
    ...(clusters === undefined ? {} : { scope: <HostClusters node={node} clusters={clusters} /> }),
  };
}
