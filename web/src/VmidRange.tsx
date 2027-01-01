import { useState, type JSX } from "react";

import { Submit } from "./blocked";
import type { Cluster, ClusterClass } from "./types";
import { Dialog, ErrorBox, Field, stageLabel, useChange } from "./ui";
import { quantity, record } from "./values";

export const vmIDVariable = "vmIDRange";

export const siteVMIDAnnotation = "kubehenge.dev/vm-id-range";

const leastID = 100;
const mostID = 999_999_999;

const rangeFormat = /^(?<start>\d+)-(?<end>\d+)$/u;

export function vmIDRangeOf(v: unknown): string {
  const r = record(v);
  const start = quantity(r["start"]);
  const end = quantity(r["end"]);
  return start === undefined || end === undefined ? "" : `${start}-${end}`;
}

export function vmIDRangeVariable(text: string): { start: number; end: number } {
  const [start = "", end = ""] = text.trim().split("-");
  return { start: Number(start), end: Number(end) };
}

export function vmIDRangeProblem(text: string, needed?: number): string | undefined {
  if (text.trim() === "") {
    return undefined;
  }
  const found = rangeFormat.exec(text.trim())?.groups;
  if (found === undefined) {
    return "Write it like 100000-100999";
  }
  const start = Number(found["start"]);
  const end = Number(found["end"]);
  if (start > end) {
    return "The start is above the end";
  }
  if (start < leastID || end > mostID) {
    return `IDs run from ${leastID} to ${mostID}`;
  }
  if (needed !== undefined && end - start + 1 < needed) {
    return `Holds ${end - start + 1} IDs. Nodes and their upgrades need ${needed}`;
  }
  return undefined;
}

export const vmIDRangeText = (text: string, site: string): string => {
  if (text.trim() !== "") {
    return text.trim();
  }
  return site === "" ? "Next free ID" : `${site} (site)`;
};

export const vmIDRangeHint = (site: string | undefined): string =>
  site === undefined ? "Empty takes the next free ID" : `Empty takes the site's, ${site}`;

export const vmIDDemand = (c: Cluster): number =>
  c.controlPlane.desired +
  c.workerPools.reduce((n, p) => n + (p.autoscaling?.max ?? p.replicas), 0) +
  1 +
  c.workerPools.length;

export function VMIDRangeField({
  value,
  onChange,
  problem,
  hint,
}: {
  value: string;
  onChange: (range: string) => void;
  problem: string | undefined;
  hint: string;
}): JSX.Element {
  return (
    <Field label="VM ID range" hint={hint} error={problem}>
      {(id) => <input id={id} value={value} onChange={(e) => onChange(e.target.value.trim())} />}
    </Field>
  );
}

export function VMIDRangeStep({
  cls,
  value,
  onChange,
  problem,
}: {
  cls: ClusterClass | undefined;
  value: string;
  onChange: (range: string) => void;
  problem: string | undefined;
}): JSX.Element | null {
  if (cls?.variables.some((v) => v.name === vmIDVariable) !== true) {
    return null;
  }
  return (
    <VMIDRangeField
      value={value}
      onChange={onChange}
      problem={problem}
      hint={vmIDRangeHint(cls.annotations?.[siteVMIDAnnotation])}
    />
  );
}

export function VMIDRangeDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const initial = vmIDRangeOf(c.variables[vmIDVariable]);
  const [value, setValue] = useState(initial);
  const { busy, error, send } = useChange(c, onClose);
  const problem = vmIDRangeProblem(value, vmIDDemand(c));
  return (
    <Dialog
      title="Edit VM ID range"
      consequence="Replaces every node, one at a time."
      onClose={onClose}
      onSubmit={() => {
        void send({ variables: { [vmIDVariable]: value.trim() === "" ? null : vmIDRangeVariable(value) } });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} unchanged={value === initial} problem={problem !== undefined}>
            {stageLabel}
          </Submit>
        </>
      }
    >
      <VMIDRangeField value={value} onChange={setValue} problem={problem} hint="Like 100000-100999" />
      <ErrorBox message={error} />
    </Dialog>
  );
}
