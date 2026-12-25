import { Fragment, useState, type JSX } from "react";

import { api } from "./api";
import { Submit } from "./blocked";
import type { Cluster, MeshPeer } from "./types";
import {
  Detail,
  Dialog,
  ErrorBox,
  Info,
  ReadError,
  Skeleton,
  filled,
  stageLabel,
  useChange,
  useSwitched,
  useOnce,
} from "./ui";
import { flag, record, text, texts } from "./values";

/** A cluster's clusterMesh variable. */
export interface Mesh {
  enabled: boolean;
  peers: string[];
}

export function meshOf(v: unknown): Mesh {
  const r = record(v);
  return { enabled: flag(r["enabled"]) === true, peers: texts(r["peers"]) ?? [] };
}

/** runsCilium tells whether a cluster runs Cilium, which Cluster Mesh links clusters of. */
export const runsCilium = (c: Cluster): boolean => text(c.variables["cni"]) === "cilium";

/** meshInfo says what Cluster Mesh links, and what a link lets each side read. */
export const meshInfo =
  "Joins clusters in the same namespace that list each other. Their workloads can reach each other.";

/** meshText says in a line whether a cluster is in a mesh, and what it is linked with. */
export function meshText(c: Cluster): string {
  if (!meshOf(c.variables["clusterMesh"]).enabled) {
    return "Off";
  }
  // The peers a change chose show before the controller has read them, so they stand beside those it has.
  const chosen = meshOf(c.variables["clusterMesh"]).peers;
  const standing = (c.mesh ?? []).filter((p) => chosen.length === 0 || chosen.includes(p.name));
  const linked = standing.filter((p) => !filled(p.refused)).map((p) => p.name);
  const waiting = standing.filter((p) => filled(p.refused)).map((p) => p.name);
  const unread = chosen.filter((n) => !standing.some((p) => p.name === n));
  if (standing.length === 0 && unread.length === 0) {
    return "On, no peers";
  }
  const parts = [
    ...(linked.length > 0 ? [`linked with ${linked.join(", ")}`] : []),
    ...(waiting.length > 0 ? [`waiting for ${waiting.join(", ")}`] : []),
    ...(unread.length > 0 ? [`peers ${unread.join(", ")}`] : []),
  ];
  return `On, ${parts.join(", ")}`;
}

/**
 * MeshPeersField chooses the clusters to link with: the other clusters of the namespace that run
 * Cilium, and those already listed, which stay offered even where the user cannot see them.
 */
export function MeshPeersField({
  namespace,
  self,
  value,
  standing,
  onChange,
}: {
  namespace: string;
  self: string;
  value: string[];
  standing?: MeshPeer[] | undefined;
  onChange: (peers: string[]) => void;
}): JSX.Element {
  const read = useOnce(api.clusters);
  const { data: clusters, error } = read;
  const others = (clusters ?? []).filter((c) => c.namespace === namespace && c.name !== self && runsCilium(c));
  const names = [...new Set([...others.map((c) => c.name), ...value])].toSorted();
  return (
    <fieldset className="group">
      <legend>Peers</legend>
      {clusters === undefined && !filled(error) && <Skeleton rows={2} />}
      {clusters !== undefined && names.length === 0 && (
        <p className="muted">No other Cilium clusters in this namespace</p>
      )}
      {names.map((name) => {
        const s = standing?.find((p) => p.name === name);
        return (
          <Fragment key={name}>
            <label className="check">
              <input
                type="checkbox"
                checked={value.includes(name)}
                onChange={(e) => onChange(e.target.checked ? [...value, name] : value.filter((x) => x !== name))}
              />{" "}
              {name}
              {s !== undefined && <span className="muted"> ({filled(s.refused) ? "Not linked" : "Linked"})</span>}
            </label>
            {s !== undefined && filled(s.refused) && <Detail>{s.refused}</Detail>}
          </Fragment>
        );
      })}
      <ReadError read={read} />
    </fieldset>
  );
}

export function ClusterMeshDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const current = meshOf(c.variables["clusterMesh"]);
  const switched = useSwitched();
  const [value, setValue] = useState(switched === null ? current : { ...current, enabled: switched.on });
  const { busy, error, send } = useChange(c, onClose);
  const peers = value.enabled ? value.peers.toSorted() : [];
  const changed =
    value.enabled !== current.enabled || JSON.stringify(peers) !== JSON.stringify(current.peers.toSorted());
  return (
    <Dialog
      title="Edit Cluster Mesh"
      onClose={onClose}
      onSubmit={() => {
        void send({ variables: { clusterMesh: value.enabled ? { enabled: true, peers } : { enabled: false } } });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit
            busy={busy}
            unchanged={!changed}
            problem={value.enabled && peers.length === 0 ? "Choose a peer first" : undefined}
          >
            {stageLabel}
          </Submit>
        </>
      }
    >
      {switched === null && (
        <div className="check-row">
          <label className="check">
            <input
              type="checkbox"
              checked={value.enabled}
              onChange={(e) => setValue({ ...value, enabled: e.target.checked })}
            />{" "}
            Join a Cluster Mesh
          </label>
          <Info about="Cluster Mesh">{meshInfo}</Info>
        </div>
      )}
      {value.enabled && (
        <MeshPeersField
          namespace={c.namespace}
          self={c.name}
          value={value.peers}
          standing={c.mesh}
          onChange={(p) => setValue({ ...value, peers: p })}
        />
      )}
      <ErrorBox message={error} />
    </Dialog>
  );
}
