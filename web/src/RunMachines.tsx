import { useLayoutEffect, useRef, useState, type JSX } from "react";

import { api } from "./api";
import { clusterPath } from "./cluster-paths";
import { useClusterLabel } from "./fleet";
import { Link } from "./router";
import type { HealthEvent, RunInfo, RunMachine, RunStep } from "./types";
import {
  age,
  dateTime,
  Detail,
  Info,
  localTimes,
  pollIdle,
  pollRunning,
  Status,
  timeOnly,
  usePoll,
  type Health,
} from "./ui";

const dots: Record<string, Health | "idle"> = {
  Ready: "ok",
  Waiting: "idle",
  Draining: "deleting",
  Deleting: "deleting",
};

// says is whether an event tells more than the name of what it is about.
function says(e: HealthEvent): boolean {
  return e.message !== "" && e.message !== e.object.split(" ").at(-1);
}

// The plain sentences for the controller's messages people meet often.
const plainEvents: Partial<Record<string, string>> = {
  ControlPlaneUnhealthy: "Waiting for the control plane to be healthy",
  FailedDrainNode: "Node not drained yet, trying again",
  TopologyCreate: "Cluster objects created",
  TopologyUpdate: "Cluster objects updated",
  TalosDrainBlocked: "Node held while it drains",
};

// The controller's lines that only head and close what keeps a drain.
const drainFrame = /^(?:Drain (?:not completed yet|times out)\b|No drain time limit$)/u;
const budgetShort =
  /^\* Pods? (?<pods>.+?): cannot evict pod .*The disruption budget \S+ needs (?<needs>\d+) healthy pods and has (?<has>\d+) currently/u;

// plainDrain says in plain words that disruption budgets hold a node's drain, or nothing where any
// line of the controller's text says something else.
function plainDrain(waiting: string): string | undefined {
  const held = waiting.split("\n").filter((line) => line !== "" && !drainFrame.test(line));
  const said = held.map((line) => {
    const { pods, needs, has } = budgetShort.exec(line)?.groups ?? {};
    const whose = pods?.includes(",") === true ? "their" : "its";
    return pods !== undefined && Number(has) <= Number(needs)
      ? `${pods} cannot be moved: ${whose} disruption budget needs ${needs} healthy pods and has only ${has}.`
      : undefined;
  });
  if (said.length === 0 || said.includes(undefined)) {
    return undefined;
  }
  const until = /^Drain times out (?<at>\S+)/mu.exec(waiting)?.groups?.["at"];
  const gives = until === undefined ? "" : ` Gives up at ${stamp(until)}`;
  return `${[...new Set(said)].join(" ")}${gives}`;
}

// The length from which a controller's message stands behind Details.
const longMessage = 140;

/** EventMessage is what an event says, in plain words where it is long, with its own words behind them. */
export function EventMessage({ event: e }: { event: HealthEvent }): JSX.Element {
  const times = e.count > 1 ? ` (${e.count} times)` : "";
  const long = e.message.length > longMessage || e.message.includes("\n");
  const reason = e.reason.replaceAll(/(?<=[a-z])(?=[A-Z])/gu, " ").toLowerCase();
  const plain = plainEvents[e.reason] ?? (long ? reason.charAt(0).toUpperCase() + reason.slice(1) : undefined);
  return (
    <>
      {plain ?? e.message}
      {times}
      {plain !== undefined && <Detail>{e.message}</Detail>}
    </>
  );
}

// eventsOfMachine are the events about one machine: of the machine itself or of what Cluster API
// makes for it, which an event names after its kind.
function eventsOfMachine(events: HealthEvent[], name: string): HealthEvent[] {
  return events.filter((e) => e.object.split(" ").at(-1) === name && says(e));
}

/** StepHow says in what order a step takes its machines. */
export function StepHow({ step }: { step: RunStep }): JSX.Element | null {
  return step.how === undefined ? null : <Info about={step.name}>{step.how}</Info>;
}

/**
 * StepMachines is the machines a step concerns, open while the step runs. A machine opens to the
 * events about it.
 */
export function StepMachines({
  run,
  step,
  events,
}: {
  run: RunInfo;
  step: RunStep;
  events: HealthEvent[];
}): JSX.Element | null {
  const [shown, setShown] = useState<string>();
  if (step.machines === undefined || step.machines.length === 0 || run.cluster === undefined) {
    return null;
  }
  const machines = clusterPath(run.namespace ?? "", run.cluster, "machines");
  return (
    <details className="step-machines" open={step.state === "running" ? true : undefined}>
      <summary>Machines ({step.machines.length})</summary>
      <div className="scroll">
        <table className="grid stack">
          <thead>
            <tr>
              <th>Name</th>
              <th>Proxmox VE node</th>
              <th>State</th>
              <th>Reason</th>
              <th>Since</th>
              <th>
                <span className="visually-hidden">Actions</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {step.machines.map((m) => (
              <MachineRows
                key={m.name}
                machine={m}
                to={`${machines}?machine=${encodeURIComponent(m.name)}`}
                events={eventsOfMachine(events, m.name)}
                open={shown === m.name}
                onToggle={() => setShown(shown === m.name ? undefined : m.name)}
              />
            ))}
          </tbody>
        </table>
      </div>
    </details>
  );
}

function MachineRows({
  machine: m,
  to,
  events,
  open,
  onToggle,
}: {
  machine: RunMachine;
  to: string;
  events: HealthEvent[];
  open: boolean;
  onToggle: () => void;
}): JSX.Element {
  const plain = plainDrain(m.waiting ?? "");
  return (
    <>
      <tr>
        <td className="nowrap">
          <Link to={to}>{m.name}</Link>
        </td>
        <td data-label="Proxmox VE node">{m.proxmoxNode ?? ""}</td>
        <td data-label="State" className="nowrap">
          <Status state={dots[m.state] ?? "progress"} text={m.state} />
        </td>
        <td data-label="Reason" className="waiting">
          {plain === undefined && localTimes(m.waiting ?? "")}
        </td>
        <td data-label="Since" className="nowrap">
          {age(m.since)}
        </td>
        <td className="row-action nowrap">
          {m.console !== undefined && (
            <a href={m.console} target="_blank" rel="noreferrer">
              Console
            </a>
          )}{" "}
          <button type="button" className="link" aria-expanded={open} onClick={onToggle}>
            {open ? "Hide events" : "Events"}
          </button>
        </td>
      </tr>
      {plain !== undefined && (
        <tr>
          <td colSpan={6} className="waiting">
            {plain}
            <Detail>{localTimes(m.waiting ?? "")}</Detail>
          </td>
        </tr>
      )}
      {open && (
        <tr>
          <td colSpan={6}>
            {events.length === 0 ? (
              <span className="muted">No events yet</span>
            ) : (
              <ul className="machine-events" aria-label={`Events of ${m.name}`}>
                {events.map((e) => (
                  <li key={`${e.object}|${e.reason}|${e.message}`}>
                    {e.object}: <EventMessage event={e} />
                  </li>
                ))}
              </ul>
            )}
          </td>
        </tr>
      )}
    </>
  );
}

// bottomSlack is how many pixels short of its end a log still counts as read to the end.
const bottomSlack = 8;

// The runs the controller reports in events on the cluster, and which of its events are theirs.
export const eventsOf: Partial<Record<RunInfo["kind"], (e: HealthEvent) => boolean>> = {
  "etcd-snapshot": (e) => e.action === "SnapshotEtcd" || e.action === "UploadEtcdSnapshots",
  "etcd-restore": (e) => e.action === "RestoreEtcd",
  change: () => true,
};

// stamp is when an event last happened: the time of day, with the date when it was not today.
function stamp(iso: string, now = new Date()): string {
  const at = new Date(iso);
  return at.toDateString() === now.toDateString() ? timeOnly(at) : dateTime(at);
}

/**
 * useRunEvents reads what the controller and Cluster API reported of a run since it began, for a
 * run that keeps no log of its own. The server lists them in the order they were first seen.
 */
export function useRunEvents(run: RunInfo): HealthEvent[] {
  const reads = eventsOf[run.kind] !== undefined && run.eventsSince !== undefined && run.cluster !== undefined;
  const { data } = usePoll(
    async () => (reads ? api.runEvents(run.namespace ?? "", run.cluster ?? "", run.eventsSince ?? "") : []),
    () => (run.state === "running" ? pollRunning : pollIdle),
  );
  return data ?? [];
}

// RunEvents is the events of a run, a calm stream: it follows new lines only while the reader is at its end.
export function RunEvents({
  events,
  of,
}: {
  events: HealthEvent[];
  of: (e: HealthEvent) => boolean;
}): JSX.Element | null {
  const log = useRef<HTMLDivElement>(null);
  const atBottom = useRef(true);
  const shown = events.filter((e) => of(e) && says(e));
  useLayoutEffect(() => {
    const el = log.current;
    if (el !== null && atBottom.current) {
      el.scrollTop = el.scrollHeight;
    }
  });
  // No events is no section: it would only say that nothing is there.
  if (shown.length === 0) {
    return null;
  }
  return (
    <section className="box run-log">
      <h3>Events</h3>
      <div
        ref={log}
        className="scroll log-follow"
        onScroll={(e) => {
          const el = e.currentTarget;
          atBottom.current = el.scrollHeight - el.scrollTop - el.clientHeight < bottomSlack;
        }}
      >
        <table className="grid stack" aria-label="Events">
          <thead>
            <tr>
              <th>Time</th>
              <th>Machine</th>
              <th>Event</th>
            </tr>
          </thead>
          <tbody>
            {shown.map((e) => (
              <tr key={`${e.object}|${e.reason}|${e.message}`}>
                <td className="nowrap">{stamp(e.last)}</td>
                <td data-label="Machine">{e.object.replace(/^Machine /u, "")}</td>
                <td data-label="Event">
                  <EventMessage event={e} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </section>
  );
}

// RunCluster names the cluster a run is for, or the appliance when it is for none.
export function RunCluster({ run }: { run: RunInfo }): JSX.Element {
  const label = useClusterLabel();
  if (run.cluster === undefined) {
    return <>Appliance</>;
  }
  const namespace = run.namespace ?? "";
  return <Link to={clusterPath(namespace, run.cluster, "")}>{label({ namespace, name: run.cluster })}</Link>;
}
