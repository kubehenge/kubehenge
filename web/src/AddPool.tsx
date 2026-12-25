import { useState, type JSX } from "react";

import { blockOf, GateButton, Reason, Submit } from "./blocked";
import { machineMinimums } from "./create-form";
import { MachineFields, sizeOf } from "./MachineFields";
import { whole } from "./network";
import {
  hasBlankRow,
  hasNodeSettings,
  nodeSettingsProblem,
  nodesOf,
  nodesVariable,
  type NodeSettings,
} from "./node-settings";
import { NodeSettingsFields } from "./NodeSettings";
import { isDefaultLabel, sizeProblem, useClass } from "./pool-machine";
import { useNewPoolRoom } from "./pool-room";
import { useListedRun } from "./Runs";
import type { Cluster, MachineSize } from "./types";
import { Dialog, ErrorBox, Field, maxWorkers, shownNumber, typedNumber, stageLabel, useChange } from "./ui";

// As the API server holds them: a DNS label, and host names of <cluster>-<pool>-<three random
// parts> within one.
const poolNamePattern = /^[a-z](?:[-a-z0-9]*[a-z0-9])?$/u;
const maxPoolNames = 44;

/** poolNameProblem says what is wrong with a new pool's name, as the API server would. */
export function poolNameProblem(c: Cluster, name: string): string | undefined {
  if (!poolNamePattern.test(name)) {
    return "Lowercase letters, digits and dashes, from a letter";
  }
  if (c.name.length + name.length > maxPoolNames) {
    return `At most ${maxPoolNames - c.name.length} characters for this cluster`;
  }
  const prefix = c.variables["nodeNamePrefix"];
  if (typeof prefix === "string" && prefix.length + name.length > maxPoolNames) {
    return `At most ${maxPoolNames - prefix.length} characters with this cluster's node name prefix`;
  }
  if (name === "control-plane") {
    return "Pool name control-plane is taken.";
  }
  if (c.workerPools.some((p) => p.name === name)) {
    return "A pool has this name";
  }
  return isDefaultLabel(name, c.workerPools) ? `${name} is the default pool's name` : undefined;
}

export const fallbackSize: MachineSize = { cores: 2, memoryMiB: 4096, diskGiB: 30 };

/** AddPoolDialog adds a worker pool with its size and, when set, its labels and taints. */
export function AddPoolDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const cls = useClass(c.class);
  const [name, setName] = useState("");
  const [workers, setWorkers] = useState(1);
  const [size, setSize] = useState<MachineSize>(sizeOf(c.variables["workerMachine"]) ?? fallbackSize);
  const [nodes, setNodes] = useState<NodeSettings>({ labels: [], taints: [] });
  const { busy, error, send } = useChange(c, onClose);
  const min = machineMinimums(cls, "workerMachine");
  const nameProblem = name === "" ? undefined : poolNameProblem(c, name);
  const workersProblem = whole(workers, 0, maxWorkers) ? undefined : `A whole number from 0 to ${maxWorkers}`;
  const { addresses: addressProblem, memory: memoryShort, left } = useNewPoolRoom(c, workers, size);
  const problem = sizeProblem(size, min);
  const nodesProblem = nodeSettingsProblem(nodes);
  const ready =
    name !== "" &&
    nameProblem === undefined &&
    workersProblem === undefined &&
    addressProblem === undefined &&
    problem === undefined &&
    nodesProblem === undefined;
  const blank = hasBlankRow(nodes);
  const off = blank
    ? "Fill in the empty label or taint, or remove it"
    : (name === "" && "Name the pool first") || undefined;
  return (
    <Dialog
      title={`Add pool to ${c.name}`}
      onClose={onClose}
      onSubmit={() => {
        void send({
          pools: {
            [name]: {
              add: true,
              replicas: workers,
              machine: size,
              ...(hasNodeSettings(nodes) && { nodes: nodesVariable(nodes) }),
            },
          },
        });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} problem={off ?? !ready}>
            {stageLabel}
          </Submit>
        </>
      }
    >
      <Field label="Name" error={nameProblem}>
        {(id) => <input id={id} value={name} autoComplete="off" onChange={(e) => setName(e.target.value.trim())} />}
      </Field>
      <Field label="Workers" error={workersProblem ?? addressProblem} hint={memoryShort ?? left}>
        {(id) => (
          <input
            id={id}
            type="number"
            min={0}
            max={maxWorkers}
            value={shownNumber(workers)}
            onChange={(e) => setWorkers(typedNumber(e.target.value))}
          />
        )}
      </Field>
      <MachineFields label="Each worker" value={size} min={min} error={problem} onChange={setSize} inGiB />
      <NodeSettingsFields value={nodes} onChange={setNodes} inherited={nodesOf(c.variables["workerNodes"])} />
      <ErrorBox message={error} />
    </Dialog>
  );
}

/** AddPoolButton opens the add-pool dialog, and says why it cannot while the cluster is not open to it. */
export function AddPoolButton({
  cluster: c,
  can,
  why,
  onClick,
}: {
  cluster: Cluster;
  can: boolean;
  why: string | undefined;
  onClick: () => void;
}): JSX.Element {
  const block = blockOf(c.blocked, "addPool") ?? (why === undefined ? undefined : { why });
  // The run's line on the page says it already.
  const told = useListedRun(block?.link);
  return (
    <>
      <GateButton disabled={!can} reason={block?.why} onClick={onClick}>
        Add pool…
      </GateButton>
      {!told && <Reason block={block} />}
    </>
  );
}
