import {
  alertingText,
  alertingVariable,
  newAlerting,
  pendingAlerting,
  type AlertingForm,
  type AlertingSecrets,
} from "./Alerting";
import {
  backupKeys,
  backupProblems,
  chooseTarget,
  keyTarget,
  needsKey,
  outsideTargets,
  backupsText,
  backupsVariable,
  classTargets,
  newBackupFields,
  type BackupFields,
} from "./Backups";
import {
  certificatesProblems,
  certificatesText,
  certificatesVariable,
  needsBindingKey,
  needsClusterToken,
  newCertificates,
  tokenLabel,
  type CertificatesForm,
} from "./Certificates";
import {
  defaultMinutes,
  defaultStart,
  describe,
  refreshesNodes,
  type UpgradeMode,
  type UpgradePolicy,
} from "./ClusterUpgrades";
import {
  egressFields,
  egressProblems,
  egressText,
  egressVariable,
  hasManagementProxy,
  newEgress,
  type EgressChoice,
  type EgressField,
} from "./EgressProxy";
import { defaultEtcdQuotaGiB, etcdText, maxEtcdQuotaGiB, minEtcdQuotaGiB } from "./EtcdSize";
import {
  etcdFieldsOf,
  etcdProblems,
  etcdSnapshotsText,
  etcdSnapshotsVariable,
  toTarget,
  uploadsItself,
  withEtcdTarget,
  type EtcdSnapshotFields,
  type EtcdSnapshotsValue,
} from "./EtcdSnapshots";
import {
  datacenterNote,
  firewallPortsProblem,
  firewallText,
  firewallVariable,
  securityGroupsProblem,
  type DatacenterFirewallState,
  type FirewallFields,
} from "./Firewall";
import {
  gitOpsFields,
  gitOpsProblems,
  gitOpsText,
  gitOpsVariable,
  newGitOps,
  type GitOpsChoice,
  type GitOpsField,
} from "./GitOps";
import { defaultGrace, graceProblem, graceText, graceVariable } from "./HostOutage";
import {
  loadBalancerFrom,
  loadBalancerProblems,
  loadBalancerText,
  loadBalancerVariable,
  recommendedImplementation,
  bgpOffered,
  type Implementation,
  type LoadBalancer,
  type LoadBalancerValue,
  type Mode,
} from "./LoadBalancer";
import { logsProblem, logsText, logsVariable, newLogs, type Logs } from "./Logs";
import { labelsText, parseLabels } from "./namespace-labels";
import {
  addressCount,
  bitsOf,
  choiceOf,
  familiesOf,
  familyFieldLabel,
  familyLabels,
  familyNames,
  familyOf,
  offNetworkText,
  hasFamily,
  inList,
  isMTU,
  isQueues,
  isVLAN,
  list,
  maxMTU,
  hostnameProblem,
  maxQueues,
  minMTU,
  networkOf,
  parseAddress,
  parseCidr,
  rangeProblem,
  sameNetwork,
  searchDomainsProblem,
  timeServersProblem,
  whole,
  type Family,
  type FamilyChoice,
} from "./network";
import {
  noNodeCustomisation,
  nodeCustomisationProblem,
  nodeCustomisationText,
  nodeCustomisationVariable,
  type NodeCustomisation,
} from "./node-customisation";
import { choosable, defaultNodeOS, findNodeOS, fipsCNI, nodeOSKey, nodeOSRef } from "./node-os";
import {
  hasNodeSettings,
  noNodeSettings,
  nodeSettingsProblem,
  nodeSettingsText,
  nodesVariable,
  type NodeSettings,
} from "./node-settings";
import {
  certificateProblem,
  mirrorsProblem,
  mirrorsText,
  mirrorsVariable,
  releaseMirrorProblems,
  releaseMirrorText,
  releaseMirrorVariable,
  trustedText,
  trustedVariable,
  type MirrorRow,
  type ReleaseMirror,
} from "./NodeSite";
import { noTimeouts, timeoutProblems, timeoutsOf, timeoutsSet, type TimeoutEntry } from "./NodeTimeouts";
import { cleanProviders, oidcProblems, oidcProviders } from "./OIDCProviders";
import { allowedNodes, anyNode, haText, placeProblem, placeText, type Place } from "./Placement";
import {
  cisText,
  enforced,
  admissionDefault,
  podSecurityOf,
  podSecurityText,
  podSecurityVariable,
  type PodSecurity,
} from "./PodSecurity";
import { everyService, tickedNames, type Ticks } from "./ServiceTicks";
import { forRelease, talosRelease } from "./Talos";
import type {
  Bridge,
  NodeDNS,
  ClusterClass,
  ClusterProposal,
  CreateRequest,
  FreeAddresses,
  NodeOSChoice,
  SharedServices,
  OIDCProvider,
  PveNode,
  Schema,
  Storage,
  TalosReleases,
  Versions,
} from "./types";
import {
  browserZone,
  bytes,
  cniName,
  haGroupsText,
  snapshotsText,
  distributionName,
  filled,
  headlampText,
  istioText,
  scanningText,
  maxWorkers,
  registeredWithRancher,
  sentence,
} from "./ui";
import { quantity, record, records, text, texts } from "./values";
import { siteVMIDAnnotation, vmIDRangeProblem, vmIDRangeText, vmIDRangeVariable, vmIDVariable } from "./VmidRange";

export { firewallOf } from "./Firewall";
export { nodeCustomisationOf } from "./node-customisation";

export const steps = ["General", "Network", "Machines", "Add-ons", "Policies", "Confirm"] as const;
export type Step = (typeof steps)[number];

export interface Machine {
  cores: number;
  memoryMiB: number;
  diskGiB: number;
}

const defaultMachine: Machine = { cores: 2, memoryMiB: 4096, diskGiB: 30 };

export const minMemoryMiB = 1024;
export const memoryStepMiB = 8;
export const maxMachine: Machine = { cores: 512, memoryMiB: 4_194_304, diskGiB: 131_072 };

export const mibPerGiB = 1024;
const places = 10;

const wholeGiB = (mib: number): number => Math.ceil(mib / mibPerGiB) * mibPerGiB;

export const gibText = (mib: number): string => `${Math.ceil((mib * places) / mibPerGiB) / places} GiB`;

export const gibShown = (mib: number): number => Math.round((mib / mibPerGiB) * places) / places;

// oxlint-disable-next-line eslint/no-magic-numbers -- the sizes themselves, named by the constant
export const controlPlaneSizes = [1, 3, 5, 7];

export interface Form {
  from: string;
  namespace: string;
  newNamespace: boolean;
  typedNamespace: string;
  namespaceRefusal: string;
  name: string;
  taken: string[];
  className: string;
  nodeOS: string;
  version: string;
  versionNote: string;
  talosVersion: string;
  controlPlaneReplicas: number;
  workerReplicas: number;
  workerAutoscale: boolean;
  workerMax: number;
  controlPlaneTimeouts: TimeoutEntry;
  workerTimeouts: TimeoutEntry;
  endpoint: string;
  bridge: string;
  vlan: string;
  mtu: string;
  queues: string;
  securityGroups: string;
  firewall: boolean;
  firewallServing: boolean;
  firewallPorts: string;
  families: FamilyChoice;
  addresses: string;
  prefix: number;
  gateway: string;
  addresses6: string;
  prefix6: number;
  gateway6: string;
  dnsServers: string;
  searchDomains: string;
  ntpServers: string;
  registryMirrors: MirrorRow[];
  trustedCAs: string;
  releaseMirror: string;
  releaseMirrorCA: string;
  loadBalancer: Implementation;
  loadBalancerAddresses: string;
  loadBalancerMode: Mode;
  loadBalancerAsn: string;
  loadBalancerPeers: string;
  loadBalancerRouterID: string;
  loadBalancerAuthenticated: boolean;
  loadBalancerPicked: boolean;
  loadBalancerPassword: string;
  pods: string;
  services: string;
  storage: string;
  storageClasses: StorageClassRow[];
  place: Place;
  hostOutageGrace: string;
  vmIDRange: string;
  nodeNamePrefix: string;
  proxmoxHA: boolean;
  volumeSnapshots: boolean;
  haGroups: boolean;
  controlPlaneMachine: Machine;
  workerMachine: Machine;
  workerNodes: NodeSettings;
  nodeCustomisation: NodeCustomisation;
  cni: string;
  headlamp: boolean;
  headlampHostname: string;
  headlampView: boolean;
  monitoring: boolean;
  grafanaHostname: string;
  alerting: AlertingForm;
  alertingSecrets: AlertingSecrets;
  logs: Logs;
  podSecurity: PodSecurity;
  cis: boolean;
  etcdQuotaGiB: number;
  istio: boolean;
  scanning: boolean;
  sharedServices: boolean;
  clusterMesh: boolean;
  meshPeers: string[];
  rancherInstall: boolean;
  rancherHostname: string;
  rancherRegister: boolean;
  rancherExists: boolean;
  mayUseTargetKey: boolean;
  useTargetKey: boolean;
  targetKeys: Record<string, boolean> | undefined;
  certificates: CertificatesForm;
  namespaceLabels: string;
  dns01Token: string;
  eabKey: string;
  gitops: GitOpsChoice;
  egress: EgressChoice;
  oidc: OIDCProvider[];
  upgradeMode: UpgradeMode;
  nodeImages: boolean;
  upgradeWindow: UpgradePolicy["window"];
  backups: boolean;
  siteZone: string;
  backupFields: BackupFields;
  storeBackupKey: boolean;
  backupKey: Record<string, string>;
  etcdSnapshots: boolean;
  etcdFields: EtcdSnapshotFields;
  servicesHost: boolean;
  registry: boolean;
  registryGiB: number;
  backupsGiB: number;
  servicesHostname: string;
  servicesBackups: boolean;
  servicesMetrics: boolean;
  servicesLogs: boolean;
  servicesArgocd: boolean;
  servicesScanning: boolean;
  beforeTicks?: { monitoring: boolean; logs: Form["logs"]; engine: Form["gitops"]["engine"] };
}

export const newUpgrades = ({
  upgradeMode: mode,
  siteZone: timeZone,
  nodeImages,
  upgradeWindow: copied,
}: Pick<Form, "upgradeMode" | "siteZone" | "nodeImages" | "upgradeWindow">): UpgradePolicy => ({
  mode,
  ...(nodeImages ? {} : { nodeImages: false }),
  ...(mode === "off" && !nodeImages
    ? {}
    : { window: { start: defaultStart, durationMinutes: defaultMinutes, timeZone, ...copied } }),
});

export const versionExamples: Record<string, string> = {
  rke2: "v1.36.5+rke2r1",
  k3s: "v1.36.5+k3s1",
  kubeadm: "v1.36.5",
  talos: "v1.36.5",
};

export { hasManagementProxy, hasManagementProxyCA } from "./EgressProxy";

export interface StorageClassRow {
  name: string;
  storage: string;
}

export const storageClassesVariable = "storageClasses";

export function storageClassProblem(rows: StorageClassRow[]): string | undefined {
  const names = new Set(["proxmox"]);
  for (const row of rows) {
    if (!/^[a-z0-9](?:[-a-z0-9.]*[a-z0-9])?$/u.test(row.name)) {
      return "Name each class in lowercase letters, digits and dashes";
    }
    if (names.has(row.name)) {
      return `Name ${row.name} is taken. Choose another`;
    }
    names.add(row.name);
    if (row.storage === "") {
      return "Choose a storage for each class";
    }
  }
  return undefined;
}

export const nodeNamePrefixVariable = "nodeNamePrefix";

export function variable(c: ClusterClass | undefined, name: string): Schema | undefined {
  return c?.variables.find((v) => v.name === name)?.schema;
}

function machineDefaults(s: Schema | undefined): Machine {
  const d = record(s?.default);
  return {
    cores: quantity(d["cores"]) ?? defaultMachine.cores,
    memoryMiB: quantity(d["memoryMiB"]) ?? defaultMachine.memoryMiB,
    diskGiB: quantity(d["diskGiB"]) ?? defaultMachine.diskGiB,
  };
}

export function machineMinimums(c: ClusterClass | undefined, key: "controlPlaneMachine" | "workerMachine"): Machine {
  const schema = variable(c, key)?.properties;
  return {
    cores: schema?.["cores"]?.minimum ?? 1,
    memoryMiB: schema?.["memoryMiB"]?.minimum ?? minMemoryMiB,
    diskGiB: schema?.["diskGiB"]?.minimum ?? 1,
  };
}

export function controlPlaneMinimums(c: ClusterClass | undefined, workers: number): Machine {
  const min = machineMinimums(c, "controlPlaneMachine");
  if (workers > 0) {
    return min;
  }
  const worker = variable(c, "workerMachine")?.properties;
  return {
    ...min,
    cores: min.cores + (worker?.["cores"]?.minimum ?? 0),
    memoryMiB: min.memoryMiB + (worker?.["memoryMiB"]?.minimum ?? 0),
  };
}

const addonNames = [
  ["headlamp", "Headlamp"],
  ["monitoring", "monitoring"],
  ["logs", "logs"],
  ["kyverno", "Kyverno"],
  ["istio", "Istio"],
  ["scanning", "scanning"],
  ["clusterMesh", "Cluster Mesh"],
  ["loadBalancer", "the load balancer"],
  ["certManager", "cert-manager"],
  ["rancher", "Rancher"],
  ["rancherAgent", "Rancher's agent"],
  ["backups", "Velero"],
  ["argocd", "Argo CD"],
  ["flux", "Flux"],
] as const;

const maxCiliumName = 32;

export const offersMesh = (form: Form, c: ClusterClass | undefined): boolean =>
  variable(c, "clusterMesh") !== undefined && form.cni === "cilium";

const meshChosen = (form: Form): boolean => form.clusterMesh && form.cni === "cilium";

export const logsChosen = (form: Form): boolean => form.logs.enabled && form.monitoring;

function classFigures(c: ClusterClass | undefined, annotation: string): Record<string, unknown> {
  try {
    return record(JSON.parse(c?.annotations?.[annotation] ?? "{}"));
  } catch {
    return {};
  }
}

export function addonMemory(
  form: Form,
  c: ClusterClass | undefined,
): { names: string[]; mib: number; controlPlaneMiB: number } {
  const { names, total, growth } = addonTotal(form, c, {
    pods: "kubehenge.dev/addon-memory",
    growth: "kubehenge.dev/addon-control-plane-memory",
  });
  const cni = quantity(classFigures(c, "kubehenge.dev/cni-control-plane-memory")[form.cni]) ?? 0;
  return { names, mib: total, controlPlaneMiB: growth + cni };
}

const bytesPerMiB = 1_048_576;
const bytesPerGiB = 1_073_741_824;

export interface Room {
  memory: number;
  freeMemory?: number | undefined;
  nodeWarning?: string | undefined;
  disk: number;
  startDisk: number;
  freeDisk?: number | undefined;
  diskWarning?: string | undefined;
  growthWarning?: string | undefined;
}

export const spreadOver = (nodes: PveNode[], form: Form): number => {
  const allowed = allowedNodes(form.place);
  return nodes.filter((n) => n.online && (allowed === undefined || allowed.includes(n.node))).length;
};

export function volumeWorkersWarning(form: Form, nodes: PveNode[], storages: Storage[]): string | undefined {
  if (!storages.some((s) => s.storage === form.storage && !s.shared)) {
    return undefined;
  }
  return form.workerReplicas > 0 && form.workerReplicas < spreadOver(nodes, form)
    ? "Fewer workers than nodes can leave volumes without a worker."
    : "Volumes on node-local storage stay on one node.";
}

const serviceVolumesGiB = (form: Form): number =>
  form.servicesHost ? (form.registry ? form.registryGiB : 0) + (form.servicesBackups ? form.backupsGiB : 0) : 0;

export function createRoom(form: Form, nodes: PveNode[], storages: Storage[]): Room {
  const workers = mostWorkers(form);
  const cp = form.controlPlaneReplicas;
  const allowed = allowedNodes(form.place);
  const usable = nodes.filter((n) => n.online && (allowed === undefined || allowed.includes(n.node)));
  const known = usable.length > 0 && usable.every((n) => n.maxMemory !== undefined);
  const chosen = storages.filter((s) => s.storage === form.storage && s.total > 0);
  const disks = chosen.some((s) => s.shared)
    ? chosen.slice(0, 1)
    : chosen.filter((s) => usable.some((n) => n.node === s.node));
  const volumes = serviceVolumesGiB(form);
  const disk = (cp * form.controlPlaneMachine.diskGiB + workers * form.workerMachine.diskGiB + volumes) * bytesPerGiB;
  const startDisk =
    (cp * form.controlPlaneMachine.diskGiB + form.workerReplicas * form.workerMachine.diskGiB + volumes) * bytesPerGiB;
  const freeDisk = disks.length > 0 ? disks.reduce((sum, s) => sum + s.avail, 0) : undefined;
  return {
    growthWarning:
      freeDisk !== undefined && startDisk <= freeDisk && disk > freeDisk && thick(chosen[0])
        ? growthWarning(form.storage, disks, { free: freeDisk, need: disk })
        : undefined,
    startDisk,
    diskWarning:
      freeDisk !== undefined && disk > freeDisk && !thick(chosen[0])
        ? `The disks need ${bytes(disk)}, ${bytes(freeDisk)} free. Thin storage may take them, until it runs out.`
        : undefined,
    memory: (cp * form.controlPlaneMachine.memoryMiB + workers * form.workerMachine.memoryMiB) * bytesPerMiB,
    freeMemory: known
      ? usable.reduce((sum, n) => sum + Math.max(0, (n.maxMemory ?? 0) - (n.memory ?? 0)), 0)
      : undefined,
    nodeWarning: memoryNodeWarning(form, nodes),
    disk,
    freeDisk,
  };
}

function growthWarning(storage: string, disks: Storage[], { free, need }: { free: number; need: number }): string {
  const where = disks.some((s) => s.shared) ? "shared" : `on ${disks.map((s) => s.node).join(", ")}`;
  return (
    `Storage ${storage} (${where}) has ${Math.floor(free / bytesPerGiB)} GiB free. ` +
    `The pools at their most workers need ${need / bytesPerGiB} GiB`
  );
}

export type AddonKey = (typeof addonNames)[number][0];

export function addonCostMiB(c: ClusterClass | undefined, keys: AddonKey[]): number {
  const figures = classFigures(c, "kubehenge.dev/addon-memory");
  return keys.reduce((sum, key) => sum + (quantity(figures[key]) ?? 0), 0);
}

export function addonCPU(form: Form, c: ClusterClass | undefined): { names: string[]; millicores: number } {
  const { names, total } = addonTotal(form, c, { pods: "kubehenge.dev/addon-cpu" });
  return { names, millicores: total };
}

export function addonMemoryRequests(form: Form, c: ClusterClass | undefined): { names: string[]; mib: number } {
  const { names, total } = addonTotal(form, c, { pods: "kubehenge.dev/addon-memory-requests" });
  return { names, mib: total };
}

function addonTotal(
  form: Form,
  c: ClusterClass | undefined,
  annotations: { pods: string; growth?: string },
): { names: string[]; total: number; growth: number } {
  const figures = classFigures(c, annotations.pods);
  const grows = annotations.growth === undefined ? {} : classFigures(c, annotations.growth);
  const on: Record<(typeof addonNames)[number][0], boolean> = {
    headlamp: form.headlamp,
    monitoring: form.monitoring,
    logs: logsChosen(form),
    kyverno: form.podSecurity.kyverno !== "off",
    istio: form.istio,
    scanning: form.scanning,
    clusterMesh: meshChosen(form),
    loadBalancer: form.loadBalancer !== "",
    certManager: form.monitoring || form.rancherInstall || form.certificates.enabled,
    rancher: form.rancherInstall,
    rancherAgent: !form.rancherInstall && form.rancherRegister,
    backups: backupsChosen(form, c),
    argocd: form.gitops.engine === "argocd",
    flux: form.gitops.engine === "flux",
  };
  const names: string[] = [];
  let total = 0;
  let growth = 0;
  for (const [key, name] of addonNames) {
    const figure = quantity(figures[key]) ?? 0;
    const grown = quantity(grows[key]) ?? 0;
    if (on[key] && (figure > 0 || grown > 0)) {
      names.push(name);
      total += figure;
      growth += grown;
    }
  }
  return { names, total, growth };
}

export const mostWorkers = (form: Form): number => (form.workerAutoscale ? form.workerMax : form.workerReplicas);

export const nodesNeeded = (form: Form): number => form.controlPlaneReplicas + mostWorkers(form) + 1;

const plainLeast = (form: Form, c: ClusterClass | undefined, key: "controlPlaneMachine" | "workerMachine"): Machine =>
  key === "controlPlaneMachine" ? controlPlaneMinimums(c, mostWorkers(form)) : machineMinimums(c, key);

const carries = (form: Form, key: "controlPlaneMachine" | "workerMachine"): boolean =>
  (key === "workerMachine") === form.workerReplicas > 0;

export function addonNeedMiB(form: Form, c: ClusterClass | undefined): number {
  const key = form.workerReplicas > 0 ? "workerMachine" : "controlPlaneMachine";
  const nodes = key === "workerMachine" ? form.workerReplicas : form.controlPlaneReplicas;
  const { mib, controlPlaneMiB } = addonMemory(form, c);
  if (mib === 0 || nodes <= 0) {
    return 0;
  }
  const own =
    key === "workerMachine"
      ? (quantity(classFigures(c, "kubehenge.dev/node-memory")["worker"]) ?? plainLeast(form, c, key).memoryMiB)
      : (quantity(classFigures(c, "kubehenge.dev/node-memory")["controlPlane"]) ?? plainLeast(form, c, key).memoryMiB) +
        controlPlaneMiB;
  return own + Math.ceil(mib / nodes / memoryStepMiB) * memoryStepMiB;
}

const millicoresPerCore = 1000;

export function addonNeedCores(form: Form, c: ClusterClass | undefined): number {
  const key = form.workerReplicas > 0 ? "workerMachine" : "controlPlaneMachine";
  const nodes = key === "workerMachine" ? form.workerReplicas : form.controlPlaneReplicas;
  const { millicores } = addonCPU(form, c);
  if (millicores === 0 || nodes <= 0) {
    return 0;
  }
  const figures = classFigures(c, "kubehenge.dev/node-cpu");
  const own =
    quantity(figures[key === "workerMachine" ? "worker" : "controlPlane"]) ??
    plainLeast(form, c, key).cores * millicoresPerCore;
  const once = key === "workerMachine" ? (quantity(figures["workers"]) ?? 0) : 0;
  return Math.ceil((own + Math.ceil((millicores + once) / nodes)) / millicoresPerCore);
}

export function addonNeedRequestedMiB(form: Form, c: ClusterClass | undefined): number {
  const key = form.workerReplicas > 0 ? "workerMachine" : "controlPlaneMachine";
  const nodes = key === "workerMachine" ? form.workerReplicas : form.controlPlaneReplicas;
  const { mib } = addonMemoryRequests(form, c);
  if (mib === 0 || nodes <= 0) {
    return 0;
  }
  const figures = classFigures(c, "kubehenge.dev/node-memory-requests");
  const own =
    quantity(figures[key === "workerMachine" ? "worker" : "controlPlane"]) ?? plainLeast(form, c, key).memoryMiB;
  const cni = quantity(classFigures(c, "kubehenge.dev/cni-memory-requests")[form.cni]) ?? 0;
  const once = key === "workerMachine" ? (quantity(figures["workers"]) ?? 0) + cni : 0;
  return own + Math.ceil((mib + once) / nodes / memoryStepMiB) * memoryStepMiB;
}

export function controlPlaneNeedMiB(form: Form, c: ClusterClass | undefined): number {
  const own = quantity(classFigures(c, "kubehenge.dev/node-memory")["controlPlane"]);
  const { names, controlPlaneMiB } = addonMemory(form, c);
  return mostWorkers(form) > 0 && names.length > 0 && own !== undefined ? own + controlPlaneMiB : 0;
}

export function machineLeast(
  form: Form,
  c: ClusterClass | undefined,
  key: "controlPlaneMachine" | "workerMachine",
): Machine {
  const min = plainLeast(form, c, key);
  if (carries(form, key)) {
    const needed = Math.max(addonNeedMiB(form, c), addonNeedRequestedMiB(form, c));
    return {
      ...min,
      cores: Math.max(min.cores, addonNeedCores(form, c)),
      memoryMiB: Math.max(min.memoryMiB, wholeGiB(needed)),
    };
  }
  if (key === "controlPlaneMachine") {
    return { ...min, memoryMiB: Math.max(min.memoryMiB, wholeGiB(controlPlaneNeedMiB(form, c))) };
  }
  return min;
}

export function addonRaise(
  form: Form,
  c: ClusterClass | undefined,
  key: "controlPlaneMachine" | "workerMachine",
): string | undefined {
  if (!carries(form, key)) {
    return undefined;
  }
  const plain = plainLeast(form, c, key);
  const least = machineLeast(form, c, key);
  const parts = [
    least.memoryMiB > plain.memoryMiB ? `${least.memoryMiB / mibPerGiB} GiB memory` : "",
    least.cores > plain.cores ? `${least.cores} cores` : "",
  ].filter((p) => p !== "");
  return parts.length === 0 ? undefined : `Add-ons raise the least to ${parts.join(" and ")}`;
}

export function withRoom(form: Form, c: ClusterClass | undefined): Form {
  const raised = { ...form };
  for (const key of ["controlPlaneMachine", "workerMachine"] as const) {
    const least = machineLeast(form, c, key);
    const rancher =
      form.rancherInstall && (key === "controlPlaneMachine" || form.workerReplicas > 0) ? rancherMinimumCores : 0;
    const m = form[key];
    raised[key] = {
      ...m,
      cores: Math.max(m.cores, least.cores, rancher),
      memoryMiB: Math.max(m.memoryMiB, least.memoryMiB),
    };
  }
  return raised;
}

export const backupsChosen = (f: Form, c: ClusterClass | undefined): boolean =>
  f.backups && variable(c, "backups") !== undefined && classTargets(c).length > 0;

export const takesTargetKey = (f: Form): boolean => f.mayUseTargetKey && f.useTargetKey;

export const hasTargetKey = (f: Form, target: string): boolean =>
  f.targetKeys === undefined || f.targetKeys[target] === true;

const keyTyped = (f: Form): boolean => !takesTargetKey(f) && backupKeys.some((k) => filled(f.backupKey[k.key]));

export const backupsWait = (f: Form, c: ClusterClass | undefined): boolean =>
  backupsKeyed(f, c) && (takesTargetKey(f) ? !hasTargetKey(f, keyTarget(f.backupFields)) : !keyTyped(f));

export const backupsKeyed = (f: Form, c: ClusterClass | undefined): boolean =>
  backupsChosen(f, c) && needsKey(f.backupFields);

export const etcdOffered = (c: ClusterClass | undefined): boolean => variable(c, "etcdSnapshots") !== undefined;

export const etcdChosen = (f: Form, c: ClusterClass | undefined): boolean => f.etcdSnapshots && etcdOffered(c);

const etcdToTarget = (f: Form, c: ClusterClass | undefined): boolean =>
  etcdChosen(f, c) && toTarget(f.etcdFields.target);

export const keyNeeded = (f: Form, c: ClusterClass | undefined): boolean => backupsKeyed(f, c) || etcdToTarget(f, c);

export const keyRequired = (f: Form, c: ClusterClass | undefined): boolean => !takesTargetKey(f) && uploadChosen(f, c);

const uploadChosen = (f: Form, c: ClusterClass | undefined): boolean =>
  etcdChosen(f, c) && f.etcdFields.upload && c !== undefined && uploadsItself(c.distribution);

export const snapshotsWait = (f: Form, c: ClusterClass | undefined): boolean =>
  etcdToTarget(f, c) && !hasTargetKey(f, f.etcdFields.target) && !keyTyped(f);

export const snapshotsWaitText = (): string => keyWaitText;

export const keyWaitText = "Needs a storage access key";

export function withBackupChoices(f: Form, c: ClusterClass | undefined, canTrust: boolean | undefined): Form {
  const targets = classTargets(c);
  const outside = outsideTargets(targets);
  const backupFields = filled(f.backupFields.target)
    ? f.backupFields
    : chooseTarget(f.backupFields, (outside[0] ?? targets[0])?.name ?? "", targets);
  return {
    ...f,
    backupFields,
    etcdFields: withEtcdTarget(f.etcdFields, outside, f.backups ? backupFields.target : undefined),
    storeBackupKey: f.storeBackupKey && canTrust !== false,
  };
}

const etcdVariable = (f: Form, c: ClusterClass): EtcdSnapshotsValue =>
  etcdSnapshotsVariable({ ...f.etcdFields, upload: f.etcdFields.upload && uploadsItself(c.distribution) });

export function withTalosRelease(f: Form, talos: TalosReleases | undefined, offered: Versions | undefined): Form {
  const runs = forRelease(offered, talos, f.talosVersion)?.versions ?? [];
  const version = filled(f.version) && runs.length > 0 && !runs.includes(f.version) ? (runs[0] ?? "") : f.version;
  return { ...f, version };
}

export interface BridgeNetwork {
  cidr?: string | undefined;
  gateway?: string | undefined;
  cidr6?: string | undefined;
  gateway6?: string | undefined;
  dns: string[];
  search: string;
}

export function bridgeNetwork(
  bridge: string,
  bridgesByNode: Record<string, Bridge[]>,
  dnsByNode: Record<string, NodeDNS>,
): { net?: BridgeNetwork; network?: string; network6?: string; node?: string } {
  const on = Object.values(bridgesByNode)
    .flat()
    .find((b) => b.bridge === bridge && (filled(b.gateway) || filled(b.gateway6)));
  if (on === undefined) {
    return {};
  }
  const dns = dnsByNode[on.node];
  const net = {
    cidr: on.cidr,
    gateway: on.gateway,
    cidr6: on.cidr6,
    gateway6: on.gateway6,
    dns: dns?.servers ?? [],
    search: dns?.search ?? "",
  };
  const network = on.cidr === undefined ? undefined : networkOf(on.cidr);
  const network6 = on.cidr6 === undefined ? undefined : networkOf(on.cidr6);
  return {
    net,
    node: on.node,
    ...(network === undefined ? {} : { network }),
    ...(network6 === undefined ? {} : { network6 }),
  };
}

export const addressesOf = (f: Form): string[] =>
  [
    ...(hasFamily(f.families, "IPv4") ? list(f.addresses) : []),
    ...(hasFamily(f.families, "IPv6") ? list(f.addresses6) : []),
    f.endpoint,
  ].filter((a) => filled(a));

type NetworkFields = Pick<
  Form,
  | "bridge"
  | "vlan"
  | "mtu"
  | "queues"
  | "families"
  | "prefix"
  | "gateway"
  | "prefix6"
  | "gateway6"
  | "dnsServers"
  | "searchDomains"
  | "ntpServers"
>;

export function networkFieldsOf(v: unknown, base: Form): NetworkFields {
  const network = record(v);
  const v6 = record(network["ipv6"]);
  return {
    families: choiceOf(network["ipFamilies"]),
    prefix6: quantity(v6["prefix"]) ?? base.prefix6,
    gateway6: text(v6["gateway"]) ?? "",
    bridge: text(network["bridge"]) ?? "",
    vlan: quantity(network["vlan"])?.toString() ?? "",
    mtu: quantity(network["mtu"])?.toString() ?? "",
    queues: quantity(network["queues"])?.toString() ?? "",
    prefix: quantity(network["prefix"]) ?? base.prefix,
    gateway: text(network["gateway"]) ?? "",
    dnsServers: (texts(network["dnsServers"]) ?? []).join(", "),
    searchDomains: (texts(network["searchDomains"]) ?? []).join(", "),
    ntpServers: (texts(network["ntp"]) ?? []).join(", "),
  };
}

export function withFreeAddresses(f: Form, free: FreeAddresses | undefined, touched: (k: keyof Form) => boolean): Form {
  const filledIn = (k: "endpoint" | "addresses" | "addresses6", found: string | undefined): string =>
    f[k] === "" && !touched(k) ? (found ?? "") : f[k];
  const endpoint = familiesOf(f.families)[0] === "IPv6" ? free?.endpoint6 : free?.endpoint;
  return {
    ...f,
    endpoint: filledIn("endpoint", endpoint),
    addresses: filledIn("addresses", free?.addresses),
    addresses6: filledIn("addresses6", free?.addresses6),
  };
}

export function withBridgeNetwork(f: Form, net: BridgeNetwork | undefined, touched: (k: keyof Form) => boolean): Form {
  if (net === undefined) {
    return f;
  }
  const bits6 = Number(net.cidr6?.split("/")[1]);
  return {
    ...f,
    prefix6: touched("prefix6") || !whole(bits6, 1, bitsOf("IPv6")) ? f.prefix6 : bits6,
    gateway6: f.gateway6 === "" && !touched("gateway6") ? (net.gateway6 ?? "") : f.gateway6,
    dnsServers:
      f.dnsServers === "" && !touched("dnsServers") && hasFamily(f.families, "IPv6")
        ? net.dns.filter((d) => familiesOf(f.families).includes(familyOf(d) ?? "IPv4")).join(", ")
        : f.dnsServers,
  };
}

export const proposedBridge = (p: ClusterProposal | undefined): string =>
  p?.choices.find((c) => c.field === "bridge")?.value ?? "";

function proposedNetwork(
  f: Form,
  p: ClusterProposal | undefined,
  { kept, siteDomains }: { kept: (k: keyof Form) => boolean; siteDomains: string[] },
): Pick<Form, "prefix" | "gateway" | "dnsServers" | "searchDomains"> {
  const proposed = record(p?.cluster.variables["network"]);
  const network = f.vlan === "" && proposed["bridge"] === f.bridge ? proposed : {};
  const open = (k: "gateway" | "dnsServers" | "searchDomains"): boolean => f[k] === "" && !kept(k);
  const domains = f.vlan === "" ? (texts(network["searchDomains"]) ?? []) : siteDomains;
  return {
    prefix: kept("prefix") ? f.prefix : (quantity(network["prefix"]) ?? f.prefix),
    gateway: open("gateway") ? (text(network["gateway"]) ?? "") : f.gateway,
    dnsServers:
      open("dnsServers") && !hasFamily(f.families, "IPv6")
        ? (texts(network["dnsServers"]) ?? []).join(", ")
        : f.dnsServers,
    searchDomains: open("searchDomains") ? domains.join(", ") : f.searchDomains,
  };
}

const proposedMirrors = (v: unknown): Form["registryMirrors"] =>
  records(v).map((m) => ({
    registry: text(m["registry"]) ?? "",
    endpoints: (texts(m["endpoints"]) ?? []).join("\n"),
    caBundle: "",
  }));

const chosenVersion = (chosen: string, p: ClusterProposal | undefined): string => chosen || (p?.cluster.version ?? "");

export function withProposal(
  f: Form,
  p: ClusterProposal | undefined,
  of: {
    kept: (k: keyof Form) => boolean;
    offered: Versions | undefined;
    perOS: boolean;
    cls: ClusterClass | undefined;
  },
): Form {
  const { kept } = of;
  const variables = p?.cluster.variables ?? {};
  const offered = of.offered?.versions ?? [];
  const dropped = of.perOS && offered.length > 0 && !offered.includes(f.version);
  const rancher = p !== undefined && record(variables["rancher"])["register"] !== false;
  return {
    ...f,
    ...proposedNetwork(f, p, { kept, siteDomains: of.cls?.searchDomains ?? [] }),
    version: chosenVersion(dropped ? "" : f.version, p),
    talosVersion: f.talosVersion || (text(variables["talosVersion"]) ?? ""),
    storage: f.storage || (text(variables["storage"]) ?? ""),
    rancherRegister: f.rancherRegister && (kept("rancherRegister") || rancher),
    registryMirrors:
      f.registryMirrors.length === 0 && !kept("registryMirrors")
        ? proposedMirrors(variables["registryMirrors"])
        : f.registryMirrors,
  };
}

export const newForm = (): Form => ({
  from: "",
  namespace: "",
  newNamespace: false,
  typedNamespace: "",
  namespaceRefusal: "",
  taken: [],
  name: "",
  className: "",
  nodeOS: "",
  version: "",
  versionNote: "",
  talosVersion: "",
  controlPlaneReplicas: 1,
  workerReplicas: 1,
  workerAutoscale: false,
  workerMax: 3,
  controlPlaneTimeouts: noTimeouts,
  workerTimeouts: noTimeouts,
  endpoint: "",
  bridge: "",
  vlan: "",
  mtu: "",
  queues: "",
  securityGroups: "",
  firewall: true,
  firewallServing: true,
  firewallPorts: "",
  families: "ipv4",
  addresses: "",
  prefix: 24,
  gateway: "",
  addresses6: "",
  prefix6: 64,
  gateway6: "",
  dnsServers: "",
  searchDomains: "",
  ntpServers: "",
  registryMirrors: [],
  trustedCAs: "",
  releaseMirror: "",
  releaseMirrorCA: "",
  loadBalancer: "",
  loadBalancerAddresses: "",
  loadBalancerMode: "l2",
  loadBalancerAsn: "",
  loadBalancerPeers: "",
  loadBalancerRouterID: "",
  loadBalancerAuthenticated: false,
  loadBalancerPicked: false,
  loadBalancerPassword: "",
  pods: "",
  services: "",
  storage: "",
  storageClasses: [],
  place: anyNode,
  hostOutageGrace: defaultGrace,
  vmIDRange: "",
  nodeNamePrefix: "",
  proxmoxHA: true,
  volumeSnapshots: false,
  haGroups: true,
  controlPlaneMachine: machineDefaults(undefined),
  workerMachine: machineDefaults(undefined),
  workerNodes: noNodeSettings,
  nodeCustomisation: noNodeCustomisation,
  cni: "",
  headlamp: false,
  headlampHostname: "",
  headlampView: false,
  monitoring: false,
  grafanaHostname: "",
  alerting: newAlerting(),
  alertingSecrets: {},
  logs: newLogs(),
  podSecurity: podSecurityOf(undefined),
  cis: false,
  etcdQuotaGiB: defaultEtcdQuotaGiB,
  istio: false,
  scanning: false,
  sharedServices: true,
  clusterMesh: false,
  meshPeers: [],
  rancherInstall: false,
  rancherHostname: "",
  rancherRegister: true,
  rancherExists: true,
  mayUseTargetKey: false,
  useTargetKey: true,
  targetKeys: undefined,
  certificates: newCertificates(),
  namespaceLabels: "",
  dns01Token: "",
  eabKey: "",
  gitops: newGitOps(),
  egress: newEgress(),
  oidc: [],
  upgradeMode: "patch",
  nodeImages: true,
  upgradeWindow: {},
  backups: true,
  siteZone: browserZone(),
  backupFields: newBackupFields(),
  storeBackupKey: true,
  backupKey: {},
  etcdSnapshots: true,
  etcdFields: etcdFieldsOf({ enabled: false }),
  servicesHost: false,
  registry: true,
  registryGiB: 50,
  backupsGiB: 100,
  servicesHostname: "",
  servicesBackups: false,
  servicesMetrics: false,
  servicesLogs: false,
  servicesArgocd: false,
  servicesScanning: false,
});

export const servicesKeys: ReadonlySet<keyof Form> = new Set<keyof Form>([
  "controlPlaneReplicas",
  "workerReplicas",
  "controlPlaneMachine",
]);

export const ticksOf = (f: Form): Ticks => ({
  registry: f.registry,
  backups: f.servicesBackups,
  metrics: f.servicesMetrics && f.monitoring,
  logs: f.servicesLogs && f.monitoring && f.logs.enabled,
  argocd: f.servicesArgocd && f.gitops.engine === "argocd",
  scanning: f.servicesScanning,
});

const fullSize = { cores: 4, memoryMiB: 12_288 };
const smallSize = { cores: 3, memoryMiB: 5120 };
const sharedLogsGiB = 20;

const presetSize = (m: Form["controlPlaneMachine"]): boolean =>
  [fullSize, smallSize].some((s) => s.cores === m.cores && s.memoryMiB === m.memoryMiB);

export function withTicks(f: Form, t: Ticks): Form {
  const was = ticksOf(f);
  const had = f.beforeTicks ?? { monitoring: f.monitoring, logs: f.logs, engine: f.gitops.engine };
  const own = {
    monitoring: was.metrics || was.logs ? had.monitoring : f.monitoring,
    logs: was.logs ? had.logs : f.logs,
    engine: was.argocd ? had.engine : f.gitops.engine,
  };
  const size = t.metrics || t.logs || t.argocd ? fullSize : smallSize;
  const machine = f.controlPlaneMachine;
  const claimedLogs = was.logs ? f.logs : { ...f.logs, enabled: true, sizeGiB: sharedLogsGiB };
  return {
    ...f,
    beforeTicks: own,
    registry: t.registry,
    servicesBackups: t.backups,
    servicesMetrics: t.metrics,
    servicesLogs: t.logs,
    servicesArgocd: t.argocd,
    servicesScanning: t.scanning,
    monitoring: t.metrics || t.logs || own.monitoring,
    logs: t.logs ? claimedLogs : own.logs,
    gitops: { ...f.gitops, engine: t.argocd ? "argocd" : own.engine },
    controlPlaneMachine: presetSize(machine) ? { ...machine, ...size } : machine,
  };
}

export function withServices(f: Form, s: SharedServices, again: boolean): Form {
  const d = s.defaults;
  const stored = again ? s.cluster : undefined;
  const hosted: Form = {
    ...f,
    servicesHost: true,
    name: stored?.name ?? d.name,
    namespace: stored?.namespace ?? f.namespace,
    registryGiB: d.registryGiB,
    backupsGiB: d.backupsGiB,
    servicesHostname: again ? (s.hostname ?? "") : "",
    endpoint: again ? (s.address ?? "") : f.endpoint,
    controlPlaneReplicas: d.nodes,
    workerReplicas: 0,
    controlPlaneMachine: { ...f.controlPlaneMachine, cores: d.cores, memoryMiB: d.memoryMiB },
  };
  return withTicks(hosted, everyService);
}

const sharedHosted = (t: Ticks): Record<string, unknown> => ({
  ...(t.metrics ? { metrics: true } : {}),
  ...(t.logs ? { logs: true } : {}),
  ...(t.argocd ? { gitops: true } : {}),
  ...(t.scanning ? { scanning: true } : {}),
});

function servicesVariable(form: Form): Record<string, unknown> {
  if (!form.servicesHost) {
    return {};
  }
  return {
    servicesHost: {
      registry: form.registry ? { enabled: true, sizeGiB: form.registryGiB } : { enabled: false },
      ...sharedHosted(ticksOf(form)),
      ...(form.servicesBackups ? { backups: { enabled: true, sizeGiB: form.backupsGiB } } : {}),
      ...(form.servicesHostname === "" ? {} : { hostname: form.servicesHostname }),
    },
  };
}

const dnsName = /^(?:[a-z0-9](?:[-a-z0-9]*[a-z0-9])?\.)*[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$/u;

const dnsNameLimit = 253;

function servicesProblems(form: Form): Problems {
  const p: Problems = {};
  if (!form.servicesHost) {
    return p;
  }
  for (const [used, key] of [
    [form.registry, "registryGiB"],
    [form.servicesBackups, "backupsGiB"],
  ] as const) {
    // oxlint-disable-next-line eslint/no-magic-numbers -- the limits of the volumes, from the chart
    if (used && !whole(form[key], 5, 16_384)) {
      p[key] = "A whole number from 5 to 16384";
    }
  }
  if (
    form.servicesHostname !== "" &&
    (form.servicesHostname.length > dnsNameLimit || !dnsName.test(form.servicesHostname))
  ) {
    p.servicesHostname = "Enter a lowercase DNS name";
  }
  return p;
}

export const namespaceOf = (f: Form, namespaces: string[]): string => f.namespace || (namespaces[0] ?? "");

export function withNamespace(f: Form, namespace: string, current = f.namespace): Form {
  return {
    ...f,
    namespace,
    newNamespace: false,
    typedNamespace: f.newNamespace ? f.namespace : f.typedNamespace,
    meshPeers: namespace === current && !f.newNamespace ? f.meshPeers : [],
  };
}

export const newNamespaceChoice = "+new";

export const maxNamespaceName = 63;

export function chosenNamespace(f: Form, namespaces: string[]): string {
  if (f.newNamespace) {
    return f.namespace;
  }
  return namespaces.length > 1 ? namespaceOf(f, namespaces) : "";
}

export const withNewNamespace = (f: Form): Form => ({
  ...f,
  namespace: f.typedNamespace,
  newNamespace: true,
  meshPeers: [],
});

const reservedNamespace = /^(?:default|cert-manager|kube-.*|.*-system)$/u;

export function namespaceProblem(name: string): string | undefined {
  if (name === "") {
    return "Enter a name";
  }
  if (!/^[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?$/u.test(name)) {
    return "Lowercase letters, digits and dashes, at most 63";
  }
  return reservedNamespace.test(name)
    ? `${name} is reserved. Avoid default, cert-manager, kube-* and *-system.`
    : undefined;
}

export function chosenNodeOS(f: Form, c: ClusterClass | undefined): NodeOSChoice | undefined {
  return findNodeOS(c?.nodeOSes, f.nodeOS) ?? defaultNodeOS(c?.nodeOSes);
}

export function templateMissing(f: Form, c: ClusterClass | undefined): string | undefined {
  return (c?.nodeOSes ?? []).length > 0 ? chosenNodeOS(f, c)?.noTemplate : c?.noTemplate;
}

function classNodeOS(f: Form, c: ClusterClass | undefined, kept: boolean): string {
  const held = findNodeOS(c?.nodeOSes, f.nodeOS);
  const os = kept && held !== undefined && choosable(held) ? held : defaultNodeOS(c?.nodeOSes);
  return os === undefined ? "" : nodeOSKey(os);
}

export function versionsNodeOS(f: Form, c: ClusterClass | undefined): string | undefined {
  const os = c?.distribution === "kubeadm" ? chosenNodeOS(f, c) : undefined;
  return os === undefined ? undefined : nodeOSKey(os);
}

function nodeOSVariable(form: Form, c: ClusterClass): Record<string, unknown> {
  const os = chosenNodeOS(form, c);
  return os === undefined ? {} : { nodeOS: nodeOSRef(os) };
}

function cniDefaultOf(c: ClusterClass | undefined): string {
  const cni = variable(c, "cni");
  if (typeof cni?.default === "string") {
    return cni.default;
  }
  const first = cni?.enum?.[0];
  return c?.variables.find((v) => v.name === "cni")?.required === true && typeof first === "string" ? first : "";
}

export function withClass(f: Form, c: ClusterClass | undefined, kept: (k: keyof Form) => boolean): Form {
  const cni = variable(c, "cni");
  const cniDefault = cniDefaultOf(c);
  return {
    ...f,
    className: c?.name ?? "",
    nodeOS: classNodeOS(f, c, kept("nodeOS")),
    version: f.version && c && new RegExp(c.versionFormat.pattern, "u").test(f.version) ? f.version : "",
    cni: kept("cni") && (cni?.enum ?? []).includes(f.cni) ? f.cni : cniDefault,
    controlPlaneMachine: kept("controlPlaneMachine")
      ? f.controlPlaneMachine
      : machineDefaults(variable(c, "controlPlaneMachine")),
    workerMachine: kept("workerMachine") ? f.workerMachine : machineDefaults(variable(c, "workerMachine")),
    workerNodes: variable(c, "workerNodes") ? f.workerNodes : noNodeSettings,
    workerAutoscale: f.workerAutoscale && variable(c, "autoscaler") !== undefined,
    oidc: kept("oidc") ? f.oidc : oidcProviders(variable(c, "oidc")?.default),
    podSecurity: kept("podSecurity") ? f.podSecurity : { ...f.podSecurity, admission: admissionDefault(c) },
  };
}

function hardeningVariables(form: Form, c: ClusterClass, defined: Set<string>): Record<string, unknown> {
  const variables: Record<string, unknown> = {};
  const cis = form.cis && defined.has("cis");
  const podSecurity = podSecurityVariable(enforced(form.podSecurity, cis), admissionDefault(c));
  if (podSecurity) {
    variables["podSecurity"] = podSecurity;
  }
  if (cis) {
    variables["cis"] = true;
  }
  if (defined.has("etcd") && form.etcdQuotaGiB !== defaultEtcdQuotaGiB) {
    variables["etcd"] = { quotaGiB: form.etcdQuotaGiB };
  }
  return variables;
}

function hardeningRows(form: Form, defined: Set<string>): [string, string][] {
  const rows: [string, string][] = [];
  const cis = form.cis && defined.has("cis");
  if (defined.has("cis")) {
    rows.push(["CIS hardening", cisText(cis)]);
  }
  if (defined.has("podSecurity")) {
    rows.push(["Pod security", podSecurityText(enforced(form.podSecurity, cis))]);
  }
  if (defined.has("etcd") && form.etcdQuotaGiB !== defaultEtcdQuotaGiB) {
    rows.push(["etcd", etcdText(form.etcdQuotaGiB)]);
  }
  return rows;
}

function headlampVariable(form: Form): Record<string, unknown> {
  const headlamp: Record<string, unknown> = { enabled: true };
  if (form.headlampHostname) {
    headlamp["hostname"] = form.headlampHostname;
  }
  if (form.headlampView) {
    headlamp["access"] = "view";
  }
  return headlamp;
}

function addOnVariables(form: Form, c: ClusterClass, defined: Set<string>): Record<string, unknown> {
  const variables: Record<string, unknown> = {};
  if (form.headlamp) {
    variables["headlamp"] = headlampVariable(form);
  }
  if (form.monitoring) {
    variables["monitoring"] = {
      enabled: true,
      ...(form.grafanaHostname && { hostname: form.grafanaHostname }),
      ...alertingVariable(form.alerting),
    };
  }
  if (logsChosen(form)) {
    variables["logs"] = logsVariable(form.logs);
  }
  Object.assign(variables, hardeningVariables(form, c, defined));
  for (const addon of ["istio", "scanning"] as const) {
    if (form[addon] && defined.has(addon)) {
      variables[addon] = { enabled: true };
    }
  }
  // Left out, the webhook connects the cluster to what the services cluster takes.
  if (!form.sharedServices && defined.has("sharedServices")) {
    variables["sharedServices"] = {};
  }
  if (meshChosen(form)) {
    variables["clusterMesh"] = { enabled: true, peers: form.meshPeers.toSorted() };
  }
  if (form.rancherInstall) {
    variables["rancher"] = { install: true, hostname: form.rancherHostname };
  } else if (!form.rancherRegister) {
    variables["rancher"] = { register: false };
  }
  const shared = takesTargetKey(form) && (backupsKeyed(form, c) || uploadChosen(form, c));
  if (backupsChosen(form, c)) {
    variables["backups"] = backupsVariable(form.backupFields, undefined, shared);
  } else if (shared) {
    variables["backups"] = { enabled: false, sharedCredential: true };
  }
  if (etcdChosen(form, c)) {
    variables["etcdSnapshots"] = etcdVariable(form, c);
  }
  const certificates = defined.has("certificates") ? certificatesVariable(form.certificates) : undefined;
  if (certificates) {
    variables["certificates"] = certificates;
  }
  return { ...variables, ...reachVariables(form, defined) };
}

function reachVariables(form: Form, defined: Set<string>): Record<string, unknown> {
  const variables: Record<string, unknown> = {};
  const gitops = gitOpsVariable(form.gitops);
  if (gitops !== undefined) {
    variables["gitops"] = gitops;
  }
  const egress = defined.has("egressProxy") ? egressVariable(form.egress) : undefined;
  if (egress !== undefined) {
    variables["egressProxy"] = egress;
  }
  const mirrors = defined.has("registryMirrors") ? mirrorsVariable(form.registryMirrors) : undefined;
  if (mirrors !== undefined) {
    variables["registryMirrors"] = mirrors;
  }
  const trusted = defined.has("trustedCAs") ? trustedVariable(form.trustedCAs) : undefined;
  if (trusted !== undefined) {
    variables["trustedCAs"] = trusted;
  }
  const release = defined.has("releaseMirror") ? releaseMirrorVariable(formReleaseMirror(form)) : undefined;
  if (release !== undefined) {
    variables["releaseMirror"] = release;
  }
  return { ...variables, ...installVariables(form, defined) };
}

function installVariables(form: Form, defined: Set<string>): Record<string, unknown> {
  const variables: Record<string, unknown> = {};
  const labels = defined.has("namespaceLabels") ? parseLabels(form.namespaceLabels).labels : {};
  if (Object.keys(labels).length > 0) {
    variables["namespaceLabels"] = labels;
  }
  return variables;
}

export interface PendingCredential {
  purpose: string;
  values: Record<string, string>;
  label: string;
  section: string;
  forget: Partial<Form>;
}

export function pendingCredentials(form: Form, c: ClusterClass): PendingCredential[] {
  const pending: PendingCredential[] = [];
  if (keyNeeded(form, c) && form.storeBackupKey && (keyRequired(form, c) || keyTyped(form))) {
    pending.push({
      purpose: "backup",
      values: form.backupKey,
      label: "S3 access key",
      section: backupsChosen(form, c) ? "Backups" : "etcd snapshots",
      forget: {},
    });
  }
  if (variable(c, "certificates") && needsClusterToken(form.certificates) && filled(form.dns01Token)) {
    pending.push({
      purpose: "dns01",
      values: { token: form.dns01Token },
      label: tokenLabel(form.certificates.provider),
      section: "Certificates",
      forget: { dns01Token: "" },
    });
  }
  if (variable(c, "certificates") && needsBindingKey(form.certificates) && filled(form.eabKey)) {
    pending.push({
      purpose: "acme-eab",
      values: { hmacKey: form.eabKey },
      label: "ACME HMAC key",
      section: "Certificates",
      forget: { eabKey: "" },
    });
  }
  if (form.monitoring && variable(c, "monitoring")) {
    for (const p of pendingAlerting(form.alerting, form.alertingSecrets)) {
      pending.push({
        ...p,
        section: "Monitoring",
        forget: { alertingSecrets: { ...form.alertingSecrets, [p.purpose]: {} } },
      });
    }
  }
  pending.push(...pendingBGPPassword(form, c));
  return pending;
}

function pendingBGPPassword(form: Form, c: ClusterClass): PendingCredential[] {
  const lb = formLoadBalancer(form, c.distribution);
  if (
    !variable(c, "loadBalancer") ||
    lb.implementation === "" ||
    lb.mode !== "bgp" ||
    !lb.authenticated ||
    !filled(form.loadBalancerPassword)
  ) {
    return [];
  }
  return [
    {
      purpose: "bgp",
      values: { password: form.loadBalancerPassword },
      label: "BGP password",
      section: "Load balancer",
      forget: { loadBalancerPassword: "" },
    },
  ];
}

function distributionVariables(form: Form): Record<string, unknown> {
  const variables: Record<string, unknown> = {};
  if (form.cni) {
    variables["cni"] = form.cni;
  }
  if (form.talosVersion) {
    variables["talosVersion"] = form.talosVersion;
  }
  return variables;
}

function interfaceOptions(form: Form): Record<string, number> {
  const options: Record<string, number> = {};
  for (const key of ["vlan", "mtu", "queues"] as const) {
    if (form[key]) {
      options[key] = Number(form[key]);
    }
  }
  return options;
}

function timeoutRequests(form: Form): Pick<CreateRequest, "controlPlaneTimeouts" | "workerTimeouts"> {
  const controlPlane = timeoutsOf(form.controlPlaneTimeouts);
  const workers = timeoutsOf(form.workerTimeouts);
  return {
    ...(timeoutsSet(controlPlane) && { controlPlaneTimeouts: controlPlane }),
    ...(timeoutsSet(workers) && { workerTimeouts: workers }),
  };
}

function workerNodesVariable(form: Form, defined: ReadonlySet<string>): Record<string, unknown> {
  return defined.has("workerNodes") && mostWorkers(form) > 0 && hasNodeSettings(form.workerNodes)
    ? { workerNodes: nodesVariable(form.workerNodes) }
    : {};
}

function graceVariables(form: Form): Record<string, unknown> {
  return form.hostOutageGrace === defaultGrace ? {} : { [graceVariable]: Number(form.hostOutageGrace) };
}

function networkVariable(form: Form, c: ClusterClass): Record<string, unknown> {
  const v4 = hasFamily(form.families, "IPv4");
  const classKnows = variable(c, "network")?.properties?.["ipFamilies"] !== undefined;
  return {
    bridge: form.bridge,
    ...((form.families !== "ipv4" || classKnows) && { ipFamilies: familyNames(form.families) }),
    ...(v4 && { addresses: list(form.addresses), prefix: form.prefix, gateway: form.gateway }),
    ...(hasFamily(form.families, "IPv6") && {
      ipv6: { addresses: list(form.addresses6), prefix: form.prefix6, gateway: form.gateway6 },
    }),
    dnsServers: list(form.dnsServers),
    ...interfaceOptions(form),
    ...(list(form.searchDomains).length > 0 && { searchDomains: list(form.searchDomains) }),
    ...(list(form.ntpServers).length > 0 && { ntp: list(form.ntpServers) }),
  };
}

function proxmoxVariables(form: Form, defined: ReadonlySet<string>): Record<string, unknown> {
  const variables: Record<string, unknown> = { ...graceVariables(form) };
  if (form.vmIDRange.trim() !== "") {
    variables[vmIDVariable] = vmIDRangeVariable(form.vmIDRange);
  }
  if (form.nodeNamePrefix !== "") {
    variables[nodeNamePrefixVariable] = form.nodeNamePrefix;
  }
  if (defined.has(storageClassesVariable) && form.storageClasses.length > 0) {
    variables[storageClassesVariable] = form.storageClasses;
  }
  const nodes = allowedNodes(form.place);
  if (nodes !== undefined) {
    variables["allowedNodes"] = nodes;
  }
  if (!form.proxmoxHA) {
    variables["proxmoxHA"] = false;
  }
  if (form.volumeSnapshots && defined.has("csi")) {
    variables["csi"] = { volumeSnapshots: true };
  }
  if (!form.haGroups && defined.has("ccm")) {
    variables["ccm"] = { haGroups: false };
  }
  if (defined.has("firewall")) {
    variables["firewall"] = firewallVariable(firewallFieldsOf(form));
  }
  if (form.firewall && list(form.securityGroups).length > 0 && defined.has("securityGroups")) {
    variables["securityGroups"] = list(form.securityGroups);
  }
  return variables;
}

export function request(form: Form, c: ClusterClass): CreateRequest {
  const defined = new Set(c.variables.map((v) => v.name));
  const variables: Record<string, unknown> = {
    controlPlaneEndpoint: form.endpoint,
    network: networkVariable(form, c),
    storage: form.storage,
    controlPlaneMachine: form.controlPlaneMachine,
    workerMachine: form.workerMachine,
    ...nodeOSVariable(form, c),
    ...proxmoxVariables(form, defined),
    ...distributionVariables(form),
    ...workerNodesVariable(form, defined),
    ...servicesVariable(form),
  };
  const customised = nodeCustomisationVariable(form.nodeCustomisation, c.distribution === "talos");
  if (Object.keys(customised).length > 0) {
    variables["nodeCustomisation"] = customised;
  }
  const lb = loadBalancerVariable(formLoadBalancer(form, c.distribution));
  if (lb) {
    variables["loadBalancer"] = lb;
  }
  Object.assign(variables, addOnVariables(form, c, defined));
  variables["oidc"] = cleanProviders(form.oidc);
  if (form.upgradeMode !== "off" || defined.has("upgrades")) {
    variables["upgrades"] = newUpgrades(form);
  }
  const req: CreateRequest = {
    ...(form.namespace ? { namespace: form.namespace } : {}),
    name: form.name,
    class: c.name,
    version: form.version,
    controlPlaneReplicas: form.controlPlaneReplicas,
    workerReplicas: form.workerReplicas,
    variables: Object.fromEntries(Object.entries(variables).filter(([k]) => defined.has(k))),
    ...timeoutRequests(form),
  };
  const key = pendingCredentials(form, c).find((p) => p.purpose === "backup");
  if (key !== undefined) {
    req.backupKey = key.values;
  }
  if (autoscales(form, c)) {
    req.workerAutoscaling = { min: form.workerReplicas, max: form.workerMax };
  }
  if (list(form.pods).length > 0) {
    req.pods = list(form.pods);
  }
  if (list(form.services).length > 0) {
    req.services = list(form.services);
  }
  return req;
}

const size = (mib: number): string => bytes(mib * bytesPerMiB).replace(".0 ", " ");
export const coresText = (n: number): string => `${n} ${n === 1 ? "core" : "cores"}`;
const machine = (m: Machine): string =>
  `${coresText(m.cores)}, ${size(m.memoryMiB)} memory, ${size(m.diskGiB * mibPerGiB)} disk`;

export const formLoadBalancerValue = (form: Form): LoadBalancerValue => ({
  implementation: form.loadBalancer,
  addresses: form.loadBalancerAddresses,
  mode: form.loadBalancerMode,
  asn: form.loadBalancerAsn,
  peers: form.loadBalancerPeers,
  routerID: form.loadBalancerRouterID,
  authenticated: form.loadBalancerAuthenticated,
});

const formLoadBalancer = (form: Form, distribution: string | undefined): LoadBalancer =>
  loadBalancerFrom(formLoadBalancerValue(form), distribution);

function rancherChoice(form: Form): string {
  if (form.rancherInstall) {
    return `Installed at ${form.rancherHostname}`;
  }
  if (!form.rancherRegister) {
    return "Not registered";
  }
  return form.rancherExists ? registeredWithRancher : "Registers once a cluster installs Rancher";
}

function meshChoice(form: Form): string {
  if (!meshChosen(form)) {
    return "Off";
  }
  return form.meshPeers.length > 0 ? `On, with ${form.meshPeers.toSorted().join(", ")}` : "On, no peers";
}

function releaseRows(form: Form, c: ClusterClass, defined: Set<string>): [string, string][] {
  const rows: [string, string][] = [["Distribution", distributionName(c.distribution)]];
  const os = chosenNodeOS(form, c);
  if (os !== undefined) {
    rows.push(["Node OS", os.title]);
  }
  if (defined.has("talosVersion")) {
    rows.push(["Talos release", form.talosVersion]);
  }
  rows.push(["Kubernetes version", form.version]);
  return rows;
}

export const firewallFieldsOf = (form: Form): FirewallFields => ({
  on: form.firewall,
  serving: form.firewallServing,
  ports: form.firewallPorts,
});

function interfaceRows(form: Form, datacenter: DatacenterFirewallState | undefined): [string, string][] {
  const rows: [string, string][] = [];
  if (form.mtu) {
    rows.push(["MTU", form.mtu]);
  }
  if (form.queues) {
    rows.push(["Multiqueue", form.queues]);
  }
  const firewall = firewallText(firewallFieldsOf(form), form.securityGroups);
  const note = form.firewall ? datacenterNote(datacenter) : undefined;
  rows.push(["Firewall", note === undefined ? firewall : `${firewall}. ${note}`]);
  return rows;
}

function loadBalancerRows(form: Form, c: ClusterClass): [string, string][] {
  const lb = formLoadBalancer(form, c.distribution);
  const rows: [string, string][] = [["Load balancer", loadBalancerText(lb, c.distribution)]];
  if (lb.implementation !== "" && lb.mode === "bgp" && lb.authenticated) {
    rows.push([
      "BGP password",
      filled(form.loadBalancerPassword) ? "Stored once created" : "None yet: the cluster waits",
    ]);
  }
  return rows;
}

const timeServersRow = (form: Form): [string, string][] =>
  list(form.ntpServers).length > 0 ? [["Time servers", list(form.ntpServers).join(", ")]] : [];

interface SummaryOffered {
  ha?: boolean;
  snapshots?: boolean;
  haGroups?: boolean;
  datacenterFirewall?: DatacenterFirewallState | undefined;
}

function vmIDRows(form: Form, c: ClusterClass, defined: ReadonlySet<string>): [string, string][] {
  return defined.has(vmIDVariable)
    ? [["VM ID range", vmIDRangeText(form.vmIDRange, c.annotations?.[siteVMIDAnnotation] ?? "")]]
    : [];
}

function vmIDProblems(form: Form, c: ClusterClass | undefined): Problems {
  const range = form.vmIDRange || (c?.annotations?.[siteVMIDAnnotation] ?? "");
  const problem = variable(c, vmIDVariable) ? vmIDRangeProblem(range, nodesNeeded(form) + 1) : undefined;
  return problem === undefined ? {} : { vmIDRange: problem };
}

function proxmoxRows(form: Form, defined: ReadonlySet<string>, offered: SummaryOffered): [string, string][] {
  const rows: [string, string][] = [];
  if (defined.has("allowedNodes")) {
    rows.push(["Placement", placeText(form.place)]);
  }
  if (defined.has(graceVariable)) {
    rows.push(["Wait for node", graceText(form.hostOutageGrace)]);
  }
  if (offered.ha === true) {
    rows.push(["Proxmox VE HA", haText(form.proxmoxHA)]);
  }
  if (offered.snapshots === true) {
    rows.push(["Volume snapshots", snapshotsText(form.volumeSnapshots)]);
  }
  if (offered.haGroups === true) {
    rows.push(["HA rule labels", haGroupsText(form.haGroups)]);
  }
  return rows;
}

const alwaysShown = new Set([
  "Node OS",
  "Load balancer",
  "etcd snapshots",
  "Namespace",
  "Name",
  "Distribution",
  "Kubernetes version",
  "Control-plane nodes",
  "Workers",
  "API address",
]);

export function changedRows(
  rows: [string, string][],
  defaults: [string, string][],
): { changed: [string, string][]; rest: [string, string][] } {
  const was = new Map(defaults);
  const changed: [string, string][] = [];
  const rest: [string, string][] = [];
  for (const row of rows) {
    const [label, value] = row;
    const shown = alwaysShown.has(label) || label.startsWith("Node addresses") || was.get(label) !== value;
    (shown ? changed : rest).push(row);
  }
  return { changed, rest };
}

const stepOfLabel = new Map<string, Step>(
  (
    [
      ["Network", ["Bridge", "MTU", "Multiqueue", "Firewall", "Address families", "API address", "DNS servers"]],
      ["Network", ["Search domains", "Time servers", "Load balancer", "BGP password", "Pod range", "Service range"]],
      ["Network", ["Pod network", "Registry mirrors", "Trusted CAs", "Release mirror"]],
      ["Machines", ["Storage", "Placement", "Wait for node", "Proxmox VE HA", "Volume snapshots"]],
      ["Machines", ["HA rule labels", "VM ID range", "Control-plane machines", "Worker machines", "etcd"]],
      ["Machines", ["Worker labels and taints", "Node customisation"]],
      [
        "Add-ons",
        ["Headlamp", "Monitoring", "Logs", "Scanning", "Istio", "Cluster Mesh", "Rancher", "Backups", "etcd snapshots"],
      ],
      ["Add-ons", ["Certificates", "GitOps"]],
      ["Policies", ["CIS hardening", "Pod security", "Egress proxy", "Namespace labels", "Automatic upgrades"]],
      ["Policies", ["Identity providers"]],
    ] as [Step, string[]][]
  ).flatMap(([step, labels]) => labels.map((l): [string, Step] => [l, step])),
);

export function rowsByStep(rows: [string, string][]): { step: Step; rows: [string, string][] }[] {
  const groups = new Map<Step, [string, string][]>();
  let step: Step = "General";
  for (const row of rows) {
    const [label] = row;
    step =
      stepOfLabel.get(label) ??
      (label.startsWith("Node addresses") || label.startsWith("Prefix length") ? "Network" : step);
    groups.set(step, [...(groups.get(step) ?? []), row]);
  }
  return steps.flatMap((s) => {
    const found = groups.get(s);
    return found === undefined ? [] : [{ step: s, rows: found }];
  });
}

function servicesRows(form: Form): [string, string][] {
  if (!form.servicesHost) {
    return [];
  }
  return [
    ["Registry", form.registry ? `${form.registryGiB} GiB` : "Off"],
    ...(form.servicesBackups ? [["Backup store", `${form.backupsGiB} GiB`] as [string, string]] : []),
    ["Services", tickedNames(ticksOf(form)).join(", ") || "None"],
    ["DNS name", form.servicesHostname || "None"],
  ];
}

export function summary(form: Form, c: ClusterClass, offered: SummaryOffered = {}): [string, string][] {
  const defined = new Set(c.variables.map((v) => v.name));
  const shownFamilies = familiesOf(form.families).length;
  const rows: [string, string][] = [
    ...(form.namespace
      ? [["Namespace", form.newNamespace ? `${form.namespace} (new)` : form.namespace] as [string, string]]
      : []),
    ["Name", form.name],
    ...servicesRows(form),
    ...releaseRows(form, c, defined),
    ["Control-plane nodes", String(form.controlPlaneReplicas)],
    [
      "Workers",
      autoscales(form, c) ? `${form.workerReplicas} to ${form.workerMax}, autoscaled` : String(form.workerReplicas),
    ],
    ["Bridge", form.vlan ? `${form.bridge}, VLAN ${form.vlan}` : form.bridge],
    ...interfaceRows(form, offered.datacenterFirewall),
    ...(form.families === "ipv4" ? [] : [["Address families", familyLabels[form.families]] as [string, string]]),
    ["API address", form.endpoint],
    ...(hasFamily(form.families, "IPv4")
      ? ([
          [familyFieldLabel("Node addresses", "IPv4", shownFamilies), list(form.addresses).join(", ")],
          [familyFieldLabel("Prefix length and gateway", "IPv4", shownFamilies), `/${form.prefix}, ${form.gateway}`],
        ] as [string, string][])
      : []),
    ...(hasFamily(form.families, "IPv6")
      ? ([
          [familyFieldLabel("Node addresses", "IPv6", shownFamilies), list(form.addresses6).join(", ")],
          [familyFieldLabel("Prefix length and gateway", "IPv6", shownFamilies), `/${form.prefix6}, ${form.gateway6}`],
        ] as [string, string][])
      : []),
    ["DNS servers", list(form.dnsServers).join(", ")],
    ["Search domains", list(form.searchDomains).join(", ") || "None"],
    ...timeServersRow(form),
  ];
  if (defined.has("loadBalancer")) {
    rows.push(...loadBalancerRows(form, c));
  }
  rows.push(
    ["Pod range", form.pods || "Automatic"],
    ["Service range", form.services || "Automatic"],
    ["Storage", form.storage],
    ...proxmoxRows(form, defined, offered),
    ...vmIDRows(form, c, defined),
    ["Control-plane machines", machine(form.controlPlaneMachine)],
  );
  if (mostWorkers(form) > 0) {
    rows.push(["Worker machines", machine(form.workerMachine)]);
    if (defined.has("workerNodes")) {
      rows.push(["Worker labels and taints", nodeSettingsText(form.workerNodes)]);
    }
  }
  if (defined.has("cni")) {
    rows.push(["Pod network", cniName(form.cni) || "Not chosen"]);
  }
  rows.push(...customisationRows(form, defined), ...addOnRows(form, c, defined));
  if (defined.has("upgrades")) {
    const upgrades = newUpgrades(form);
    rows.push(["Automatic upgrades", describe(upgrades, refreshesNodes(upgrades), c.distribution)]);
  }
  if (defined.has("oidc")) {
    const providers = cleanProviders(form.oidc);
    rows.push(["Identity providers", providers.length > 0 ? providers.map((p) => p.issuerURL).join(", ") : "None"]);
  }
  return rows;
}

function monitoringText(form: Form): string {
  if (!form.monitoring) {
    return "Off";
  }
  const sends = alertingText(form.alerting);
  return `On${form.grafanaHostname ? `, Grafana at ${form.grafanaHostname}` : ""}${sends ? `, sends to ${sends}` : ""}`;
}

const storedOnceCreated = (typed: string): string =>
  filled(typed) ? "Stored once created" : "None yet: the cluster waits";

function certificatesRows(form: Form): [string, string][] {
  const rows: [string, string][] = [["Certificates", certificatesText(form.certificates)]];
  if (needsClusterToken(form.certificates)) {
    rows.push([tokenLabel(form.certificates.provider), storedOnceCreated(form.dns01Token)]);
  }
  if (needsBindingKey(form.certificates)) {
    rows.push(["ACME HMAC key", storedOnceCreated(form.eabKey)]);
  }
  return rows;
}

const customisationRows = (form: Form, defined: Set<string>): [string, string][] =>
  defined.has("nodeCustomisation") ? [["Node customisation", nodeCustomisationText(form.nodeCustomisation)]] : [];

function backupRows(form: Form, c: ClusterClass, defined: Set<string>): [string, string][] {
  const rows: [string, string][] = [];
  const takes = takesTargetKey(form);
  let key = form.storeBackupKey ? "own access key" : "access key to store later";
  if (takes) {
    key = "target's key";
  }
  if (backupsWait(form, c)) {
    key = takes ? "waits for the target's key" : "waits for the cluster's access key";
  }
  if (defined.has("backups")) {
    rows.push([
      "Backups",
      backupsChosen(form, c)
        ? `${backupsText(backupsVariable(form.backupFields))}${needsKey(form.backupFields) ? `, ${key}` : ""}`
        : "Off",
    ]);
  }
  if (etcdOffered(c)) {
    const sum = etcdSnapshotsText(etcdVariable(form, c), c.distribution);
    const typed = keyTyped(form);
    let etcdKey = key;
    if (!keyRequired(form, c) && !typed) {
      etcdKey = "target's key";
    }
    let etcd = form.etcdSnapshots ? `${sum}, ${etcdKey}` : "Off";
    if (snapshotsWait(form, c)) {
      etcd = snapshotsWaitText();
    }
    rows.push(["etcd snapshots", etcd]);
  }
  return rows;
}

function addOnRows(form: Form, c: ClusterClass, defined: Set<string>): [string, string][] {
  const rows: [string, string][] = [];
  if (defined.has("headlamp")) {
    rows.push(["Headlamp", headlampText(form.headlamp, form.headlampHostname, form.headlampView)]);
  }
  if (defined.has("monitoring")) {
    rows.push(["Monitoring", monitoringText(form)]);
  }
  if (defined.has("logs")) {
    rows.push(["Logs", logsText({ ...form.logs, enabled: logsChosen(form) })]);
  }
  if (defined.has("scanning")) {
    rows.push(["Scanning", scanningText(form.scanning)]);
  }
  rows.push(...hardeningRows(form, defined));
  if (defined.has("istio")) {
    rows.push(["Istio", istioText(form.istio)]);
  }
  if (!form.sharedServices && defined.has("sharedServices")) {
    rows.push(["Shared services", "Off"]);
  }
  if (defined.has("clusterMesh") && form.cni === "cilium") {
    rows.push(["Cluster Mesh", meshChoice(form)]);
  }
  if (defined.has("rancher")) {
    rows.push(["Rancher", rancherChoice(form)]);
  }
  rows.push(...backupRows(form, c, defined));
  if (defined.has("certificates")) {
    rows.push(...certificatesRows(form));
  }
  return [...rows, ...reachRows(form, defined, c)];
}

function reachRows(form: Form, defined: Set<string>, c: ClusterClass): [string, string][] {
  const rows: [string, string][] = [];
  if (defined.has("gitops")) {
    rows.push(["GitOps", gitOpsText(form.gitops)]);
  }
  if (defined.has("egressProxy")) {
    rows.push(["Egress proxy", egressText(form.egress, hasManagementProxy(c))]);
  }
  if (defined.has("registryMirrors") && mirrorsVariable(form.registryMirrors) !== undefined) {
    rows.push(["Registry mirrors", mirrorsText(form.registryMirrors)]);
  }
  if (defined.has("trustedCAs") && trustedVariable(form.trustedCAs) !== undefined) {
    rows.push(["Trusted CAs", trustedText(form.trustedCAs)]);
  }
  if (defined.has("releaseMirror") && releaseMirrorVariable(formReleaseMirror(form)) !== undefined) {
    rows.push(["Release mirror", releaseMirrorText(formReleaseMirror(form), undefined)]);
  }
  return [...rows, ...installRows(form, defined)];
}

function installRows(form: Form, defined: Set<string>): [string, string][] {
  const rows: [string, string][] = [];
  if (defined.has("namespaceLabels")) {
    rows.push(["Namespace labels", labelsText(parseLabels(form.namespaceLabels).labels)]);
  }
  return rows;
}

export const rancherMinimumCores = 4;

export type FieldKey =
  | "name"
  | "registryGiB"
  | "backupsGiB"
  | "servicesHostname"
  | "servicesBackups"
  | "servicesMetrics"
  | "servicesLogs"
  | "servicesArgocd"
  | "servicesScanning"
  | "namespace"
  | "class"
  | "nodeOS"
  | "version"
  | "talosVersion"
  | "controlPlaneReplicas"
  | "workerReplicas"
  | "workerMax"
  | "timeouts"
  | "etcdQuotaGiB"
  | "addons"
  | "bridge"
  | "vlan"
  | "mtu"
  | "queues"
  | "securityGroups"
  | "firewallPorts"
  | "endpoint"
  | "addresses"
  | "prefix"
  | "gateway"
  | "addresses6"
  | "prefix6"
  | "gateway6"
  | "dnsServers"
  | "searchDomains"
  | "ntpServers"
  | "loadBalancerAddresses"
  | "loadBalancerAsn"
  | "loadBalancerPeers"
  | "loadBalancerRouterID"
  | "loadBalancerPassword"
  | "pods"
  | "services"
  | "storage"
  | "storageClasses"
  | "volumeSnapshots"
  | "placement"
  | "hostOutageGrace"
  | "vmIDRange"
  | "nodeNamePrefix"
  | "controlPlaneMachine"
  | "workerMachine"
  | "workerNodes"
  | "nodeCustomisation"
  | "cni"
  | "rancherHostname"
  | "headlampHostname"
  | "grafanaHostname"
  | "logs"
  | "backupTarget"
  | "backupSchedule"
  | "backupTimeZone"
  | "backupRetention"
  | "backupKey"
  | "etcdTarget"
  | "etcdSchedule"
  | "etcdKeep"
  | "certificates"
  | "namespaceLabels"
  | `gitops.${GitOpsField}`
  | `egress.${EgressField}`
  | "registryMirrors"
  | "trustedCAs"
  | "releaseMirror"
  | "releaseMirrorCA"
  | "oidc";

type Problems = Partial<Record<FieldKey, string>>;

export const maxClusterName = 40;

function nameProblem(name: string): string | undefined {
  if (name === "") {
    return "Enter a name";
  }
  if (name.length > maxClusterName) {
    return `Name must be ${maxClusterName} characters or fewer`;
  }
  if (!/^[-a-z0-9]+$/u.test(name)) {
    return "Use only lowercase letters, digits and dashes";
  }
  if (!/^[a-z]/u.test(name)) {
    return "Start the name with a letter";
  }
  return name.endsWith("-") ? "End the name with a letter or digit" : undefined;
}

const nameTaken = (form: Form): string | undefined =>
  form.taken.includes(form.name) ? `${form.name} is in use. Enter another name.` : undefined;

function newNamespaceProblems(form: Form): Problems {
  const problem = form.newNamespace
    ? (namespaceProblem(form.namespace) ?? (form.namespaceRefusal === "" ? undefined : form.namespaceRefusal))
    : undefined;
  return problem === undefined ? {} : { namespace: problem };
}

function generalProblems(form: Form, c: ClusterClass | undefined): Problems {
  const p: Problems = { ...newNamespaceProblems(form), ...servicesProblems(form) };
  const name = nameProblem(form.name) ?? nameTaken(form);
  if (name !== undefined) {
    p.name = name;
  }
  const prefix = form.nodeNamePrefix === "" ? undefined : nameProblem(form.nodeNamePrefix);
  if (prefix !== undefined) {
    p.nodeNamePrefix = prefix;
  }
  const os = chosenNodeOS(form, c);
  const missing = templateMissing(form, c);
  if (!c) {
    p.class = "Choose a distribution";
  } else if (os !== undefined && !choosable(os)) {
    p.nodeOS = `${os.title} is not released yet`;
  } else if (filled(missing)) {
    p[os === undefined ? "class" : "nodeOS"] = sentence(missing);
  } else {
    if (variable(c, "talosVersion") !== undefined && !talosRelease.test(form.talosVersion)) {
      p.talosVersion = "Choose a Talos release with a VM template";
    }
    if (!new RegExp(c.versionFormat.pattern, "u").test(form.version)) {
      p.version = `Enter a version like ${versionExamples[c.distribution] ?? "v1.36.5"}`;
    }
  }
  if (!whole(form.workerReplicas, 0, maxWorkers)) {
    p.workerReplicas = `A whole number from 0 to ${maxWorkers}`;
  }
  if (autoscales(form, c)) {
    const least = Number.isNaN(form.workerReplicas) ? 0 : Math.max(form.workerReplicas, 1);
    if (!whole(form.workerMax, least, maxWorkers)) {
      p.workerMax = `A whole number from ${least} to ${maxWorkers}`;
    }
  }
  return p;
}

export const autoscales = (form: Form, c: ClusterClass | undefined): boolean =>
  form.workerAutoscale && variable(c, "autoscaler") !== undefined;

export function addonsProblem(form: Form, c: ClusterClass | undefined): string | undefined {
  const agent =
    form.rancherInstall || !form.rancherRegister
      ? 0
      : (quantity(classFigures(c, "kubehenge.dev/addon-memory")["rancherAgent"]) ?? 0);
  return autoscales(form, c) && form.workerReplicas === 0 && addonMemory(form, c).mib - agent > 0
    ? "The add-ons need a worker. On General, set the fewest workers to 1 or more."
    : undefined;
}

function familyNetworks(form: Form): {
  family: Family;
  key: "addresses" | "addresses6";
  entries: string[];
  gateway: string;
  prefix: number;
}[] {
  return familiesOf(form.families).map((family) =>
    family === "IPv4"
      ? { family, key: "addresses", entries: list(form.addresses), gateway: form.gateway, prefix: form.prefix }
      : { family, key: "addresses6", entries: list(form.addresses6), gateway: form.gateway6, prefix: form.prefix6 },
  );
}

function addressProblems(form: Form, routed: boolean): Problems {
  const p: Problems = {};
  const needed = nodesNeeded(form);
  const networks = familyNetworks(form);
  for (const n of networks) {
    const { count, bad } = addressCount(n.entries, n.gateway, n.prefix);
    const other = n.entries.find((e) => {
      const f = familyOf(e.split(/[/-]/u)[0] ?? "");
      return f !== undefined && f !== n.family;
    });
    if (n.entries.length === 0) {
      p[n.key] = "Enter at least one address, range or network";
    } else if (other !== undefined) {
      p[n.key] = `${other} is an ${n.family === "IPv4" ? "IPv6" : "IPv4"} address. Enter ${n.family} addresses here`;
    } else if (bad !== undefined) {
      p[n.key] = offNetworkText(bad);
    } else if (count < needed) {
      p[n.key] = `Enter at least ${needed} addresses, one per node plus one spare`;
    }
  }
  const [primary] = networks;
  const endpointFamily = familyOf(form.endpoint);
  if (primary === undefined || endpointFamily === undefined) {
    p.endpoint = `Enter an ${primary?.family ?? "IPv4"} address`;
  } else if (endpointFamily !== primary.family) {
    p.endpoint = `Use an ${primary.family} address, the primary family`;
  } else if (
    inList(
      form.endpoint,
      networks.flatMap((n) => n.entries),
    )
  ) {
    p.endpoint = "Use an address outside the node addresses";
  } else if (!routed && addressCount([form.endpoint], primary.gateway, primary.prefix).bad !== undefined) {
    p.endpoint = "Use an address on the gateway's network";
  }
  return p;
}

function dnsProblem(form: Form): string | undefined {
  const servers = list(form.dnsServers);
  const families = familiesOf(form.families);
  if (servers.length === 0) {
    return "Enter at least one DNS server";
  }
  const got = servers.map((d) => familyOf(d));
  const only = families.length === 1 ? (families[0] ?? "IP") : "IP";
  if (got.some((f) => f === undefined || !families.includes(f))) {
    return `DNS servers must be ${only} addresses`;
  }
  const lacking = families.find((f) => !got.includes(f));
  return lacking === undefined ? undefined : `Add an ${lacking} DNS server too`;
}

function rangesProblem(form: Form, v: string): string | undefined {
  const ranges = list(v);
  for (const r of ranges) {
    const problem = rangeProblem(r);
    if (problem !== undefined) {
      return problem;
    }
  }
  const got = ranges.map((r) => parseCidr(r)?.address.family);
  const want = familiesOf(form.families);
  return ranges.length === 0 || got.join(",") === want.join(",")
    ? undefined
    : `Enter one range per family, in order: ${want.join(", ")}`;
}

function interfaceProblems(form: Form): Problems {
  const p: Problems = {};
  if (form.vlan && !isVLAN(form.vlan)) {
    p.vlan = "A whole number from 1 to 4094";
  }
  if (form.mtu && !isMTU(form.mtu)) {
    p.mtu = `A whole number from ${minMTU} to ${maxMTU}`;
  }
  if (form.queues && !isQueues(form.queues)) {
    p.queues = `A whole number from 1 to ${maxQueues}`;
  }
  const groups = form.firewall ? securityGroupsProblem(form.securityGroups) : undefined;
  if (groups !== undefined) {
    p.securityGroups = groups;
  }
  const ports = firewallPortsProblem(firewallFieldsOf(form));
  if (ports !== undefined) {
    p.firewallPorts = ports;
  }
  return p;
}

function balancerProblems(form: Form, c: ClusterClass | undefined): Problems {
  const lb = loadBalancerProblems(formLoadBalancerValue(form), c?.distribution, {
    families: form.families,
    gateway: form.gateway,
    prefix: form.prefix,
    gateway6: form.gateway6,
    prefix6: form.prefix6,
    addresses: [
      ...(hasFamily(form.families, "IPv4") ? list(form.addresses) : []),
      ...(hasFamily(form.families, "IPv6") ? list(form.addresses6) : []),
    ],
    endpoint: form.endpoint,
  });
  const p: Problems = {};
  if (lb.addresses !== undefined) {
    p.loadBalancerAddresses = lb.addresses;
  }
  if (lb.asn !== undefined) {
    p.loadBalancerAsn = lb.asn;
  }
  if (lb.peers !== undefined) {
    p.loadBalancerPeers = lb.peers;
  }
  if (lb.routerID !== undefined) {
    p.loadBalancerRouterID = lb.routerID;
  }
  if (form.loadBalancerAuthenticated && /[\s:,]/u.test(form.loadBalancerPassword)) {
    p.loadBalancerPassword = "No spaces, colons or commas";
  }
  return p;
}

export const withSiteZone = (f: Form, zone: string): Form => ({
  ...f,
  siteZone: zone,
  etcdFields: f.etcdFields.timeZone === f.siteZone ? { ...f.etcdFields, timeZone: zone } : f.etcdFields,
  backupFields: f.backupFields.timeZone === f.siteZone ? { ...f.backupFields, timeZone: zone } : f.backupFields,
});

export function setLoadBalancer(
  set: <K extends keyof Form>(k: K, v: Form[K]) => void,
  patch: Partial<LoadBalancerValue>,
  picked: boolean,
): void {
  if (patch.implementation !== undefined) {
    set("loadBalancer", patch.implementation);
    set("loadBalancerPicked", true);
  }
  if (patch.addresses !== undefined) {
    set("loadBalancerAddresses", patch.addresses);
    if (!picked && patch.implementation === undefined) {
      set("loadBalancer", recommendedImplementation(patch.addresses));
    }
  }
  if (patch.mode !== undefined) {
    set("loadBalancerMode", patch.mode);
  }
  if (patch.asn !== undefined) {
    set("loadBalancerAsn", patch.asn);
  }
  if (patch.peers !== undefined) {
    set("loadBalancerPeers", patch.peers);
  }
  if (patch.routerID !== undefined) {
    set("loadBalancerRouterID", patch.routerID);
  }
  if (patch.authenticated !== undefined) {
    set("loadBalancerAuthenticated", patch.authenticated);
  }
}

function cniProblem(form: Form, c: ClusterClass | undefined): string | undefined {
  if (chosenNodeOS(form, c)?.fips === true && form.cni !== "" && form.cni !== fipsCNI) {
    return "FIPS mode needs Canal";
  }
  if (form.cni === "cilium" && form.name.length > maxCiliumName) {
    return `Cilium needs a cluster name of ${maxCiliumName} characters or fewer`;
  }
  return undefined;
}

function networkProblems(form: Form, c: ClusterClass | undefined): Problems {
  const p: Problems = {};
  if (!form.bridge) {
    p.bridge = "Choose a bridge";
  }
  Object.assign(p, interfaceProblems(form));
  for (const family of familiesOf(form.families)) {
    const [prefixKey, gatewayKey] =
      family === "IPv4" ? (["prefix", "gateway"] as const) : (["prefix6", "gateway6"] as const);
    if (!whole(form[prefixKey], 1, bitsOf(family))) {
      p[prefixKey] = `A whole number from 1 to ${bitsOf(family)}`;
    }
    if (familyOf(form[gatewayKey]) !== family) {
      p[gatewayKey] = `Enter an ${family} address`;
    }
  }
  const lbValue = formLoadBalancerValue(form);
  Object.assign(
    p,
    addressProblems(form, lbValue.mode === "bgp" && bgpOffered(c?.distribution, lbValue.implementation)),
  );
  const dns = dnsProblem(form);
  if (dns !== undefined) {
    p.dnsServers = dns;
  }
  const domains = searchDomainsProblem(list(form.searchDomains));
  if (domains !== undefined) {
    p.searchDomains = domains;
  }
  const ntpProblem = timeServersProblem(list(form.ntpServers));
  if (ntpProblem !== undefined) {
    p.ntpServers = ntpProblem;
  }
  Object.assign(p, nodeSiteProblems(form, c), balancerProblems(form, c));
  for (const [key, v] of [
    ["pods", form.pods],
    ["services", form.services],
  ] as const) {
    const problem = v ? rangesProblem(form, v) : undefined;
    if (problem !== undefined) {
      p[key] = problem;
    }
  }
  if (c?.variables.find((v) => v.name === "cni")?.required === true && !form.cni) {
    p.cni = "Choose a pod network";
  } else {
    const cni = cniProblem(form, c);
    if (cni !== undefined) {
      p.cni = cni;
    }
  }
  return p;
}

function machineProblem(
  form: Form,
  c: ClusterClass | undefined,
  key: "controlPlaneMachine" | "workerMachine",
): string | undefined {
  const m = form[key];
  const min = machineLeast(form, c, key);
  const plain = plainLeast(form, c, key);
  const why = (raised: boolean): string => {
    if (raised) {
      return " for the add-ons chosen";
    }
    return key === "controlPlaneMachine" && mostWorkers(form) === 0 ? " without workers" : "";
  };
  if (!whole(m.cores, min.cores)) {
    return `A whole number of cores, at least ${min.cores}${why(min.cores > plain.cores)}`;
  }
  if (m.cores > maxMachine.cores) {
    return `At most ${maxMachine.cores} cores`;
  }
  if (
    form.rancherInstall &&
    m.cores < rancherMinimumCores &&
    (key === "controlPlaneMachine" || form.workerReplicas > 0)
  ) {
    return `Rancher needs at least ${rancherMinimumCores} cores on every node`;
  }
  if (!whole(m.memoryMiB, min.memoryMiB) || m.memoryMiB % memoryStepMiB !== 0) {
    return `At least ${gibText(min.memoryMiB)} of memory${why(min.memoryMiB > plain.memoryMiB)}`;
  }
  if (m.memoryMiB > maxMachine.memoryMiB) {
    return `At most ${gibText(maxMachine.memoryMiB)} of memory`;
  }
  if (!whole(m.diskGiB, min.diskGiB)) {
    return `A whole number of GiB of disk, at least ${min.diskGiB}`;
  }
  return m.diskGiB > maxMachine.diskGiB ? `At most ${maxMachine.diskGiB} GiB of disk` : undefined;
}

function timeoutFieldProblems(form: Form): Problems {
  const wrong = [form.controlPlaneTimeouts, form.workerTimeouts].some(
    (t) => Object.keys(timeoutProblems(t)).length > 0,
  );
  return wrong ? { timeouts: "Check the node timeouts" } : {};
}

function machineProblems(form: Form, c: ClusterClass | undefined): Problems {
  const p: Problems = {};
  if (!form.storage) {
    p.storage = "Choose a storage";
  }
  const classes = storageClassProblem(form.storageClasses);
  if (classes !== undefined) {
    p.storageClasses = classes;
  }
  const placement = variable(c, "allowedNodes") ? placeProblem(form.place) : undefined;
  if (placement !== undefined) {
    p.placement = placement;
  }
  if (variable(c, "etcd") !== undefined && !whole(form.etcdQuotaGiB, minEtcdQuotaGiB, maxEtcdQuotaGiB)) {
    p.etcdQuotaGiB = `A whole number from ${minEtcdQuotaGiB} to ${maxEtcdQuotaGiB}`;
  }
  const grace = variable(c, graceVariable) ? graceProblem(form.hostOutageGrace) : undefined;
  if (grace !== undefined) {
    p.hostOutageGrace = grace;
  }
  Object.assign(p, vmIDProblems(form, c), timeoutFieldProblems(form));
  for (const key of ["controlPlaneMachine", "workerMachine"] as const) {
    const problem = machineProblem(form, c, key);
    if (problem !== undefined) {
      p[key] = problem;
    }
  }
  const nodes = variable(c, "workerNodes") && mostWorkers(form) > 0 ? nodeSettingsProblem(form.workerNodes) : undefined;
  if (nodes !== undefined) {
    p.workerNodes = nodes;
  }
  const customised = variable(c, "nodeCustomisation")
    ? nodeCustomisationProblem(form.nodeCustomisation, c?.distribution === "talos")
    : undefined;
  if (customised !== undefined) {
    p.nodeCustomisation = customised;
  }
  return p;
}

export function addonRoomProblem(form: Form, c: ClusterClass | undefined): string | undefined {
  for (const key of ["controlPlaneMachine", "workerMachine"] as const) {
    const least = machineLeast(form, c, key);
    const plain = plainLeast(form, c, key);
    const raised = least.memoryMiB > plain.memoryMiB || least.cores > plain.cores;
    const problem = raised ? machineProblem(form, c, key) : undefined;
    if (problem !== undefined) {
      return `${key === "workerMachine" ? "Workers" : "Control plane"}: ${problem}`;
    }
  }
  return undefined;
}

export function cniMemoryWarning(form: Form, c: ClusterClass | undefined): string | undefined {
  const cni = quantity(classFigures(c, "kubehenge.dev/cni-memory")[form.cni]) ?? 0;
  const { mib } = addonMemory(form, c);
  if (cni === 0 || mib === 0 || form.workerReplicas <= 0) {
    return undefined;
  }
  const own =
    quantity(classFigures(c, "kubehenge.dev/node-memory")["worker"]) ?? plainLeast(form, c, "workerMachine").memoryMiB;
  const room = form.workerReplicas * Math.max(form.workerMachine.memoryMiB - own, 0);
  const short = Math.min(mib + cni - room, mib);
  return short > 0 ? `${cniName(form.cni)}'s pods leave the add-ons ${short} MiB short on the workers` : undefined;
}

function addOnProblems(form: Form, c: ClusterClass | undefined): Problems {
  const p: Problems = {};
  if (form.rancherInstall) {
    const rancher = form.rancherHostname ? hostnameProblem(form.rancherHostname) : "Enter a host name";
    if (rancher !== undefined) {
      p.rancherHostname = rancher;
    }
  }
  for (const [on, key, name] of [
    [form.headlamp, "headlampHostname", form.headlampHostname],
    [form.monitoring, "grafanaHostname", form.grafanaHostname],
  ] as const) {
    const found = on ? hostnameProblem(name) : undefined;
    if (found !== undefined) {
      p[key] = found;
    }
  }
  const logs = logsChosen(form) ? logsProblem(form.logs) : undefined;
  if (logs !== undefined) {
    p.logs = logs;
  }
  const addons = addonsProblem(form, c) ?? addonRoomProblem(form, c);
  if (addons !== undefined) {
    p.addons = addons;
  }
  const certificates = variable(c, "certificates") ? Object.values(certificatesProblems(form.certificates)) : [];
  if (certificates.length > 0) {
    p.certificates = certificates.join(" ");
  }
  if (variable(c, "gitops") !== undefined) {
    const g = gitOpsProblems(form.gitops);
    for (const field of gitOpsFields) {
      const problem = g[field];
      if (problem !== undefined) {
        p[`gitops.${field}`] = problem;
      }
    }
  }
  return {
    ...p,
    ...backupsProblems(form, c),
    ...etcdSnapshotsProblems(form, c),
    ...accessKeyProblems(form, c),
  };
}

function policyProblems(form: Form, c: ClusterClass | undefined): Problems {
  const labels = variable(c, "namespaceLabels") ? parseLabels(form.namespaceLabels).problem : undefined;
  return { ...egressFormProblems(form, c), ...(labels === undefined ? {} : { namespaceLabels: labels }) };
}

function egressFormProblems(form: Form, c: ClusterClass | undefined): Problems {
  const p: Problems = {};
  if (variable(c, "egressProxy") === undefined) {
    return p;
  }
  const e = egressProblems(form.egress);
  for (const field of egressFields) {
    const problem = e[field];
    if (problem !== undefined) {
      p[`egress.${field}`] = problem;
    }
  }
  return p;
}

export const formReleaseMirror = (form: Form): ReleaseMirror => ({
  url: form.releaseMirror,
  caBundle: form.releaseMirrorCA,
});

function nodeSiteProblems(form: Form, c: ClusterClass | undefined): Problems {
  const p: Problems = {};
  const mirrors = variable(c, "registryMirrors") === undefined ? undefined : mirrorsProblem(form.registryMirrors);
  if (mirrors !== undefined) {
    p.registryMirrors = mirrors;
  }
  const trusted = variable(c, "trustedCAs") === undefined ? undefined : certificateProblem(form.trustedCAs);
  if (trusted !== undefined) {
    p.trustedCAs = trusted;
  }
  if (variable(c, "releaseMirror") !== undefined) {
    const release = releaseMirrorProblems(formReleaseMirror(form));
    if (release.url !== undefined) {
      p.releaseMirror = release.url;
    }
    if (release.caBundle !== undefined) {
      p.releaseMirrorCA = release.caBundle;
    }
  }
  return p;
}

function backupsProblems(form: Form, c: ClusterClass | undefined): Problems {
  const p: Problems = {};
  if (!backupsChosen(form, c)) {
    return p;
  }
  const b = backupProblems(form.backupFields, classTargets(c));
  for (const [key, found] of [
    ["backupTarget", b.target],
    ["backupSchedule", b.schedule],
    ["backupTimeZone", b.timeZone],
    ["backupRetention", b.retention],
  ] as const) {
    if (found !== undefined) {
      p[key] = found;
    }
  }
  return p;
}

function etcdSnapshotsProblems(form: Form, c: ClusterClass | undefined): Problems {
  const p: Problems = {};
  if (!etcdChosen(form, c)) {
    return p;
  }
  const e = etcdProblems(form.etcdFields, outsideTargets(classTargets(c)), {
    ...(backupsChosen(form, c) && { backups: form.backupFields.target }),
  });
  for (const [key, found] of [
    ["etcdTarget", e.target],
    ["etcdSchedule", e.schedule],
    ["etcdKeep", e.keep],
  ] as const) {
    if (found !== undefined) {
      p[key] = found;
    }
  }
  return p;
}

function accessKeyProblems(form: Form, c: ClusterClass | undefined): Problems {
  const wanted = keyRequired(form, c) || (keyNeeded(form, c) && keyTyped(form));
  if (wanted && form.storeBackupKey && !backupKeys.every((k) => filled(form.backupKey[k.key]))) {
    return { backupKey: "Enter both parts of the access key" };
  }
  return {};
}

export function fieldProblems(step: Step, form: Form, c: ClusterClass | undefined): Problems {
  switch (step) {
    case "General": {
      return generalProblems(form, c);
    }
    case "Network": {
      return networkProblems(form, c);
    }
    case "Machines": {
      return machineProblems(form, c);
    }
    case "Add-ons": {
      return addOnProblems(form, c);
    }
    case "Policies": {
      const o = oidcProblems(form.oidc);
      return { ...policyProblems(form, c), ...(o.length > 0 && { oidc: o.join(" ") }) };
    }
    case "Confirm": {
      break;
    }
  }
  return {};
}

export function problems(step: Step, form: Form, c: ClusterClass | undefined): string[] {
  return Object.values(fieldProblems(step, form, c));
}

const minorOf = (v: string): number => Number(/^v1\.(?<minor>\d+)\./u.exec(v)?.groups?.["minor"] ?? 0);

export function versionLabel(v: string, stable: string | undefined): string {
  if (!filled(stable)) {
    return v;
  }
  if (v === stable) {
    return `${v} (stable)`;
  }
  return minorOf(v) > minorOf(stable) ? `${v} (newer than stable)` : v;
}

export function offeredBridges(byNode: Record<string, Bridge[]>, allowed: string[] | undefined): Bridge[] {
  const seen = new Map<string, Bridge>();
  for (const b of Object.values(byNode).flat()) {
    const known = seen.get(b.bridge);
    if (!known || (!known.usable && b.usable)) {
      seen.set(b.bridge, b);
    }
  }
  if (!allowed) {
    return [...seen.values()];
  }
  return allowed.map((name) => seen.get(name) ?? { bridge: name, node: "", vlanAware: false, usable: true });
}

const listed = (c: ClusterClass, annotation: string): string[] =>
  (c.annotations?.[annotation] ?? "")
    .split(",")
    .map((s) => s.trim())
    .filter((s) => s !== "");

export const snapshotStoragesAnnotation = "kubehenge.dev/snapshot-storages";

export interface SnapshotsOffer {
  offered: boolean;
  problem: string | undefined;
}

export function snapshotsOffer(cls: ClusterClass | undefined, storage: string | undefined): SnapshotsOffer {
  const offered = cls?.variables.some((v) => v.name === "csi") === true;
  if (!cls || !offered) {
    return { offered, problem: undefined };
  }
  if (storage === undefined || storage === "") {
    return { offered, problem: "Choose a storage first" };
  }
  if (!listed(cls, snapshotStoragesAnnotation).includes(storage)) {
    return {
      offered,
      problem: `Unavailable on ${storage}. Snapshots need ZFS, LVM, LVM-thin, directory or btrfs storage.`,
    };
  }
  return { offered, problem: undefined };
}

export function snapshotsProblems(step: Step, form: Form, offer: SnapshotsOffer): Problems {
  if (step !== "Machines" || !offer.offered || !form.volumeSnapshots || offer.problem === undefined) {
    return {};
  }
  return { volumeSnapshots: offer.problem };
}

export function bridgeMtuProblems(step: Step, form: Form, bridges: Bridge[]): Problems {
  if (step !== "Network" || !form.mtu || !isMTU(form.mtu)) {
    return {};
  }
  const mtu = bridges.find((b) => b.bridge === form.bridge)?.mtu;
  if (mtu === undefined || Number(form.mtu) <= mtu) {
    return {};
  }
  return { mtu: `The bridge has MTU ${mtu}. Use ${mtu} or less` };
}

export function gatewayProblems(step: Step, form: Form, net: BridgeNetwork | undefined): Problems {
  const cidr = net?.cidr === undefined ? undefined : parseCidr(net.cidr);
  const gateway = parseAddress(form.gateway);
  if (step !== "Network" || cidr === undefined || gateway === undefined || gateway.family !== cidr.address.family) {
    return {};
  }
  if (sameNetwork(gateway, cidr.address, cidr.bits)) {
    return {};
  }
  return { gateway: `Not in the bridge's network ${networkOf(net?.cidr ?? "") ?? ""}` };
}

export function bridgeNodeProblems(
  step: Step,
  form: Form,
  nodes: { bridgesByNode: Record<string, Bridge[]>; online: string[] },
): Problems {
  if (step !== "Network" || !form.bridge) {
    return {};
  }
  const on = (node: string): boolean | undefined => {
    const known = nodes.bridgesByNode[node];
    return known === undefined || known.length === 0 ? undefined : known.some((b) => b.bridge === form.bridge);
  };
  const allowed = allowedNodes(form.place) ?? nodes.online;
  const holders = Object.keys(nodes.bridgesByNode).filter((node) => on(node) === true);
  if (holders.length === 0 || allowed.length === 0 || allowed.some((node) => on(node) !== false)) {
    return {};
  }
  const [only, ...rest] = holders.toReversed();
  const named = rest.length === 0 ? holders.join("") : `${rest.toReversed().join(", ")} and ${only}`;
  const allow = rest.length === 0 ? `Allow ${named}` : "Allow one of them";
  return { bridge: `${form.bridge} is only on ${named}. ${allow} or choose another bridge.` };
}

export function memoryNodeWarning(form: Form, nodes: PveNode[]): string | undefined {
  const chosen = allowedNodes(form.place);
  const candidates = nodes.filter((n) => n.online && (chosen === undefined || chosen.includes(n.node)));
  const need = Math.max(form.controlPlaneMachine.memoryMiB, form.workerReplicas > 0 ? form.workerMachine.memoryMiB : 0);
  const [best] = candidates.toSorted((a, b) => freeMiB(b) - freeMiB(a));
  if (best === undefined || freeMiB(best) >= need) {
    return undefined;
  }
  if (candidates.every((n) => n.maxMemory !== undefined && n.maxMemory / bytesPerMiB < need)) {
    return undefined;
  }
  const needGiB = Math.ceil(need / mibPerGiB);
  return `No node has ${needGiB} GiB free, the most is ${Math.floor(freeMiB(best) / mibPerGiB)} GiB on ${best.node}. The cluster waits for room.`;
}

function thick(s: Storage | undefined): boolean {
  if (s === undefined) {
    return false;
  }
  const kind = s.type ?? "";
  if (kind === "lvm") {
    return true;
  }
  if (kind === "zfspool" || kind === "zfs") {
    return s.sparse === false;
  }
  if (kind === "" || kind === "lvmthin" || kind === "rbd") {
    return false;
  }
  return s.preallocation === "falloc" || s.preallocation === "full";
}

export function capacityProblems(
  step: Step,
  form: Form,
  { nodes, storages }: { nodes: PveNode[]; storages: Storage[] },
): Problems {
  if (step !== "Machines") {
    return {};
  }
  const p: Problems = {};
  const allowed = allowedNodes(form.place);
  const usable = nodes.filter((n) => n.online && (allowed === undefined || allowed.includes(n.node)));
  const biggest = usable.every((n) => n.maxMemory !== undefined)
    ? Math.max(0, ...usable.map((n) => (n.maxMemory ?? 0) / bytesPerMiB))
    : Infinity;
  const workers = mostWorkers(form) > 0;
  for (const [key, m, used] of [
    ["controlPlaneMachine", form.controlPlaneMachine, true],
    ["workerMachine", form.workerMachine, workers],
  ] as const) {
    if (used && usable.length > 0 && m.memoryMiB > biggest) {
      p[key] = `No node has ${size(m.memoryMiB)} of memory. Lower the machine's memory.`;
    }
  }
  const room = createRoom(form, nodes, storages);
  if (
    room.freeDisk !== undefined &&
    room.startDisk > room.freeDisk &&
    thick(storages.find((s) => s.storage === form.storage))
  ) {
    p[workers ? "workerMachine" : "controlPlaneMachine"] ??=
      `The disks need ${bytes(room.startDisk)}, ${bytes(room.freeDisk)} free. Lower a disk size or the node count.`;
  }
  return p;
}

function freeMiB(n: PveNode): number {
  return n.maxMemory === undefined || n.memory === undefined ? Infinity : (n.maxMemory - n.memory) / bytesPerMiB;
}

export function offeredStorages(storages: Storage[], allowed: string[] | undefined): Storage[] {
  const seen = new Map<string, Storage>();
  for (const s of storages) {
    if (s.usable && !seen.has(s.storage)) {
      seen.set(s.storage, s);
    }
  }
  return [...seen.values()].filter((s) => !allowed || allowed.includes(s.storage));
}

export const classBridges = (c: ClusterClass | undefined): string[] | undefined =>
  texts(variable(c, "network")?.properties?.["bridge"]?.enum);
export const classStorages = (c: ClusterClass | undefined): string[] | undefined => texts(variable(c, "storage")?.enum);
