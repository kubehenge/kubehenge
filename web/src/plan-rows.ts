import { autoscalerText, poolText } from "./Autoscaling";
import { backupsRows, everything, optionRows, type OptionRow } from "./ClusterOptions";
import { etcdSnapshotsRows } from "./EtcdSnapshots";
import { nodeCustomisationChanges, nodeCustomisationOf } from "./node-customisation";
import { labelText, nodesOf, taintText, type NodeSettings } from "./node-settings";
import { timeoutsText } from "./NodeTimeouts";
import { memoryText, poolLabel, poolSize } from "./pool-machine";
import type { Cluster, ClusterClass, Effect, MachineSize, PlannedChange, WorkerPool } from "./types";
import { siteZone } from "./ui";

const controlPlaneTimeoutsLabel = "Control plane timeouts";
type Pools = readonly { name: string }[];

const poolTimeoutsLabel = (pool: string, pools: Pools): string => `Pool ${poolLabel(pool, pools)} timeouts`;

const bothSides = (before: Cluster, after: Cluster): Pools => [...before.workerPools, ...after.workerPools];

const settingLabels: Record<string, string[]> = {
  version: ["Kubernetes version"],
  controlPlaneReplicas: ["Control plane"],
  workerPools: ["Workers"],
  pools: ["Worker pools"],
  controlPlaneTimeouts: [controlPlaneTimeoutsLabel],
  controlPlaneMachine: ["Control-plane size"],
  workerMachine: ["Worker size"],
  workerNodes: ["Worker node settings"],
  cis: ["CIS hardening", "Pod security"],
  nodeCustomisation: ["Node customisation"],
  autoscaling: ["Autoscaling"],
  allowedNodes: ["Placement"],
  vmIDRange: ["VM ID range"],
  namespaceLabels: ["Namespace labels"],
  autoscaler: ["Autoscaler"],
  backups: ["Backups"],
  ccm: ["HA rule labels"],
  certificates: ["Certificates"],
  clusterMesh: ["Cluster Mesh"],
  firewall: ["Firewall"],
  securityGroups: ["Firewall"],
  csi: ["Volume snapshots"],
  etcd: ["etcd"],
  etcdSnapshots: ["etcd snapshots"],
  egressProxy: ["Egress proxy"],
  registryMirrors: ["Registry mirrors"],
  trustedCAs: ["Trusted CAs"],
  releaseMirror: ["Release mirror"],
  gitops: ["GitOps"],
  headlamp: ["Headlamp"],
  istio: ["Istio"],
  loadBalancer: ["Load balancer"],
  logs: ["Logs"],
  monitoring: ["Monitoring"],
  nodeOS: ["Node OS"],
  oidc: ["Identity providers"],
  podSecurity: ["Pod security"],
  proxmoxHA: ["Proxmox VE HA"],
  rancher: ["Rancher"],
  talosVersion: ["Talos release"],
  upgrades: ["Automatic upgrades"],
};

const labelsOf = (setting: string): string[] => settingLabels[setting] ?? [setting];

export const settingLabel = (setting: string): string => labelsOf(setting)[0] ?? setting;

export const effects: Record<Effect, string> = {
  none: "Replaces no machine",
  scales: "Adds or removes machines",
  "control-plane": "Replaces control planes one by one",
  workers: "Replaces workers one by one",
  all: "Replaces every machine one by one",
};

const weight: Effect[] = ["none", "scales", "workers", "control-plane", "all"];

export function worstEffect(changes: PlannedChange[]): Effect {
  const has = (e: Effect): boolean => changes.some((x) => x.effect === e);
  if (has("workers") && has("control-plane")) {
    return "all";
  }
  return changes.reduce<Effect>(
    (worst, x) => (weight.indexOf(x.effect) > weight.indexOf(worst) ? x.effect : worst),
    "none",
  );
}

const workersText = (c: Cluster, pools: Pools): string =>
  c.workerPools.length === 1
    ? String(c.workerPools[0]?.replicas)
    : c.workerPools.map((p) => `${poolLabel(p.name, pools)} ${p.replicas}`).join(", ");

function autoscalingText(c: Cluster, pools: Pools): string {
  const scaled = c.workerPools.flatMap((p) =>
    p.autoscaling ? [`${poolLabel(p.name, pools)} ${p.autoscaling.min} to ${p.autoscaling.max}`] : [],
  );
  return scaled.length === 0 ? "Off" : scaled.join(", ");
}

function timeoutRows(c: Cluster, cls: ClusterClass | undefined, pools: Pools): Setting[] {
  return [
    {
      label: controlPlaneTimeoutsLabel,
      value: timeoutsText(c.controlPlaneTimeouts ?? {}, cls?.controlPlaneTimeouts),
    },
    ...c.workerPools.map((p) => ({
      label: poolTimeoutsLabel(p.name, pools),
      value: timeoutsText(p.timeouts ?? {}, cls?.workerTimeouts),
    })),
  ];
}

function settingRows(c: Cluster, cls: ClusterClass | undefined, pools: Pools): Setting[] {
  const zone = cls === undefined ? "" : siteZone([cls]).inEffect;
  return [
    { label: "Kubernetes version", value: c.version },
    { label: "Control plane", value: String(c.controlPlane.desired) },
    { label: "Workers", value: workersText(c, pools) },
    { label: "Autoscaling", value: autoscalingText(c, pools) },
    ...timeoutRows(c, cls, pools),
    ...optionRows<string>(c, { ...everything, zone }, [
      ...backupsRows(c, true, zone),
      ...etcdSnapshotsRows(c, true, zone),
      { label: "Autoscaler", value: autoscalerText(c), group: "Nodes" },
    ]),
  ];
}

type Setting = Pick<OptionRow<string>, "label" | "value">;

export interface PlanRow {
  label: string;
  now: string;
  after: string;
  machines?: string;
  effect: Effect | undefined;
}

const valueOf = (rows: Setting[], label: string): string => rows.find((r) => r.label === label)?.value ?? "";

function nodeRows(row: PlanRow, before: Cluster, after: Cluster): PlanRow[] {
  const diff = nodeCustomisationChanges(
    nodeCustomisationOf(before.variables["nodeCustomisation"]),
    nodeCustomisationOf(after.variables["nodeCustomisation"]),
  );
  if (diff.was.length === 0) {
    return [row];
  }
  return diff.was.map((was, i) => ({
    label: i === 0 ? row.label : "",
    now: was,
    after: diff.now[i] ?? "",
    effect: i === 0 ? row.effect : undefined,
  }));
}

const groups = (c: Cluster): Map<string, number> =>
  new Map([["", c.controlPlane.desired], ...c.workerPools.map((p) => [p.name, p.replicas] as const)]);

export function scaleText(before: Cluster, after: Cluster): string | undefined {
  const [was, is] = [groups(before), groups(after)];
  const by = [...new Set([...was.keys(), ...is.keys()])].map((n) => (is.get(n) ?? 0) - (was.get(n) ?? 0));
  const adds = by.reduce((sum, n) => sum + Math.max(n, 0), 0);
  const removes = by.reduce((sum, n) => sum - Math.min(n, 0), 0);
  return scaledText(adds, removes);
}

export function scaledText(adds: number, removes: number): string | undefined {
  if (adds > 0 && removes > 0) {
    return `Adds ${machinesText(adds)}, removes ${removes}`;
  }
  if (adds > 0) {
    return `Adds ${machinesText(adds)}`;
  }
  return removes > 0 ? `Removes ${machinesText(removes)}` : undefined;
}

function counted(row: PlanRow, before: Cluster, after: Cluster): PlanRow {
  if (row.label !== "Control plane" && row.label !== "Workers") {
    return row;
  }
  const own = (c: Cluster): Cluster =>
    row.label === "Workers" ? { ...c, controlPlane: before.controlPlane } : { ...c, workerPools: before.workerPools };
  const machines = scaleText(own(before), own(after));
  return machines === undefined ? row : { ...row, machines };
}

export function planRows(
  { before, after }: { before: Cluster; after: Cluster },
  changes: PlannedChange[],
  cls?: ClusterClass,
): PlanRow[] {
  const all = bothSides(before, after);
  const now = settingRows(before, cls, all);
  const then = settingRows(after, cls, all);
  const pools = [...new Set(all.map((p) => p.name))].map((name) => poolTimeoutsLabel(name, all));
  return changes.flatMap(({ setting, effect }) => {
    if (setting === "pools") {
      return poolRows({ before, after }, effect, { labels: [...labelsOf(setting), ...pools], now, after: then });
    }
    const rows = labelsOf(setting).map((label) => ({
      label,
      now: valueOf(now, label),
      after: valueOf(then, label),
      effect,
    }));
    const changed = rows.filter((r) => r.now !== r.after);
    const shown = (changed.length > 0 ? changed : rows.slice(0, 1)).map((r) => counted(r, before, after));
    return shown.flatMap((r) => (r.label === "Node customisation" ? nodeRows(r, before, after) : [r]));
  });
}

const has = (c: Cluster, n: string): WorkerPool | undefined => c.workerPools.find((p) => p.name === n);

const machinesText = (n: number): string => `${n} machine${n === 1 ? "" : "s"}`;

function nodesText(n: NodeSettings): string {
  return [
    ...(n.labels.length > 0 ? [`labels ${n.labels.map(labelText).join(" ")}`] : []),
    ...(n.taints.length > 0 ? [`taints ${n.taints.map(taintText).join(" ")}`] : []),
  ].join(", ");
}

function newPoolText(c: Cluster, p: WorkerPool): string {
  const size = poolSize(c, p);
  const nodes = nodesText(nodesOf(p.nodes));
  return [
    `${p.replicas} worker${p.replicas === 1 ? "" : "s"}`,
    ...(size === undefined ? [] : [`${size.cores} cores`, memoryText(size.memoryMiB), `${size.diskGiB} GiB`]),
    ...(nodes === "" ? [] : [nodes]),
  ].join(", ");
}

const sizeParts = (m: MachineSize): Record<"cores" | "memory" | "disk", string> => ({
  cores: `${m.cores} core${m.cores === 1 ? "" : "s"}`,
  memory: `${memoryText(m.memoryMiB)} memory`,
  disk: `${m.diskGiB} GiB disk`,
});

function sizeChange(
  a: MachineSize | undefined,
  b: MachineSize | undefined,
): { now: string; after: string } | undefined {
  if (a === undefined || b === undefined) {
    return undefined;
  }
  const [x, y] = [sizeParts(a), sizeParts(b)];
  const keys = (["cores", "memory", "disk"] as const).filter((k) => x[k] !== y[k]);
  return keys.length === 0
    ? undefined
    : {
        now: keys.map((k) => x[k]).join(", "),
        after: keys.map((k) => y[k]).join(", "),
      };
}

function changedPoolRows(
  { before, after }: { before: Cluster; after: Cluster },
  { n, all }: { n: string; all: Pools },
  effect: Effect,
): PlanRow[] {
  const was = has(before, n);
  const is = has(after, n);
  if (was === undefined || is === undefined) {
    return [];
  }
  const label = poolLabel(n, all);
  const size = sizeChange(poolSize(before, was), poolSize(after, is));
  const [nodesWas, nodesIs] = [nodesText(nodesOf(was.nodes)), nodesText(nodesOf(is.nodes))];
  return [
    ...(size === undefined ? [] : [{ label: `${label} pool`, ...size, effect }]),
    ...(nodesWas === nodesIs
      ? []
      : [
          {
            label: `${label} pool nodes`,
            now: nodesWas || "none",
            after: nodesIs || "none",
            effect,
          },
        ]),
  ];
}

function poolRows(
  { before, after }: { before: Cluster; after: Cluster },
  effect: Effect,
  settings: { labels: string[]; now: Setting[]; after: Setting[] },
): PlanRow[] {
  const { labels, now, after: afterRows } = settings;
  const all = bothSides(before, after);
  const names = [...new Set(all.map((p) => p.name))];
  const edge = names.filter((n) => has(before, n) === undefined || has(after, n) === undefined);
  const edgeLabels = new Set(edge.map((n) => poolTimeoutsLabel(n, all)));
  const out: PlanRow[] = edge.map((n) => {
    const was = has(before, n);
    const is = has(after, n);
    return {
      label: `${is === undefined ? "Delete" : "New"} pool ${poolLabel(n, all)}`,
      now: was === undefined ? "" : newPoolText(before, was),
      after: is === undefined ? "" : newPoolText(after, is),
      machines: `${is === undefined ? "Removes" : "Adds"} ${machinesText((is ?? was)?.replicas ?? 0)}`,
      effect,
    };
  });
  const others = labels
    .filter((l) => !edgeLabels.has(l) && (edge.length === 0 || l !== labelsOf("pools")[0]))
    .map((label) => ({ label, now: valueOf(now, label), after: valueOf(afterRows, label), effect }))
    .filter((r) => r.now !== r.after);
  const changed = names
    .filter((n) => !edge.includes(n))
    .flatMap((n) => changedPoolRows({ before, after }, { n, all }, effect));
  const rows = [...out, ...changed, ...others];
  return rows.length > 0 ? rows : [{ label: labelsOf("pools")[0] ?? "", now: "", after: "", effect }];
}

const poolSide = (c: Cluster, name: string): string => {
  const p = c.workerPools.find((x) => x.name === name);
  return p === undefined ? "" : poolText(p);
};

function named(label: string, now: string, after: string): string {
  if (now === "") {
    return `${label}: ${after}`;
  }
  const [was, is] = [now.split(", "), after.split(", ")];
  const [gone, added] = [was.filter((x) => !is.includes(x)), is.filter((x) => !was.includes(x))];
  if (gone.length === 0 && added.length === 0) {
    return `${label}: changed`;
  }
  if (gone.length === was.length) {
    return `${label}: ${now} to ${after}`;
  }
  if (gone.length === 0) {
    return `${label}: added ${added.join(", ")}`;
  }
  return added.length === 0
    ? `${label}: removed ${gone.join(", ")}`
    : `${label}: ${gone.join(", ")} to ${added.join(", ")}`;
}

const poolLine = (label: string, now: string, after: string): string =>
  after === "" ? `${label}: deleted` : named(label, now, after);

export function changeLines(
  { before, after }: { before: Cluster; after: Cluster },
  changes: PlannedChange[],
  cls?: ClusterClass,
): string[] {
  return changes.flatMap((change) => {
    if (change.setting === "controlPlaneReplicas") {
      return [named("Control plane", String(before.controlPlane.desired), String(after.controlPlane.desired))];
    }
    const all = bothSides(before, after);
    const names = [...new Set(all.map((p) => p.name))];
    const sized = names
      .filter((n) => poolSide(before, n) !== poolSide(after, n))
      .filter((n) => change.setting !== "pools" || poolSide(before, n) === "" || poolSide(after, n) === "")
      .map((n) => {
        const added = after.workerPools.find((p) => p.name === n);
        return added !== undefined && poolSide(before, n) === ""
          ? `New pool ${poolLabel(n, all)}: ${newPoolText(after, added)}`
          : poolLine(names.length === 1 ? "Workers" : poolLabel(n, all), poolSide(before, n), poolSide(after, n));
      });
    if (change.setting === "workerPools") {
      return sized;
    }
    const comesOrGoes = new Set(
      names
        .filter((n) => poolSide(before, n) === "" || poolSide(after, n) === "")
        .map((n) => poolTimeoutsLabel(n, all)),
    );
    const rows = planRows({ before, after }, [change], cls).filter((r) => r.label !== "");
    if (change.setting !== "pools") {
      return rows.map((r) => named(r.label, r.now, r.after));
    }
    const settings = rows.filter(
      (r) => r.machines === undefined && !comesOrGoes.has(r.label) && (r.now !== "" || r.after !== ""),
    );
    return [...sized, ...settings.map((r) => named(r.label, r.now, r.after))];
  });
}

export const shownChanges = (changes: PlannedChange[]): PlannedChange[] =>
  changes.some((c) => c.setting === "firewall") ? changes.filter((c) => c.setting !== "securityGroups") : changes;

export const settingsOfRow = (setting: string): string[] =>
  setting === "firewall" ? [setting, "securityGroups"] : [setting];
