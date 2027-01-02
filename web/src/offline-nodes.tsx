import type { JSX } from "react";

import { api } from "./api";
import { clusterPath } from "./cluster-paths";
import { usePlace } from "./place";
import { Link } from "./router";
import type { Cluster, PveNode } from "./types";
import { filled, pollCache, pollIdle, usePoll, type Poll, type Problem } from "./ui";

export const nodesKept = { cache: pollCache<PveNode[]>(), key: "nodes" };

export function useProxmoxNodesRead(): Poll<PveNode[]> {
  const at = usePlace();
  return usePoll(async () => api.nodes(at), pollIdle, { cache: nodesKept.cache, key: `${nodesKept.key}${at}` });
}

export const useProxmoxNodes = (): PveNode[] | undefined => useProxmoxNodesRead().data;

export const unreachable = (n: PveNode): boolean => !n.online && filled(n.fault);

export const offlineOf = (nodes: PveNode[] | undefined): Set<string> =>
  new Set((nodes ?? []).filter((n) => !n.online && !unreachable(n)).map((n) => n.node));

const certificateFailed = "certificate verify failed";

export const silentWord = (reason: string | undefined): string =>
  reason?.includes(certificateFailed) === true ? "certificate not trusted" : "not answering";

export const silentState = (reason: string | undefined): string => {
  const word = silentWord(reason);
  return word.charAt(0).toUpperCase() + word.slice(1);
};

export function silentNodes(nodes: readonly Pick<PveNode, "node" | "fault">[]): string {
  const by = new Map<string, string[]>();
  for (const n of nodes) {
    const word = silentWord(n.fault);
    by.set(word, [...(by.get(word) ?? []), n.node]);
  }
  return [...by].map(([word, names]) => `${names.join(", ")} ${word}`).join(", ");
}

export const certificateCause = (reason: string): boolean => reason.includes(certificateFailed);

export const nodeCommand = "pvecm updatecerts --force && systemctl restart pveproxy";

const shownClusters = 3;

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
