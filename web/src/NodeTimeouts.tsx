import type { JSX } from "react";

import type { NodeTimeouts } from "./types";
import { Field } from "./ui";

const secondsPerMinute = 60;
const maxMinutes = 1440;

export interface TimeoutEntry {
  drain: string;
  detach: string;
  deletion: string;
}

export const noTimeouts: TimeoutEntry = { drain: "", detach: "", deletion: "" };

const minutesOf = (s: number | undefined): string => (s === undefined ? "" : String(s / secondsPerMinute));

export const entryOf = (t: NodeTimeouts): TimeoutEntry => ({
  drain: minutesOf(t.nodeDrainTimeoutSeconds),
  detach: minutesOf(t.nodeVolumeDetachTimeoutSeconds),
  deletion: minutesOf(t.nodeDeletionTimeoutSeconds),
});

function seconds(text: string, perUnit: number, most: number): number | null | undefined {
  if (text.trim() === "") {
    return null;
  }
  const n = Number(text);
  if (!Number.isFinite(n) || n < 0 || n > most) {
    return undefined;
  }
  return Math.round(n * perUnit);
}

export function timeoutProblems(e: TimeoutEntry): Partial<Record<keyof TimeoutEntry, string>> {
  const out: Partial<Record<keyof TimeoutEntry, string>> = {};
  if (seconds(e.drain, secondsPerMinute, maxMinutes) === undefined) {
    out.drain = `0 to ${maxMinutes} minutes`;
  }
  if (seconds(e.detach, secondsPerMinute, maxMinutes) === undefined) {
    out.detach = `0 to ${maxMinutes} minutes`;
  }
  if (seconds(e.deletion, secondsPerMinute, maxMinutes) === undefined) {
    out.deletion = `0 to ${maxMinutes} minutes`;
  }
  return out;
}

export function timeoutsOf(e: TimeoutEntry): NodeTimeouts {
  const drain = seconds(e.drain, secondsPerMinute, maxMinutes);
  const detach = seconds(e.detach, secondsPerMinute, maxMinutes);
  const deletion = seconds(e.deletion, secondsPerMinute, maxMinutes);
  return {
    ...(typeof drain === "number" && { nodeDrainTimeoutSeconds: drain }),
    ...(typeof detach === "number" && { nodeVolumeDetachTimeoutSeconds: detach }),
    ...(typeof deletion === "number" && { nodeDeletionTimeoutSeconds: deletion }),
  };
}

export const timeoutsSet = (t: NodeTimeouts): boolean =>
  t.nodeDrainTimeoutSeconds !== undefined ||
  t.nodeVolumeDetachTimeoutSeconds !== undefined ||
  t.nodeDeletionTimeoutSeconds !== undefined;

const classDefault = "class default";

interface Part {
  label: string;
  key: keyof NodeTimeouts;
}

const parts: Part[] = [
  { label: "Drain", key: "nodeDrainTimeoutSeconds" },
  { label: "volume detach", key: "nodeVolumeDetachTimeoutSeconds" },
  { label: "node removal", key: "nodeDeletionTimeoutSeconds" },
];

function partValue(v: number | undefined): string | undefined {
  if (v === undefined) {
    return undefined;
  }
  if (v === 0) {
    return "no limit";
  }
  return `${v / secondsPerMinute} min`;
}

export function timeoutsText(own: NodeTimeouts, fallback: NodeTimeouts = {}): string {
  const all = !timeoutsSet(own) && timeoutsSet(fallback);
  const text = parts
    .map((p) => {
      const value = partValue(own[p.key] ?? fallback[p.key]);
      if (value === undefined) {
        return `${p.label} ${classDefault}`;
      }
      return !all && own[p.key] === undefined ? `${p.label} ${value} (${classDefault})` : `${p.label} ${value}`;
    })
    .join(", ");
  return all ? `${text} (${classDefault}s)` : text;
}

const noLimitHint = "0 for no limit";

const emptyHint = (classes: number | undefined): string =>
  classes === undefined ? noLimitHint : `Empty takes ${classes / secondsPerMinute}, ${noLimitHint}`;

export function NodeTimeoutFields({
  value,
  onChange,
  fallback,
}: {
  value: TimeoutEntry;
  onChange: (e: TimeoutEntry) => void;
  fallback: NodeTimeouts | undefined;
}): JSX.Element {
  const problems = timeoutProblems(value);
  return (
    <>
      <Field
        label="Drain (minutes)"
        error={problems.drain}
        hint={emptyHint(fallback?.nodeDrainTimeoutSeconds)}
        info="How long a removed node gets to move its pods elsewhere."
      >
        {(id) => (
          <input
            id={id}
            type="number"
            min={0}
            max={maxMinutes}
            step="any"
            value={value.drain}
            onChange={(e) => onChange({ ...value, drain: e.target.value })}
          />
        )}
      </Field>
      <Field
        label="Volume detach (minutes)"
        error={problems.detach}
        hint={emptyHint(fallback?.nodeVolumeDetachTimeoutSeconds)}
        info="How long to wait for its volumes to detach from the VM."
      >
        {(id) => (
          <input
            id={id}
            type="number"
            min={0}
            max={maxMinutes}
            step="any"
            value={value.detach}
            onChange={(e) => onChange({ ...value, detach: e.target.value })}
          />
        )}
      </Field>
      <Field
        label="Node removal (minutes)"
        error={problems.deletion}
        hint={emptyHint(fallback?.nodeDeletionTimeoutSeconds)}
        info="How long to wait for the node to leave the cluster."
      >
        {(id) => (
          <input
            id={id}
            type="number"
            min={0}
            max={maxMinutes}
            step="any"
            value={value.deletion}
            onChange={(e) => onChange({ ...value, deletion: e.target.value })}
          />
        )}
      </Field>
    </>
  );
}
