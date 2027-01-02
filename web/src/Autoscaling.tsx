import { Fragment, useEffect, useState, type JSX, type ReactNode } from "react";

import { api } from "./api";
import { Submit } from "./blocked";
import { autoscales, controlPlaneSizes, mostWorkers, variable } from "./create-form";
import type { StepProps } from "./CreateSteps";
import { addressCount, whole } from "./network";
import { usePlace } from "./place";
import { useAutoscalerInCluster } from "./Placement";
import { poolSize, poolSuffix as suffixOf } from "./pool-machine";
import type {
  AutoscalerSettings,
  Autoscaling,
  ChangeRequest,
  Cluster,
  ClusterClass,
  PveNode,
  WorkerPool,
} from "./types";
import { Dialog, ErrorBox, Field, bytes, maxWorkers, shownNumber, typedNumber, stageLabel, useChange } from "./ui";
import { flag, quantity, record, text, texts } from "./values";

const bytesPerMiB = 1_048_576;

const fixedOrAutoscaled = (
  <>
    <option value="fixed">Fixed</option>
    <option value="autoscaled">Autoscaled</option>
  </>
);

export function WorkerFields({
  form,
  set,
  shown,
  cls,
  growthWarning,
}: StepProps & { cls: ClusterClass | undefined; growthWarning?: string | undefined }): JSX.Element {
  const offered = variable(cls, "autoscaler") !== undefined;
  const auto = autoscales(form, cls);
  let leastHint: string | undefined;
  if (auto && form.workerReplicas === 0) {
    leastHint = "With 0, the pool empties when idle";
  } else if (mostWorkers(form) === 0) {
    leastHint = "With 0, the control planes run the workloads";
  }
  return (
    <>
      {offered && (
        <Field label="Scaling">
          {(id) => (
            <select
              id={id}
              value={auto ? "autoscaled" : "fixed"}
              onChange={(e) => set("workerAutoscale", e.target.value === "autoscaled")}
            >
              {fixedOrAutoscaled}
            </select>
          )}
        </Field>
      )}
      <Field label={auto ? "Fewest workers" : "Workers"} error={shown("workerReplicas")} hint={leastHint}>
        {(id) => (
          <input
            id={id}
            type="number"
            min={0}
            max={maxWorkers}
            value={shownNumber(form.workerReplicas)}
            onChange={(e) => set("workerReplicas", typedNumber(e.target.value))}
          />
        )}
      </Field>
      {auto && (
        <Field
          label="Most workers"
          error={shown("workerMax")}
          hint={growthWarning ?? "Each needs its own node address"}
        >
          {(id) => (
            <input
              id={id}
              type="number"
              min={1}
              max={maxWorkers}
              value={shownNumber(form.workerMax)}
              onChange={(e) => set("workerMax", typedNumber(e.target.value))}
            />
          )}
        </Field>
      )}
    </>
  );
}

export const poolText = (p: WorkerPool): string =>
  p.autoscaling ? `${p.replicas} of ${p.autoscaling.min} to ${p.autoscaling.max}, autoscaled` : String(p.replicas);

export interface PoolEntry {
  autoscale: boolean;
  replicas: string;
  min: string;
  max: string;
}

const growth = 2;

export const poolEntry = (p: WorkerPool): PoolEntry => ({
  autoscale: p.autoscaling !== undefined,
  replicas: String(p.replicas),
  min: String(p.autoscaling?.min ?? p.replicas),
  max: String(p.autoscaling?.max ?? Math.min(maxWorkers, Math.max(p.replicas, 1) * growth)),
});

const number = (s: string): number => (/^\d+$/u.test(s) ? Number(s) : Number.NaN);

const entryMost = (e: PoolEntry): number => number(e.autoscale ? e.max : e.replicas) || 0;

const entryLeast = (e: PoolEntry): number => number(e.autoscale ? e.min : e.replicas);

export const poolMost = (p: WorkerPool): number => p.autoscaling?.max ?? p.replicas;

function runsAddons(c: Cluster): boolean {
  const on = (name: string): boolean => flag(record(c.variables[name])["enabled"]) === true;
  const kyverno = text(record(c.variables["podSecurity"])["kyverno"]);
  return (
    on("headlamp") ||
    on("monitoring") ||
    on("istio") ||
    on("clusterMesh") ||
    on("backups") ||
    on("certificates") ||
    on("gitops") ||
    flag(record(c.variables["rancher"])["install"]) === true ||
    c.variables["loadBalancer"] !== undefined ||
    (kyverno !== undefined && kyverno !== "off")
  );
}

export function addressRoom(c: Cluster): number | undefined {
  const n = record(c.variables["network"]);
  const v6 = record(n["ipv6"]);
  const rooms = (
    [
      [texts(n["addresses"]) ?? [], text(n["gateway"]) ?? "", quantity(n["prefix"])],
      [texts(v6["addresses"]) ?? [], text(v6["gateway"]) ?? "", quantity(v6["prefix"])],
    ] as const
  )
    .filter(([entries]) => entries.length > 0)
    .map(([entries, gateway, prefix]) => {
      const counted = prefix === undefined ? undefined : addressCount(entries, gateway, prefix);
      return counted?.bad === undefined ? counted?.count : undefined;
    });
  const known = rooms.filter((r) => r !== undefined);
  return known.length === 0 || known.length < rooms.length ? undefined : Math.min(...known);
}

export interface PoolProblem {
  least?: string;
  most?: string;
}

interface Scaling {
  c: Cluster;
  controlPlane: number;
  entries: Record<string, PoolEntry>;
}

function entryProblem(s: Scaling, e: PoolEntry, kept: boolean): PoolProblem | undefined {
  const least = entryLeast(e);
  if (!whole(least, 0, maxWorkers)) {
    return {
      least:
        (e.autoscale ? e.min : e.replicas).trim() === "" ? "Enter a number" : `A whole number from 0 to ${maxWorkers}`,
    };
  }
  if (e.autoscale) {
    if (!whole(number(e.max), Math.max(least, 1), maxWorkers)) {
      return {
        most: e.max.trim() === "" ? "Enter a number" : `A whole number from ${Math.max(least, 1)} to ${maxWorkers}`,
      };
    }
    if (!kept && runsAddons(s.c)) {
      return { least: "Keep at least 1 for the add-ons" };
    }
  }
  const need = s.controlPlane + 1 + Object.values(s.entries).reduce((n, x) => n + entryMost(x), 0);
  const wasNeed = (s.c.controlPlane.desired || 1) + 1 + s.c.workerPools.reduce((n, p) => n + poolMost(p), 0);
  const have = addressRoom(s.c);
  if (have !== undefined && need > have && need > wasNeed) {
    const why = `Needs ${need} node addresses, but there are ${have}. Enter a lower number.`;
    return e.autoscale ? { most: why } : { least: why };
  }
  return undefined;
}

export function poolProblems(s: Scaling): Record<string, PoolProblem> {
  const kept = Object.values(s.entries).some((e) => entryLeast(e) > 0);
  const problems: Record<string, PoolProblem> = {};
  for (const [name, e] of Object.entries(s.entries)) {
    const p = entryProblem(s, e, kept);
    if (p !== undefined) {
      problems[name] = p;
    }
  }
  return problems;
}

export function roomFor(s: Scaling): Record<string, number> {
  const have = addressRoom(s.c);
  const all = Object.values(s.entries).reduce((n, e) => n + entryMost(e), 0);
  const room: Record<string, number> = {};
  if (have !== undefined) {
    for (const [name, e] of Object.entries(s.entries)) {
      room[name] = Math.max(0, have - s.controlPlane - 1 - (all - entryMost(e)));
    }
  }
  return room;
}

function poolDiff(p: WorkerPool, e: PoolEntry): { replicas?: number; autoscaling?: Autoscaling | null } {
  if (e.autoscale) {
    const bounds = { min: number(e.min), max: number(e.max) };
    return p.autoscaling?.min === bounds.min && p.autoscaling.max === bounds.max ? {} : { autoscaling: bounds };
  }
  const typed = e.replicas === String(p.replicas) ? {} : { replicas: number(e.replicas) };
  return p.autoscaling ? { autoscaling: null, ...typed } : typed;
}

export function poolChange(
  pools: WorkerPool[],
  entries: Record<string, PoolEntry>,
): Pick<ChangeRequest, "workerPools" | "autoscaling"> {
  const workerPools: Record<string, number> = {};
  const autoscaling: Record<string, Autoscaling | null> = {};
  for (const p of pools) {
    const e = entries[p.name];
    const d = e ? poolDiff(p, e) : {};
    if (d.replicas !== undefined) {
      workerPools[p.name] = d.replicas;
    }
    if (d.autoscaling !== undefined) {
      autoscaling[p.name] = d.autoscaling;
    }
  }
  return {
    ...(Object.keys(workerPools).length > 0 && { workerPools }),
    ...(Object.keys(autoscaling).length > 0 && { autoscaling }),
  };
}

export function freeMemory(c: Cluster, nodes: PveNode[]): number | undefined {
  const allowed = texts(c.variables["allowedNodes"]);
  const usable = nodes.filter((n) => n.online && (allowed === undefined || allowed.includes(n.node)));
  if (usable.length === 0 || usable.some((n) => n.maxMemory === undefined)) {
    return undefined;
  }
  return usable.reduce((sum, n) => sum + Math.max(0, (n.maxMemory ?? 0) - (n.memory ?? 0)), 0);
}

export function roomLine(c: Cluster, nodes: PveNode[]): string | undefined {
  const free = freeMemory(c, nodes);
  const have = addressRoom(c);
  const taken = c.controlPlane.desired + 1 + c.workerPools.reduce((n, p) => n + poolMost(p), 0);
  const parts = [
    free === undefined ? "" : `${bytes(free)} memory free`,
    have === undefined ? "" : `addresses for ${Math.max(0, have - taken)} more nodes`,
  ].filter(Boolean);
  const line = parts.join(", ");
  return line === "" ? undefined : line.charAt(0).toUpperCase() + line.slice(1);
}

export function addedWorkers(before: Cluster, p: WorkerPool): number {
  const was = before.workerPools.find((x) => x.name === p.name);
  return Math.max(0, poolMost(p) - (was === undefined ? 0 : poolMost(was)));
}

export const addedWorkersMiB = (before: Cluster, after: Cluster, p: WorkerPool): number =>
  addedWorkers(before, p) * (poolSize(after, p)?.memoryMiB ?? 0);

export function roomWarning(
  { before, after }: { before: Cluster; after: Cluster },
  pool: string,
  nodes: PveNode[],
): string | undefined {
  const p = after.workerPools.find((x) => x.name === pool);
  const free = freeMemory(after, nodes);
  if (p?.autoscaling === undefined || free === undefined) {
    return undefined;
  }
  const added = addedWorkers(before, p);
  const wanted = addedWorkersMiB(before, after, p) * bytesPerMiB;
  if (!(wanted > free)) {
    return undefined;
  }
  return `${added} more ${added === 1 ? "worker needs" : "workers need"} ${bytes(wanted)}, the nodes have ${bytes(free)} free`;
}

export function PoolFields({
  pool: p,
  pools,
  entry: e,
  problem,
  warning,
  room,
  onChange,
}: {
  pool: WorkerPool;
  pools: readonly WorkerPool[];
  entry: PoolEntry;
  problem: PoolProblem | undefined;
  warning: string | undefined;
  room: number | undefined;
  onChange: (e: PoolEntry) => void;
}): JSX.Element {
  const poolSuffix = (name: string): string => suffixOf(name, pools);
  return (
    <>
      <Field
        label={`Scaling${poolSuffix(p.name)}`}
        info="Fixed keeps the count you set. Autoscaled adds and removes workers with the load."
      >
        {(id) => (
          <select
            id={id}
            value={e.autoscale ? "autoscaled" : "fixed"}
            onChange={(ev) => onChange({ ...e, autoscale: ev.target.value === "autoscaled" })}
          >
            {fixedOrAutoscaled}
          </select>
        )}
      </Field>
      {e.autoscale ? (
        <>
          <Field label={`Fewest workers${poolSuffix(p.name)}`} error={problem?.least}>
            {(id) => (
              <input
                id={id}
                type="number"
                min={0}
                max={maxWorkers}
                value={e.min}
                onChange={(ev) => onChange({ ...e, min: ev.target.value })}
              />
            )}
          </Field>
          <Field
            label={`Most workers${poolSuffix(p.name)}`}
            error={problem?.most}
            hint={room === undefined ? undefined : `Node addresses leave room for ${room}`}
          >
            {(id) => (
              <input
                id={id}
                type="number"
                min={1}
                max={maxWorkers}
                value={e.max}
                onChange={(ev) => onChange({ ...e, max: ev.target.value })}
              />
            )}
          </Field>
          {warning !== undefined && <p className="warning">{warning}</p>}
        </>
      ) : (
        <Field
          label={`Workers${poolSuffix(p.name)}`}
          error={problem?.least}
          hint={p.autoscaling ? "Keeps its current workers unless changed" : undefined}
        >
          {(id) => (
            <input
              id={id}
              type="number"
              min={0}
              max={maxWorkers}
              value={e.replicas}
              onChange={(ev) => onChange({ ...e, replicas: ev.target.value })}
            />
          )}
        </Field>
      )}
    </>
  );
}

export function usePveNodes(): PveNode[] {
  const [nodes, setNodes] = useState<PveNode[]>([]);
  const at = usePlace();
  useEffect(() => {
    async function load(): Promise<void> {
      try {
        setNodes(await api.nodes(at));
      } catch {}
    }
    void load();
  }, [at]);
  return nodes;
}

const expanders = [
  ["least-waste", "Tightest fit"],
  ["most-pods", "Most waiting pods"],
  ["random", "Random"],
] as const;

const defaultMinutes = 10;

const maxMinutes = 1440;

function settingsOf(v: unknown): Required<AutoscalerSettings> {
  const r = record(v);
  const expander = text(r["expander"]);
  return {
    placement: text(r["placement"]) === "workload" ? "workload" : "management",
    expander: expanders.find(([k]) => k === expander)?.[0] ?? "least-waste",
    scaleDownDelayAfterAddMinutes: quantity(r["scaleDownDelayAfterAddMinutes"]) ?? defaultMinutes,
    scaleDownUnneededMinutes: quantity(r["scaleDownUnneededMinutes"]) ?? defaultMinutes,
  };
}

export function autoscalerText(c: Cluster): string {
  const s = settingsOf(c.variables["autoscaler"]);
  const pools = c.workerPools.filter((p) => p.autoscaling).length;
  return [
    pools === 0 ? "Off for every pool" : `On for ${pools} ${pools === 1 ? "pool" : "pools"}`,
    ...(s.placement === "workload" ? ["runs on control planes"] : []),
    ...(s.scaleDownUnneededMinutes === defaultMinutes ? [] : [`down after ${s.scaleDownUnneededMinutes} min`]),
  ].join(", ");
}

function MinutesField({
  label,
  hint,
  value,
  onChange,
}: {
  label: string;
  hint?: string;
  value: string;
  onChange: (v: string) => void;
}): JSX.Element {
  const problem = whole(number(value), 1, maxMinutes) ? undefined : `A whole number from 1 to ${maxMinutes}`;
  return (
    <Field label={label} error={problem} hint={hint}>
      {(id) => (
        <input
          id={id}
          type="number"
          min={1}
          max={maxMinutes}
          value={value}
          onChange={(e) => onChange(e.target.value)}
        />
      )}
    </Field>
  );
}

export function AutoscalerDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const current = settingsOf(c.variables["autoscaler"]);
  const [value, setValue] = useState(current);
  const [delay, setDelay] = useState(String(current.scaleDownDelayAfterAddMinutes));
  const [unneeded, setUnneeded] = useState(String(current.scaleDownUnneededMinutes));
  const { busy, error, send } = useChange(c, onClose);
  const inCluster = useAutoscalerInCluster(c);
  const grows = c.workerPools.some((p) => p.autoscaling);
  const next: Required<AutoscalerSettings> = {
    ...value,
    scaleDownDelayAfterAddMinutes: number(delay),
    scaleDownUnneededMinutes: number(unneeded),
  };
  const invalid = [delay, unneeded].some((m) => !whole(number(m), 1, maxMinutes));
  const changed = JSON.stringify(next) !== JSON.stringify(current);
  return (
    <Dialog
      title="Edit autoscaler"
      onClose={onClose}
      onSubmit={() => {
        void send({ variables: { autoscaler: next } });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} unchanged={!changed} problem={invalid}>
            {stageLabel}
          </Submit>
        </>
      }
    >
      {(inCluster || current.placement === "workload") && (
        <Field
          label="Runs"
          hint={value.placement === "workload" ? "Its token reads the machines of the namespace's clusters" : undefined}
          info={
            value.placement === "workload"
              ? "Needs VM.Audit on the workload pool and the management cluster's API reachable."
              : undefined
          }
        >
          {(id) => (
            <select
              id={id}
              value={value.placement}
              onChange={(e) =>
                setValue({ ...value, placement: e.target.value === "workload" ? "workload" : "management" })
              }
            >
              <option value="management">Management cluster (recommended)</option>
              {(inCluster || current.placement === "workload") && (
                <option value="workload">Cluster&apos;s control planes</option>
              )}
            </select>
          )}
        </Field>
      )}
      <Field label="Pool that grows" hint={grows ? undefined : "Needs an autoscaled pool"}>
        {(id) => (
          <select
            id={id}
            disabled={!grows}
            value={value.expander}
            onChange={(e) =>
              setValue({ ...value, expander: expanders.find(([k]) => k === e.target.value)?.[0] ?? "least-waste" })
            }
          >
            {expanders.map(([k, label]) => (
              <option key={k} value={k}>
                {label}
              </option>
            ))}
          </select>
        )}
      </Field>
      <MinutesField label="Wait after adding (minutes)" value={delay} onChange={setDelay} />
      <MinutesField label="Unneeded for (minutes)" value={unneeded} onChange={setUnneeded} />
      <ErrorBox message={error} />
    </Dialog>
  );
}

export function scaledCluster(c: Cluster, controlPlane: number, entries: Record<string, PoolEntry>): Cluster {
  const workerPools = c.workerPools.map((p): WorkerPool => {
    const e = entries[p.name] ?? poolEntry(p);
    if (e.autoscale) {
      return { ...p, autoscaling: { min: entryLeast(e) || 0, max: entryMost(e) } };
    }
    const { autoscaling: _, ...fixed } = p;
    return { ...fixed, replicas: entryMost(e) };
  });
  return {
    ...c,
    controlPlane: { ...c.controlPlane, desired: controlPlane },
    workers: { ...c.workers, desired: workerPools.reduce((sum, p) => sum + p.replicas, 0) },
    workerPools,
  };
}

function submitReason(invalid: boolean, changed: boolean): string | undefined {
  if (invalid) {
    return "Fix the numbers first";
  }
  return changed ? undefined : "Change a number first";
}

function StagedNote({ now, staged }: { now: string; staged: string }): JSX.Element | null {
  return now === staged ? null : (
    <p className="staged-value">
      Now {now}, staged {staged}
    </p>
  );
}

export function ScaleDialog({
  cluster: c,
  onClose,
  renderChecks,
  live = c,
}: {
  cluster: Cluster;
  onClose: () => void;
  renderChecks: (after: Cluster) => ReactNode;
  live?: Cluster;
}): JSX.Element {
  const current = c.controlPlane.desired || 1;
  const [controlPlane, setControlPlane] = useState(current);
  const [pools, setPools] = useState<Record<string, PoolEntry>>(
    Object.fromEntries(c.workerPools.map((p) => [p.name, poolEntry(p)])),
  );
  const nodes = usePveNodes();
  const { busy, error, send } = useChange(c, onClose);
  const scaling = { c, controlPlane, entries: pools };
  const invalid = poolProblems(scaling);
  const room = roomFor(scaling);
  const change = poolChange(c.workerPools, pools);
  const changed = controlPlane !== current || Object.keys(change).length > 0;
  const after = scaledCluster(c, controlPlane, pools);
  return (
    <Dialog
      title={`Scale ${c.name}`}
      onClose={onClose}
      onSubmit={() => {
        void send({ ...(controlPlane !== current && { controlPlaneReplicas: controlPlane }), ...change });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} problem={submitReason(Object.keys(invalid).length > 0, changed) ?? false}>
            {stageLabel}
          </Submit>
        </>
      }
    >
      <Field label="Control-plane nodes">
        {(id) => (
          <select id={id} value={controlPlane} onChange={(e) => setControlPlane(Number(e.target.value))}>
            {[...new Set([...controlPlaneSizes, current])]
              .toSorted((a, b) => a - b)
              .map((n) => (
                <option key={n} value={n}>
                  {n}
                </option>
              ))}
          </select>
        )}
      </Field>
      <StagedNote now={String(live.controlPlane.desired || 1)} staged={String(current)} />
      {c.workerPools.map((p) => {
        const entry = pools[p.name] ?? poolEntry(p);
        const was = live.workerPools.find((x) => x.name === p.name);
        return (
          <Fragment key={p.name}>
            <PoolFields
              pool={p}
              pools={c.workerPools}
              entry={entry}
              problem={invalid[p.name]}
              warning={roomWarning({ before: c, after }, p.name, nodes)}
              room={room[p.name]}
              onChange={(e) => setPools({ ...pools, [p.name]: e })}
            />
            {was !== undefined && <StagedNote now={poolText(was)} staged={poolText(p)} />}
          </Fragment>
        );
      })}
      <p className="hint">{roomLine(after, nodes)}</p>
      {(changed || c.paused === true) && Object.keys(invalid).length === 0 && renderChecks(after)}
      <ErrorBox message={error} />
    </Dialog>
  );
}
