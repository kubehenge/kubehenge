import type { JSX } from "react";

import type { NodeTimeouts } from "./types";
import { Field } from "./ui";

const secondsPerMinute = 60;
// The server's limit: a day.
const maxMinutes = 1440;

/** A form's timeouts as typed, all in minutes. Empty is the class's. */
export interface TimeoutEntry {
  drain: string;
  detach: string;
  deletion: string;
}

export const noTimeouts: TimeoutEntry = { drain: "", detach: "", deletion: "" };

const minutesOf = (s: number | undefined): string => (s === undefined ? "" : String(s / secondsPerMinute));

/** entryOf is timeouts as a form shows them. */
export const entryOf = (t: NodeTimeouts): TimeoutEntry => ({
  drain: minutesOf(t.nodeDrainTimeoutSeconds),
  detach: minutesOf(t.nodeVolumeDetachTimeoutSeconds),
  deletion: minutesOf(t.nodeDeletionTimeoutSeconds),
});

// Empty is the class's. Anything else must be a number in range, or undefined says it is not.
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

/** timeoutProblems says which timeouts are not numbers in range. */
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

/** timeoutsOf is what a form's timeouts ask for. Call it only when timeoutProblems finds none. */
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

/** timeoutsSet tells whether any timeout is set. */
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

/** partValue is one timeout as it reads, or undefined when neither the cluster nor the class sets it. */
function partValue(v: number | undefined): string | undefined {
  if (v === undefined) {
    return undefined;
  }
  if (v === 0) {
    return "no limit";
  }
  return `${v / secondsPerMinute} min`;
}

/**
 * timeoutsText is the timeouts a machine's node gets, as they apply: the cluster's own, and for
 * those it leaves out the class's, marked as such. All three from the class are marked once.
 */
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

// emptyHint says what an empty field takes, the class's wait where it sets one, as text and not a grey value.
const emptyHint = (classes: number | undefined): string =>
  classes === undefined ? noLimitHint : `Empty takes ${classes / secondsPerMinute}, ${noLimitHint}`;

/**
 * NodeTimeoutFields are the waits a removed machine's node is given: for its pods to drain, for its
 * volumes to detach, and for its Node to be removed. The class's, where set, show as the hint.
 */
export function NodeTimeoutFields({
  value,
  onChange,
  fallback,
}: {
  value: TimeoutEntry;
  onChange: (e: TimeoutEntry) => void;
  /** The class's timeouts, which an empty field takes. */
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
