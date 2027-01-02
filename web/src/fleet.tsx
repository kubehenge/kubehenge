import { createContext, use, useCallback, useEffect, useMemo, useRef, useState, type JSX, type ReactNode } from "react";

import { adminPath } from "./admin-views";
import { api } from "./api";
import { GateButton, Reason } from "./blocked";
import { clusterPath, type View } from "./cluster-paths";
import { upgradePolicy } from "./ClusterUpgrades";
import { keptCache } from "./kept-state";
import { useClusterChanges } from "./live";
import { onSame, placeOf, usePlaces } from "./place";
import { useSend } from "./proof";
import { delayedWords } from "./request-words";
import { listRequests, refuseRequest, toDecide, type AssistantRequest } from "./requests-api";
import { lostSecrets, lostText } from "./RestoreSecrets";
import { Link, navigate } from "./router";
import { hasKeptPlan } from "./staging-context";
import type { Attention, Cluster, FleetHealth, Replicas, RunInfo } from "./types";
import {
  ErrorBox,
  ReadError,
  age,
  scheduleTime,
  Skeleton,
  Status,
  distributionName,
  filled,
  pollIdle,
  pollRunning,
  settled,
  shortVersion,
  usePoll,
  dateTime,
} from "./ui";

export { hasKeptPlan } from "./staging-context";

const pollChanging = 10_000;

const provisioningGrace = 3_600_000;

export interface Fleet {
  clusters: Cluster[] | undefined;
  health: Map<string, FleetHealth> | undefined;
  runs: RunInfo[] | undefined;
  error: string | undefined;
  errorStatus?: number | undefined;
  healthRead: ReadOf;
  runsRead: ReadOf;
  requests: AssistantRequest[] | undefined;
  requestsRead: ReadOf;
  showRequest: (q: AssistantRequest) => void;
  stale: boolean;
  kept: boolean;
  reload: () => Promise<void>;
  next: () => number;
  show: (c: Cluster) => void;
}

export interface ReadOf {
  error: string | undefined;
  stale: boolean;
  next: () => number;
  reload: () => Promise<void>;
}

const withCluster = (list: Cluster[] | undefined, c: Cluster): Cluster[] | undefined =>
  list && [...list.filter((x) => fleetKey(x) !== fleetKey(c)), c];

const FleetContext = createContext<Fleet | null>(null);

export const fleetKey = (c: { namespace: string; name: string }): string => `${c.namespace}/${c.name}`;

interface Named {
  namespace: string;
  name: string;
}

export const clusterLabel = (c: Named, all: readonly Named[] | undefined): string =>
  all?.some((o) => o.name === c.name && o.namespace !== c.namespace) === true ? fleetKey(c) : c.name;

export function useClusterLabel(): (c: Named) => string {
  const clusters = use(FleetContext)?.clusters;
  return (c) => clusterLabel(c, clusters);
}

export function AwayNotice(): JSX.Element | null {
  const away = (usePlaces() ?? []).filter((p) => p.awaySince !== undefined);
  return away.length === 0 ? null : (
    <output className="notice warning">
      {away.map((p) => (
        <div key={p.id}>
          Proxmox VE {p.name} is not reachable since {dateTime(p.awaySince ?? "")}. Its clusters are held.
        </div>
      ))}
    </output>
  );
}

export const inPlace = (c: Cluster, place: string): boolean => place === "" || onSame(c, place);

export function PlaceFilter({
  value,
  onChange,
}: {
  value: string;
  onChange: (place: string) => void;
}): JSX.Element | null {
  const places = usePlaces() ?? [];
  return places.length === 0 ? null : (
    <label className="filter">
      Proxmox VE{" "}
      <select value={value} onChange={(e) => onChange(e.target.value)}>
        <option value="">All</option>
        {places.map((p) => (
          <option key={p.id} value={p.id}>
            {p.name}
          </option>
        ))}
      </select>
    </label>
  );
}

export function PlaceHead(): JSX.Element | null {
  return (usePlaces() ?? []).length === 0 ? null : <th className="fleet-place">Proxmox VE</th>;
}

export function PlaceCell({ location }: { location: string | undefined }): JSX.Element | null {
  const places = usePlaces() ?? [];
  return places.length === 0 ? null : (
    <td className="nowrap fleet-place" data-label="Proxmox VE">
      {placeOf(places, location)?.name ?? location}
    </td>
  );
}

const keptClusters = keptCache<Cluster[]>("clusters");
const keptHealth = keptCache<FleetHealth[]>("fleet-health");

const noFleet =
  <T,>(cache: Map<string, T>) =>
  (): Promise<T | undefined> =>
    Promise.resolve(cache.get(""));
const noRuns = (): Promise<undefined> => Promise.resolve(undefined);
const noRequests = (): Promise<undefined> => Promise.resolve(undefined);

export function FleetProvider({ reads = true, children }: { reads?: boolean; children: ReactNode }): JSX.Element {
  const [kept, setKept] = useState(() => ({
    clusters: keptClusters.has(""),
    health: keptHealth.has(""),
  }));
  const readClusters = useCallback(async () => {
    const list = await api.clusters();
    setKept((k) => (k.clusters ? { ...k, clusters: false } : k));
    return list;
  }, []);
  const readHealth = useCallback(async () => {
    const found = await api.fleetHealth();
    setKept((k) => (k.health ? { ...k, health: false } : k));
    return found;
  }, []);
  const { data, error, errorStatus, stale, reload, next, put } = usePoll<Cluster[] | undefined>(
    reads ? readClusters : noFleet(keptClusters),
    (list) => (list?.every((c) => settled(c)) === true ? pollIdle : pollChanging),
    { cache: keptClusters, key: "" },
  );
  const {
    data: read,
    error: healthError,
    stale: healthStale,
    next: nextHealth,
    reload: reloadHealth,
  } = usePoll<FleetHealth[] | undefined>(reads ? readHealth : noFleet(keptHealth), pollIdle, {
    cache: keptHealth,
    key: "",
  });
  const {
    data: runs,
    error: runsError,
    stale: runsStale,
    next: nextRuns,
    reload: reloadRuns,
  } = usePoll<RunInfo[] | undefined>(reads ? api.runs : noRuns, (list) =>
    list?.some((r) => r.state === "running" || r.state === "stalled") === true ? pollChanging : pollIdle,
  );
  const {
    data: requests,
    error: requestsError,
    stale: requestsStale,
    next: nextRequests,
    reload: reloadRequests,
    put: putRequests,
  } = usePoll<AssistantRequest[] | undefined>(reads ? listRequests : noRequests, (list) =>
    list?.some((q) => q.state === "acting" || q.state === "delayed") === true ? pollRunning : pollIdle,
  );
  const showRequest = useCallback(
    (q: AssistantRequest) => {
      putRequests((list) => list?.map((x) => (x.id === q.id ? q : x)));
    },
    [putRequests],
  );
  useClusterChanges(() => {
    void reload();
    void reloadRuns();
  }, reads);
  const first = useRef(true);
  useEffect(() => {
    if (first.current) {
      first.current = false;
    } else if (reads) {
      void reload();
      void reloadHealth();
      void reloadRuns();
      void reloadRequests();
    }
  }, [reads, reload, reloadHealth, reloadRuns, reloadRequests]);
  const show = useCallback(
    (c: Cluster) => {
      put((list) => withCluster(list, c));
      void reloadRuns();
    },
    [put, reloadRuns],
  );
  const fleet = useMemo(
    () => ({
      clusters: data,
      health: read && new Map(read.map((h) => [fleetKey(h), h])),
      runs,
      error,
      errorStatus,
      healthRead: {
        error: healthError,
        stale: healthStale,
        next: nextHealth,
        reload: reloadHealth,
      },
      runsRead: { error: runsError, stale: runsStale, next: nextRuns, reload: reloadRuns },
      requests,
      requestsRead: { error: requestsError, stale: requestsStale, next: nextRequests, reload: reloadRequests },
      showRequest,
      stale,
      kept: kept.clusters || kept.health,
      reload,
      next,
      show,
    }),
    [
      data,
      read,
      runs,
      error,
      errorStatus,
      healthError,
      healthStale,
      nextHealth,
      reloadHealth,
      runsError,
      runsStale,
      nextRuns,
      reloadRuns,
      requests,
      requestsError,
      requestsStale,
      nextRequests,
      reloadRequests,
      showRequest,
      stale,
      kept,
      reload,
      next,
      show,
    ],
  );
  return <FleetContext value={fleet}>{children}</FleetContext>;
}

export function useFleet(): Fleet | null {
  return use(FleetContext);
}

export type Group = "needs" | "running" | "healthy" | "unknown";

export interface Standing {
  group: Group;
  state: "ok" | "progress" | "error" | "warning" | "deleting" | "idle";
  reason: string;
  view: View;
  verdict: string;
}

export const groups: { group: Group; label: string }[] = [
  { group: "needs", label: "Needs you" },
  { group: "running", label: "In progress" },
  { group: "healthy", label: "Healthy" },
  { group: "unknown", label: "Unknown" },
];

const steady = (r: Replicas): boolean => r.ready === r.desired && r.available === r.desired && r.upToDate === r.desired;

const firstWord = (s: string): string => s.split(" ")[0] ?? s;

function rollout(what: string, r: Replicas): string {
  if (r.upToDate < r.desired) {
    return `${what}: ${r.upToDate} of ${r.desired} replaced`;
  }
  return `${what}: ${r.ready} of ${r.desired} ready`;
}

export function standing(c: Cluster, found?: FleetHealth, now = Date.now()): Standing {
  if (c.deleting) {
    if (
      c.deletion?.abandoned === undefined &&
      c.conditions.some((x) => x.type === "DeletionStalled" && x.status === "True")
    ) {
      return {
        group: "needs",
        state: "warning",
        reason: "Deletion stalled",
        view: "",
        verdict: "Deletion stalled",
      };
    }
    return {
      group: "running",
      state: "deleting",
      reason: "Deleting",
      view: "",
      verdict: "Deleting",
    };
  }
  const own = failure(c) ?? (templateWait(c) === undefined && c.available ? underWay(c) : undefined);
  const seen = finding(found);
  if (own !== undefined && seen?.group === "needs" && found?.verdict !== "unreachable") {
    const state = own.state === "error" ? own.state : seen.state;
    return { ...own, state, reason: seen.reason, view: seen.view };
  }
  return (
    own ??
    templateWait(c) ??
    (c.available ? undefined : comingUp(c, now)) ??
    seen ?? {
      group: "healthy",
      state: "ok",
      reason: restingReason(c),
      view: "",
      verdict: "Available",
    }
  );
}

function failure(c: Cluster): Standing | undefined {
  if (c.phase === "Failed") {
    return { group: "needs", state: "error", reason: "Failed", view: "health", verdict: "Failed" };
  }
  if (filled(c.talos?.failed)) {
    return {
      group: "needs",
      state: "error",
      reason: `Talos upgrade failed on ${firstWord(c.talos.failed)}`,
      view: "",
      verdict: "Upgrade failed",
    };
  }
  const failed = (c.machines ?? []).filter((m) => m.phase === "Failed");
  if (failed.length > 0) {
    const reason = failed.length === 1 ? `Machine ${failed[0]?.name ?? ""} failed` : `${failed.length} machines failed`;
    return { group: "needs", state: "error", reason, view: "machines", verdict: "Degraded" };
  }
  if (filled(c.controllerError)) {
    return {
      group: "needs",
      state: "error",
      reason: "Controller error",
      view: "",
      verdict: "Error",
    };
  }
  const lost = lostSecrets(c.conditions).length;
  if (lost > 0) {
    return { group: "needs", state: "warning", reason: lostText(lost), view: "health", verdict: "Degraded" };
  }
  if (filled(c.stalled)) {
    return {
      group: "needs",
      state: "warning",
      reason: "Machines stuck for 20 minutes",
      view: "machines",
      verdict: "Stuck",
    };
  }
  return undefined;
}

function templateWait(c: Cluster): Standing | undefined {
  const cond = c.conditions.find((x) => x.type === "TemplateMissing" && x.status === "True");
  if (cond === undefined) {
    return undefined;
  }
  if (cond.reason === "Failed") {
    return {
      group: "needs",
      state: "warning",
      reason: "Template build failed",
      view: "health",
      verdict: "Template failed",
    };
  }
  const building = cond.reason === "Building";
  return {
    group: "running",
    state: "progress",
    reason: building ? "Template building" : "Template waits to build",
    view: "health",
    verdict: building ? "Building" : "Waiting",
  };
}

function comingUp(c: Cluster, now: number): Standing {
  if (c.conditions.some((x) => x.type === "TopologyReconciled" && x.reason === "ClusterClassNotReconciled")) {
    return {
      group: "running",
      state: "progress",
      reason: "Waiting for ClusterClass",
      view: "",
      verdict: "Waiting",
    };
  }
  if (now - Date.parse(c.created) < provisioningGrace) {
    const cp = c.controlPlane;
    return {
      group: "running",
      state: "progress",
      reason: `Creating: ${cp.ready} of ${cp.desired} control planes`,
      view: "machines",
      verdict: "Creating",
    };
  }
  return {
    group: "needs",
    state: "error",
    reason: "Not available",
    view: "health",
    verdict: "Not available",
  };
}

const moving = (reason: string, verdict = "Updating"): Standing => ({
  group: "running",
  state: "progress",
  reason,
  view: "machines",
  verdict,
});

export const upgradeHeldCondition = "UpgradeHeld";

const rancherHolds = new Set(["RancherKubernetes", "RancherElsewhere"]);

function held(c: Cluster): Standing | undefined {
  const hold = c.conditions.find((x) => x.type === upgradeHeldCondition && x.status === "True");
  if (hold === undefined) {
    return undefined;
  }
  if (hold.reason === "TalosUpgrade") {
    return moving("Upgrade waits for Talos", "Upgrading");
  }
  const reason = rancherHolds.has(hold.reason ?? "") ? "Upgrade held for Rancher" : "Upgrade held";
  return { group: "needs", state: "warning", reason, view: "health", verdict: "Upgrade held" };
}

export const addonConflictCondition = "AddonConflict";

export const addonsWaitingCondition = "AddonsWaiting";
export const volumeMissingReason = "VolumeMissing";

export const addonChangesPendingCondition = "AddonChangesPending";

const isTrue = (c: Cluster, type: string): boolean => c.conditions.some((x) => x.type === type && x.status === "True");

export const windowTime = (c: Cluster, opens: string): string =>
  scheduleTime(opens, upgradePolicy(c.variables["upgrades"]).window?.timeZone);

function addonStanding(c: Cluster): Standing | undefined {
  if (isTrue(c, addonConflictCondition)) {
    return {
      group: "needs",
      state: "warning",
      reason: "Add-on conflict",
      view: "",
      verdict: "Add-on conflict",
    };
  }
  const waiting = c.conditions.some(
    (x) => x.type === addonsWaitingCondition && x.status === "True" && x.reason === volumeMissingReason,
  );
  return waiting
    ? {
        group: "needs",
        state: "warning",
        reason: "Add-ons wait for a volume",
        view: "health",
        verdict: "Waiting",
      }
    : undefined;
}

export const shownVersion = (c: Cluster): string =>
  c.running === undefined ? shortVersion(c.version) : `${shortVersion(c.running)} to ${shortVersion(c.version)}`;

function restingReason(c: Cluster): string {
  if (isTrue(c, addonChangesPendingCondition) && c.addonChanges !== undefined) {
    return `Add-ons update ${windowTime(c, c.addonChanges.opens)}`;
  }
  const version = shownVersion(c);
  return c.talos ? `Talos ${c.talos.version}, Kubernetes ${version}` : `${distributionName(c.distribution)} ${version}`;
}

export const rollingOut = (c: Cluster): boolean =>
  c.conditions.some((x) => x.type === "TopologyReconciled" && x.status !== "True" && x.reason === "ClusterUpgrading");

function underWay(c: Cluster): Standing | undefined {
  if (filled(c.talos?.upgrading)) {
    return moving(`Upgrading Talos on ${firstWord(c.talos.upgrading)}`, "Upgrading");
  }
  const hold = held(c) ?? addonStanding(c);
  if (hold !== undefined) {
    return hold;
  }
  const reconciling = c.conditions.find((x) => x.type === "TopologyReconciled" && x.status !== "True");
  if (rollingOut(c)) {
    return moving(`Upgrading to ${shortVersion(c.version)}`, "Upgrading");
  }
  if (reconciling) {
    return moving("Applying changes");
  }
  if (!steady(c.controlPlane)) {
    return moving(rollout("Control plane", c.controlPlane));
  }
  if (!steady(c.workers)) {
    return moving(rollout("Workers", c.workers));
  }
  const waiting = (c.machines ?? []).filter((m) => !m.ready);
  if (waiting.length > 0) {
    return moving(
      waiting.length === 1 ? `${waiting[0]?.name ?? ""} not ready` : `${waiting.length} machines not ready`,
    );
  }
  return undefined;
}

export function faultsOf(h: FleetHealth): { worst: Attention; more: number } | undefined {
  const items = h.attention.filter((x) => x.silenced === undefined && x.section !== "pods");
  const [worst] = items;
  if (worst === undefined) {
    return undefined;
  }
  if (worst.severity === "progress") {
    return { worst, more: items.length - 1 + (h.more ?? 0) };
  }
  const faults = h.problems ?? items.filter((x) => x.severity !== "progress").length + (h.more ?? 0);
  return { worst, more: faults - 1 };
}

function finding(h: FleetHealth | undefined): Standing | undefined {
  if (h === undefined) {
    return undefined;
  }
  if (h.verdict === "unreachable") {
    return {
      group: "needs",
      state: "error",
      reason: "API server unreachable",
      view: "health",
      verdict: "Unreachable",
    };
  }
  const faults = faultsOf(h);
  if (faults === undefined) {
    return undefined;
  }
  const { worst, more } = faults;
  const reason = more > 0 ? `${worst.what} and ${more} more` : worst.what;
  const view: View = worst.section === "backups" ? "backups" : "health";
  if (worst.severity === "progress") {
    return { group: "running", state: "progress", reason, view, verdict: "Updating" };
  }
  return { group: "needs", state: worst.severity, reason, view, verdict: "Degraded" };
}

export function PodsNote({ cluster: c }: { cluster: Cluster }): JSX.Element | null {
  const pods = useFleet()?.health?.get(fleetKey(c))?.failingPods ?? 0;
  if (c.deleting || pods === 0) {
    return null;
  }
  return (
    <div className="hint">
      <Link className="pods-note" to={clusterPath(c.namespace, c.name, "health")}>
        {pods} {pods === 1 ? "pod" : "pods"} failing
      </Link>
    </div>
  );
}

export function ClusterStatus({
  cluster,
  unread: notRead = false,
}: {
  cluster: Cluster;
  unread?: boolean;
}): JSX.Element {
  const fleet = useFleet();
  if (notRead) {
    return <Status state="idle" text="Unknown" />;
  }
  const s = standingIn(cluster, fleet?.health, fleet?.healthRead.error !== undefined);
  const badge =
    fleet?.kept === true ? (
      <span className="status-kept" aria-busy="true">
        <Status state={s.state} text={s.verdict} />
      </span>
    ) : (
      <Status state={s.state} text={s.verdict} />
    );
  return fleet?.stale === true || fleet?.healthRead.stale === true ? (
    <>
      {badge}
      <span className="hint-warning stale-mark" title="Last read failed">
        Stale
      </span>
    </>
  ) : (
    badge
  );
}

export const groupLabel = (g: { group: Group; label: string }, failed: boolean): string =>
  g.group === "unknown" && !failed ? "Loading" : g.label;

const notAnswering = "Management cluster not answering";

export const noConnection = "No connection";

const downWhy = (fleet: Fleet | null): string | undefined => {
  if (fleet?.error === undefined) {
    return undefined;
  }
  return fleet.errorStatus === 0 ? noConnection : notAnswering;
};

export function useNotAnswering(): string | undefined {
  return downWhy(useFleet());
}

export function CreateButton({ refused, title }: { refused: boolean; title: string | undefined }): JSX.Element {
  const fleet = useFleet();
  const why = downWhy(fleet);
  const block = why === undefined ? undefined : { why, link: adminPath("management") };
  return (
    <>
      <Reason block={block} />
      <GateButton
        className="primary"
        disabled={refused}
        reason={block?.why}
        title={title}
        onClick={() => navigate("/clusters/new")}
      >
        Create cluster
      </GateButton>
    </>
  );
}

function RailCreate({ refused, onCreate }: { refused: boolean; onCreate: () => void }): JSX.Element {
  const fleet = useFleet();
  return (
    <GateButton
      className="icon"
      ariaLabel="Create cluster"
      title={refused ? "Needs VM.Allocate" : "Create cluster (G N)"}
      disabled={refused}
      reason={downWhy(fleet)}
      onClick={onCreate}
    >
      +
    </GateButton>
  );
}

const staleNote = (readAt: string | undefined): string =>
  readAt === undefined ? "Stale" : `Stale, read ${age(readAt)} ago`;

export function healthReadAt(health: Map<string, FleetHealth> | undefined): string | undefined {
  const times = [...(health?.values() ?? [])].map((h) => h.read).toSorted();
  return times.at(-1);
}

const severity: Record<Standing["state"], number> = {
  error: 0,
  warning: 1,
  progress: 2,
  deleting: 3,
  ok: 4,
  idle: 5,
};

const unread = (failed: boolean): Standing => ({
  group: "unknown",
  state: "idle",
  reason: failed ? "Health not read" : "Reading health",
  view: "",
  verdict: failed ? "Unknown" : "Loading…",
});

function standingIn(c: Cluster, health: Map<string, FleetHealth> | undefined, failed: boolean): Standing {
  const found = health?.get(fleetKey(c));
  const s = standing(c, found);
  return found === undefined && s.group === "healthy" ? unread(failed || health !== undefined) : s;
}

export function ranked(
  clusters: Cluster[],
  found?: Map<string, FleetHealth>,
  failed = false,
): { cluster: Cluster; standing: Standing }[] {
  const order = new Map(groups.map((g, i) => [g.group, i]));
  return clusters
    .map((cluster) => ({ cluster, standing: standingIn(cluster, found, failed) }))
    .toSorted(
      (a, b) =>
        (order.get(a.standing.group) ?? 0) - (order.get(b.standing.group) ?? 0) ||
        severity[a.standing.state] - severity[b.standing.state] ||
        a.cluster.name.localeCompare(b.cluster.name) ||
        a.cluster.namespace.localeCompare(b.cluster.namespace),
    );
}

function RailRead({
  fleet,
  listed,
  onCluster,
}: {
  fleet: Fleet;
  listed: boolean;
  onCluster: boolean;
}): JSX.Element | null {
  if (!listed) {
    return fleet.error === undefined ? (
      <Skeleton rows={4} />
    ) : (
      <p className="rail-note hint-warning" title={fleet.error}>
        Not answering
      </p>
    );
  }
  if (!onCluster || fleet.healthRead.error === undefined) {
    return null;
  }
  return (
    <div className="rail-note">
      <ReadError read={fleet.healthRead} />
    </div>
  );
}

const railClass = (greyed: boolean): string => `rail${greyed ? " rail-stale" : ""}`;

export function FleetRail({
  current,
  canCreate,
  onCreate,
}: {
  current: { namespace: string; name: string } | undefined;
  canCreate: boolean | undefined;
  onCreate: () => void;
}): JSX.Element {
  const fleet = useFleet();
  const label = useClusterLabel();
  const list =
    fleet?.clusters === undefined
      ? undefined
      : ranked(fleet.clusters, fleet.health, fleet.healthRead.error !== undefined);
  const stale = (fleet?.stale === true || fleet?.healthRead.stale === true) && list !== undefined;
  const kept = fleet?.kept === true && list !== undefined;
  const failed = fleet?.healthRead.error !== undefined;
  const readAt = healthReadAt(fleet?.health);
  return (
    <nav className={railClass(stale || kept)} aria-label="Clusters" aria-busy={kept}>
      <div className="rail-head">
        <h2>Clusters {list !== undefined && <span className="count">{list.length}</span>}</h2>
        <RailCreate refused={canCreate === false} onCreate={onCreate} />
      </div>
      {fleet !== null && <RailRead fleet={fleet} listed={list !== undefined} onCluster={current !== undefined} />}
      {stale && current !== undefined && (
        <p className="rail-note hint-warning" title={fleet.error ?? fleet.healthRead.error}>
          {staleNote(readAt)}
        </p>
      )}
      {list?.length === 0 && <p className="rail-note">No clusters yet</p>}
      {list !== undefined &&
        groups.map((g) => {
          const { group } = g;
          const heading = groupLabel(g, failed || fleet?.health !== undefined);
          const members = list.filter((m) => m.standing.group === group);
          if (members.length === 0) {
            return null;
          }
          return (
            <section key={group} className={`rail-group rail-${group}`} aria-label={heading}>
              <h3>
                {heading} <span className="count">{members.length}</span>
              </h3>
              <ul>
                {members.map(({ cluster: c, standing: s }) => (
                  <li key={`${c.namespace}/${c.name}`}>
                    <Link
                      to={clusterPath(c.namespace, c.name, s.view)}
                      className="rail-item"
                      current={current?.namespace === c.namespace && current.name === c.name}
                    >
                      <span className={`dot dot-${s.state}`} aria-hidden="true" />
                      <span className="rail-name" title={fleetKey(c)}>
                        {label(c)}
                      </span>
                      <span className="rail-why" title={s.reason}>
                        {s.reason}
                      </span>
                      {hasKeptPlan(c) && <span className="rail-plan">Changes in the plan</span>}
                    </Link>
                  </li>
                ))}
              </ul>
            </section>
          );
        })}
    </nav>
  );
}

export function ApprovalsLink({ path }: { path: string }): JSX.Element {
  const waiting = useFleet()?.requests?.filter((q) => toDecide(q)).length ?? 0;
  return (
    <Link to="/approvals" current={path === "/approvals" || path.startsWith("/approvals/")}>
      Approvals
      {waiting > 0 && (
        <>
          {" "}
          <span className="count">{waiting}</span>
          <span className="visually-hidden"> waiting</span>
        </>
      )}
    </Link>
  );
}

const tick = 1000;
const minute = 60;

export function Countdown({ at, words }: { at: string; words: string }): JSX.Element {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), tick);
    return () => window.clearInterval(t);
  }, []);
  const left = Date.parse(at) - now;
  const seconds = Math.floor(left / tick);
  const clock = `${Math.floor(seconds / minute)}:${String(seconds % minute).padStart(2, "0")}`;
  return <span>{left > 0 ? `${words} ${clock} unless you cancel` : "Due now"}</span>;
}

export function PendingDeletions({ cluster, named = false }: { cluster?: string; named?: boolean }): JSX.Element {
  const fleet = useFleet();
  const label = useClusterLabel();
  const { busy, error, send } = useSend();
  const [said, setSaid] = useState<string>();
  const nameOf = (ref: string): string => {
    const [namespace = "", name = ""] = ref.split("/");
    return label({ namespace, name });
  };
  const counting = (fleet?.requests ?? []).filter(
    (q) =>
      q.state === "delayed" &&
      q.action === "delete_cluster" &&
      (cluster === undefined || q.clusters?.includes(cluster) === true),
  );
  const namesOf = (q: AssistantRequest): string => (q.clusters ?? []).map((ref) => nameOf(ref)).join(", ");
  const cancel = (q: AssistantRequest): void => {
    void send(async () => {
      const after = await refuseRequest(q.id, { confirm: "", note: "" });
      setSaid(named ? `Deletion of ${namesOf(q)} cancelled` : "Deletion cancelled");
      fleet?.showRequest(after);
      void fleet?.requestsRead.reload();
    });
  };
  return (
    <>
      {counting.map((q) => (
        <div key={q.id} className="warning">
          <Countdown at={q.runsAt ?? ""} words={named ? `${namesOf(q)} will be deleted in` : delayedWords(q)[2]} />{" "}
          <button type="button" disabled={busy} onClick={() => cancel(q)}>
            {delayedWords(q)[1]}
          </button>
        </div>
      ))}
      {said !== undefined && <output className="muted">{said}</output>}
      <ErrorBox message={error} />
    </>
  );
}
