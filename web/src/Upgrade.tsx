import { useEffect, useState, type JSX } from "react";

import { api } from "./api";
import { addedWorkersMiB, addressRoom, freeMemory, poolMost } from "./Autoscaling";
import { rollingOut } from "./fleet";
import { sizeOf } from "./MachineFields";
import { offlineOf, unreachable } from "./offline-nodes";
import { effects } from "./plan-rows";
import { Link } from "./router";
import type { Cluster, ClusterHealth, Effect, Plan, PveNode, UpgradeChecks } from "./types";
import { Detail, Info, Status, bytes, errorMessage, localDates } from "./ui";

const effectOrder: Effect[] = ["none", "scales", "workers", "control-plane", "all"];

export interface PlanRead {
  version: string;
  plan?: Plan;
  error?: string;
}

export function usePlan(c: Cluster, version: string): PlanRead | undefined {
  const [read, setRead] = useState<PlanRead>();
  const { namespace, name, generation } = c;
  const running = c.version;
  useEffect(() => {
    let current = true;
    async function check(): Promise<void> {
      try {
        const plan = await api.plan({ namespace, name, generation }, { version });
        if (current) {
          setRead({ version, plan });
        }
      } catch (err) {
        if (current) {
          setRead({ version, error: errorMessage(err) });
        }
      }
    }
    if (version !== running) {
      void check();
    }
    return () => {
      current = false;
    };
  }, [namespace, name, generation, running, version]);
  return read?.version === version ? read : undefined;
}

type CheckState = "ok" | "info" | "warning" | "error" | "progress";

export interface Check {
  what: string;
  state: CheckState;
  text: string;
  detail?: string[];
  open?: boolean;
  blocking?: boolean;
  info?: string;
  retry?: () => void;
}

function useUpgradeChecks(c: Cluster, version: string | undefined): UpgradeChecks | string | undefined {
  const [read, setRead] = useState<{ version: string; checks: UpgradeChecks | string }>();
  const { namespace, name } = c;
  useEffect(() => {
    let current = true;
    async function load(to: string): Promise<void> {
      try {
        const checks = await api.upgradeChecks(namespace, name, to);
        if (current) {
          setRead({ version: to, checks });
        }
      } catch (err) {
        if (current) {
          setRead({ version: to, checks: errorMessage(err) });
        }
      }
    }
    if (version !== undefined) {
      void load(version);
    }
    return () => {
      current = false;
    };
  }, [namespace, name, version]);
  return version !== undefined && read?.version === version ? read.checks : undefined;
}

const isoDateLength = 10;

function removedAPIsCheck(checks: UpgradeChecks | string | undefined): Check {
  const what = "Removed APIs";
  if (checks === undefined) {
    return { what, state: "progress", text: "Checking" };
  }
  if (typeof checks === "string") {
    return { what, state: "warning", text: "Not checked", detail: [checks] };
  }
  if (checks.removedAPIs.length > 0) {
    return {
      what,
      state: "warning",
      text: "In use. Accept to upgrade",
      info: "Clients still call APIs this release removes, so they will fail. Move them to the new API, then upgrade.",
      open: true,
      detail: [
        ...checks.removedAPIs.map(
          (a) =>
            `${a.api}, removed in ${a.removedIn}${a.seen === undefined ? "" : `, last requested ${localDates(a.seen.slice(0, isoDateLength))}`}`,
        ),
        ...(checks.basis === "gauge" ? ["No request counts, so every use since start counts."] : []),
      ],
    };
  }
  const unread = checks.unchecked.filter((u) => !u.startsWith("the admission webhooks"));
  return unread.length > 0
    ? { what, state: "warning", text: "Not checked", detail: unread }
    : { what, state: "ok", text: "None in use" };
}

function webhooksCheck(checks: UpgradeChecks | string | undefined): Check | undefined {
  const what = "Webhooks";
  if (checks === undefined) {
    return { what, state: "progress", text: "Checking" };
  }
  if (typeof checks === "string") {
    return undefined;
  }
  if (checks.webhooks.length > 0) {
    return {
      what,
      state: "warning",
      text: "Check before upgrading",
      info: "A webhook with one endpoint blocks changes while its node drains. Add a second replica before upgrading.",
      open: true,
      detail: checks.webhooks.map((w) => `${w.name}: Service ${w.service} ${w.why}`),
    };
  }
  const unread = checks.unchecked.filter((u) => u.startsWith("the admission webhooks"));
  return unread.length > 0
    ? { what, state: "warning", text: "Not checked", detail: unread }
    : { what, state: "ok", text: "None at risk" };
}

function changeCheck(read: PlanRead | undefined): Check {
  if (read === undefined) {
    return { what: "Change", state: "progress", text: "Checking" };
  }
  if (read.plan === undefined) {
    return { what: "Change", state: "error", text: read.error ?? "Refused" };
  }
  const effectIndexes = read.plan.changes.map((ch) => effectOrder.indexOf(ch.effect));
  return { what: "Change", state: "info", text: effects[effectOrder[Math.max(0, ...effectIndexes)] ?? "none"] };
}

function spareAddresses(c: Cluster): number | undefined {
  const room = addressRoom(c);
  return room === undefined
    ? undefined
    : room - c.controlPlane.desired - c.workerPools.reduce((sum, p) => sum + poolMost(p), 0);
}

function addressCheck(before: Cluster, after: Cluster): Check | undefined {
  const spare = spareAddresses(after);
  if (spare === undefined) {
    return undefined;
  }
  return spare > 0
    ? { what: "Addresses", state: "ok", text: `${spare} spare` }
    : {
        what: "Addresses",
        state: "error",
        text: "None spare. Choose fewer nodes.",
        blocking: spare < (spareAddresses(before) ?? spare),
      };
}

function healthCheck(health: ClusterHealth | string | undefined): Check {
  if (health === undefined) {
    return { what: "Health", state: "progress", text: "Checking" };
  }
  if (typeof health === "string") {
    return { what: "Health", state: "warning", text: health };
  }
  if (health.verdict === "unreachable") {
    return { what: "Health", state: "error", text: "Unreachable" };
  }
  const found = health.attention;
  const errors = found.filter((a) => a.severity === "error").length;
  const warnings = found.filter((a) => a.severity === "warning").length;
  if (errors + warnings === 0) {
    return { what: "Health", state: "ok", text: "No problems" };
  }
  const count = errors + warnings;
  return {
    what: "Health",
    state: errors > 0 ? "error" : "warning",
    text: `${count} ${count === 1 ? "problem" : "problems"}`,
  };
}

const bytesPerMiB = 1_048_576;

function addedMiB(before: Cluster, after: Cluster): number {
  const controlPlane = sizeOf(after.variables["controlPlaneMachine"])?.memoryMiB ?? 0;
  const added = Math.max(0, after.controlPlane.desired - before.controlPlane.desired) * controlPlane;
  return after.workerPools.reduce((sum, p) => sum + addedWorkersMiB(before, after, p), added);
}

export type NodesRead = PveNode[] | string | undefined;

const notChecked = "Could not be checked";

function memoryCheck(before: Cluster, after: Cluster, read: NodesRead): Check | undefined {
  const wanted = addedMiB(before, after) * bytesPerMiB;
  if (typeof read === "string") {
    return wanted > 0 ? { what: "Memory", state: "warning", text: notChecked, detail: [read] } : undefined;
  }
  const free = freeMemory(after, read ?? []);
  if (!(wanted > 0) || free === undefined) {
    return undefined;
  }
  return wanted > free
    ? { what: "Memory", state: "error", text: `Needs ${bytes(wanted)}, ${bytes(free)} free`, blocking: true }
    : { what: "Memory", state: "ok", text: `${bytes(free)} free` };
}

function nodesCheck(c: Cluster, nodes: NodesRead): Check | undefined {
  if (nodes === undefined) {
    return { what: "Nodes", state: "progress", text: "Checking" };
  }
  if (typeof nodes === "string") {
    return { what: "Nodes", state: "warning", text: notChecked, detail: [nodes] };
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
    };
  }
  const away = used.filter((n) => unreachable(n));
  if (away.length > 0) {
    return {
      what: "Nodes",
      state: "warning",
      text: `${away.map((n) => n.node).join(", ")} not reachable`,
      detail: away.map((n) => `${n.node}: ${n.fault ?? ""}`),
    };
  }
  return { what: "Nodes", state: "ok", text: "All online" };
}

const counted = (n: number, what: string): string => `${n} ${what}${n === 1 ? "" : "s"}`;

export function volumesCheck(after: Cluster): Check | undefined {
  const held = after.volumeNodes ?? [];
  if (held.length === 0 || !after.workerPools.some((p) => poolMost(p) > 0)) {
    return undefined;
  }
  const workers = after.workerPools.reduce((sum, p) => sum + (p.autoscaling?.min ?? p.replicas), 0);
  const text = `On ${counted(held.length, "node")}, ${counted(workers, "worker")}`;
  if (workers >= held.length) {
    return { what: "Volumes", state: "ok", text };
  }
  return {
    what: "Volumes",
    state: "warning",
    text,
    detail: ["A pod starts only on its volume's node.", `Nodes with volumes: ${held.join(", ")}`],
  };
}

const workersMost = (c: Cluster): number => c.workerPools.reduce((sum, p) => sum + poolMost(p), 0);

export function workersCheck(before: Cluster, after: Cluster): Check | undefined {
  return workersMost(before) > 0 && workersMost(after) === 0
    ? { what: "Workers", state: "warning", text: "None left", detail: ["Pods stay pending until a worker is added."] }
    : undefined;
}

function controlPlaneCheck(before: Cluster, after: Cluster): Check | undefined {
  return after.controlPlane.desired === 1 && before.controlPlane.desired > 1
    ? { what: "Control plane", state: "warning", text: "One has no high availability" }
    : undefined;
}

function standingCheck(c: Cluster): Check | undefined {
  if (c.paused === true) {
    return { what: "Cluster", state: "warning", text: "Paused. Nothing runs until it is resumed" };
  }
  return rollingOut(c) ? { what: "Upgrade", state: "warning", text: "Running" } : undefined;
}

export function scaleChecks(before: Cluster, after: Cluster, nodes: NodesRead): Check[] {
  return [
    controlPlaneCheck(before, after),
    workersCheck(before, after),
    addressCheck(before, after),
    memoryCheck(before, after, nodes),
    volumesCheck(after),
  ].filter((ch) => ch !== undefined);
}

export function useChecks({
  before,
  after = before,
  version,
  read,
  change = false,
  on = true,
}: {
  before: Cluster;
  after?: Cluster;
  version?: string | undefined;
  read?: PlanRead | undefined;
  change?: boolean;
  on?: boolean;
}): Check[] {
  const found = useUpgradeChecks(before, on ? version : undefined);
  const [health, setHealth] = useState<ClusterHealth | string>();
  const [nodes, setNodes] = useState<NodesRead>();
  const { namespace, name } = before;
  const [tries, setTries] = useState(0);
  useEffect(() => {
    let current = true;
    async function load(): Promise<void> {
      try {
        const h = await api.health(namespace, name);
        if (current) {
          setHealth(h);
        }
      } catch (err) {
        if (current) {
          setHealth(errorMessage(err));
        }
      }
      try {
        const listed = await api.nodes();
        if (current) {
          setNodes(listed);
        }
      } catch (err) {
        if (current) {
          setNodes(errorMessage(err));
        }
      }
    }
    if (on) {
      void load();
    }
    return () => {
      current = false;
    };
    // oxlint-disable-next-line react/exhaustive-effect-dependencies -- tries asks for the reads again
  }, [namespace, name, on, tries]);
  const optional = (check: Check | undefined): Check[] => (check === undefined ? [] : [check]);
  const again = (): void => {
    setHealth(undefined);
    setNodes(undefined);
    setTries((n) => n + 1);
  };
  const retried = (check: Check | undefined, answer: unknown): Check | undefined =>
    check !== undefined && typeof answer === "string" ? { ...check, retry: again } : check;
  return [
    ...(change ? [changeCheck(read)] : []),
    ...optional(standingCheck(before)),
    ...scaleChecks(before, after, nodes),
    ...optional(retried(nodesCheck(before, nodes), nodes)),
    ...(version === undefined ? [] : [removedAPIsCheck(found), ...optional(webhooksCheck(found))]),
    ...optional(retried(healthCheck(health), health)),
  ];
}

export const needsAccepting = (checks: Check[]): boolean =>
  checks.some((ch) => (ch.state === "warning" || ch.state === "error") && ch.blocking !== true);

export const blocked = (checks: Check[]): boolean => checks.some((ch) => ch.blocking === true);

export const stillChecking = (checks: Check[]): boolean => checks.some((ch) => ch.state === "progress");

export function ChecksList({
  checks,
  healthPath,
  label,
}: {
  checks: Check[];
  healthPath: string;
  label: string;
}): JSX.Element {
  return (
    <div className="preflight-verdict">
      <Status state={verdict(checks).state} text={verdict(checks).text} />
      <ChecksParts checks={checks} healthPath={healthPath} label={label} />
    </div>
  );
}

function verdict(checks: Check[]): { state: "ok" | "progress" | "warning" | "error"; text: string } {
  const problems = checks.filter((ch) => ch.state === "warning" || ch.state === "error");
  if (problems.length > 0) {
    return {
      state: problems.some((ch) => ch.state === "error") ? "error" : "warning",
      text: `${problems.length} to look at`,
    };
  }
  return stillChecking(checks) ? { state: "progress", text: "Checking…" } : { state: "ok", text: "No problems" };
}

function ChecksParts({
  checks,
  healthPath,
  label,
}: {
  checks: Check[];
  healthPath: string;
  label: string;
}): JSX.Element {
  return (
    <dl className="preflight" aria-label={label}>
      {checks.map((ch) => (
        <div key={ch.what}>
          <dt>{ch.what === "Health" ? <Link to={healthPath}>Health</Link> : ch.what}</dt>
          <dd>
            {ch.state === "info" ? <span>{ch.text}</span> : <Status state={ch.state} text={ch.text} />}
            {ch.info !== undefined && <Info about={ch.what}>{ch.info}</Info>}
            {ch.detail !== undefined && ch.open === true && <FindingList lines={ch.detail} />}
            {ch.detail !== undefined && ch.open !== true && (
              <Detail>
                <FindingList lines={ch.detail} />
              </Detail>
            )}
            {ch.retry !== undefined && (
              <button type="button" onClick={() => ch.retry?.()}>
                Try now
              </button>
            )}
          </dd>
        </div>
      ))}
    </dl>
  );
}

function FindingList({ lines }: { lines: string[] }): JSX.Element {
  return (
    <ul className="finding-list">
      {lines.map((line) => (
        <li key={line}>{line}</li>
      ))}
    </ul>
  );
}

export function Accept({
  required,
  accepted,
  onChange,
}: {
  required: boolean;
  accepted: boolean;
  onChange: (accepted: boolean) => void;
}): JSX.Element | null {
  if (!required) {
    return null;
  }
  return (
    <label className="accept">
      <input type="checkbox" checked={accepted} onChange={(e) => onChange(e.target.checked)} />
      Accept the risks
    </label>
  );
}

export function ScaleChecks({
  cluster,
  after,
  healthPath,
}: {
  cluster: Cluster;
  after: Cluster;
  healthPath: string;
}): JSX.Element {
  const checks = useChecks({ before: cluster, after });
  return <ChecksList checks={checks} healthPath={healthPath} label="Before scaling" />;
}
