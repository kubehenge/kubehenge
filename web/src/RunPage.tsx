import { useState, type JSX } from "react";

import { api } from "./api";
import { clusterPath } from "./cluster-paths";
import { useClusterLabel, useFleet } from "./fleet";
import { ReportProblem } from "./ReportProblem";
import { Link } from "./router";
import { askOf, startOf, TryAgain } from "./RunAgain";
import { runPath, runTitle, runView } from "./Runs";
import type { HealthEvent, Job, RunInfo, RunStep } from "./types";
import {
  dateTime,
  timeOnly,
  age,
  Elapsed,
  ErrorBox,
  logLines,
  pollIdle,
  pollRunning,
  ReadError,
  Skeleton,
  shortVersion,
  Status,
  usePoll,
} from "./ui";

const states: Record<RunInfo["state"], { state: "progress" | "warning" | "ok" | "error"; text: string }> = {
  running: { state: "progress", text: "Running" },
  stalled: { state: "warning", text: "Stalled" },
  succeeded: { state: "ok", text: "Succeeded" },
  failed: { state: "error", text: "Failed" },
};

const stepStates: Record<RunStep["state"], string> = {
  done: "Done",
  running: "Running",
  waiting: "Waiting",
  failed: "Failed",
};
const stepDots: Record<RunStep["state"], string> = {
  done: "ok",
  running: "progress",
  waiting: "idle",
  failed: "error",
};

const msPerMinute = 60_000;

// took says how long a finished run took. A running one has only its start, which says the same.
function took(r: RunInfo): string | undefined {
  if (r.started === undefined || r.finished === undefined) {
    return undefined;
  }
  const end = new Date(r.finished).getTime();
  const minutes = Math.max(0, Math.round((end - new Date(r.started).getTime()) / msPerMinute));
  return minutes < 1 ? "<1 min" : `${minutes} min`;
}

/**
 * RunPage follows one run: what it does and for which cluster, who started it, how long it has
 * taken, its first error pinned above its steps, and the log the appliance keeps of its own work.
 */
export function RunPage({ id }: { id: string }): JSX.Element {
  const fleet = useFleet();
  const [retryError, setRetryError] = useState<string>();
  const run = fleet?.runs?.find((r) => r.id === id);
  if (run === undefined) {
    const unread = fleet?.runs === undefined;
    return (
      <section className="page">
        <div className="page-head">
          <h2>Run</h2>
        </div>
        {unread && fleet?.runsRead.error === undefined && <Skeleton rows={3} />}
        {unread && fleet !== null && <ReadError read={fleet.runsRead} />}
        {!unread && <p className="muted">Run no longer kept. Runs stay 1 h, failed ones 1 day.</p>}
      </section>
    );
  }
  const { state, text } = states[run.state];
  const { to, place } = runView(run);
  const spent = took(run);
  return (
    <section className="page run-page">
      <div className="page-head">
        <div className="page-title">
          <h2>
            {runTitle(run)} <Status state={state} text={text} />
          </h2>
          <p className="facts">
            <span>
              <RunCluster run={run} />
            </span>
            {run.to !== undefined && (
              <span>
                {run.from !== undefined && `from ${shortVersion(run.from)} `}to {shortVersion(run.to)}
              </span>
            )}
            {run.by !== undefined && <span>by {run.by}</span>}
            {run.started !== undefined && <span>started {age(run.started)} ago</span>}
            {spent !== undefined && <span>took {spent}</span>}
          </p>
        </div>
        <div className="page-actions">
          <Link to={to} className="button">
            {place}
          </Link>
          <TryAgain run={run} to={to} onError={setRetryError} />
        </div>
      </div>
      <ErrorBox message={retryError} />
      <PinnedError run={run} />
      <HalfDone run={run} />
      <RunSteps run={run} />
      <RunLog run={run} />
    </section>
  );
}

// HalfDone says how far a failed run got, and what Try again does with it.
function HalfDone({ run }: { run: RunInfo }): JSX.Element | null {
  const cluster = useFleet()?.clusters?.find((c) => c.namespace === run.namespace && c.name === run.cluster);
  if (run.state !== "failed" || run.steps === undefined || run.steps.length === 0) {
    return null;
  }
  const done = run.steps.filter((s) => s.state === "done").length;
  const again = startOf(run) !== undefined || askOf(run, cluster) !== undefined;
  return (
    <p className="muted">
      {done} of {run.steps.length} steps done.{again && " Try again starts over."}
    </p>
  );
}

/** RunSteps lists the steps a run takes with where each stands, or the phase where it reports no steps. */
export function RunSteps({ run }: { run: RunInfo }): JSX.Element | null {
  if (run.steps !== undefined && run.steps.length > 0) {
    return (
      <ol className="steps" aria-label="Steps">
        {run.steps.map((s, i) => (
          <li key={s.name} className={`step step-${s.state}`}>
            <span className={`dot dot-${stepDots[s.state]}`} aria-hidden="true" />
            <span className="step-name">{s.name}</span>
            <span className="step-state">{stepStates[s.state]}</span>
            {s.at !== undefined && <span className="step-detail">{stepTime(run, i)}</span>}
            {s.detail !== undefined && <span className="step-detail">{s.detail}</span>}
          </li>
        ))}
      </ol>
    );
  }
  return run.phase === undefined ? null : <p className="muted">{run.phase}</p>;
}

const progressStates = { running: "Running", stalled: "Stalled", failed: "Failed", succeeded: "Done" } as const;

/**
 * RunProgress is a run's progress where the work belongs: what it is, how long it has gone, the
 * steps done, current and next, and its first error pinned. The run page is one click further.
 */
export function RunProgress({ run }: { run: RunInfo }): JSX.Element {
  return (
    <section className={`run-progress run-progress-${run.state}`} aria-label={`${runTitle(run)} progress`}>
      <div className="run-progress-head">
        <strong>{runTitle(run)}</strong>
        <span className="muted">
          <output>{progressStates[run.state]}</output>
          {run.state === "running" && run.started !== undefined && (
            <>
              {" "}
              <Elapsed since={run.started} />
            </>
          )}
        </span>
        <span className="spacer" />
        <Link to={runPath(run.id)}>Open run</Link>
      </div>
      <PinnedError run={run} />
      <RunSteps run={run} />
    </section>
  );
}

/**
 * RunsProgress is the progress of each run, under way, held up or failed, of one cluster or of one
 * kind, on the page that run belongs to.
 */
export function RunsProgress({
  cluster,
  kind,
}: {
  cluster?: { namespace: string; name: string };
  kind?: RunInfo["kind"];
}): JSX.Element | null {
  const runs = useFleet()?.runs?.filter(
    (r) =>
      r.state !== "succeeded" &&
      (kind === undefined || r.kind === kind) &&
      (cluster === undefined || (r.namespace === cluster.namespace && r.cluster === cluster.name)),
  );
  if (runs === undefined || runs.length === 0) {
    return null;
  }
  return (
    <div className="run-progresses">
      {runs.map((r) => (
        <RunProgress key={r.id} run={r} />
      ))}
    </div>
  );
}

// stepTime is how long a step took: from the step before it, or from the start of the run.
function stepTime(run: RunInfo, i: number): string {
  const end = Date.parse(run.steps?.[i]?.at ?? "");
  const start = Date.parse(i > 0 ? (run.steps?.[i - 1]?.at ?? "") : (run.started ?? ""));
  const minutes = Math.round((end - start) / msPerMinute);
  if (Number.isNaN(minutes) || minutes < 0) {
    return "";
  }
  return minutes < 1 ? "<1 min" : `${minutes} min`;
}

// RunCluster names the cluster a run is for, or the appliance when it is for none.
function RunCluster({ run }: { run: RunInfo }): JSX.Element {
  const label = useClusterLabel();
  if (run.cluster === undefined) {
    return <>Appliance</>;
  }
  const namespace = run.namespace ?? "";
  return <Link to={clusterPath(namespace, run.cluster, "")}>{label({ namespace, name: run.cluster })}</Link>;
}

// RunLog is whichever log a run's kind keeps.
function RunLog({ run }: { run: RunInfo }): JSX.Element | null {
  const of = eventsOf[run.kind];
  if (run.kind === "management-cluster" || run.kind === "template") {
    return <JobLog run={run} />;
  }
  if (run.kind === "backup" || run.kind === "restore") {
    return <BackupLog run={run} />;
  }
  if (of === undefined || run.eventsSince === undefined || run.namespace === undefined || run.cluster === undefined) {
    return null;
  }
  return <RunEvents run={run} since={run.eventsSince} of={of} />;
}

// PinnedError is what holds a stalled run up, or a run's first error, above its steps.
function PinnedError({ run }: { run: RunInfo }): JSX.Element | null {
  if (run.error === undefined) {
    return null;
  }
  const stalled = run.state === "stalled";
  return (
    <div className={stalled ? "pinned-error stalled" : "pinned-error"} role="alert">
      <strong>{stalled ? "Held up by" : "Error"}</strong>
      <p>{run.error}</p>
      <ReportProblem run={run} />
    </div>
  );
}

async function jobOf(kind: RunInfo["kind"]): Promise<Job | undefined> {
  if (kind === "template") {
    const templates = await api.templates();
    return templates.job;
  }
  const status = await api.setupStatus();
  return status.job;
}

// BackupLog is the end of a finished backup's or restore's log, for those who may read the cluster's
// logs: Velero writes it to the target once the run is over.
function BackupLog({ run }: { run: RunInfo }): JSX.Element | null {
  const cluster = useFleet()?.clusters?.find((c) => c.namespace === run.namespace && c.name === run.cluster);
  if (cluster?.allowed.kubeconfig !== true || run.state === "running" || run.state === "stalled") {
    return null;
  }
  return <VeleroLogBox run={run} namespace={cluster.namespace} cluster={cluster.name} />;
}

function VeleroLogBox({ run, namespace, cluster }: { run: RunInfo; namespace: string; cluster: string }): JSX.Element {
  const name = run.id.split("/").at(-1) ?? "";
  const read = run.kind === "restore" ? api.restoreLog : api.backupLog;
  const logRead = usePoll(async () => read(namespace, cluster, name), pollIdle);
  const { data: log, error } = logRead;
  return (
    <section className="box run-log">
      <h3>Log</h3>
      <ReadError read={logRead} />
      {log === undefined && error === undefined && <Skeleton rows={6} />}
      {log !== undefined && (
        <pre className="log" aria-label="Log">
          {log.lines.join("\n")}
        </pre>
      )}
    </section>
  );
}

// The runs the controller reports in events on the cluster, and which of its events are theirs.
const eventsOf: Partial<Record<RunInfo["kind"], (e: HealthEvent) => boolean>> = {
  "etcd-snapshot": (e) => e.action === "SnapshotEtcd" || e.action === "UploadEtcdSnapshots",
  "etcd-restore": (e) => e.action === "RestoreEtcd",
  change: () => true,
};

// stamp is when an event last happened: the time of day, with the date when it was not today.
function stamp(iso: string, now = new Date()): string {
  const at = new Date(iso);
  return at.toDateString() === now.toDateString() ? timeOnly(at) : dateTime(at);
}

/** eventLines are those of a run's events its kind reports, oldest first. */
export function eventLines(events: HealthEvent[], of: (e: HealthEvent) => boolean): string[] {
  return events
    .filter((e) => of(e))
    .map((e) => {
      const times = e.count > 1 ? ` (${e.count} times)` : "";
      return `${stamp(e.last)} ${e.object}: ${e.message}${times}`;
    });
}

// RunEvents is what the controller and Cluster API reported of a run since it began.
function RunEvents({
  run,
  since,
  of,
}: {
  run: RunInfo;
  since: string;
  of: (e: HealthEvent) => boolean;
}): JSX.Element | null {
  const { data: events } = usePoll(
    async () => api.runEvents(run.namespace ?? "", run.cluster ?? "", since),
    () => (run.state === "running" ? pollRunning : pollIdle),
  );
  const lines = eventLines(events ?? [], of);
  // No events is no section: it would only say that nothing is there.
  if (lines.length === 0) {
    return null;
  }
  return (
    <section className="box run-log">
      <h3>Events</h3>
      <pre className="log" aria-label="Events">
        {lines.join("\n")}
      </pre>
    </section>
  );
}

// JobLog is the end of the log the appliance keeps of a run of its own.
function JobLog({ run }: { run: RunInfo }): JSX.Element | null {
  const { data: job } = usePoll(
    async () => jobOf(run.kind),
    (shown) => (shown?.state === "running" ? pollRunning : pollIdle),
  );
  const log = job?.log ?? [];
  return (
    <section className="box run-log">
      <h3>Log</h3>
      {log.length === 0 ? (
        <p className="muted">{job === undefined ? "Loading…" : "No log yet"}</p>
      ) : (
        <pre className="log" aria-label="Log">
          {log.slice(-logLines).join("\n")}
        </pre>
      )}
    </section>
  );
}
