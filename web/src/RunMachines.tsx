import { useLayoutEffect, useRef, useState, type JSX } from "react";

import { api } from "./api";
import { clusterPath } from "./cluster-paths";
import { useClusterLabel } from "./fleet";
import { Link } from "./router";
import type { HealthEvent, RunInfo, RunMachine, RunStep } from "./types";
import { age, dateTime, Info, pollIdle, pollRunning, Status, timeOnly, usePoll, type Health } from "./ui";

const dots: Record<string, Health | "idle"> = {
  Ready: "ok",
  Waiting: "idle",
  Draining: "deleting",
  Deleting: "deleting",
};

function eventsOfMachine(events: HealthEvent[], name: string): HealthEvent[] {
  return events.filter((e) => e.object.split(" ").at(-1) === name);
}

export function StepHow({ step }: { step: RunStep }): JSX.Element | null {
  return step.how === undefined ? null : <Info about={step.name}>{step.how}</Info>;
}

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
        <td data-label="Reason">{m.waiting ?? ""}</td>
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
      {open && (
        <tr>
          <td colSpan={6}>
            {events.length === 0 ? (
              <span className="muted">No events yet</span>
            ) : (
              <ul className="machine-events" aria-label={`Events of ${m.name}`}>
                {events.map((e) => (
                  <li key={`${e.object}|${e.reason}|${e.message}`}>
                    {e.object}: {e.message}
                    {e.count > 1 ? ` (${e.count} times)` : ""}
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

const bottomSlack = 8;

export const eventsOf: Partial<Record<RunInfo["kind"], (e: HealthEvent) => boolean>> = {
  "etcd-snapshot": (e) => e.action === "SnapshotEtcd" || e.action === "UploadEtcdSnapshots",
  "etcd-restore": (e) => e.action === "RestoreEtcd",
  change: () => true,
};

function stamp(iso: string, now = new Date()): string {
  const at = new Date(iso);
  return at.toDateString() === now.toDateString() ? timeOnly(at) : dateTime(at);
}

export function eventLines(events: HealthEvent[], of: (e: HealthEvent) => boolean): string[] {
  return events
    .filter((e) => of(e))
    .map((e) => {
      const times = e.count > 1 ? ` (${e.count} times)` : "";
      return `${stamp(e.last)} ${e.object}: ${e.message}${times}`;
    });
}

export function useRunEvents(run: RunInfo): HealthEvent[] {
  const reads = eventsOf[run.kind] !== undefined && run.eventsSince !== undefined && run.cluster !== undefined;
  const { data } = usePoll(
    async () => (reads ? api.runEvents(run.namespace ?? "", run.cluster ?? "", run.eventsSince ?? "") : []),
    () => (run.state === "running" ? pollRunning : pollIdle),
  );
  return data ?? [];
}

export function RunEvents({
  events,
  of,
}: {
  events: HealthEvent[];
  of: (e: HealthEvent) => boolean;
}): JSX.Element | null {
  const log = useRef<HTMLPreElement>(null);
  const atBottom = useRef(true);
  const text = eventLines(events, of).join("\n");
  useLayoutEffect(() => {
    const el = log.current;
    if (el !== null && atBottom.current) {
      el.scrollTop = el.scrollHeight;
    }
  });
  if (text === "") {
    return null;
  }
  return (
    <section className="box run-log">
      <h3>Events</h3>
      <pre
        ref={log}
        className="log log-follow"
        aria-label="Events"
        onScroll={(e) => {
          const el = e.currentTarget;
          atBottom.current = el.scrollHeight - el.scrollTop - el.clientHeight < bottomSlack;
        }}
      >
        {text}
      </pre>
    </section>
  );
}

export function RunCluster({ run }: { run: RunInfo }): JSX.Element {
  const label = useClusterLabel();
  if (run.cluster === undefined) {
    return <>Appliance</>;
  }
  const namespace = run.namespace ?? "";
  return <Link to={clusterPath(namespace, run.cluster, "")}>{label({ namespace, name: run.cluster })}</Link>;
}
