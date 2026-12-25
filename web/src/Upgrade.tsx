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

/** PlanRead is what the API server makes of a version, checked without being made. */
export interface PlanRead {
  version: string;
  plan?: Plan;
  error?: string;
}

/** usePlan has the API server check an upgrade to version, unless it is the version running. */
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

// info is a fact about the change that is neither a pass nor a problem, so it gets no green tick.
type CheckState = "ok" | "info" | "warning" | "error" | "progress";

/** Check is one line of what to know before a change goes ahead. */
export interface Check {
  what: string;
  state: CheckState;
  text: string;
  /** What the box says when this is the only problem to accept. */
  accept?: string;
  /** The findings behind a warning, one per line. */
  detail?: string[];
  /** Shows the findings in full, for a warning that must not be missed. */
  open?: boolean;
  /** A limit the change cannot pass. It is refused, never accepted as a risk. */
  blocking?: boolean;
  /** What the line means and the first step to take, behind the "i" beside it. */
  info?: string;
  /** Reads again what the check could not read. */
  retry?: () => void;
}

/** useUpgradeChecks reads what the version would run into inside the cluster. */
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

// isoDateLength is the part of a timestamp that names the day.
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
      text: "Blocks changes while its node drains",
      accept: "Accept blocked changes",
      info: "Add a second replica before upgrading.",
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

// A rollout makes each new node before it removes the old one, so it needs one address spare.
function spareAddresses(c: Cluster): number | undefined {
  const room = addressRoom(c);
  // The pools are what a plan changes, where the workers' status is what the cluster has now.
  return room === undefined
    ? undefined
    : room - c.controlPlane.desired - c.workerPools.reduce((sum, p) => sum + poolMost(p), 0);
}

// Like the server, a cluster already short is refused only when the change leaves it shorter.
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

// The memory the machines a change adds need, in MiB.
function addedMiB(before: Cluster, after: Cluster): number {
  const controlPlane = sizeOf(after.variables["controlPlaneMachine"])?.memoryMiB ?? 0;
  const added = Math.max(0, after.controlPlane.desired - before.controlPlane.desired) * controlPlane;
  return after.workerPools.reduce((sum, p) => sum + addedWorkersMiB(before, after, p), added);
}

/** NodesRead is the Proxmox VE nodes, or why they could not be read, unset until they answer. */
export type NodesRead = PveNode[] | string | undefined;

// Said of the Nodes and Memory lines when the node list fails, its cause behind Detail.
const notChecked = "Could not be checked";

// memoryCheck compares the memory new machines need with what the nodes have free. Machines that
// cannot fit are refused, as the server refuses them.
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

// nodesCheck names the Proxmox VE nodes that run the cluster's machines and are offline, or are up
// and out of the appliance's reach, which a change that deletes or makes a VM there runs into.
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
      text: `${away.map((n) => n.node).join(", ")} not answering`,
      detail: away.map((n) => `${n.node}: ${n.fault ?? ""}`),
    };
  }
  return used.length === 0
    ? undefined
    : { what: "Nodes", state: "ok", text: `${used.map((n) => n.node).join(", ")} online` };
}

const counted = (n: number, what: string): string => `${n} ${what}${n === 1 ? "" : "s"}`;

/**
 * volumesCheck warns when the cluster would have fewer workers than Proxmox VE nodes holding its
 * volumes on node-local storage. An autoscaled pool counts at its minimum. A cluster that asks for
 * no workers runs its pods on its control planes and gets no line.
 */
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

// A cluster with no worker left has nowhere to run its pods. The admission webhook warns of it too.
const workersMost = (c: Cluster): number => c.workerPools.reduce((sum, p) => sum + poolMost(p), 0);

export function workersCheck(before: Cluster, after: Cluster): Check | undefined {
  return workersMost(before) > 0 && workersMost(after) === 0
    ? { what: "Workers", state: "warning", text: "None left", detail: ["Pods stay pending until a worker is added."] }
    : undefined;
}

// Going from several control-plane nodes to one gives up the cluster's high availability.
function controlPlaneCheck(before: Cluster, after: Cluster): Check | undefined {
  return after.controlPlane.desired === 1 && before.controlPlane.desired > 1
    ? { what: "Control plane", state: "warning", text: "One has no high availability" }
    : undefined;
}

// A paused cluster carries out nothing until it is resumed, and one upgrading is busy with that.
function standingCheck(c: Cluster): Check | undefined {
  if (c.paused === true) {
    return { what: "Cluster", state: "warning", text: "Paused. Nothing runs until it is resumed" };
  }
  return rollingOut(c) ? { what: "Upgrade", state: "warning", text: "Running" } : undefined;
}

/**
 * scaleChecks are the addresses and memory a change of the cluster's size needs, and the workers
 * its volumes need, from the same figures in the Scale dialog as in Review plan.
 */
export function scaleChecks(before: Cluster, after: Cluster, nodes: NodesRead): Check[] {
  return [
    controlPlaneCheck(before, after),
    workersCheck(before, after),
    addressCheck(before, after),
    memoryCheck(before, after, nodes),
    volumesCheck(after),
  ].filter((ch) => ch !== undefined);
}

/**
 * useChecks reads what to know before a change goes ahead: what it replaces, whether the nodes have
 * the addresses and memory it needs, the removed APIs and fail-closed webhooks an upgrade meets,
 * the offline nodes, and what is wrong with the cluster already. The dialog of a change and the
 * plan that applies it show the same list. Nothing is read while it is off.
 */
export function useChecks({
  before,
  after = before,
  version,
  read,
  change = false,
  on = true,
}: {
  before: Cluster;
  /** The cluster as the change would leave it. */
  after?: Cluster;
  /** The version to read the removed APIs and webhooks for, unless the change sets none. */
  version?: string | undefined;
  /** What the API server makes of the version, for the Change line that a dialog shows. */
  read?: PlanRead | undefined;
  change?: boolean;
  on?: boolean;
}): Check[] {
  const found = useUpgradeChecks(before, on ? version : undefined);
  const [health, setHealth] = useState<ClusterHealth | string>();
  // Unread until the list answers, so that the plan waits for it.
  const [nodes, setNodes] = useState<NodesRead>();
  const { namespace, name } = before;
  // Counts the times the reads were asked for again, which reads the health and the nodes anew.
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
        // A list that fails leaves the offline nodes and the free memory unknown, which is a risk to accept.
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
  // A check that could not read what it needs offers to read it again.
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

/** needsAccepting is whether a list holds a problem that goes ahead only on the admin's say. */
export const needsAccepting = (checks: Check[]): boolean =>
  checks.some((ch) => (ch.state === "warning" || ch.state === "error") && ch.blocking !== true);

/** blocked is whether a list holds a limit the change cannot pass. */
export const blocked = (checks: Check[]): boolean => checks.some((ch) => ch.blocking === true);

/** stillChecking is whether a check has not answered yet, so that nothing it may find is passed over. */
export const stillChecking = (checks: Check[]): boolean => checks.some((ch) => ch.state === "progress");

/** ChecksList shows the checks, a problem with its findings behind Detail. */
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

// verdict is the one line over the checks: the worst of them, so that no part reads clear beside another that does not.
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

// Problems first, the worst at the top.
const stateRank: Partial<Record<CheckState, number>> = { error: 0, warning: 1 };
const rank = (ch: Check): number => stateRank[ch.state] ?? Object.keys(stateRank).length;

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
      {checks
        .toSorted((a, b) => rank(a) - rank(b))
        .map((ch) => (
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

/**
 * Accept is the box to tick before a change goes ahead that met a problem or replaces nodes, as the
 * command line asks.
 */
export function Accept({
  checks,
  required,
  accepted,
  onChange,
}: {
  checks: Check[];
  required: boolean;
  accepted: boolean;
  onChange: (accepted: boolean) => void;
}): JSX.Element | null {
  if (!required) {
    return null;
  }
  const problems = checks.filter((ch) => ch.state === "warning" || ch.state === "error");
  const only = problems.length === 1 ? problems[0]?.accept : undefined;
  return (
    <label className="accept">
      <input type="checkbox" checked={accepted} onChange={(e) => onChange(e.target.checked)} />
      {only ?? "Accept the risks"}
    </label>
  );
}

/** ScaleChecks is the Scale dialog's list, the same checks Review plan makes of the cluster as scaled. */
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
