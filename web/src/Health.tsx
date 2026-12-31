import { Fragment, useState, type JSX } from "react";

import { api } from "./api";
import { useClusterHealth, pollUnwell } from "./cluster-health";
import { attentionFix } from "./cluster-paths";
import { faultStep, withoutInstall, type FaultPlaces, type FaultStep } from "./fault-steps";
import { machineStatus, poolLabel } from "./pool-machine";
import { Link } from "./router";
import type {
  AddonRelease,
  Attention,
  Cluster,
  ClusterHealth,
  ClusterRef,
  Condition,
  FiringAlert,
  HealthCheck,
  HealthEvent,
  HealthNode,
  HealthSection,
  HealthVM,
  Machine,
  PodLogs,
  PoolState,
  Severity,
  UnwellPod,
} from "./types";
import {
  dateTime,
  BreakableText,
  Detail,
  Dialog,
  Faults,
  Info,
  Field,
  ReadError,
  Status,
  abnormal,
  age,
  bytes,
  onlyChanging,
  ErrorBox,
  errorMessage,
  filled,
  localDates,
  Said,
  sentence,
  silenceText,
  usePoll,
  Skeleton,
  type Problem,
} from "./ui";
import { useUpgradeTold, Verdict } from "./Verdict";

const msPerSecond = 1000;
const percent = 100;
const millicoresPerCore = 1000;

type State = "ok" | "progress" | "warning" | "error" | "idle";

const severityState: Record<Severity, State> = {
  error: "error",
  warning: "warning",
  progress: "progress",
};
const severityRank: Severity[] = ["error", "warning", "progress"];

/** The id of the part of the page a section's details are in, which the tiles and the list link to. */
const anchor = (section: string): string => `health-${section}`;

// The sections of this page that have an anchor. An item of any other section gets no link, since
// it would point nowhere.
const pageSections: ReadonlySet<string> = new Set(["addons", "cluster-api", "control-plane", "conditions"]);

type PodRef = NonNullable<Attention["pod"]>;

// What may be done with an unwell pod from this page: its logs to those who may read them, and its
// page in Headlamp when one runs.
interface PodActions {
  logs: ((pod: UnwellPod) => void) | undefined;
  headlamp: string | undefined;
}

// worst is the gravest of severities, or ok for none.
function worst(severities: Severity[]): State {
  const found = severityRank.find((s) => severities.includes(s));
  return found === undefined ? "ok" : severityState[found];
}

// since shows how long ago, with the time itself on hover.
function Since({ at, empty = "" }: { at?: string | undefined; empty?: string }): JSX.Element {
  return (
    <td data-label="Since" title={filled(at) ? dateTime(at) : undefined}>
      {filled(at) ? age(at) : empty}
    </td>
  );
}

// SectionNote says why a section shows less than it should: it could not be read, or only in part.
function SectionNote<T>({ section, what }: { section: HealthSection<T>; what: string }): JSX.Element | null {
  if (filled(section.error)) {
    return (
      <div className="warning">
        Couldn&apos;t read {what}
        <Detail>{section.error}</Detail>
      </div>
    );
  }
  if (section.truncated === true) {
    return <p className="muted">First {section.items.length} shown</p>;
  }
  return null;
}

// ReadNote says only that a section could not be read, as a section with nothing to report has no panel.
function ReadNote<T>({ section, what }: { section: HealthSection<T>; what: string }): JSX.Element | null {
  return filled(section.error) ? <SectionNote section={section} what={what} /> : null;
}

interface Tile {
  section: string;
  label: string;
  value: string;
  state: State;
  detail?: string | undefined;
}

function readyState(nodes: HealthNode[]): State {
  const ready = nodes.filter((n) => n.ready).length;
  if (ready === nodes.length) {
    return "ok";
  }
  if (onlyChanging(nodes)) {
    return "progress";
  }
  return ready * 2 <= nodes.length ? "error" : "warning";
}

const notRead = { value: "Not read", state: "idle" } as const;

// etcdNote is what the control plane's provider says of etcd, which kubeadm's does and the others do not.
function etcdNote(h: ClusterHealth): { detail: string; healthy: boolean } | undefined {
  const etcd = h.controlPlane.conditions.find((x) => x.type === "EtcdClusterHealthy");
  if (etcd === undefined) {
    return undefined;
  }
  if (etcd.status === "True") {
    return { detail: "etcd healthy", healthy: true };
  }
  if (etcd.expected === true) {
    return { detail: "etcd changing", healthy: true };
  }
  return { detail: "etcd unhealthy", healthy: false };
}

function controlPlaneTile(h: ClusterHealth): Tile {
  const nodes = h.nodes.items.filter((n) => n.role === "control-plane");
  const etcd = etcdNote(h);
  // Unread, its nodes are only machines whose readiness nobody knows, not nodes known to be down.
  if (nodes.length === 0 || filled(h.workload)) {
    return {
      section: "nodes",
      label: "Control plane",
      ...notRead,
      detail: etcd?.detail,
    };
  }
  const leaving = nodes.filter((n) => n.leaving === true).length;
  const staying = nodes.filter((n) => n.leaving !== true);
  const ready = staying.filter((n) => n.ready).length;
  const state = etcd?.healthy === false ? "error" : readyState(staying);
  return {
    section: "nodes",
    label: "Control plane",
    value: `${ready} of ${staying.length} ready${leaving > 0 ? `, ${leaving} leaving` : ""}`,
    state,
    detail: etcd?.detail,
  };
}

function workersTile(h: ClusterHealth): Tile {
  const nodes = h.nodes.items.filter((n) => n.role === "worker");
  if (filled(h.workload)) {
    return { section: "nodes", label: "Workers", ...notRead };
  }
  if (nodes.length === 0) {
    return filled(h.nodes.error)
      ? { section: "nodes", label: "Workers", ...notRead }
      : {
          section: "nodes",
          label: "Workers",
          value: "None",
          state: "ok",
          // The control planes stay tainted while a pool may grow, so pods wait for a worker instead.
          detail: h.pools.items.some((p) => p.autoscaling !== undefined)
            ? "Autoscaled from 0"
            : "Workloads on the control plane",
        };
  }
  const ready = nodes.filter((n) => n.ready).length;
  return {
    section: "nodes",
    label: "Workers",
    value: `${ready} of ${nodes.length} ready`,
    state: readyState(nodes),
  };
}

function pressureTile(h: ClusterHealth): Tile {
  const joined = h.nodes.items.filter((n) => n.joined);
  if (joined.length === 0) {
    return { section: "nodes", label: "Node pressure", ...notRead };
  }
  const pressed = joined.filter(
    (n) => (n.pressure ?? []).length > 0 || (n.unschedulable === true && n.leaving !== true),
  );
  if (pressed.length === 0) {
    return {
      section: "nodes",
      label: "Node pressure",
      value: "None",
      state: "ok",
    };
  }
  return {
    section: "nodes",
    label: "Node pressure",
    value: `${pressed.length} of ${joined.length} nodes`,
    state: "warning",
  };
}

function podsTile(h: ClusterHealth): Tile {
  if (filled(h.workload) || (filled(h.pods.error) && h.pods.items.length === 0)) {
    return { section: "faults", label: "Unhealthy pods", ...notRead };
  }
  const n = h.pods.items.length;
  return {
    section: "faults",
    label: "Unhealthy pods",
    value: n === 0 ? "None" : `${n}${h.pods.truncated === true ? "+" : ""}`,
    state: worst(h.pods.items.map((p) => p.severity)),
  };
}

function addonsTile(h: ClusterHealth): Tile {
  const releases = h.addons.items;
  if (filled(h.addons.error)) {
    return { section: "addons", label: "Add-ons", ...notRead };
  }
  if (releases.length === 0) {
    return { section: "addons", label: "Add-ons", value: "None", state: "ok" };
  }
  const deployed = releases.filter((r) => r.ready).length;
  return {
    section: "addons",
    label: "Add-ons",
    value: `${deployed} of ${releases.length} deployed`,
    state: worst(h.attention.filter((a) => a.section === "addons").map((a) => a.severity)),
  };
}

function healthChecksTile(h: ClusterHealth): Tile {
  const checks = h.healthChecks.items;
  if (filled(h.healthChecks.error)) {
    return { section: "cluster-api", label: "Health checks", ...notRead };
  }
  if (checks.length === 0) {
    return {
      section: "cluster-api",
      label: "Health checks",
      value: "None",
      state: "warning",
    };
  }
  let expected = 0;
  let healthy = 0;
  for (const x of checks) {
    expected += x.expected;
    healthy += x.healthy;
  }
  let state: State = "ok";
  if (checks.some((x) => !x.allowed)) {
    state = "error";
  } else if (checks.some((x) => (x.remediating ?? []).length > 0)) {
    state = "progress";
  }
  return {
    section: "cluster-api",
    label: "Health checks",
    value: `${healthy} of ${expected} healthy`,
    state,
  };
}

// certificatesTile says whether any certificate runs out within the renewal window, which the controller
// watches. A machine's certificates renew when the machine is replaced, on its own or at an upgrade.
function certificatesTile(h: ClusterHealth): Tile {
  const found = h.attention.find((a) => a.what === "Certificates expire" || a.what === "Renewing certificates");
  const section = "nodes";
  if (found === undefined) {
    return {
      section,
      label: "Certificates",
      value: "None expire in 60 days",
      state: "ok",
    };
  }
  return found.what === "Certificates expire"
    ? { section, label: "Certificates", value: "Expire soon", state: "warning" }
    : { section, label: "Certificates", value: "Renewing", state: "progress" };
}

const alertsNamed = 3;

function alertsTile(alerts: HealthSection<FiringAlert>): Tile {
  if (filled(alerts.error)) {
    return { section: "faults", label: "Alerts", ...notRead };
  }
  const firing = alerts.items.filter((a) => a.silenced !== true);
  if (firing.length === 0) {
    return { section: "faults", label: "Alerts", value: "None", state: "ok" };
  }
  const names = [
    ...new Set(
      firing.toSorted((a, b) => Number(b.severity === "error") - Number(a.severity === "error")).map((a) => a.title),
    ),
  ];
  const more = names.length - alertsNamed;
  return {
    section: "faults",
    label: "Alerts",
    value: `${firing.length}${alerts.truncated === true ? "+" : ""} firing`,
    state: worst(firing.map((a) => a.severity)),
    detail: `${names.slice(0, alertsNamed).join(", ")}${more > 0 ? ` +${more}` : ""}`,
  };
}

// A stale reading is the last one shown once a later read failed or none answered in time.
function Tiles({ health: h, stale }: { health: ClusterHealth; stale: boolean }): JSX.Element {
  const tiles = [
    controlPlaneTile(h),
    workersTile(h),
    pressureTile(h),
    podsTile(h),
    addonsTile(h),
    healthChecksTile(h),
    certificatesTile(h),
  ];
  if (h.alerts !== undefined) {
    tiles.push(alertsTile(h.alerts));
  }
  return (
    <ul className={stale ? "glance glance-stale" : "glance"} aria-label={stale ? "At a glance, stale" : "At a glance"}>
      {tiles.map((t) => (
        <li key={t.label}>
          <a className={`glance-item glance-${t.state}`} href={`#${anchor(t.section)}`}>
            <span className="muted">{t.label}</span>
            <Status state={t.state} text={t.value} />
            {filled(t.detail) && <span className="muted">{t.detail}</span>}
          </a>
        </li>
      ))}
    </ul>
  );
}

const podKey = (p: PodRef): string => `${p.namespace}/${p.name}`;

/** AcceptUpgrade lets the automatic upgrade to a version go past what its checks listed. */
function AcceptUpgrade({
  cluster,
  version,
  findings,
}: {
  cluster: { namespace: string; name: string };
  version: string;
  /** What the checks found, which the upgrade goes past. */
  findings: string | undefined;
}): JSX.Element {
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState(false);
  const [error, setError] = useState<string>();
  if (done) {
    return <span className="hint">Accepted for {version}.</span>;
  }
  const accept = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await api.acceptUpgrade(cluster.namespace, cluster.name, version);
      setAsking(false);
      setDone(true);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <>
      <button type="button" onClick={() => setAsking(true)}>
        Upgrade anyway
      </button>
      {asking && (
        <Dialog
          title={`Upgrade to ${version}`}
          onClose={() => setAsking(false)}
          onSubmit={() => {
            void accept();
          }}
          actions={
            <>
              <button type="button" onClick={() => setAsking(false)}>
                Cancel
              </button>
              <button type="submit" className="primary" disabled={busy}>
                Upgrade anyway
              </button>
            </>
          }
        >
          <p>The next automatic upgrade goes ahead despite these findings.</p>
          {filled(findings) && <p className="warning">{withoutInstall(localDates(findings))}</p>}
          <ErrorBox message={error} />
        </Dialog>
      )}
    </>
  );
}

// podRemedy is what to do first about a pod that is not running, by the reason it gives.
const podRemedy: Record<string, string> = {
  CrashLoopBackOff: "Read its log for why it keeps exiting.",
  Error: "Read its log for why it exited.",
  OOMKilled: "It ran out of memory. Raise its memory limit.",
  ImagePullBackOff: "Check the image name and that the cluster can pull it.",
  ErrImagePull: "Check the image name and that the cluster can pull it.",
  CreateContainerConfigError: "Check the config map or secret it names exists.",
  Pending: "Check its requests and the nodes' taints.",
};

// podButtons are a pod fault's way to its log and to Headlamp, when it has either.
function podButtons(pod: UnwellPod, { logs, headlamp }: PodActions): JSX.Element | undefined {
  const canLog = logs !== undefined && pod.containers.length > 0;
  if (!canLog && !filled(headlamp)) {
    return undefined;
  }
  return (
    <>
      {canLog && (
        <button type="button" onClick={() => logs(pod)}>
          Logs
        </button>
      )}
      {filled(headlamp) && (
        <a
          className="button"
          href={`${headlamp}/pods/${encodeURIComponent(pod.namespace)}/${encodeURIComponent(pod.name)}`}
          target="_blank"
          rel="noopener noreferrer"
        >
          Headlamp
        </a>
      )}
    </>
  );
}

interface FaultCluster {
  namespace: string;
  name: string;
}

// FaultButtons are the buttons behind a fault's Details: the place it is done, the pod's own and the way to accept it.
function FaultButtons({
  a,
  fix,
  step,
  podActions,
  cluster,
}: {
  a: Attention;
  fix: { to: string } | undefined;
  step: FaultStep | undefined;
  podActions: JSX.Element | undefined;
  cluster: FaultCluster;
}): JSX.Element {
  return (
    <>
      {fix !== undefined && <Link to={fix.to}>Open it</Link>}
      {step?.link !== undefined && <Link to={step.link.to}>{step.link.label}</Link>}
      {fix === undefined && step?.link === undefined && pageSections.has(a.section) && (
        <a href={`#${anchor(a.section)}`}>Show it</a>
      )}
      {podActions}
      {filled(a.accept) && <AcceptUpgrade cluster={cluster} version={a.accept} findings={a.message} />}
      {filled(a.docs) && (
        <a href={a.docs} target="_blank" rel="noreferrer">
          How to fix
        </a>
      )}
    </>
  );
}

function machinePlace(a: Attention, { nodes }: FaultPlaces): string | undefined {
  const vm = nodes?.find((n) => n.machine !== undefined && n.machine === a.machine)?.vm;
  return vm === undefined ? undefined : `Machine ${a.machine} is VM ${vm.id} on ${vm.node}.`;
}

function resumeButton(a: Attention, step: FaultStep | undefined): JSX.Element | undefined {
  const resume = a.what === "Paused" ? step?.link : undefined;
  return (
    resume && (
      <Link className="fault-button" to={resume.to}>
        {resume.label}
      </Link>
    )
  );
}

// faultProblem is one attention item as the fault line shows it, with the buttons its fix opens.
function faultProblem(
  a: Attention,
  pod: UnwellPod | undefined,
  on: { actions: PodActions; cluster: FaultCluster; places: FaultPlaces },
): Problem {
  const { actions, cluster, places } = on;
  const fix = attentionFix(cluster, a);
  const podActions = pod === undefined ? undefined : podButtons(pod, actions);
  const step = faultStep({ ...cluster, ...places }, a, pod);
  const where = machinePlace(a, places);
  const remedy = (pod === undefined ? undefined : podRemedy[pod.reason]) ?? step?.remedy;
  const command = filled(a.command) ? a.command : step?.command;
  const acts = [
    command,
    fix,
    podActions,
    step?.link,
    filled(a.accept) ? a.accept : undefined,
    filled(a.docs) ? a.docs : undefined,
  ].some((x) => x !== undefined);
  return {
    direct: resumeButton(a, step),
    // An alert's description holds figures that change between reads, which would close an opened row.
    key: `${a.section}/${a.what}/${(a.section === "alerts" ? (a.fingerprint ?? a.since) : a.message) ?? ""}`,
    severity: a.severity,
    title: a.what,
    detail: filled(a.message) ? withoutInstall(localDates(a.message)) : undefined,
    remedy: acts && where !== undefined ? [remedy, where].filter((s) => filled(s)).join(" ") : remedy,
    command,
    acts,
    actions:
      acts || pageSections.has(a.section) ? (
        <FaultButtons a={a} fix={fix} step={step} podActions={podActions} cluster={cluster} />
      ) : undefined,
    since: a.since,
    silenced: a.silenced === undefined ? undefined : silenceText(a.silenced),
  };
}

// HealthFaults lists everything the cluster's read found wrong, once each, worst first, with what to do next.
// The progress of Cluster API's own objects, which an upgrade's run line counts.
const rollout = (a: Attention): boolean =>
  a.severity === "progress" && (a.section === "cluster-api" || a.section === "control-plane");

function HealthFaults({
  health: h,
  actions,
  cluster,
  told,
}: {
  health: ClusterHealth;
  actions: PodActions;
  cluster: { namespace: string; name: string };
  told: boolean;
}): JSX.Element | null {
  const pods = new Map(h.pods.items.map((p) => [podKey(p), p]));
  const places: FaultPlaces = {
    online: h.nodes.items.find((n) => n.vm?.status === "running")?.vm?.node,
    nodes: h.nodes.items,
  };
  const problem = (a: Attention): Problem =>
    faultProblem(a, a.pod === undefined ? undefined : pods.get(podKey(a.pod)), { actions, cluster, places });
  const workloads = h.attention.filter((a) => a.section === "pods").map((a) => problem(a));
  return (
    <div id={anchor("faults")}>
      <Faults
        problems={h.attention.filter((a) => a.section !== "pods" && !(told && rollout(a))).map((a) => problem(a))}
        label="Needs attention"
      />
      {workloads.length > 0 && (
        <>
          <h3>
            Workloads <span className="muted">{workloads.length}</span>
          </h3>
          <Faults problems={workloads} label="Workloads" />
        </>
      )}
    </div>
  );
}

// SilencedAlerts lists the alerts a silence holds back, greyed, so that nothing is hidden.
function SilencedAlerts({ alerts }: { alerts: FiringAlert[] }): JSX.Element | null {
  const held = alerts.filter((a) => a.silenced === true);
  if (held.length === 0) {
    return null;
  }
  return (
    <ul className="problems silenced-alerts" aria-label="Silenced alerts">
      {held.map((a) => (
        <li key={`${a.name}/${a.namespace ?? ""}`} className="problem silenced">
          <div className="fault-line">
            <Status state="idle" text={a.title} />
            <span className="muted">Silenced</span>
          </div>
        </li>
      ))}
    </ul>
  );
}

const share = (part: number, whole: number): string => `${Math.round((part / whole) * percent)}%`;

// uptime is how long a VM has run, as the page says how long ago things happened.
function uptime(seconds: number): string {
  return age(new Date(Date.now() - seconds * msPerSecond).toISOString());
}

const cores = (millicores: number): string => (millicores / millicoresPerCore).toFixed(1);

function CPUCell({ node: n, vm }: { node: HealthNode; vm: HealthVM | undefined }): JSX.Element {
  return (
    <td data-label="CPU">
      {vm !== undefined && vm.status === "running" && (
        <div className="use">
          <meter className="bar" min={0} max={1} value={vm.cpu} aria-label={`${n.name}'s CPU use`} />
          <span className="use-figure">
            {share(vm.cpu, 1)} of {vm.cores} {vm.cores === 1 ? "core" : "cores"}
          </span>
        </div>
      )}
      {n.cpu !== undefined && n.cpu.allocatable > 0 && (
        <div className="hint">
          Requested {cores(n.cpu.requested)} of {cores(n.cpu.allocatable)} cores
        </div>
      )}
    </td>
  );
}

function MemoryCell({ node: n }: { node: HealthNode }): JSX.Element {
  const use = n.memoryUse;
  return (
    <td data-label="Memory">
      {use !== undefined && (
        <div className="use" title={`From ${use.source}`}>
          <meter className="bar" min={0} max={use.max} value={use.used} aria-label={`${n.name}'s memory use`} />
          <span className="use-figure">
            {bytes(use.used)} of {bytes(use.max)}
          </span>
        </div>
      )}
      {n.memory !== undefined && n.memory.allocatable > 0 && (
        <div className="hint">
          Requested {bytes(n.memory.requested)} of {bytes(n.memory.allocatable)}
        </div>
      )}
    </td>
  );
}

// nodeStatus says how a node stands. inside is whether the cluster itself was read, without which a
// node not ready may have joined long ago.
function nodeStatus(n: HealthNode, inside: boolean): { state: State; text: string } {
  if (!n.joined) {
    if (n.ready) {
      return { state: "ok", text: "Ready" };
    }
    return inside ? { state: "progress", text: "Joining" } : { state: "idle", text: "Unknown" };
  }
  if (!n.ready) {
    // As the machines say it: down once it has been not ready for longer than starting takes.
    if (n.down !== true) {
      return { state: "progress", text: "Not ready" };
    }
    return {
      state: "error",
      text: n.silent === true ? "Not reporting" : "Not ready",
    };
  }
  if (n.leaving === true) {
    return { state: (n.pressure ?? []).length === 0 ? "progress" : "warning", text: "Leaving" };
  }
  if ((n.pressure ?? []).length > 0 || n.unschedulable === true) {
    return { state: "warning", text: "Ready" };
  }
  return { state: "ok", text: "Ready" };
}

// How the node conditions reporting a shortage read.
const pressureText: Record<string, string> = {
  MemoryPressure: "Memory pressure",
  DiskPressure: "Disk pressure",
  PIDPressure: "PID pressure",
  NetworkUnavailable: "No network",
};

// nodeNotes lists what keeps work off a node: its pressures and a cordon.
function nodeNotes(n: HealthNode): string[] {
  const notes = (n.pressure ?? []).map((p) => pressureText[p] ?? p);
  if (n.leaving === true) {
    if (!n.joined || !n.ready) {
      notes.push("Leaving");
    }
  } else if (n.unschedulable === true) {
    notes.push("Cordoned");
  }
  return notes;
}

function rowClass(n: HealthNode, state: string): string {
  if (n.silenced !== undefined) {
    return "silenced";
  }
  return state === "ok" ? "" : "attention";
}

function NodeRow({
  node: n,
  machine,
  inside,
  pools,
}: {
  node: HealthNode;
  machine: Machine | undefined;
  inside: boolean;
  pools: readonly { name: string }[];
}): JSX.Element {
  // A machine not ready or on its way out reads here as it does on Machines and in its run.
  const own = machine !== undefined && (n.leaving === true || !machine.ready);
  const s = own ? machineStatus(machine, false, n) : nodeStatus(n, inside);
  const { vm } = n;
  return (
    <tr className={rowClass(n, s.state)}>
      <td className="nowrap">
        {n.name}
        {n.silenced !== undefined && <div className="hint">{silenceText(n.silenced)}</div>}
        <div className="hint">
          {n.role === "control-plane"
            ? "Control plane"
            : `Worker${filled(n.pool) ? `, pool ${poolLabel(n.pool, pools)}` : ""}`}
        </div>
        {(n.taints ?? []).length > 0 && (
          <ul className="node-tags" aria-label={`${n.name} taints`}>
            {(n.taints ?? []).map((t) => (
              <li key={t} className="taint" title="Not from the pool">
                <BreakableText text={t} />
              </li>
            ))}
          </ul>
        )}
      </td>
      <td data-label="Status">
        <Status state={s.state} text={s.text} />
        {filled(n.message) && (
          <Detail>
            <Said text={n.message} />
          </Detail>
        )}
        {nodeNotes(n).map((x) => (
          <div key={x} className="hint">
            {x}
          </div>
        ))}
      </td>
      <CPUCell node={n} vm={vm} />
      <MemoryCell node={n} />
      <td data-label="Pods" className="nowrap">
        {n.joined ? n.pods : ""}
      </td>
      <td data-label="Kubelet">
        <BreakableText text={n.kubelet ?? ""} />
      </td>
      <td data-label="Up" className="nowrap lesser">
        {vm !== undefined && vm.status === "running" ? uptime(vm.uptime) : (vm?.status ?? "")}
      </td>
    </tr>
  );
}

function Nodes({ health: h, machines }: { health: ClusterHealth; machines: Machine[] }): JSX.Element {
  return (
    <div className="box scroll" id={anchor("nodes")}>
      <h3>Nodes</h3>
      <SectionNote section={h.nodes} what="nodes" />
      {filled(h.vms) && (
        <div className="muted">
          No figures from Proxmox VE
          <Detail>{h.vms}</Detail>
        </div>
      )}
      <table className="grid stack-wide nodes-table">
        <thead>
          <tr>
            <th>Name</th>
            <th>Status</th>
            <th>CPU</th>
            <th>Memory</th>
            <th>Pods</th>
            <th>Kubelet</th>
            <th className="lesser">Up</th>
          </tr>
        </thead>
        <tbody>
          {h.nodes.items.length === 0 && (
            <tr>
              <td colSpan={7} className="muted">
                No nodes yet
              </td>
            </tr>
          )}
          {h.nodes.items.map((n) => (
            <NodeRow
              key={n.name}
              node={n}
              machine={machines.find((m) => m.name === n.machine)}
              inside={!filled(h.workload)}
              pools={h.pools.items}
            />
          ))}
        </tbody>
      </table>
    </div>
  );
}

function addonStatus(r: AddonRelease): { state: State; text: string } {
  if (r.ready) {
    return { state: "ok", text: "Deployed" };
  }
  if (r.status === "failed") {
    return { state: "error", text: "Failed" };
  }
  return {
    state: "progress",
    text: filled(r.status) ? sentence(r.status).replace(/\.$/u, "") : "Installing",
  };
}

function Addons({ health: h }: { health: ClusterHealth }): JSX.Element {
  return (
    <div className="scroll" id={anchor("addons")}>
      <h4>Add-ons</h4>
      <SectionNote section={h.addons} what="add-ons" />
      <table className="grid stack">
        <thead>
          <tr>
            <th>Release</th>
            <th>Chart</th>
            <th>Status</th>
            <th>Revision</th>
            <th>Since</th>
          </tr>
        </thead>
        <tbody>
          {h.addons.items.length === 0 && (
            <tr>
              <td colSpan={5} className="muted">
                No add-ons
              </td>
            </tr>
          )}
          {h.addons.items.map((r) => {
            const s = addonStatus(r);
            return (
              <tr key={r.name} className={s.state === "ok" ? "" : "attention"}>
                <td>
                  {r.release}
                  {filled(r.namespace) && <div className="hint">{r.namespace}</div>}
                </td>
                <td data-label="Chart">
                  {r.chart}
                  {filled(r.version) && ` ${r.version}`}
                </td>
                <td data-label="Status">
                  <Status state={s.state} text={s.text} />
                  {filled(r.message) && (
                    <Detail>
                      <Said text={r.message} />
                    </Detail>
                  )}
                </td>
                <td data-label="Revision">{r.revision ?? ""}</td>
                <Since at={r.since} />
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

function poolStatus(p: PoolState): { state: State; text: string } {
  if (p.rollingOut) {
    return { state: "progress", text: "Rolling out" };
  }
  if (p.ready < p.desired || p.available < p.desired) {
    return { state: "warning", text: "Short of machines" };
  }
  return { state: "ok", text: "Steady" };
}

function Pools({ pools }: { pools: HealthSection<PoolState> }): JSX.Element | null {
  if (pools.items.length === 0 && !filled(pools.error)) {
    return null;
  }
  return (
    <>
      <h5>Worker pools</h5>
      <SectionNote section={pools} what="worker pools" />
      <table className="grid stack">
        <thead>
          <tr>
            <th>Pool</th>
            <th>Status</th>
            <th>Desired</th>
            <th>Ready</th>
            <th>Available</th>
            <th>Up to date</th>
          </tr>
        </thead>
        <tbody>
          {pools.items.map((p) => {
            const s = poolStatus(p);
            return (
              <tr key={p.name} className={s.state === "ok" ? "" : "attention"}>
                <td className="nowrap">{poolLabel(p.name, pools.items)}</td>
                <td data-label="Status">
                  <Status state={s.state} text={s.text} />
                  {filled(p.message) && (
                    <Detail>
                      <Said text={p.message} />
                    </Detail>
                  )}
                </td>
                <td data-label="Desired">
                  {p.desired}
                  {p.autoscaling && (
                    <div className="hint">
                      Autoscaled, {p.autoscaling.min} to {p.autoscaling.max}
                    </div>
                  )}
                  {filled(p.autoscalerDown) && <div className="hint-warning">{p.autoscalerDown}</div>}
                </td>
                <td data-label="Ready">{p.ready}</td>
                <td data-label="Available">{p.available}</td>
                <td data-label="Up to date">{p.upToDate}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </>
  );
}

function checkStatus(x: HealthCheck): { state: State; text: string } {
  if (!x.allowed) {
    return { state: "error", text: "Replacing paused" };
  }
  if ((x.remediating ?? []).length > 0) {
    return { state: "progress", text: "Replacing machines" };
  }
  return {
    state: x.healthy === x.expected ? "ok" : "warning",
    text: `${x.healthy} of ${x.expected} healthy`,
  };
}

function HealthChecks({ checks, pools }: { checks: HealthSection<HealthCheck>; pools: PoolState[] }): JSX.Element {
  return (
    <>
      <h5>Machine health checks</h5>
      <SectionNote section={checks} what="health checks" />
      <table className="grid">
        <thead>
          <tr>
            <th>Check</th>
            <th>Status</th>
            <th>Replacing</th>
          </tr>
        </thead>
        <tbody>
          {checks.items.length === 0 && (
            <tr>
              <td colSpan={3} className="muted">
                None: failed machines stay
              </td>
            </tr>
          )}
          {checks.items.map((x) => {
            const s = checkStatus(x);
            return (
              <tr key={x.name} className={s.state === "ok" ? "" : "attention"}>
                <td className="nowrap">{poolLabel(x.name, pools)}</td>
                <td>
                  <Status state={s.state} text={s.text} />
                  {filled(x.message) && (
                    <Detail>
                      <Said text={x.message} />
                    </Detail>
                  )}
                </td>
                <td>{(x.remediating ?? []).join(", ")}</td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </>
  );
}

function ConditionTable({ conditions, empty }: { conditions: Condition[]; empty: string }): JSX.Element {
  return (
    <table className="grid events">
      <thead>
        <tr>
          <th>Type</th>
          <th>Status</th>
          <th>Reason</th>
          <th>Message</th>
          <th>Since</th>
        </tr>
      </thead>
      <tbody>
        {conditions.length === 0 && (
          <tr>
            <td colSpan={5} className="muted">
              {empty}
            </td>
          </tr>
        )}
        {conditions.map((x) => {
          const attention = abnormal(x.type, x.status) && x.expected !== true;
          return (
            <tr key={x.type} className={attention ? "attention" : ""}>
              <td className="nowrap">
                {attention && <span className="visually-hidden">Needs attention: </span>}
                {x.type}
              </td>
              <td>{x.status}</td>
              <td className="nowrap">{x.reason ?? ""}</td>
              <td className="message">
                <Said text={withoutInstall(localDates(x.message ?? ""))} />
              </td>
              <Since at={x.since} />
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}

function ClusterAPI({ health: h }: { health: ClusterHealth }): JSX.Element {
  const cp = h.controlPlane;
  return (
    <div className="scroll" id={anchor("cluster-api")}>
      <h4>
        Cluster API{" "}
        <Info about="Cluster API">
          Cluster API is the Kubernetes project that builds and replaces the machines. Rows here show what it holds now.
        </Info>
      </h4>
      <Pools pools={h.pools} />
      <h5 id={anchor("control-plane")}>Control plane</h5>
      {filled(cp.error) && (
        <div className="warning">
          Couldn&apos;t read the control plane
          <Detail>{cp.error}</Detail>
        </div>
      )}
      <Detail>
        <ConditionTable conditions={cp.conditions} empty="No conditions yet" />
      </Detail>
      <HealthChecks checks={h.healthChecks} pools={h.pools.items} />
    </div>
  );
}

type Source = "" | HealthEvent["source"];

const sources: { value: Source; label: string }[] = [
  { value: "", label: "All" },
  { value: "workload", label: "In the cluster" },
  { value: "management", label: "Cluster API" },
];

const sourceNames = { workload: "In the cluster", management: "Cluster API", mixed: "" };

const eventKey = (e: HealthEvent): string => `${e.source}/${e.object}/${e.reason}/${e.message}`;

function EventRow({
  e,
  nested,
  open,
  onToggle,
}: {
  e: HealthEvent;
  nested?: boolean;
  open?: boolean;
  onToggle?: (() => void) | undefined;
}): JSX.Element {
  const classes = [e.type === "Warning" ? "attention" : "", nested === true ? "nested" : ""].filter(Boolean).join(" ");
  return (
    <tr className={classes}>
      <Since at={e.last} />
      <td>
        {e.reason}
        <div className="hint">{sourceNames[e.source]}</div>
      </td>
      <td>{e.object}</td>
      <td className="message">
        {onToggle === undefined ? (
          <Said text={localDates(e.message)} />
        ) : (
          <button type="button" className="link" aria-expanded={open} onClick={onToggle}>
            {e.message}
          </button>
        )}
      </td>
      <td className={e.count > 1 ? "count" : "count once"}>{e.count}</td>
    </tr>
  );
}

function Events({ events }: { events: HealthSection<HealthEvent> }): JSX.Element | null {
  const [source, setSource] = useState<Source>("");
  const [open, setOpen] = useState<readonly string[]>([]);
  const toggle = (key: string): void =>
    setOpen((was) => (was.includes(key) ? was.filter((k) => k !== key) : [...was, key]));
  if (events.items.length === 0 && !filled(events.error)) {
    return null;
  }
  const shown = events.items.filter((e) => source === "" || e.source === source || e.source === "mixed");
  return (
    <div className="box scroll" id={anchor("events")}>
      <div className="section-head">
        <h3>Last hour&apos;s events</h3>
        <fieldset className="segmented">
          <legend className="visually-hidden">Events from</legend>
          {sources.map((s) => (
            <button
              key={s.value}
              type="button"
              className={s.value === source ? "primary" : undefined}
              aria-pressed={s.value === source}
              onClick={() => setSource(s.value)}
            >
              {s.label}
            </button>
          ))}
        </fieldset>
      </div>
      <SectionNote section={events} what="events" />
      <table className="grid events">
        <thead>
          <tr>
            <th>Last</th>
            <th>Reason</th>
            <th>Object</th>
            <th>Message</th>
            <th>Count</th>
          </tr>
        </thead>
        <tbody>
          {shown.length === 0 && (
            <tr>
              <td colSpan={5} className="muted">
                No events
              </td>
            </tr>
          )}
          {shown.map((e) => {
            const key = eventKey(e);
            const folded = e.folded ?? [];
            const isOpen = open.includes(key);
            return (
              <Fragment key={key}>
                <EventRow e={e} open={isOpen} onToggle={folded.length > 0 ? () => toggle(key) : undefined} />
                {isOpen && folded.map((f) => <EventRow key={eventKey(f)} e={f} nested />)}
              </Fragment>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

// LogsDialog shows the last lines of an unwell pod's container, the unwell one first.
function LogsDialog({
  cluster,
  pod,
  onClose,
}: {
  cluster: ClusterRef;
  pod: UnwellPod;
  onClose: () => void;
}): JSX.Element {
  const [container, setContainer] = useState(pod.containers[0] ?? "");
  return (
    <Dialog
      title={`Logs of ${pod.name}`}
      onClose={onClose}
      actions={
        <button type="button" onClick={onClose}>
          Close
        </button>
      }
    >
      {pod.containers.length > 1 && (
        <Field label="Container">
          {(id) => (
            <select id={id} value={container} onChange={(e) => setContainer(e.target.value)}>
              {pod.containers.map((x) => (
                <option key={x} value={x}>
                  {x}
                </option>
              ))}
            </select>
          )}
        </Field>
      )}
      {/* Its own poll for each container, so lines of the one shown before never stand under another's name. */}
      <PodLog key={container} cluster={cluster} pod={pod} container={container} />
    </Dialog>
  );
}

// PodLog follows a container's last lines while its dialog is open, as a crash loop writes new ones.
function PodLog({ cluster, pod, container }: { cluster: ClusterRef; pod: UnwellPod; container: string }): JSX.Element {
  const read = usePoll((): Promise<PodLogs> => api.podLogs(cluster, pod, container), pollUnwell);
  const { data: logs, error } = read;
  return (
    <>
      <ReadError read={read} />
      {logs === undefined && !filled(error) && <Skeleton rows={8} />}
      {logs?.previous === true && <p className="muted">Previous run</p>}
      {logs !== undefined && (
        // oxlint-disable-next-line jsx-a11y/no-noninteractive-tabindex, jsx-a11y/prefer-tag-over-role -- a log that scrolls takes the focus so the keyboard can read it in every browser
        <pre className="log pod-log" role="region" tabIndex={0} aria-label={`Log of ${container}`}>
          {logs.lines.length === 0 ? "No lines yet" : logs.lines.join("\n")}
        </pre>
      )}
    </>
  );
}

/**
 * HealthView is a cluster's health page: what needs attention first, then its nodes, unwell pods, add-ons,
 * what Cluster API reports, the last hour's events and, last, the cluster's own conditions.
 */
export function HealthView({ cluster: c, headlamp }: { cluster: Cluster; headlamp?: string | undefined }): JSX.Element {
  const ref = { namespace: c.namespace, name: c.name };
  const read = useClusterHealth(ref);
  const { data: h, error, stale } = read;
  const [logsOf, setLogsOf] = useState<UnwellPod>();
  const told = useUpgradeTold(c);
  if (!h) {
    return (
      <>
        <div className="box">
          <ReadError read={read} />
          {!filled(error) && <Skeleton rows={2} />}
        </div>
        {!filled(error) && (
          <div className="box">
            <Skeleton rows={8} />
          </div>
        )}
      </>
    );
  }
  const actions: PodActions = {
    logs: h.logs ? setLogsOf : undefined,
    headlamp,
  };
  return (
    <>
      <div className="box">
        <Verdict cluster={c} health={h} stale={stale} told={told} />
        <ReadError read={read} />
        <HealthFaults health={h} actions={actions} cluster={ref} told={told} />
        <Tiles health={h} stale={stale} />
        <ReadNote section={h.pods} what="pods" />
        <ReadNote section={h.volumes} what="volume claims" />
        {h.alerts !== undefined && <ReadNote section={h.alerts} what="alerts" />}
        <SilencedAlerts alerts={h.alerts?.items ?? []} />
      </div>
      <Nodes health={h} machines={c.machines ?? []} />
      <Events events={h.events} />
      <details className="box support">
        <summary>For support</summary>
        <Addons health={h} />
        <ClusterAPI health={h} />
        <div className="scroll" id={anchor("conditions")}>
          <h4>
            Conditions{" "}
            <Info about="conditions">
              Each row is one fact the controller keeps about the cluster. A False under Ready or Available needs a
              look.
            </Info>
          </h4>
          <ConditionTable conditions={h.clusterConditions} empty="No conditions yet" />
        </div>
      </details>
      {logsOf !== undefined && <LogsDialog cluster={ref} pod={logsOf} onClose={() => setLogsOf(undefined)} />}
    </>
  );
}
