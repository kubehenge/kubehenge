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
  /** The id the interface gave the request, which its journal lines carry; "" when none came. */
  readonly requestId: string;
  /** The API's code for the refusal, such as "passphrase". Empty when it gave none. */
  readonly code: string;
  /** What the refusal lists, such as the names a certificate covers. */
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

/** referenceMark sets a request's id apart from the message an error shows it under. */
export const referenceMark = "\nReference: ";

export const httpUnauthorised = 401;
const httpForbidden = 403;

// The session's CSRF token, which every change has to carry in a header, and its user.
let csrf = "";
let sessionUser = "";

// What the server answers a change that carries another session's CSRF token, as a tab does after
// a sign-in in a second tab replaced the session.
const csrfRefused = "missing or wrong CSRF token";
const sessionChanged = "The session changed in another tab. Try again.";

// Called when the server no longer knows the session, so the interface returns to sign-in and can
// say why.
let onSignedOut: (() => void) | undefined;

export function setSignedOutHandler(handler: () => void): void {
  onSignedOut = handler;
}

// Called once an upgrade has started, with the release it goes to.
let onUpgrading: ((to: string | undefined, from: string | undefined) => void) | undefined;

export function setUpgradingHandler(handler: (to: string | undefined, from: string | undefined) => void): void {
  onUpgrading = handler;
}

// lostSession acts on the server refusing a session: the upgrade screen when one is under way, else
// the sign-in page. A refused sign-in is neither.
async function lostSession(method: string, path: string): Promise<void> {
  const signIn = path.startsWith("/api/session");
  // A wrong password is no news of an upgrade.
  const upgrading = (method === "GET" || !signIn) && (await upgradeUnderway());
  if (!upgrading && !signIn) {
    onSignedOut?.();
  }
}

// upgradeUnderway tells whether the appliance is upgrading, and if so shows the upgrade screen.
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

// The release that served the first answer. A different one later means the appliance was
// upgraded under this page, which then runs an old frontend against a new server.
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

// Set once any answer comes from `kubehenge serve --demo`, whose every answer says so, signed in or not.
let demo = false;

/** isDemo tells whether the interface is the demo, with sample clusters and no Proxmox VE behind it. */
export function isDemo(): boolean {
  return demo;
}

function noteDemo(res: Response): void {
  if (res.headers.get("X-Kubehenge-Demo") === "1") {
    demo = true;
  }
}

/** The message for a request that got no answer at all, such as while the appliance restarts. */
export const noAnswer = "No answer from Kubehenge. Check the connection.";

/** The same for a write, which may have gone through before the answer was lost. */
export const noAnswerToWrite = "No answer from Kubehenge. The request may still be running, so check before you retry.";

async function fetchAnswer(path: string, init: RequestInit): Promise<Response> {
  try {
    return await fetch(path, init);
  } catch {
    // The browser's own text ("Failed to fetch", "NetworkError when…") tells users nothing.
    throw new ApiError(0, init.method === undefined || init.method === "GET" ? noAnswer : noAnswerToWrite);
  }
}

// readDeadline bounds a read: one the network loses would otherwise hold a page's polling, which
// asks again only once the read before has answered.
const readDeadline = 30_000;

// A read with ?wait=true is one the server holds for up to 45 seconds.
const waitDeadline = 60_000;

// deadline is a signal that aborts a request once it has run for long, or once cancel does.
function deadline(long = readDeadline, cancel?: AbortSignal): { signal: AbortSignal; clear: () => void } {
  const ctl = new AbortController();
  cancel?.addEventListener("abort", () => ctl.abort(), { once: true });
  const t = setTimeout(() => ctl.abort(), long);
  return { signal: ctl.signal, clear: () => clearTimeout(t) };
}

// The reads a signed-in page starts with. Each waits on the one before (the session, the setup
// status, then the fleet), so they are made together as the page loads, and the first read of each
// takes its answer.
const firstReads = ["/api/session", "/api/setup", "/api/clusters", "/api/fleet/health", "/api/runs"];

// An answer made before it was asked for is taken only this soon after, when it is still current.
const primedFor = 10_000;

const primed = keepCache(new Map<string, { at: number; answer: Promise<Response> }>());

/** primeFirstReads makes the first reads of a signed-in page at once, before the page asks. */
export function primeFirstReads(): void {
  const at = Date.now();
  for (const path of firstReads) {
    const answer = fetchAnswer(path, { method: "GET", credentials: "same-origin", signal: deadline().signal });
    void unheard(answer);
    primed.set(path, { at, answer });
  }
}

// unheard waits on an answer the page may never ask for, signed out or still setting up, so that
// its failure goes unreported unless the page takes it.
async function unheard(answer: Promise<unknown>): Promise<void> {
  try {
    await answer;
  } catch {
    // The read that takes it reports it.
  }
}

function takePrimed(path: string): Promise<Response> | undefined {
  const p = primed.get(path);
  primed.delete(path);
  return p && Date.now() - p.at < primedFor ? p.answer : undefined;
}

// errorOf is the API's own message in a failed answer's body, or "" when the body is not its JSON
// error, and the request's id, from the body or else the header, with the refusal's code and names.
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
  } catch {
    // The body was not JSON.
  }
  return found;
}

/** httpPreconditionFailed answers a change made against a cluster someone has changed since. */
export const httpPreconditionFailed = 412;

/** A cluster as the user was shown it, which a change to it is made against. */
export type ClusterShown = Pick<Cluster, "namespace" | "name" | "generation">;

// What a call sends: its JSON body, and headers besides those every call has.
interface Sent {
  body?: unknown;
  /** A multipart body, which the browser gives its own Content-Type. */
  form?: FormData;
  headers?: Record<string, string>;
  signal?: AbortSignal;
}

// send is sendOnce, with a write counted as in flight until it settles, which keeps its dialog open.
async function send(method: string, path: string, sent: Sent = {}): Promise<Response> {
  return method === "GET" ? sendOnce(method, path, sent) : tracked(async () => sendOnce(method, path, sent));
}

// sendOnce makes one call of the API and returns its answer when it is a success. Otherwise it throws
// the API's own message, and a lost session returns the interface to sign-in.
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
    // The server refuses sessions during an upgrade.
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

// request makes a call whose answer is JSON of type T. The server is the release this frontend came
// with (noteRelease tells when it no longer is), so its answers have the types it declares.
export async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  if (method === "GET") {
    return read<T>(path);
  }
  return answerOf<T>(await send(method, path, { body }));
}

// read is a GET, which gives up after readDeadline or once cancel does.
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

// requestAgainst is request for a change to a cluster, made against the generation of the cluster
// its user was shown: the server refuses it once someone else has changed the cluster since.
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

// act makes a call whose answer has no body.
async function act(method: string, path: string, body?: unknown): Promise<void> {
  await send(method, path, { body });
}

/** SilenceAsk is a silence's end time, or the change run, and the machine it is for when not the whole cluster. */
export interface SilenceAsk {
  machine?: string;
  until?: string;
  change?: boolean;
}

const silencePath = (ns: string, name: string, machine: string | undefined): string =>
  `${clusterPath(ns, name)}${machine === undefined ? "" : `/machines/${encodeURIComponent(machine)}`}/silence`;

// download fetches a file the API hands out, such as a kubeconfig.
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

// followSession takes up the session a change was refused under. The same user's new session
// gives its CSRF token, so the next try goes through. Another user's, or none, returns to sign-in,
// since the page shows the first user's clusters.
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

const clusterPath = (ns: string, name: string): string =>
  `/api/clusters/${encodeURIComponent(ns)}/${encodeURIComponent(name)}`;

/**
 * etcdSnapshotURL is where a cluster's snapshot downloads decrypted. A download asks for no change,
 * so a plain link fetches it and the browser streams it to disk, whatever its size.
 */
export const etcdSnapshotURL = (ns: string, name: string, snapshot: string): string =>
  `${clusterPath(ns, name)}/etcd-snapshots/${encodeURIComponent(snapshot)}`;

// A backup target's key, a cluster's credential, or with no cluster, the one for every cluster.
/** Whose credential it is: a cluster's, a backup target's, or with neither, every cluster's. */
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

  classes: () => Promise<ClusterClass[]>;
  clusters: () => Promise<Cluster[]>;
  cluster: (ns: string, name: string, cancel?: AbortSignal) => Promise<Cluster>;
  create: (req: CreateRequest) => Promise<Cluster>;
  /** checkCreate has the API server check a cluster without creating it, and gives it as YAML to apply. */
  checkCreate: (req: CreateRequest) => Promise<CreateCheck>;
  /** proposeCluster asks for a new cluster's defaults. It writes nothing. */
  proposeCluster: (req: {
    name: string;
    distribution: string;
    bridge: string;
    namespace: string;
    nodeOS?: string | undefined;
  }) => Promise<ClusterProposal>;
  /** checkNamespace asks whether clusters may go to a new namespace of this name, which it does not make. */
  checkNamespace: (name: string) => Promise<unknown>;
  /** makeNamespace has the controller make a new namespace for clusters, and waits for it. */
  makeNamespace: (name: string) => Promise<unknown>;
  /** change is made against the cluster as its user was shown it. A newer generation refuses it. */
  change: (c: ClusterShown, req: ChangeRequest) => Promise<Cluster>;
  plan: (c: ClusterShown, req: ChangeRequest) => Promise<Plan>;
  /**
   * remove deletes the cluster. confirm is its name as the user typed it. deleteEtcdSnapshots takes
   * its snapshots on the backup volume too.
   */
  remove: (ns: string, name: string, typed: { confirm: string; deleteEtcdSnapshots: boolean }) => Promise<void>;
  backups: (ns: string, name: string) => Promise<ClusterBackups>;
  backUp: (ns: string, name: string) => Promise<BackupRun>;
  /** deleteBackup has Velero delete a backup before it runs out, once its name is typed to confirm. */
  deleteBackup: (ns: string, name: string, typed: { backup: string; confirm: string }) => Promise<BackupRun>;
  /** backupNamespaces are the namespaces there now that the backup does not leave out. */
  backupNamespaces: (ns: string, name: string, backup: string) => Promise<{ present: string[] }>;
  /** restore brings back a backup into the cluster, whole or what the request picks of it. */
  restore: (ns: string, name: string, req: RestoreRequest) => Promise<RestoreRun>;
  restoreResults: (ns: string, name: string, restore: string) => Promise<RestoreResults>;
  /** backupLog and restoreLog are the end of a finished backup's or restore's log. */
  backupLog: (ns: string, name: string, backup: string) => Promise<VeleroLog>;
  restoreLog: (ns: string, name: string, restore: string) => Promise<VeleroLog>;
  etcdSnapshots: (ns: string, name: string) => Promise<ClusterEtcdSnapshots>;
  /** podSecurityCheck lists the running pods a Pod Security level would refuse, restricted by default. */
  podSecurityCheck: (ns: string, name: string, level?: string) => Promise<PodSecurityCheck>;
  takeEtcdSnapshot: (ns: string, name: string) => Promise<void>;
  /** removedClusters lists the removed clusters of a namespace whose snapshots the backup volume keeps. */
  removedClusters: (ns: string) => Promise<RemovedCluster[]>;
  /** deleteRemoved deletes a removed cluster's snapshots and backup keys, its name typed to confirm. */
  deleteRemoved: (ns: string, name: string, confirm: string) => Promise<void>;
  /** defragmentEtcd asks the controller to defragment every etcd member at once. */
  defragmentEtcd: (ns: string, name: string) => Promise<void>;
  etcdRestorePlan: (ns: string, name: string, snapshot: string) => Promise<EtcdRestorePlan>;
  /**
   * restoreEtcd asks the controller to take the cluster's etcd back to a snapshot. confirm is the
   * cluster's name as the user typed it.
   */
  restoreEtcd: (ns: string, name: string, req: { snapshot: string; confirm: string }) => Promise<void>;
  /** controlPlaneRecovery says how the control plane is recovered keeping machine: by the controller, or by hand. */
  controlPlaneRecovery: (ns: string, name: string, machine: string) => Promise<ControlPlaneRecovery>;
  /** recoverControlPlane asks the controller to reset etcd to machine's own and replace the other control planes. */
  recoverControlPlane: (cluster: ClusterRef, ask: { machine: string; confirm: string }) => Promise<void>;
  /** abandonDeletion has the controller give up on what the cluster's deletion waits for. */
  abandonDeletion: (cluster: ClusterRef, confirm: string) => Promise<void>;

  setupStatus: () => Promise<SetupStatus>;
  setup: (
    settings: ManagementSettings,
    passphrase: string,
    more?: { stamp?: string | undefined; targetKeys?: TargetKeyChanges | undefined },
  ) => Promise<Job>;
  setupCheck: (settings: ManagementSettings) => Promise<SetupFindings>;
  siteCARoll: (siteCA: string) => Promise<SiteCARoll>;
  /** timeZoneCheck refuses a time zone name the server's time zone database does not know. */
  timeZoneCheck: (timeZone: string) => Promise<unknown>;
  /** vmIDRangeSuggestion is a block of VM IDs no guest holds, for new clusters. None is empty. */
  vmIDRangeSuggestion: () => Promise<{ range?: string }>;

  health: (ns: string, name: string) => Promise<ClusterHealth>;
  /** upgradeChecks reads the removed APIs in use and the fail-closed webhooks an upgrade to version would meet. */
  upgradeChecks: (ns: string, name: string, version: string) => Promise<UpgradeChecks>;
  /** acceptUpgrade lets the automatic upgrade to version go past the findings that are listed now. */
  acceptUpgrade: (ns: string, name: string, version: string) => Promise<UpgradeChecks>;
  /** runEvents are the management cluster's events about a cluster's objects since a time, oldest first. */
  runEvents: (ns: string, name: string, since: string) => Promise<HealthEvent[]>;
  fleetHealth: () => Promise<FleetHealth[]>;
  runs: () => Promise<RunInfo[]>;
  /** activity is the appliance's, for those with Sys.Audit on /, over the last days. */
  activity: (days: number) => Promise<Activity>;
  clusterActivity: (ns: string, name: string, days: number) => Promise<Activity>;
  podLogs: (cluster: ClusterRef, pod: { namespace: string; name: string }, container: string) => Promise<PodLogs>;
  kubeconfig: (ns: string, name: string) => Promise<Blob>;
  /** talosconfig is a Talos cluster's, which signs in to its nodes' Talos API. */
  talosconfig: (ns: string, name: string) => Promise<Blob>;
  /** retryTalosUpgrade takes back the failed node upgrade that holds a Talos cluster's others. */
  retryTalosUpgrade: (ns: string, name: string) => Promise<void>;
  /** applyAddonChanges applies the add-on chart changes that wait for the upgrade window now. */
  applyAddonChanges: (ns: string, name: string) => Promise<void>;
  /** replaceMachine marks a machine for its cluster's health check to replace. */
  replaceMachine: (ns: string, name: string, machine: string) => Promise<void>;
  /** keepMachine takes that mark back. */
  keepMachine: (ns: string, name: string, machine: string) => Promise<void>;
  /** deleteMachine deletes a worker, its pool shrinking by one. */
  deleteMachine: (ns: string, name: string, machine: string) => Promise<void>;
  /** cordonMachine keeps new pods off a machine's node. */
  cordonMachine: (ns: string, name: string, machine: string) => Promise<void>;
  /** silence silences a cluster, or one machine when named, until a time or the end of the change run. */
  silence: (ns: string, name: string, ask: SilenceAsk) => Promise<void>;
  /** unsilence ends a cluster's silence, or one machine's when named. */
  unsilence: (ns: string, name: string, machine?: string) => Promise<void>;
  /** uncordonMachine lets pods onto a machine's node again. */
  uncordonMachine: (ns: string, name: string, machine: string) => Promise<void>;
  /** forgetMachine asks Kubehenge to let go of a machine that cannot finish deleting. Its VM stays in Proxmox VE. */
  forgetMachine: (ns: string, name: string, machine: string) => Promise<void>;
  /** rebootMachine has Proxmox VE shut a machine's VM down and start it again. */
  rebootMachine: (ns: string, name: string, machine: string) => Promise<void>;
  /** supportBundle is a cluster's .tar.gz of its objects, events and the logs naming them. */
  supportBundle: (ns: string, name: string) => Promise<Blob>;
  /** managementBundle is the management cluster's .tar.gz, for a failed run or upgrade. */
  managementBundle: () => Promise<Blob>;
  /** reportProblem is the known cause of a failure, else the address of the bug form prefilled. */
  reportProblem: (
    scope: { namespace: string; cluster: string } | undefined,
    failure: ProblemRequest,
  ) => Promise<ProblemOutcome>;
  bootLog: (ns: string, name: string, machine: string) => Promise<BootLog>;
  /** askBootLog has the controller read a machine's boot log again. */
  askBootLog: (ns: string, name: string, machine: string) => Promise<BootLog>;
  ingressCA: (ns: string, name: string) => Promise<Blob>;
  storedCredential: (purpose: string, cluster?: ClusterRef) => Promise<StoredCredential>;
  storeCredential: (
    purpose: string,
    change: { values: Record<string, string>; resourceVersion?: string | undefined },
    owner?: CredentialOwner,
  ) => Promise<StoredCredential>;
  removeCredential: (purpose: string, cluster?: ClusterRef, target?: string) => Promise<void>;
  /** deployKeyState asks the repository's host whether it takes the cluster's deploy key. */
  deployKeyState: (ns: string, name: string) => Promise<DeployKeyState>;
  /** rotateDeployKey replaces the cluster's deploy key and returns the new one. */
  rotateDeployKey: (ns: string, name: string) => Promise<DeployKeyState>;
  /** trustHostKey takes the repository host's new keys. */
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
  /** replaceInterfaceCertificate sends certificate and key files in any format, and the passphrase of an encrypted one. */
  replaceInterfaceCertificate: (files: File[], passphrase: string) => Promise<InterfaceCertificateReplaced>;
  makeInterfaceCertificateSelfSigned: () => Promise<InterfaceCertificate>;
  /** signInterfaceCertificateByApplianceCA serves a certificate the appliance's own CA signs, making the CA first. */
  signInterfaceCertificateByApplianceCA: () => Promise<InterfaceCertificate>;
  resetInterfaceCertificate: () => Promise<InterfaceCertificate>;
  /** setInterfaceAddress changes the name or address users reach the interface at. */
  setInterfaceAddress: (name: string) => Promise<InterfaceCertificate>;
  /** setInterfaceACME saves the ACME setting, which starts the first order. */
  setInterfaceACME: (req: ACMERequest) => Promise<InterfaceCertificate>;
  orderInterfaceACME: () => Promise<InterfaceCertificate>;
  acmeProviders: () => Promise<{ providers: string[] }>;
  credential: (name: "kubeconfig" | "talosconfig", passphrase: string) => Promise<Blob>;
  removeManagement: (passphrase: string, removeBackups: boolean) => Promise<Job>;
  takeOverManagement: (passphrase: string) => Promise<void>;
  /** reconnectManagement gets a new token for the management cluster from the state. */
  reconnectManagement: (passphrase: string) => Promise<void>;
  /** cancelManagement stops the apply or removal under way. */
  cancelManagement: () => Promise<void>;
  /** statePassphrase requires newPassphrase to open the management cluster's state, or stops requiring one. */
  statePassphrase: (required: boolean, passphrase: string, newPassphrase: string) => Promise<void>;
  managementHealth: () => Promise<ManagementHealth>;
  rebootReady: () => Promise<RebootReadiness>;
  managementBackups: () => Promise<ManagementBackups>;
  configureManagementBackups: (req: ManagementBackupRequest) => Promise<ManagementBackups>;
  stopManagementBackups: () => Promise<void>;
  managementSnapshots: () => Promise<ManagementSnapshots>;
  takeManagementSnapshot: () => Promise<ManagementBackups>;
  /** restoreManagement restores the management cluster's etcd as a run of the appliance's. */
  restoreManagement: (snapshot: string, passphrase: string, confirm: boolean) => Promise<Job>;
  /** recreateManagement makes the management cluster's VMs again and restores a snapshot into them. */
  recreateManagement: (snapshot: string, passphrase: string, nodes?: string[]) => Promise<Job>;
  /** recoverManagement makes the management cluster again from the backup volume or the appliance's copy. */
  recoverManagement: (passphrase: string, nodes?: string[]) => Promise<Job>;
  dismissBackupWarning: () => Promise<ManagementBackups>;
  /** rotateSpecKey replaces the recovery key and re-seals every stored spec to it. */
  rotateSpecKey: () => Promise<ManagementBackups>;
  /** snapshotKey downloads the key that opens the management cluster's etcd snapshots. */
  snapshotKey: (passphrase: string) => Promise<Blob>;
  /** exportManagement downloads the appliance's state, encrypted with exportPassphrase. */
  exportManagement: (passphrase: string, exportPassphrase: string) => Promise<Blob>;
  /** importManagement puts an export, as base64, into an appliance with no management cluster. */
  importManagement: (bundle: string, exportPassphrase: string) => Promise<ManagementBackups>;
  /** restoreSecrets puts back the Secrets of the cluster's spec that are missing, and names them. */
  restoreSecrets: (
    ns: string,
    name: string,
    body: { spec: string; earlier: boolean; identity: string },
  ) => Promise<{ restored: string[]; skipped: string[] }>;
  /** clusterSpec downloads the cluster's spec as the backup target keeps it. */
  clusterSpec: (ns: string, name: string) => Promise<Blob>;
  upgrades: () => Promise<Upgrades>;
  /** upgrade asks the updater for version. The interface then shows the upgrade screen. */
  upgrade: (version: string) => Promise<void>;
  /** upgradeState tells, signed in or not, which release runs and whether an upgrade is under way. */
  upgradeState: () => Promise<UpgradeState>;
  /** nodeOS, such as almalinux-10, narrows kubeadm's versions to those with a template on it. */
  versions: (distribution: string, nodeOS?: string) => Promise<Versions>;
  talosReleases: () => Promise<TalosReleases>;
  templates: () => Promise<Templates>;
  createTemplate: (req: TemplateRequest) => Promise<Job>;
  deleteTemplate: (vmid: number) => Promise<void>;
  /** Has the weekly template build run now. */
  refreshTemplates: () => Promise<TemplateRefresh>;
  rolloutTemplate: (vmid: number) => Promise<void>;
  releasePins: () => Promise<ReleasePins>;
  /** Reads a release's checksum file and install script, to show their digests. */
  checkReleasePin: (version: string) => Promise<ReleasePin>;
  /** Pins a release once it still has the digests shown. */
  addReleasePin: (pin: ReleasePin) => Promise<ReleasePin>;
  removeReleasePin: (version: string) => Promise<void>;
  templateBuilds: () => Promise<TemplateBuilds>;
  /** Asks for a missing template, for one who may create clusters. */
  requestTemplateBuild: (req: TemplateBuildRequest) => Promise<void>;

  upgradeSettings: (settings: Upgrades["settings"]) => Promise<Upgrades["settings"]>;
  /** Lets the appliance keep the state passphrase and a token of its own to apply unattended. */
  automaticManagement: (passphrase: string) => Promise<ManagementAutomatic>;
  /** Deletes what automaticManagement kept, and its Proxmox VE user. */
  stopAutomaticManagement: () => Promise<ManagementAutomatic>;
  /** Replaces the API token automatic upgrades act with, deleting the old one once the new one works. */
  replaceUpgradeToken: () => Promise<ManagementAutomatic>;

  storages: () => Promise<Storage[]>;
  nodes: () => Promise<PveNode[]>;
  bridges: (node: string) => Promise<Bridge[]>;
  /** The DNS servers and search domain a node resolves with. */
  dns: (node: string) => Promise<NodeDNS>;
  /** The IANA time zone a node is set to. */
  timeZone: (node: string) => Promise<{ timeZone: string }>;
  /**
   * Free addresses for a new cluster's API and nodes, where nodes is above 0, and which of check a host answers on.
   * They are on the network a family's gateway and prefix length give, else on the bridge's.
   */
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
    },
  ) => Promise<FreeAddresses>;
  haRules: () => Promise<HARules>;
  datacenterFirewall: () => Promise<DatacenterFirewall>;
  /** addApplianceBackupJob adds the Proxmox VE backup job for the appliance's container that the installer adds. */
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

  classes: () => request("GET", "/api/classes"),
  clusters: () => request("GET", "/api/clusters"),
  cluster: (ns, name, cancel) => read(clusterPath(ns, name), cancel),
  create: (req) => request("POST", "/api/clusters", req),
  checkCreate: (req) => request("POST", "/api/clusters?dryRun=All", req),
  proposeCluster: (req) => request("POST", "/api/clusters/proposal", req),
  checkNamespace: (name) => request("POST", `/api/namespaces/${encodeURIComponent(name)}?dryRun=All`),
  makeNamespace: (name) => request("POST", `/api/namespaces/${encodeURIComponent(name)}`),
  change: (c, req) =>
    requestAgainst("PATCH", clusterPath(c.namespace, c.name), {
      // Switching CIS hardening off takes the cluster's name, which the plan's tick has confirmed.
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
  versions: (distribution, nodeOS) =>
    request(
      "GET",
      `/api/versions/${encodeURIComponent(distribution)}${nodeOS === undefined ? "" : `?nodeOS=${encodeURIComponent(nodeOS)}`}`,
    ),
  talosReleases: () => request("GET", "/api/talos/releases"),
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

  storages: () => request("GET", "/api/proxmox/storages"),
  nodes: () => request("GET", "/api/proxmox/nodes"),
  bridges: (node) => request("GET", `/api/proxmox/nodes/${encodeURIComponent(node)}/bridges`),
  dns: (node) => request("GET", `/api/proxmox/nodes/${encodeURIComponent(node)}/dns`),
  timeZone: (node) => request("GET", `/api/proxmox/nodes/${encodeURIComponent(node)}/timezone`),
  freeAddresses: (node, bridge, req) =>
    request("POST", `/api/proxmox/nodes/${encodeURIComponent(node)}/bridges/${encodeURIComponent(bridge)}/free`, req),
  haRules: () => request("GET", "/api/proxmox/ha-rules"),
  datacenterFirewall: () => request("GET", "/api/proxmox/datacenter-firewall"),
  addApplianceBackupJob: () => act("POST", "/api/appliance/backup-job"),
};

/** dnsOf reads how a node resolves names. A node whose DNS cannot be read offers none. */
export async function dnsOf(node: string): Promise<NodeDNS> {
  try {
    return await api.dns(node);
  } catch {
    return { servers: [], search: "" };
  }
}

/** timeZoneOf reads a node's time zone. A node whose zone cannot be read offers none. */
export async function timeZoneOf(node: string): Promise<string> {
  try {
    const { timeZone } = await api.timeZone(node);
    return timeZone;
  } catch {
    return "";
  }
}

/** bridgesOf lists a node's bridges. A node whose bridges cannot be read offers none. */
export async function bridgesOf(node: string): Promise<Bridge[]> {
  try {
    return await api.bridges(node);
  } catch {
    return [];
  }
}
