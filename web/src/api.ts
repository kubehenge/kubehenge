import { keptUser } from "./kept-state";
import { clearPollCaches, keepCache } from "./poll-cache";
import type {
  ACMERequest,
  Activity,
  ApiTokens,
  CreatedApiToken,
  BackupRun,
  BootLog,
  Bridge,
  ChangeRequest,
  Cluster,
  ClusterBackups,
  ClusterClass,
  ClusterProposal,
  ClusterHealth,
  ClusterRef,
  RemovedCluster,
  ClusterEtcdSnapshots,
  CreateCheck,
  ControlPlaneRecovery,
  CreateRequest,
  EtcdRestorePlan,
  FleetHealth,
  HealthEvent,
  InterfaceCertificate,
  InterfaceCertificateReplaced,
  FreeAddresses,
  DatacenterFirewall,
  LocationCertificate,
  LocationChoice,
  LocationForm,
  LocationRequest,
  Locations,
  LocationStarted,
  HARules,
  Job,
  ManagementAutomatic,
  ManagementHealth,
  ManagementBackupRequest,
  ManagementBackups,
  ManagementSettings,
  TargetKeyChanges,
  ManagementSnapshots,
  NodeDNS,
  NotificationSent,
  PodLogs,
  PodSecurityCheck,
  RebootReadiness,
  Plan,
  UpgradeChecks,
  PveNode,
  Realm,
  RestoreRequest,
  RestoreResults,
  VeleroLog,
  RestoreRun,
  RunInfo,
  Session,
  SetupFindings,
  SetupStatus,
  SiteCARoll,
  Storage,
  StoredCredential,
  DeployKeyState,
  ReleasePin,
  ReleasePins,
  TalosReleases,
  TemplateBuildRequest,
  TemplateBuilds,
  TemplateRefresh,
  TemplateRequest,
  Templates,
  ProblemOutcome,
  ProblemRequest,
  UpgradeState,
  Upgrades,
  Versions,
} from "./types";
import { tracked } from "./writes";

export class ApiError extends Error {
  readonly status: number;
  readonly requestId: string;
  readonly code: string;
  readonly names: string[];

  constructor(status: number, message: string, detail: { requestId?: string; code?: string; names?: string[] } = {}) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.requestId = detail.requestId ?? "";
    this.code = detail.code ?? "";
    this.names = detail.names ?? [];
  }
}

export const referenceMark = "\nReference: ";

export const httpUnauthorised = 401;
const httpForbidden = 403;

let csrf = "";
let sessionUser = "";

const csrfRefused = "missing or wrong CSRF token";
const sessionChanged = "The session changed in another tab. Try again.";

let onSignedOut: (() => void) | undefined;

export function setSignedOutHandler(handler: () => void): void {
  onSignedOut = handler;
}

let onUpgrading: ((to: string | undefined, from: string | undefined) => void) | undefined;

export function setUpgradingHandler(handler: (to: string | undefined, from: string | undefined) => void): void {
  onUpgrading = handler;
}

async function lostSession(method: string, path: string): Promise<void> {
  const signIn = path.startsWith("/api/session");
  const upgrading = (method === "GET" || !signIn) && (await upgradeUnderway());
  if (!upgrading && !signIn) {
    onSignedOut?.();
  }
}

async function upgradeUnderway(): Promise<boolean> {
  try {
    const s = await request<UpgradeState>("GET", "/api/upgrade");
    if (s.state === "updating") {
      onUpgrading?.(s.to, s.version);
    }
    return s.state === "updating";
  } catch {
    return false;
  }
}

let release = "";
let onUpgraded: ((version: string) => void) | undefined;

export function setUpgradedHandler(handler: (version: string) => void): void {
  onUpgraded = handler;
}

function noteRelease(res: Response): void {
  const v = res.headers.get("X-Kubehenge-Version");
  if (v === null || v === "") {
    return;
  }
  if (!release) {
    release = v;
  } else if (v !== release) {
    onUpgraded?.(v);
  }
}

let demo = false;

export function isDemo(): boolean {
  return demo;
}

function noteDemo(res: Response): void {
  if (res.headers.get("X-Kubehenge-Demo") === "1") {
    demo = true;
  }
}

export const noAnswer = "No answer from Kubehenge. Check the connection.";

export const noAnswerToWrite = "No answer from Kubehenge. The request may still be running, so check before you retry.";

async function fetchAnswer(path: string, init: RequestInit): Promise<Response> {
  try {
    return await fetch(path, init);
  } catch {
    throw new ApiError(0, init.method === undefined || init.method === "GET" ? noAnswer : noAnswerToWrite);
  }
}

const readDeadline = 30_000;

const waitDeadline = 60_000;

function deadline(long = readDeadline, cancel?: AbortSignal): { signal: AbortSignal; clear: () => void } {
  const ctl = new AbortController();
  cancel?.addEventListener("abort", () => ctl.abort(), { once: true });
  const t = setTimeout(() => ctl.abort(), long);
  return { signal: ctl.signal, clear: () => clearTimeout(t) };
}

const firstReads = ["/api/session", "/api/setup", "/api/clusters", "/api/fleet/health", "/api/runs"];

const primedFor = 10_000;

const primed = keepCache(new Map<string, { at: number; answer: Promise<Response> }>());

export function primeFirstReads(): void {
  const at = Date.now();
  for (const path of firstReads) {
    const answer = fetchAnswer(path, { method: "GET", credentials: "same-origin", signal: deadline().signal });
    void unheard(answer);
    primed.set(path, { at, answer });
  }
}

async function unheard(answer: Promise<unknown>): Promise<void> {
  try {
    await answer;
  } catch {}
}

function takePrimed(path: string): Promise<Response> | undefined {
  const p = primed.get(path);
  primed.delete(path);
  return p && Date.now() - p.at < primedFor ? p.answer : undefined;
}

async function errorOf(res: Response): Promise<{ message: string; requestId: string; code: string; names: string[] }> {
  const found = { message: "", requestId: res.headers.get("X-Request-Id") ?? "", code: "", names: [] as string[] };
  try {
    const data: unknown = await res.json();
    if (typeof data === "object" && data !== null && "error" in data && typeof data.error === "string") {
      found.message = data.error;
      if ("requestId" in data && typeof data.requestId === "string" && data.requestId !== "") {
        found.requestId = data.requestId;
      }
      if ("code" in data && typeof data.code === "string") {
        found.code = data.code;
      }
      if ("names" in data && Array.isArray(data.names)) {
        found.names = data.names.filter((n): n is string => typeof n === "string");
      }
    }
  } catch {}
  return found;
}

export const httpPreconditionFailed = 412;

export type ClusterShown = Pick<Cluster, "namespace" | "name" | "generation">;

interface Sent {
  body?: unknown;
  form?: FormData;
  headers?: Record<string, string>;
  signal?: AbortSignal;
}

async function send(method: string, path: string, sent: Sent = {}): Promise<Response> {
  return method === "GET" ? sendOnce(method, path, sent) : tracked(async () => sendOnce(method, path, sent));
}

async function sendOnce(
  method: string,
  path: string,
  { body, form, headers: extra = {}, signal }: Sent = {},
): Promise<Response> {
  const headers: Record<string, string> = { ...extra };
  if (body !== undefined) {
    headers["Content-Type"] = "application/json";
  }
  if (method !== "GET" && csrf) {
    headers["X-Kubehenge-CSRF"] = csrf;
  }
  const init: RequestInit = { method, headers, credentials: "same-origin" };
  if (body !== undefined) {
    init.body = JSON.stringify(body);
  } else if (form !== undefined) {
    init.body = form;
  }
  if (signal !== undefined) {
    init.signal = signal;
  }
  const res = await ((method === "GET" ? takePrimed(path) : undefined) ?? fetchAnswer(path, init));
  noteRelease(res);
  noteDemo(res);
  if (!res.ok) {
    const { message, requestId, code, names } = await errorOf(res);
    if (res.status === httpUnauthorised) {
      await lostSession(method, path);
    }
    if (res.status === httpForbidden && message === csrfRefused) {
      await followSession();
      throw new ApiError(res.status, sessionChanged, { requestId });
    }
    throw new ApiError(res.status, message || res.statusText, { requestId, code, names });
  }
  return res;
}

export async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  if (method === "GET") {
    return read<T>(path);
  }
  return answerOf<T>(await send(method, path, { body }));
}

async function read<T>(path: string, cancel?: AbortSignal): Promise<T> {
  const d = deadline(path.endsWith("?wait=true") ? waitDeadline : readDeadline, cancel);
  try {
    return await answerOf<T>(await send("GET", path, { signal: d.signal }));
  } catch (err) {
    throw d.signal.aborted ? new ApiError(0, noAnswer) : err;
  } finally {
    d.clear();
  }
}

async function requestAgainst<T>(
  method: string,
  path: string,
  change: { body: ChangeRequest; generation: number },
): Promise<T> {
  return answerOf<T>(
    await send(method, path, { body: change.body, headers: { "X-Kubehenge-Generation": String(change.generation) } }),
  );
}

async function answerOf<T>(res: Response): Promise<T> {
  // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- the server's declared answer, as request says
  return (await res.json()) as T;
}

async function act(method: string, path: string, body?: unknown): Promise<void> {
  await send(method, path, { body });
}

export interface SilenceAsk {
  machine?: string;
  until?: string;
  change?: boolean;
}

const silencePath = (ns: string, name: string, machine: string | undefined): string =>
  `${clusterPath(ns, name)}${machine === undefined ? "" : `/machines/${encodeURIComponent(machine)}`}/silence`;

async function download(method: string, path: string, body?: unknown): Promise<Blob> {
  const res = await send(method, path, { body });
  return res.blob();
}

function remember(s: Session): Session {
  ({ csrf } = s);
  sessionUser = s.user;
  keptUser(s.user);
  return s;
}

async function followSession(): Promise<void> {
  const was = sessionUser;
  try {
    if (remember(await request<Session>("GET", "/api/session")).user !== was) {
      onSignedOut?.();
    }
  } catch (err) {
    if (err instanceof ApiError && err.status === httpUnauthorised) {
      onSignedOut?.();
    }
  }
}

const interfaceCertificatePath = "/api/appliance/certificate";

export const firstLocation = "local";

const atLocation = (path: string, location: string | undefined): string => {
  if (location === undefined || location === "" || location === firstLocation) {
    return path;
  }
  return `${path}${path.includes("?") ? "&" : "?"}location=${encodeURIComponent(location)}`;
};

const locationPath = (id: string): string => `/api/locations/${encodeURIComponent(id)}`;

const clusterPath = (ns: string, name: string): string =>
  `/api/clusters/${encodeURIComponent(ns)}/${encodeURIComponent(name)}`;

export const etcdSnapshotURL = (ns: string, name: string, snapshot: string): string =>
  `${clusterPath(ns, name)}/etcd-snapshots/${encodeURIComponent(snapshot)}`;

export type CredentialOwner = ClusterRef | { target: string } | undefined;

const credentialPath = (purpose: string, cluster?: ClusterRef, target?: string): string => {
  if (target !== undefined) {
    return `/api/backup-targets/${encodeURIComponent(target)}/key`;
  }
  return cluster === undefined
    ? `/api/credentials/${encodeURIComponent(purpose)}`
    : `${clusterPath(cluster.namespace, cluster.name)}/credentials/${encodeURIComponent(purpose)}`;
};

export interface Api {
  realms: () => Promise<Realm[]>;
  session: () => Promise<Session>;
  signIn: (username: string, realm: string, password: string) => Promise<Session>;
  signInWithToken: (id: string, secret: string) => Promise<Session>;
  secondFactor: (kind: string, code: string) => Promise<Session>;
  signOut: () => Promise<void>;

  classes: (location?: string) => Promise<ClusterClass[]>;
  clusters: () => Promise<Cluster[]>;
  cluster: (ns: string, name: string, cancel?: AbortSignal) => Promise<Cluster>;
  create: (req: CreateRequest) => Promise<Cluster>;
  checkCreate: (req: CreateRequest) => Promise<CreateCheck>;
  proposeCluster: (req: {
    name: string;
    distribution: string;
    bridge: string;
    namespace: string;
    nodeOS?: string | undefined;
    location?: string | undefined;
  }) => Promise<ClusterProposal>;
  checkNamespace: (name: string) => Promise<unknown>;
  makeNamespace: (name: string) => Promise<unknown>;
  change: (c: ClusterShown, req: ChangeRequest) => Promise<Cluster>;
  plan: (c: ClusterShown, req: ChangeRequest) => Promise<Plan>;
  remove: (ns: string, name: string, typed: { confirm: string; deleteEtcdSnapshots: boolean }) => Promise<void>;
  backups: (ns: string, name: string) => Promise<ClusterBackups>;
  backUp: (ns: string, name: string) => Promise<BackupRun>;
  deleteBackup: (ns: string, name: string, typed: { backup: string; confirm: string }) => Promise<BackupRun>;
  backupNamespaces: (
    ns: string,
    name: string,
    backup: string,
  ) => Promise<{ present: string[]; held?: string[]; size?: number }>;
  restore: (ns: string, name: string, req: RestoreRequest) => Promise<RestoreRun>;
  restoreResults: (ns: string, name: string, restore: string) => Promise<RestoreResults>;
  backupLog: (ns: string, name: string, backup: string) => Promise<VeleroLog>;
  restoreLog: (ns: string, name: string, restore: string) => Promise<VeleroLog>;
  etcdSnapshots: (ns: string, name: string) => Promise<ClusterEtcdSnapshots>;
  podSecurityCheck: (ns: string, name: string, level?: string) => Promise<PodSecurityCheck>;
  takeEtcdSnapshot: (ns: string, name: string) => Promise<void>;
  removedClusters: (ns: string) => Promise<RemovedCluster[]>;
  deleteRemoved: (ns: string, name: string, confirm: string) => Promise<void>;
  defragmentEtcd: (ns: string, name: string) => Promise<void>;
  etcdRestorePlan: (ns: string, name: string, snapshot: string) => Promise<EtcdRestorePlan>;
  restoreEtcd: (ns: string, name: string, req: { snapshot: string; confirm: string }) => Promise<void>;
  controlPlaneRecovery: (ns: string, name: string, machine: string) => Promise<ControlPlaneRecovery>;
  recoverControlPlane: (cluster: ClusterRef, ask: { machine: string; confirm: string }) => Promise<void>;
  abandonDeletion: (cluster: ClusterRef, confirm: string) => Promise<void>;

  setupStatus: () => Promise<SetupStatus>;
  wholeRunLog: () => Promise<SetupStatus>;
  setup: (
    settings: ManagementSettings,
    passphrase: string,
    more?: { stamp?: string | undefined; targetKeys?: TargetKeyChanges | undefined },
  ) => Promise<Job>;
  setupCheck: (settings: ManagementSettings) => Promise<SetupFindings>;
  siteCARoll: (siteCA: string) => Promise<SiteCARoll>;
  timeZoneCheck: (timeZone: string) => Promise<unknown>;
  vmIDRangeSuggestion: () => Promise<{ range?: string }>;

  health: (ns: string, name: string) => Promise<ClusterHealth>;
  upgradeChecks: (ns: string, name: string, version: string) => Promise<UpgradeChecks>;
  acceptUpgrade: (ns: string, name: string, version: string) => Promise<UpgradeChecks>;
  runEvents: (ns: string, name: string, since: string) => Promise<HealthEvent[]>;
  fleetHealth: () => Promise<FleetHealth[]>;
  runs: () => Promise<RunInfo[]>;
  activity: (days: number) => Promise<Activity>;
  clusterActivity: (ns: string, name: string, days: number) => Promise<Activity>;
  podLogs: (cluster: ClusterRef, pod: { namespace: string; name: string }, container: string) => Promise<PodLogs>;
  kubeconfig: (ns: string, name: string) => Promise<Blob>;
  talosconfig: (ns: string, name: string) => Promise<Blob>;
  retryTalosUpgrade: (ns: string, name: string) => Promise<void>;
  applyAddonChanges: (ns: string, name: string) => Promise<void>;
  replaceMachine: (ns: string, name: string, machine: string) => Promise<void>;
  keepMachine: (ns: string, name: string, machine: string) => Promise<void>;
  deleteMachine: (ns: string, name: string, machine: string) => Promise<void>;
  cordonMachine: (ns: string, name: string, machine: string) => Promise<void>;
  silence: (ns: string, name: string, ask: SilenceAsk) => Promise<void>;
  unsilence: (ns: string, name: string, machine?: string) => Promise<void>;
  uncordonMachine: (ns: string, name: string, machine: string) => Promise<void>;
  forgetMachine: (ns: string, name: string, machine: string) => Promise<void>;
  rebootMachine: (ns: string, name: string, machine: string) => Promise<void>;
  supportBundle: (ns: string, name: string) => Promise<Blob>;
  managementBundle: () => Promise<Blob>;
  reportProblem: (
    scope: { namespace: string; cluster: string } | undefined,
    failure: ProblemRequest,
  ) => Promise<ProblemOutcome>;
  bootLog: (ns: string, name: string, machine: string) => Promise<BootLog>;
  askBootLog: (ns: string, name: string, machine: string) => Promise<BootLog>;
  ingressCA: (ns: string, name: string) => Promise<Blob>;
  storedCredential: (purpose: string, cluster?: ClusterRef) => Promise<StoredCredential>;
  storeCredential: (
    purpose: string,
    change: { values: Record<string, string>; resourceVersion?: string | undefined },
    owner?: CredentialOwner,
  ) => Promise<StoredCredential>;
  removeCredential: (purpose: string, cluster?: ClusterRef, target?: string) => Promise<void>;
  deployKeyState: (ns: string, name: string) => Promise<DeployKeyState>;
  rotateDeployKey: (ns: string, name: string) => Promise<DeployKeyState>;
  trustHostKey: (ns: string, name: string, fingerprints: string[]) => Promise<void>;
  apiTokens: () => Promise<ApiTokens>;
  createApiToken: (req: {
    name: string;
    comment: string;
    expireDays: number;
    privsep: boolean;
  }) => Promise<CreatedApiToken>;
  revokeApiToken: (name: string) => Promise<void>;
  notifications: () => Promise<NotificationSent[]>;
  testNotifications: () => Promise<NotificationSent[]>;
  interfaceCertificate: () => Promise<InterfaceCertificate>;
  replaceInterfaceCertificate: (files: File[], passphrase: string) => Promise<InterfaceCertificateReplaced>;
  makeInterfaceCertificateSelfSigned: () => Promise<InterfaceCertificate>;
  signInterfaceCertificateByApplianceCA: () => Promise<InterfaceCertificate>;
  resetInterfaceCertificate: () => Promise<InterfaceCertificate>;
  setInterfaceAddress: (name: string) => Promise<InterfaceCertificate>;
  setInterfaceACME: (req: ACMERequest) => Promise<InterfaceCertificate>;
  orderInterfaceACME: () => Promise<InterfaceCertificate>;
  acmeProviders: () => Promise<{ providers: string[] }>;
  credential: (name: "kubeconfig" | "talosconfig", passphrase: string) => Promise<Blob>;
  removeManagement: (passphrase: string, removeBackups: boolean) => Promise<Job>;
  takeOverManagement: (passphrase: string) => Promise<void>;
  reconnectManagement: (passphrase: string) => Promise<void>;
  cancelManagement: () => Promise<void>;
  statePassphrase: (required: boolean, passphrase: string, newPassphrase: string) => Promise<void>;
  managementHealth: () => Promise<ManagementHealth>;
  rebootReady: () => Promise<RebootReadiness>;
  managementBackups: () => Promise<ManagementBackups>;
  configureManagementBackups: (req: ManagementBackupRequest) => Promise<ManagementBackups>;
  stopManagementBackups: () => Promise<void>;
  managementSnapshots: () => Promise<ManagementSnapshots>;
  takeManagementSnapshot: () => Promise<ManagementBackups>;
  restoreManagement: (snapshot: string, passphrase: string, confirm: boolean) => Promise<Job>;
  recreateManagement: (snapshot: string, passphrase: string, nodes?: string[]) => Promise<Job>;
  recoverManagement: (passphrase: string, nodes?: string[]) => Promise<Job>;
  dismissBackupWarning: () => Promise<ManagementBackups>;
  rotateSpecKey: () => Promise<ManagementBackups>;
  snapshotKey: (passphrase: string) => Promise<Blob>;
  exportManagement: (passphrase: string, exportPassphrase: string) => Promise<Blob>;
  importManagement: (bundle: string, exportPassphrase: string) => Promise<ManagementBackups>;
  restoreSecrets: (
    ns: string,
    name: string,
    body: { spec: string; earlier: boolean; identity: string },
  ) => Promise<{ restored: string[]; skipped: string[] }>;
  clusterSpec: (ns: string, name: string) => Promise<Blob>;
  upgrades: () => Promise<Upgrades>;
  upgrade: (version: string) => Promise<void>;
  upgradeState: () => Promise<UpgradeState>;
  versions: (distribution: string, nodeOS?: string, location?: string) => Promise<Versions>;
  talosReleases: (location?: string) => Promise<TalosReleases>;
  templates: () => Promise<Templates>;
  createTemplate: (req: TemplateRequest) => Promise<Job>;
  deleteTemplate: (vmid: number) => Promise<void>;
  refreshTemplates: () => Promise<TemplateRefresh>;
  rolloutTemplate: (vmid: number) => Promise<void>;
  releasePins: () => Promise<ReleasePins>;
  checkReleasePin: (version: string) => Promise<ReleasePin>;
  addReleasePin: (pin: ReleasePin) => Promise<ReleasePin>;
  removeReleasePin: (version: string) => Promise<void>;
  templateBuilds: () => Promise<TemplateBuilds>;
  requestTemplateBuild: (req: TemplateBuildRequest) => Promise<void>;

  upgradeSettings: (settings: Upgrades["settings"]) => Promise<Upgrades["settings"]>;
  automaticManagement: (passphrase: string) => Promise<ManagementAutomatic>;
  stopAutomaticManagement: () => Promise<ManagementAutomatic>;
  replaceUpgradeToken: () => Promise<ManagementAutomatic>;

  storages: (location?: string) => Promise<Storage[]>;
  nodes: (location?: string) => Promise<PveNode[]>;
  bridges: (node: string, location?: string) => Promise<Bridge[]>;
  dns: (node: string, location?: string) => Promise<NodeDNS>;
  timeZone: (node: string) => Promise<{ timeZone: string }>;
  freeAddresses: (
    node: string,
    bridge: string,
    req: {
      vlan: number;
      nodes: number;
      check: string[];
      families?: string[];
      gateway?: string;
      prefix?: number;
      gateway6?: string;
      prefix6?: number;
      location?: string | undefined;
    },
  ) => Promise<FreeAddresses>;
  haRules: (location?: string) => Promise<HARules>;
  datacenterFirewall: (location?: string) => Promise<DatacenterFirewall>;
  locationChoices: () => Promise<LocationChoice[]>;
  locations: () => Promise<Locations>;
  locationCertificate: (url: string) => Promise<LocationCertificate>;
  locationForm: (req: LocationRequest) => Promise<LocationForm>;
  addLocation: (req: LocationRequest) => Promise<LocationStarted>;
  changeLocation: (id: string, req: LocationRequest) => Promise<LocationStarted>;
  removeLocation: (id: string, req: LocationRequest) => Promise<LocationStarted>;
  forgetLocation: (id: string, req: LocationRequest) => Promise<LocationStarted>;
  addApplianceBackupJob: () => Promise<void>;
}

export const api: Api = {
  realms: () => request("GET", "/api/realms"),
  session: async () => remember(await request("GET", "/api/session")),
  signIn: async (username, realm, password) => {
    clearPollCaches();
    return remember(await request("POST", "/api/session", { username, realm, password }));
  },
  signInWithToken: async (id, secret) => {
    clearPollCaches();
    return remember(await request("POST", "/api/session/token", { id, secret }));
  },
  secondFactor: async (kind, code) => remember(await request("POST", "/api/session/second-factor", { kind, code })),
  signOut: async () => {
    clearPollCaches();
    await act("DELETE", "/api/session");
    csrf = "";
    sessionUser = "";
  },

  classes: (location) => request("GET", atLocation("/api/classes", location)),
  clusters: () => request("GET", "/api/clusters"),
  cluster: (ns, name, cancel) => read(clusterPath(ns, name), cancel),
  create: (req) => request("POST", "/api/clusters", req),
  checkCreate: (req) => request("POST", "/api/clusters?dryRun=All", req),
  proposeCluster: (req) => request("POST", "/api/clusters/proposal", req),
  checkNamespace: (name) => request("POST", `/api/namespaces/${encodeURIComponent(name)}?dryRun=All`),
  makeNamespace: (name) => request("POST", `/api/namespaces/${encodeURIComponent(name)}`),
  change: (c, req) =>
    requestAgainst("PATCH", clusterPath(c.namespace, c.name), {
      body: req.variables?.["cis"] === false ? { ...req, confirm: c.name } : req,
      generation: c.generation,
    }),
  plan: (c, req) =>
    requestAgainst("POST", `${clusterPath(c.namespace, c.name)}/plan`, { body: req, generation: c.generation }),
  remove: (ns, name, { confirm, deleteEtcdSnapshots }) =>
    act("DELETE", clusterPath(ns, name), deleteEtcdSnapshots ? { confirm, deleteEtcdSnapshots } : { confirm }),
  backups: (ns, name) => request("GET", `${clusterPath(ns, name)}/backups`),
  backUp: (ns, name) => request("POST", `${clusterPath(ns, name)}/backups`),
  backupNamespaces: (ns, name, backup) =>
    request("GET", `${clusterPath(ns, name)}/backups/${encodeURIComponent(backup)}/namespaces`),
  deleteBackup: (ns, name, { backup, confirm }) =>
    request("DELETE", `${clusterPath(ns, name)}/backups/${encodeURIComponent(backup)}`, { confirm }),
  restore: (ns, name, req) => request("POST", `${clusterPath(ns, name)}/restores`, req),
  restoreResults: (ns, name, restore) =>
    request("GET", `${clusterPath(ns, name)}/restores/${encodeURIComponent(restore)}/results`),
  backupLog: (ns, name, backup) => request("GET", `${clusterPath(ns, name)}/backups/${encodeURIComponent(backup)}/log`),
  restoreLog: (ns, name, restore) =>
    request("GET", `${clusterPath(ns, name)}/restores/${encodeURIComponent(restore)}/log`),
  etcdSnapshots: (ns, name) => request("GET", `${clusterPath(ns, name)}/etcd-snapshots`),
  podSecurityCheck: (ns, name, level) =>
    request("GET", `${clusterPath(ns, name)}/pod-security-check${level === "baseline" ? "?level=baseline" : ""}`),
  takeEtcdSnapshot: (ns, name) => act("POST", `${clusterPath(ns, name)}/etcd-snapshots`),
  removedClusters: (ns) => request("GET", `/api/removed-etcd-snapshots/${encodeURIComponent(ns)}`),
  deleteRemoved: (ns, name, confirm) =>
    act("DELETE", `/api/removed-etcd-snapshots/${encodeURIComponent(ns)}/${encodeURIComponent(name)}`, { confirm }),
  defragmentEtcd: (ns, name) => act("POST", `${clusterPath(ns, name)}/etcd-defrag`),
  etcdRestorePlan: (ns, name, snapshot) => request("GET", `${etcdSnapshotURL(ns, name, snapshot)}/restore-plan`),
  restoreEtcd: (ns, name, req) => act("POST", `${clusterPath(ns, name)}/etcd-restores`, req),
  controlPlaneRecovery: (ns, name, machine) =>
    request("GET", `${clusterPath(ns, name)}/control-plane-recovery?machine=${encodeURIComponent(machine)}`),
  recoverControlPlane: (cluster, ask) =>
    act("POST", `${clusterPath(cluster.namespace, cluster.name)}/control-plane-recovery`, ask),
  abandonDeletion: (cluster, confirm) =>
    act("POST", `${clusterPath(cluster.namespace, cluster.name)}/abandon-deletion`, { confirm }),

  setupStatus: () => request("GET", "/api/setup"),
  wholeRunLog: () => request("GET", "/api/setup?log=all"),
  setup: async (settings, passphrase, { stamp, targetKeys } = {}) =>
    answerOf(
      await send("POST", "/api/setup", {
        body: { settings, passphrase, targetKeys },
        headers: stamp === undefined ? {} : { "X-Kubehenge-Settings": stamp },
      }),
    ),
  setupCheck: (settings) => request("POST", "/api/setup/check", { settings }),
  siteCARoll: (siteCA) => request("POST", "/api/setup/site-ca-roll", { siteCA }),
  timeZoneCheck: (timeZone) => request("POST", "/api/setup/time-zone", { timeZone }),
  vmIDRangeSuggestion: () => request("GET", "/api/setup/vm-id-range"),

  health: (ns, name) => request("GET", `${clusterPath(ns, name)}/health`),
  upgradeChecks: (ns, name, version) =>
    request("GET", `${clusterPath(ns, name)}/upgrade-checks?version=${encodeURIComponent(version)}`),
  acceptUpgrade: (ns, name, version) =>
    request("POST", `${clusterPath(ns, name)}/upgrade-checks/accept?version=${encodeURIComponent(version)}`),
  runEvents: (ns, name, since) => request("GET", `${clusterPath(ns, name)}/events?since=${encodeURIComponent(since)}`),
  fleetHealth: () => request("GET", "/api/fleet/health"),
  runs: () => request("GET", "/api/runs"),
  activity: (days) => request("GET", `/api/activity?days=${days}`),
  clusterActivity: (ns, name, days) => request("GET", `${clusterPath(ns, name)}/activity?days=${days}`),
  podLogs: (cluster, pod, container) =>
    request(
      "GET",
      `${clusterPath(cluster.namespace, cluster.name)}/pods/${encodeURIComponent(pod.namespace)}/${encodeURIComponent(pod.name)}/logs?container=${encodeURIComponent(container)}`,
    ),
  kubeconfig: (ns, name) => download("GET", `${clusterPath(ns, name)}/kubeconfig`),
  talosconfig: (ns, name) => download("GET", `${clusterPath(ns, name)}/talosconfig`),
  retryTalosUpgrade: (ns, name) => act("DELETE", `${clusterPath(ns, name)}/talos-upgrade-failure`),
  applyAddonChanges: (ns, name) => act("POST", `${clusterPath(ns, name)}/addon-changes`),
  replaceMachine: (ns, name, machine) =>
    act("PUT", `${clusterPath(ns, name)}/machines/${encodeURIComponent(machine)}/replacement`),
  keepMachine: (ns, name, machine) =>
    act("DELETE", `${clusterPath(ns, name)}/machines/${encodeURIComponent(machine)}/replacement`),
  deleteMachine: (ns, name, machine) =>
    act("DELETE", `${clusterPath(ns, name)}/machines/${encodeURIComponent(machine)}`),
  cordonMachine: (ns, name, machine) =>
    act("PUT", `${clusterPath(ns, name)}/machines/${encodeURIComponent(machine)}/cordon`),
  silence: (ns, name, { machine, ...body }) => act("PUT", silencePath(ns, name, machine), body),
  unsilence: (ns, name, machine) => act("DELETE", silencePath(ns, name, machine)),
  uncordonMachine: (ns, name, machine) =>
    act("DELETE", `${clusterPath(ns, name)}/machines/${encodeURIComponent(machine)}/cordon`),
  rebootMachine: (ns, name, machine) =>
    act("POST", `${clusterPath(ns, name)}/machines/${encodeURIComponent(machine)}/reboot`),
  forgetMachine: (ns, name, machine) =>
    act("PUT", `${clusterPath(ns, name)}/machines/${encodeURIComponent(machine)}/forgotten`, { confirm: machine }),
  supportBundle: (ns, name) => download("GET", `${clusterPath(ns, name)}/support-bundle`),
  managementBundle: () => download("GET", "/api/setup/management-bundle"),
  reportProblem: (scope, failure) =>
    request(
      "POST",
      scope === undefined ? "/api/setup/problem" : `${clusterPath(scope.namespace, scope.cluster)}/problem`,
      failure,
    ),
  bootLog: (ns, name, machine) =>
    request("GET", `${clusterPath(ns, name)}/machines/${encodeURIComponent(machine)}/boot-log`),
  askBootLog: (ns, name, machine) =>
    request("POST", `${clusterPath(ns, name)}/machines/${encodeURIComponent(machine)}/boot-log`),
  ingressCA: (ns, name) => download("GET", `${clusterPath(ns, name)}/certificates/ca`),
  storedCredential: (purpose, cluster) => request("GET", credentialPath(purpose, cluster)),
  storeCredential: (purpose, change, owner) => {
    const path =
      owner !== undefined && "target" in owner
        ? credentialPath(purpose, undefined, owner.target)
        : credentialPath(purpose, owner);
    return request("PUT", path, change);
  },
  removeCredential: (purpose, cluster, target) => act("DELETE", credentialPath(purpose, cluster, target)),
  deployKeyState: (ns, name) => request("GET", `${clusterPath(ns, name)}/gitops/key`),
  rotateDeployKey: (ns, name) => request("POST", `${clusterPath(ns, name)}/gitops/rotate-key`),
  trustHostKey: (ns, name, fingerprints) =>
    act("POST", `${clusterPath(ns, name)}/gitops/trust-host-key`, { fingerprints }),
  apiTokens: () => request("GET", "/api/tokens"),
  createApiToken: (req) => request("POST", "/api/tokens", req),
  revokeApiToken: (name) => act("DELETE", `/api/tokens/${encodeURIComponent(name)}`),
  notifications: () => request("GET", "/api/notifications"),
  testNotifications: () => request("POST", "/api/notifications/test"),
  interfaceCertificate: () => request("GET", interfaceCertificatePath),
  replaceInterfaceCertificate: async (files, passphrase) => {
    const form = new FormData();
    for (const f of files) {
      form.append("file", f, f.name);
    }
    if (passphrase !== "") {
      form.append("passphrase", passphrase);
    }
    return answerOf(await send("PUT", interfaceCertificatePath, { form }));
  },
  makeInterfaceCertificateSelfSigned: () => request("POST", `${interfaceCertificatePath}/self-signed`),
  signInterfaceCertificateByApplianceCA: () => request("POST", `${interfaceCertificatePath}/appliance-ca`),
  resetInterfaceCertificate: () => request("DELETE", interfaceCertificatePath),
  setInterfaceAddress: (name) => request("PUT", `${interfaceCertificatePath}/address`, { name }),
  setInterfaceACME: (req) => request("PUT", `${interfaceCertificatePath}/acme`, req),
  orderInterfaceACME: () => request("POST", `${interfaceCertificatePath}/acme/order`),
  acmeProviders: () => request("GET", `${interfaceCertificatePath}/acme/providers`),
  credential: (name, passphrase) => download("POST", "/api/setup/credential", { name, passphrase }),
  removeManagement: (passphrase, removeBackups) =>
    request("POST", "/api/setup/remove", { passphrase, confirm: "remove", removeBackups }),
  takeOverManagement: (passphrase) => act("POST", "/api/setup/take-over", { passphrase }),
  reconnectManagement: (passphrase) => act("POST", "/api/setup/reconnect", { passphrase }),
  cancelManagement: () => act("POST", "/api/setup/cancel"),
  statePassphrase: (required, passphrase, newPassphrase) =>
    act("PUT", "/api/setup/state-passphrase", { required, passphrase, newPassphrase }),
  managementHealth: () => request("GET", "/api/setup/health"),
  rebootReady: () => request("GET", "/api/appliance/reboot-ready"),
  managementBackups: () => request("GET", "/api/appliance/etcd-backups"),
  configureManagementBackups: (req) => request("PUT", "/api/appliance/etcd-backups", req),
  stopManagementBackups: () => act("DELETE", "/api/appliance/etcd-backups"),
  managementSnapshots: () => request("GET", "/api/appliance/etcd-backups/snapshots"),
  takeManagementSnapshot: () => request("POST", "/api/appliance/etcd-backups/snapshots"),
  restoreManagement: (snapshot, passphrase, confirm) =>
    request("POST", `/api/appliance/etcd-backups/snapshots/${encodeURIComponent(snapshot)}/restore`, {
      passphrase,
      confirm,
    }),
  recreateManagement: (snapshot, passphrase, nodes) =>
    request("POST", `/api/appliance/etcd-backups/snapshots/${encodeURIComponent(snapshot)}/recreate`, {
      passphrase,
      nodes,
    }),
  recoverManagement: (passphrase, nodes) =>
    request("POST", "/api/appliance/etcd-backups/recover", { passphrase, nodes }),
  dismissBackupWarning: () => request("POST", "/api/appliance/etcd-backups/warning/dismissal"),
  rotateSpecKey: () => request("POST", "/api/appliance/spec-key/rotation"),
  snapshotKey: (passphrase) => download("POST", "/api/appliance/etcd-backups/key", { passphrase }),
  exportManagement: (passphrase, exportPassphrase) =>
    download("POST", "/api/appliance/export", { passphrase, exportPassphrase }),
  importManagement: (bundle, exportPassphrase) =>
    request("POST", "/api/appliance/import", { bundle, exportPassphrase }),
  restoreSecrets: (ns, name, body) => request("POST", `${clusterPath(ns, name)}/secrets`, body),
  clusterSpec: (ns, name) => download("GET", `${clusterPath(ns, name)}/spec`),
  upgrades: () => request("GET", "/api/appliance/upgrades"),
  upgrade: async (version) => {
    await act("POST", "/api/appliance/upgrades", { version });
    onUpgrading?.(version, release || undefined);
  },
  upgradeState: () => request("GET", "/api/upgrade"),
  versions: (distribution, nodeOS, location) => {
    const query = nodeOS === undefined ? "" : `?nodeOS=${encodeURIComponent(nodeOS)}`;
    return request("GET", atLocation(`/api/versions/${encodeURIComponent(distribution)}${query}`, location));
  },
  talosReleases: (location) => request("GET", atLocation("/api/talos/releases", location)),
  templates: () => request("GET", "/api/templates"),
  createTemplate: (req) => request("POST", "/api/templates", req),
  deleteTemplate: (vmid) => act("DELETE", `/api/templates/${vmid}`),
  refreshTemplates: () => request("POST", "/api/templates/refresh"),
  rolloutTemplate: (vmid) => act("POST", `/api/templates/${vmid}/rollout`),
  releasePins: () => request("GET", "/api/release-pins"),
  checkReleasePin: (version) => request("POST", "/api/release-pins/check", { version }),
  addReleasePin: (pin) =>
    request("POST", "/api/release-pins", { version: pin.version, file: pin.file, script: pin.script }),
  removeReleasePin: (version) => act("DELETE", `/api/release-pins/${encodeURIComponent(version)}`),
  templateBuilds: () => request("GET", "/api/template-builds"),
  requestTemplateBuild: (req) => act("POST", "/api/template-builds", req),

  upgradeSettings: (settings) => request("PUT", "/api/appliance/upgrades/settings", settings),
  automaticManagement: (passphrase) => request("PUT", "/api/appliance/upgrades/management", { passphrase }),
  stopAutomaticManagement: () => request("DELETE", "/api/appliance/upgrades/management"),
  replaceUpgradeToken: () => request("POST", "/api/appliance/upgrades/management/token"),

  storages: (location) => request("GET", atLocation("/api/proxmox/storages", location)),
  nodes: (location) => request("GET", atLocation("/api/proxmox/nodes", location)),
  bridges: (node, location) =>
    request("GET", atLocation(`/api/proxmox/nodes/${encodeURIComponent(node)}/bridges`, location)),
  dns: (node, location) => request("GET", atLocation(`/api/proxmox/nodes/${encodeURIComponent(node)}/dns`, location)),
  timeZone: (node) => request("GET", `/api/proxmox/nodes/${encodeURIComponent(node)}/timezone`),
  freeAddresses: (node, bridge, { location, ...req }) => {
    const path = `/api/proxmox/nodes/${encodeURIComponent(node)}/bridges/${encodeURIComponent(bridge)}/free`;
    return request("POST", atLocation(path, location), req);
  },
  haRules: (location) => request("GET", atLocation("/api/proxmox/ha-rules", location)),
  locationChoices: () => request("GET", "/api/locations/choices"),
  locations: () => request("GET", "/api/locations"),
  locationCertificate: (url) => request("POST", "/api/locations/certificate", { url }),
  locationForm: (req) => request("POST", "/api/locations/form", req),
  addLocation: (req) => request("POST", "/api/locations", req),
  changeLocation: (id, req) => request("PUT", locationPath(id), req),
  removeLocation: (id, req) => request("DELETE", locationPath(id), req),
  forgetLocation: (id, req) => request("POST", `${locationPath(id)}/forget`, req),
  datacenterFirewall: (location) => request("GET", atLocation("/api/proxmox/datacenter-firewall", location)),
  addApplianceBackupJob: () => act("POST", "/api/appliance/backup-job"),
};

export async function dnsOf(node: string, location?: string): Promise<NodeDNS> {
  try {
    return await api.dns(node, location);
  } catch {
    return { servers: [], search: "" };
  }
}

export async function timeZoneOf(node: string): Promise<string> {
  try {
    const { timeZone } = await api.timeZone(node);
    return timeZone;
  } catch {
    return "";
  }
}

export async function bridgesOf(node: string, location?: string): Promise<Bridge[]> {
  try {
    return await api.bridges(node, location);
  } catch {
    return [];
  }
}
