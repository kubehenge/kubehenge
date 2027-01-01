import { useState, type JSX } from "react";

import { Submit, GateButton } from "./blocked";
import {
  hasNodeSettings,
  labelText,
  nodeSettingsProblem,
  nodesOf,
  nodesVariable,
  sameNodeSettings,
  taintText,
  type NodeSettings,
} from "./node-settings";
import { NodeSettingsFields } from "./NodeSettings";
import { poolLabel } from "./pool-machine";
import type { Cluster, WorkerPool } from "./types";
import { BreakableText, Dialog, ErrorBox, stageLabel, useChange } from "./ui";

export const poolNodes = (c: Cluster, p: WorkerPool): NodeSettings => nodesOf(p.nodes ?? c.variables["workerNodes"]);

export function NodeTags({ nodes }: { nodes: NodeSettings }): JSX.Element | null {
  if (!hasNodeSettings(nodes)) {
    return null;
  }
  return (
    <ul className="node-tags">
      {nodes.labels.map((l) => (
        <li key={`label ${l.key}`}>
          <BreakableText text={labelText(l)} />
        </li>
      ))}
      {nodes.taints.map((t) => (
        <li key={`taint ${t.key}`} className="taint">
          <BreakableText text={taintText(t)} />
        </li>
      ))}
    </ul>
  );
}

export function NodesDialog({
  cluster: c,
  pool,
  onClose,
}: {
  cluster: Cluster;
  pool: WorkerPool;
  onClose: () => void;
}): JSX.Element {
  const was = poolNodes(c, pool);
  const [value, setValue] = useState<NodeSettings>(was);
  const [inherit, setInherit] = useState(false);
  const { busy, error, send } = useChange(c, onClose);
  const problem = inherit ? undefined : nodeSettingsProblem(value);
  const changed = inherit ? pool.nodes !== undefined : !sameNodeSettings(value, was);
  return (
    <Dialog
      title={`${poolLabel(pool.name, c.workerPools)} labels and taints`}
      onClose={onClose}
      onSubmit={() => {
        void send({ pools: { [pool.name]: { nodes: inherit ? null : nodesVariable(value) } } });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} unchanged={!changed} problem={problem !== undefined}>
            {stageLabel}
          </Submit>
        </>
      }
    >
      {changed && <p className="muted">Changing labels or taints replaces this pool's nodes, one at a time.</p>}
      <NodeSettingsFields
        value={value}
        onChange={(v) => {
          setInherit(false);
          setValue(v);
        }}
      />
      <GateButton
        title="Same as the cluster"
        reason={inherit || (pool.nodes === undefined && !changed) ? "Same as the cluster already" : undefined}
        onClick={() => {
          setInherit(true);
          setValue(nodesOf(c.variables["workerNodes"]));
        }}
      >
        Use the cluster's
      </GateButton>
      <ErrorBox message={error} />
    </Dialog>
  );
}
