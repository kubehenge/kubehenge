// The interface's API, as pkg/ui serves it.

export interface Realm {
  realm: string;
  type: string;
  comment?: string;
  default?: boolean;
}

export interface SecondFactor {
  totp: boolean;
  yubico: boolean;
  recovery?: number[];
}

export interface Session {
  user: string;
  csrf: string;
  secondFactor?: SecondFactor;
  /** Port of the shared Headlamp on this host name, when one runs. */
  headlamp?: number;
  /** Whether the user may create clusters: VM.Allocate on the workload pool. */
  canCreate?: boolean;
  /** Whether the user may install Rancher and trust identity providers of their own: Sys.Modify on the workload pool. */
  canTrust?: boolean;
  /** The namespace the interface creates clusters in unless the creator chooses another. */
  namespace?: string;
  /** Every namespace the interface creates and changes clusters in, namespace first. */
  namespaces?: string[];
  /** Whether the user may have a backup target's key put into a cluster. */
  canUseTargetKeys?: boolean;
  /** The backup targets with a stored key. */
  targetKeys?: Record<string, boolean>;
  /** The release the server runs. */
  version?: string;
}

/** A cluster, by where it lives. */
export interface ClusterRef {
  namespace: string;
  name: string;
}

/** A notification target's last sending: a notice, or a test. */
export interface NotificationSent {
  kind: string;
  at?: string;
  title?: string;
  error?: string;
}

/** One of the signed-in user's own Proxmox VE API tokens: never its secret. */
export interface ApiToken {
  name: string;
  comment?: string;
  expires?: string;
  privsep: boolean;
}

/** The user's API tokens. readOnly says why they cannot be changed, when they cannot. */
export interface ApiTokens {
  user: string;
  readOnly?: string;
  tokens: ApiToken[];
}

/** A token just made: its secret is shown once. */
export interface CreatedApiToken {
  id: string;
  secret: string;
  privsep: boolean;
  expires?: string;
}

/** What the interface tells of a credential it stores: never its values. */
export interface StoredCredential {
  purpose: string;
  set: boolean;
  /** The stored version, which a replacement names so that it never undoes another's. */
  resourceVersion?: string;
  /** The Proxmox VE user who last stored it, and when. */
  setBy?: string;
  setAt?: string;
  /** Whether the user may store, replace or remove it. */
  canChange: boolean;
  /** Set by a save whose key the store refused. */
  refused?: boolean;
}

export interface Schema {
  type?: string;
  format?: string;
  description?: string;
  default?: unknown;
  enum?: unknown[];
  minimum?: number;
  maximum?: number;
  multipleOf?: number;
  properties?: Record<string, Schema>;
  required?: string[];
}

export interface ClassVariable {
  name: string;
  required: boolean;
  schema: Schema;
}

export interface ClusterClass {
  name: string;
  distribution: string;
  variables: ClassVariable[];
  annotations?: Record<string, string>;
  versionFormat: { pattern: string };
  /** Why no cluster of the class on its default node OS can be built yet: the template its machines clone is missing. */
  noTemplate?: string;
  /** What keeps a cluster of the class from being created now, by action. */
  blocked?: Blocked;
  /** The operating systems the class's nodes may run, in the order to offer them. Absent for Talos. */
  nodeOSes?: NodeOSChoice[];
  /** The waits the class gives a removed machine's node, for the control planes and for the workers. */
  controlPlaneTimeouts?: NodeTimeouts;
  workerTimeouts?: NodeTimeouts;
  /** The management cluster's release mirror, which the class's nodes take unless a cluster names its own. */
  releaseMirror?: string;
  /** The appliance's search domains and registry mirrors, which a new cluster starts from. */
  searchDomains?: string[];
  registryMirrors?: { registry: string; endpoints: string[] }[];
  /** Whether the nodes of a cluster that sets no trusted CAs trust the appliance's site CA. */
  siteCA?: boolean;
}

/**
 * How long a removed machine waits for its node, in seconds, before the deletion goes on without
 * it. A timeout that is absent is the class's, and 0 is never.
 */
export interface NodeTimeouts {
  nodeDrainTimeoutSeconds?: number;
  nodeVolumeDetachTimeoutSeconds?: number;
  nodeDeletionTimeoutSeconds?: number;
}

/** A node OS as a cluster's nodeOS variable names it: a family, such as almalinux, one of its releases, and FIPS mode. */
export interface NodeOSRef {
  family: string;
  release: string;
  /** Boots the nodes in FIPS mode, from templates of their own. */
  fips?: boolean;
}

/** A node OS Kubehenge builds VM templates of. */
export interface NodeOS extends NodeOSRef {
  /** As people read it, such as AlmaLinux 10. */
  title: string;
  /** The QEMU CPU type its VMs get, such as x86-64-v2-AES. The Proxmox VE nodes' CPUs have to offer it. */
  cpuType: string;
  /** The mandatory access control it enforces, such as selinux. */
  mac: string;
  /** What a cluster runs unless it chooses another. */
  default?: boolean;
  /** Why it cannot be chosen yet. */
  unreleased?: string;
}

/** A node OS a class's clusters may run, and why none of them can be built on it yet. */
export interface NodeOSChoice extends NodeOS {
  /** Why no cluster of the class on it can be built yet: its template is missing. */
  noTemplate?: string;
}

/** An add-on chart change that waits for the upgrade window. Equal from and to mean new values only. */
export interface AddonChange {
  addon: string;
  chart: string;
  from: string;
  to: string;
}

/** The add-on changes waiting, and when the upgrade window opens (RFC 3339). */
export interface AddonChanges {
  opens: string;
  changes: AddonChange[];
}

export interface Condition {
  type: string;
  status: string;
  /** A change under way explains it, so it is no fault. */
  expected?: boolean;
  reason?: string;
  message?: string;
  since: string;
}

export interface Replicas {
  desired: number;
  ready: number;
  available: number;
  upToDate: number;
}

/** The least and the most workers the cluster autoscaler keeps a pool between. */
export interface Autoscaling {
  min: number;
  max: number;
}

export interface WorkerPool {
  name: string;
  class: string;
  /** For an autoscaled pool, the workers it asks for at the moment. */
  replicas: number;
  autoscaling?: Autoscaling;
  /** The pool's own size. Unset, it takes the cluster's workerMachine. */
  machine?: MachineSize;
  /** The pool's own timeouts. Those it lacks are the class's. */
  timeouts?: NodeTimeouts;
  /** The pool's own labels and taints, as the workerNodes variable holds them. Unset, it takes the cluster's. */
  nodes?: unknown;
}

/** A machine's size, as the controlPlaneMachine and workerMachine variables give it. */
export interface MachineSize {
  cores: number;
  memoryMiB: number;
  diskGiB: number;
}

/** A worker pool to add or change: its workers, and its own size, or the cluster's with null. */
export interface PoolChange {
  /** Adds the pool, so that a name the cluster's pools already go by is refused. */
  add?: boolean;
  replicas?: number;
  machine?: MachineSize | null;
  /** Replaces all the pool's timeouts. Those left out are the class's. */
  timeouts?: NodeTimeouts;
  /** The pool's own labels and taints, or the cluster's with null. */
  nodes?: NodesVariable | null;
}

/** The workerNodes variable's value. */
export interface NodesVariable {
  labels: { key: string; value: string }[];
  taints: { key: string; value?: string; effect: string }[];
}

/** A pod that the restricted Pod Security level would refuse to start. */
export interface RefusedPod {
  namespace: string;
  name: string;
  reasons: string;
}

/** The running pods the restricted Pod Security level would refuse. */
export interface PodSecurityCheck {
  checked: number;
  truncated: boolean;
  refused: RefusedPod[];
  /** Why nothing was checked. */
  skipped?: string;
}

export interface Machine {
  name: string;
  silenced?: Silence;
  /** What keeps an action on the machine from starting now, by action. */
  blocked?: Blocked;
  node?: string;
  /** The Proxmox VE node its VM runs on, where the user may see the VM. */
  proxmoxNode?: string;
  /** Its VM is not among those Proxmox VE lists with a name, because its node dropped out of the statistics. */
  notReporting?: boolean;
  /** The state Proxmox VE gives its VM, such as running or stopped, where the user may see the VM. */
  vm?: string;
  /** Its VM's ID, where the user may see the VM. */
  vmid?: number;
  role: "control-plane" | "worker";
  /** The worker pool a worker belongs to. */
  pool?: string;
  version?: string;
  phase: string;
  /** Where it is in its life, in the same word as a run says it. */
  state?: string;
  ready: boolean;
  /** What keeps it from being ready, as Cluster API sums it up. */
  waiting?: string;
  /** Marked for its health check to replace. */
  replacing?: boolean;
  /** Why replacement is held back for now, such as a Proxmox VE node that reboots. */
  held?: string;
  /** When the hold ends whatever the node does. */
  heldUntil?: string;
  /** Why a machine that has been deleting for long cannot finish. */
  stalled?: string;
  /** Why the last request to forget the machine was refused. */
  forgetRefused?: string;
  addresses?: string[];
  created: string;
  /** The Talos release its node runs, on a Talos cluster. */
  talos?: string;
  /** Opens its VM's console in Proxmox VE, for a user who may use it. */
  console?: string;
  /** Set when the user may reboot its VM. */
  reboot?: boolean;
}

/** A section of the health page from one source: what was read, or why it was not. */
export interface HealthSection<T> {
  items: T[];
  error?: string;
  /** The list stopped at the interface's limit. */
  truncated?: boolean;
}

export type Severity = "error" | "warning" | "progress";

/** A silence on a cluster or node: its end time, or for the change run under way. */
export interface Silence {
  until?: string;
  change?: boolean;
  auto?: boolean;
}

export interface Attention {
  severity: Severity;
  /** Set when the item is about a silenced cluster or node, so it counts for nothing. */
  silenced?: Silence;
  /** The part of the page with the details. */
  section: string;
  what: string;
  message?: string;
  since?: string;
  /** Alertmanager's name for the alert the item is about. */
  fingerprint?: string;
  pod?: { namespace: string; name: string };
  /** The Cluster API machine the item is about, which the machines view acts on. */
  machine?: string;
  /** The version whose findings Upgrade anyway accepts, on a skipped automatic upgrade. */
  accept?: string;
  /** The page that says how to fix the item. */
  docs?: string;
  /** A command to run, shown as code under the message. */
  command?: string;
}

export interface HealthVM {
  id: number;
  node: string;
  status: string;
  /** The share of its cores in use, from 0 to 1. */
  cpu: number;
  cores: number;
  memory: number;
  maxMemory: number;
  /** Seconds. */
  uptime: number;
  /** The CPU load of the last hour, a point a minute. null where it did not run. */
  load?: (number | null)[];
}

/** A node's memory in use and where the figure comes from. */
export interface MemoryUse {
  used: number;
  max: number;
  source: string;
}

export interface HealthNode {
  name: string;
  silenced?: Silence;
  machine?: string;
  role: "control-plane" | "worker";
  pool?: string;
  /** Whether the node was read inside the cluster. The fields up to pods need it. */
  joined: boolean;
  memoryUse?: MemoryUse;
  ready: boolean;
  /** Not ready for longer than starting or rebooting takes: a fault, not work under way. */
  down?: boolean;
  /** Its kubelet stopped reporting. */
  silent?: boolean;
  since?: string;
  message?: string;
  pressure?: string[];
  unschedulable?: boolean;
  /** Its machine is being deleted, so its cordon and going down are expected. */
  leaving?: boolean;
  taints?: string[];
  kubelet?: string;
  /** Millicores the pods on it ask for, of what it offers. */
  cpu?: { requested: number; allocatable: number };
  /** Bytes the pods on it ask for, of what it offers. */
  memory?: { requested: number; allocatable: number };
  pods: number;
  vm?: HealthVM;
}

export interface UnwellPod {
  namespace: string;
  name: string;
  node?: string;
  severity: Severity;
  reason: string;
  message?: string;
  restarts: number;
  since?: string;
  /** The unwell container first. */
  containers: string[];
}

export interface PendingVolume {
  namespace: string;
  name: string;
  storageClass?: string;
  since: string;
}

export interface AddonRelease {
  name: string;
  release: string;
  namespace?: string;
  chart: string;
  version?: string;
  status: string;
  revision?: number;
  ready: boolean;
  message?: string;
  since?: string;
}

export interface PoolState {
  name: string;
  desired: number;
  ready: number;
  available: number;
  upToDate: number;
  rollingOut: boolean;
  message?: string;
  autoscaling?: Autoscaling;
  /** Set when the autoscaler of an autoscaled pool does not run, with why. */
  autoscalerDown?: string;
}

export interface HealthCheck {
  name: string;
  expected: number;
  healthy: number;
  /** Whether it may replace machines now. It stops when too many fail. */
  allowed: boolean;
  message?: string;
  remediating?: string[];
}

export interface HealthEvent {
  source: "workload" | "management" | "mixed";
  type: string;
  reason: string;
  message: string;
  object: string;
  count: number;
  /** When the event was first seen, which is where it stands in a run's events. */
  first?: string;
  last: string;
  /** What the reporter was doing, as Kubehenge's controller names its runs. */
  action?: string;
  /** The events of a settling node that this line stands for, newest first. */
  folded?: HealthEvent[];
}

/** One thing a user did, or tried, through the interface. */
export interface ActivityEntry {
  /** Which of the user's assistants did it. */
  assistant?: string;
  at: string;
  user: string;
  what: string;
  /** namespace/name */
  cluster?: string;
  failed?: boolean;
  details?: Record<string, string>;
  /** The settings' values too long for details. */
  changes?: ValueChange[];
  /** How many more settings changed than changes holds. */
  more?: number;
}

/** A value of a setting, as it was and is. */
export interface ValueChange {
  name: string;
  was: string;
  is: string;
  cut?: boolean;
}

/** Who did what through the interface, and the management cluster's events, newest first. */
export interface Activity {
  since: string;
  entries: ActivityEntry[];
  error?: string;
  events: HealthSection<HealthEvent>;
}

/** How one cluster stands, as its health page sums it up, for the fleet. */
export interface FleetHealth {
  namespace: string;
  name: string;
  read: string;
  verdict: ClusterHealth["verdict"];
  workload?: string;
  /** The worst few items needing attention, the worst first. */
  attention: Attention[];
  silenced?: Silence;
  /** How many more there are. */
  more?: number;
  /** How many warnings and errors there are in all. */
  problems?: number;
  failingPods?: number;
  /** Absent for a cluster without backups, or whose backups could not be read. */
  backups?: { last?: string };
}

/** A piece of work that runs on its own once started, with how far it is or what went wrong. */
/** ProblemRequest is a failure to report: the step that failed and its error. */
export interface ProblemRequest {
  step: string;
  error: string;
}

/** ProblemOutcome is the cause Kubehenge found, or else the address of the bug form prefilled. */
export interface ProblemOutcome {
  cause?: { what: string; fix: string };
  url?: string;
}

export interface RunInfo {
  id: string;
  kind:
    | "management-cluster"
    | "template"
    | "template-refresh"
    | "appliance-upgrade"
    | "etcd-snapshot"
    | "etcd-restore"
    | "backup"
    | "restore"
    | "change";
  namespace?: string;
  cluster?: string;
  /** The Kubernetes versions a change of version goes from and to. */
  from?: string;
  to?: string;
  what: string;
  /** A stalled change is still under way, but its machines have stopped coming. */
  state: "running" | "stalled" | "succeeded" | "failed";
  phase?: string;
  by?: string;
  started?: string;
  finished?: string;
  /** The first thing that went wrong, or what holds a stalled run up. */
  error?: string;
  /** The steps the run takes, where it reports them. */
  steps?: RunStep[];
  /** What a change of a cluster sets. */
  settings?: string[];
  /** For a run of the management cluster, which one it was. */
  action?: "apply" | "remove" | "etcd-restore";
  /** A restore's and a template build's choices, for starting it again. */
  restore?: RestoreRequest;
  template?: TemplateRequest;
  /** The snapshot an etcd restore restores. */
  snapshot?: string;
  /** The release an upgrade of the appliance upgrades to. */
  release?: string;
  /** Where the events of a run that keeps no log of its own begin. */
  eventsSince?: string;
}

/** A step of a run, and how far it has come. */
export interface RunStep {
  name: string;
  state: "done" | "running" | "waiting" | "failed";
  detail?: string;
  /** When the step was done, if it says. */
  at?: string;
  /** In what order the step takes its machines. */
  how?: string;
  /** The machines the step concerns. */
  machines?: RunMachine[];
}

/** A machine a step of a change concerns, new or left from before it. */
export interface RunMachine {
  name: string;
  role: "control-plane" | "worker";
  pool?: string;
  /** The Proxmox VE node and VM ID of its VM, where the user may see the VM. */
  proxmoxNode?: string;
  vmid?: number;
  console?: string;
  state: string;
  /** What keeps it from being ready, or from being gone. */
  waiting?: string;
  since: string;
}

/** An alert firing in a cluster's Alertmanager, neither silenced nor inhibited. */
export interface FiringAlert {
  name: string;
  /** The name in plain words. */
  title: string;
  severity: "error" | "warning";
  namespace?: string;
  summary?: string;
  since: string;
  /** Alertmanager holds it back under a silence, whoever made it. */
  silenced?: boolean;
}

export interface ClusterHealth {
  read: string;
  verdict: "healthy" | "changing" | "degraded" | "unreachable";
  attention: Attention[];
  /** Why nothing from inside the cluster shows, when nothing does. */
  workload?: string;
  nodes: HealthSection<HealthNode>;
  pods: HealthSection<UnwellPod>;
  volumes: HealthSection<PendingVolume>;
  addons: HealthSection<AddonRelease>;
  pools: HealthSection<PoolState>;
  clusterConditions: Condition[];
  controlPlane: { kind?: string; conditions: Condition[]; error?: string };
  healthChecks: HealthSection<HealthCheck>;
  events: HealthSection<HealthEvent>;
  /** The alerts firing in the cluster, for a cluster with the monitoring add-on. */
  alerts?: HealthSection<FiringAlert>;
  /** Why the nodes show no figures from Proxmox VE, when they show none. */
  vms?: string;
  /** Whether the user may read the pods' logs here: Sys.Modify on the cluster's pool. */
  logs: boolean;
}

/** The end of a finished backup's or restore's log, as Velero keeps it in the target. */
export interface VeleroLog {
  lines: string[];
  /** The log has lines before these. */
  more?: boolean;
}

export interface PodLogs {
  container: string;
  /** The lines are from the container's last run, as a crash-looping one has none of its own yet. */
  previous: boolean;
  lines: string[];
}

/** The end of one log a node wrote as it booted: cloud-init's, a unit's journal, the kernel's or a Talos service's. */
export interface BootLogSection {
  name: string;
  lines?: string[];
  /** Why this log could not be read. */
  error?: string;
}

/** A machine's boot log, as the controller last read it, and whether it is asked to read it again. */
export interface BootLog {
  asked: boolean;
  log?: {
    read: string;
    /** Why none of its logs could be read. */
    error?: string;
    sections?: BootLogSection[];
  };
}

/** What VMs use of what they have: CPU in cores, the rest in bytes. */
export interface Usage {
  cpu: number;
  cores: number;
  memory: number;
  maxMemory: number;
  disk: number;
}

export interface Cluster {
  namespace: string;
  name: string;
  class: string;
  distribution: string;
  version: string;
  /** The version the cluster runs now, while it upgrades to `version`. */
  running?: string;
  /** Counts the changes to the cluster's settings. A change is made against the one it was shown. */
  generation: number;
  /** Cluster API has stopped reconciling it: nothing upgrades, renews certificates or replaces machines. */
  paused?: boolean;
  /** Set while the whole cluster is silenced. */
  silenced?: Silence;
  /** A change run is under way, which a silence may last for. */
  changing?: boolean;
  created: string;
  createdBy?: string;
  autoUpgraded?: string;
  deleting: boolean;
  phase: string;
  available: boolean;
  /** The error Kubehenge's controller last met on the cluster, until a reconcile succeeds. */
  controllerError?: string;
  /** The worst its machines report while they have stopped coming. */
  stalled?: string;
  conditions: Condition[];
  endpoint?: string;
  pods?: string[];
  services?: string[];
  controlPlane: Replicas;
  workers: Replicas;
  workerPools: WorkerPool[];
  /** The control planes' own timeouts. Those absent are the class's. */
  controlPlaneTimeouts?: NodeTimeouts;
  variables: Record<string, unknown>;
  pool: string;
  allowed: { change: boolean; kubeconfig: boolean };
  /** The actions that cannot start now, each with why in a few words. See blocked.ts. */
  blocked?: Blocked;
  machines?: Machine[];
  /** The Proxmox VE nodes the cluster's VMs run on, in the fleet list. */
  hosts?: string[];
  /** Absent where Proxmox VE does not tell. */
  usage?: Usage;
  /** The Proxmox VE nodes holding the cluster's volumes on node-local storage. Each needs a worker. */
  volumeNodes?: string[];
  /** The cluster's name in the shared Headlamp. */
  headlamp?: string;
  /** The add-ons' web interfaces served at a host name. */
  webInterfaces?: { name: string; url: string }[];
  /** How each peer the cluster lists for Cluster Mesh stands, while it is on. */
  mesh?: MeshPeer[];
  /** Which template builds the nodes run and when they next move. Absent for Talos. */
  nodeImage?: NodeImage;
  /** The operating system the nodes run. Absent for Talos. */
  nodeOS?: NodeOS;
  /** The deploy key and the repository host's keys Kubehenge made for the cluster's GitOps. */
  gitops?: GitOpsKeys;
  /** How a Talos cluster's nodes stand with its Talos release. */
  talos?: TalosStatus;
  /** The add-on chart changes that wait for the upgrade window, while any do. */
  addonChanges?: AddonChanges;
  /** The sizes of the etcd databases, once the controller has read them. */
  etcd?: EtcdSizes;
  /** The last recovery of the control plane from a stalled roll: etcd reset to one machine's own. */
  recovery?: EtcdRestoreStatus;
  /** What the cluster's deletion waits on, while it is being deleted, since deletedAt. */
  deletion?: DeletionStatus;
  deletedAt?: string;
}

/** DeletionStatus is what a cluster's deletion waits on, and what abandoning it leaves behind. */
export interface DeletionStatus {
  waiting?: { kind: string; name: string; finalizers?: string[]; reason?: string }[];
  /** What abandoning the deletion would leave behind, should it not finish. */
  mayLeave?: string[];
  /** When the controller took up the abandonment. */
  abandoned?: string;
  leftBehind?: string[];
}

/** A Talos cluster's nodes, upgraded in place to its Talos release one at a time. */
export interface TalosStatus {
  /** The release the nodes are upgraded to. */
  version: string;
  /** The release new machines boot first, before their upgrade. */
  image?: string;
  /** The node under way, as "<node> to <release> since <time>[, rebooted at <time>]". */
  upgrading?: string;
  /** The last node done, as "<node> to <release> at <time>". */
  upgraded?: string;
  /** The node that failed, as "<node> to <release> at <time>: <why>", which holds the rest. */
  failed?: string;
  /** Why the next control-plane node waits: its reboot would cost etcd its quorum. */
  waiting?: string;
  /** What holds the node under way before its reboot: pods a disruption budget keeps, or StatefulSets short of replicas. */
  held?: string;
}

/** One etcd member as the controller last read it. */
export interface EtcdMember {
  name: string;
  leader?: boolean;
  learner?: boolean;
  /** The database file's size, and the part of it that holds data, in bytes. */
  dbSize: number;
  dbSizeInUse: number;
  /** The database as a whole percent of the limit, rounded as the warning rounds it. */
  quotaPercent?: number;
  alarms?: string[];
  errors?: string[];
}

/** What the controller last read of a cluster's etcd members, and its last defragmentation. */
export interface EtcdSizes {
  read: string;
  quotaBytes: number;
  members: EtcdMember[];
  error?: string;
  warning?: string;
  defrag?: { at: string; members: string[]; error?: string };
  /** A defragmentation asked for that the controller has not yet run. */
  requested?: boolean;
}

/** The Talos releases a cluster can start on, be upgraded to, and have a template made of. */
export interface TalosReleases {
  /** The releases the template pool has a template of, newest first. */
  templates: string[];
  /** The newest pinned release of each minor version, newest first. */
  releases: string[];
  /** The release templates are made of unless another is asked for. */
  default: string;
  /** The Kubernetes minor versions each release runs, such as "1.36", oldest first. */
  kubernetes: Record<string, string[]>;
  /** Why releases is empty. */
  error?: string;
}

/** The VM template builds a cluster's nodes are cloned from. */
export interface NodeImage {
  /** The nodes move to new builds inside the upgrade window. */
  refreshes: boolean;
  /** The nodes run the newest builds offered by then. */
  since: string;
  builds: { template: string; build: string; built: string }[];
  /** The last refresh, as "<build> to <build> at <time>". */
  last?: string;
  /** The coming refresh: the build it takes, none while it is not built yet, and its earliest start. */
  next?: { build?: string; due: string };
  /** A newer build the nodes leave out, as its kernel is older than the previous one's. */
  skipped?: string;
}

/** What the controller made for a cluster's GitOps: public halves and fingerprints only. */
export interface GitOpsKeys {
  deployKey?: string;
  deployKeyFingerprint?: string;
  /** The repository URL the deploy key was made for. */
  deployKeyUrl?: string;
  hostKeys?: string[];
  /** What the host presents now in place of hostKeys. */
  newHostKeys?: string[];
  keyState?: string;
}

/** A cluster's deploy key and whether the repository's host takes it: accepted, waiting or unknown. */
export interface DeployKeyState {
  deployKey: string;
  deployKeyFingerprint: string;
  state: "accepted" | "waiting" | "unknown";
  problem?: string;
}

/** A cluster another lists to link with in a Cluster Mesh. refused says why the two are not linked. */
export interface MeshPeer {
  name: string;
  refused?: string;
}

/** An OpenID Connect provider a cluster's API server accepts ID tokens from. */
export interface OIDCProvider {
  issuerURL: string;
  clientID: string;
  usernameClaim?: string;
  usernamePrefix?: string;
  groupsClaim?: string;
  groupsPrefix?: string;
  scopes?: string[];
  certificateAuthority?: string;
}

export interface Storage {
  storage: string;
  node: string;
  shared: boolean;
  content: string[];
  /** Whether Proxmox VE reports it available on the node. */
  active: boolean;
  avail: number;
  total: number;
  usable: boolean;
  /** The storage plugin, such as lvm, lvmthin, zfspool, rbd, dir or nfs. Absent where Proxmox VE did not say. */
  type?: string;
  /** Whether a ZFS pool allocates a disk's space on write. */
  sparse?: boolean;
  /** How a storage that keeps files lays out a new disk: off, metadata, falloc or full. Absent is off. */
  preallocation?: string;
}

export interface PveNode {
  node: string;
  /** Whether the node is a cluster member that answers calls forwarded to it. */
  online: boolean;
  /** Why a member of the cluster does not answer them, such as `HTTP 596: certificate verify failed`. */
  fault?: string;
  /** Memory in use and in all, in bytes, while the node is online. */
  memory?: number;
  maxMemory?: number;
}

/** HARule is an enabled HA node-affinity rule of Proxmox VE, offered as a place for a cluster. */
export interface HARule {
  rule: string;
  comment?: string;
  nodes: string[];
  negative?: boolean;
  strict?: boolean;
  /** The nodes the user sees that the rule keeps to: its own, or every other one for a negative rule. */
  allowed: string[];
}

/** Whether Proxmox VE's datacenter firewall is on. "unknown" to a user without Sys.Audit on /. */
export interface DatacenterFirewall {
  state: "on" | "off" | "unknown";
}

export interface HARules {
  /** Whether the user may read the rules, which takes Sys.Audit on /, or is offered them. */
  readable: boolean;
  /** The rules are offered by Kubehenge, as an administrator allowed: their names and nodes only. */
  offered?: boolean;
  rules: HARule[];
}

export interface Bridge {
  bridge: string;
  node: string;
  vlanAware: boolean;
  comment?: string;
  /** The node's own IPv4 address on the bridge, like 192.0.2.5/24, and its gateway, where it has them. */
  cidr?: string;
  gateway?: string;
  /** The same for IPv6, like 2001:db8::5/64. */
  cidr6?: string;
  gateway6?: string;
  /** The bridge's MTU where a node lists one: the nodes' interface MTU cannot exceed it. */
  mtu?: number;
  /** The SDN zone of a VNet, which a node's own bridge lacks. */
  zone?: string;
  /** The VNet's display name. */
  alias?: string;
  usable: boolean;
}

/**
 * FreeAddresses are free addresses on the nodes' network for a new cluster, the endpoint's and a
 * range for its nodes, and which of the addresses checked a host answers on. Network is the one
 * searched. It is missing where nothing was probed.
 */
export interface FreeAddresses {
  network?: string;
  endpoint?: string;
  addresses?: string;
  /** Nodes were asked for and the network has no free run for them. */
  full?: boolean;
  /** The same for the IPv6 network, with an IPv6 family asked for. */
  network6?: string;
  endpoint6?: string;
  addresses6?: string;
  full6?: boolean;
  answering: string[];
}

/** CreateCheck is a new cluster the API server checked without creating it, as YAML to apply. */
export interface CreateCheck {
  manifest: string;
  warnings?: string[];
}

/** NodeDNS is how a Proxmox VE node resolves names: its DNS servers, and its search domain, empty where it has none. */
export interface NodeDNS {
  servers: string[];
  search: string;
}

export interface ManagementSettings {
  /** Proxmox VE nodes the management cluster's VMs are placed on in turn. */
  nodes: string[];
  imageDatastore: string;
  vmDatastore: string;
  bridge: string;
  vlan?: number;
  /** The management VMs' interface MTU. Absent: the bridge's. */
  mtu?: number;
  /** The address families, the primary one first. Absent: IPv4 alone. */
  ipFamilies?: string[];
  /** The IPv4 node addresses and gateway, empty without IPv4. */
  nodeAddresses: string[];
  apiAddress: string;
  gateway: string;
  /** The IPv6 node addresses and gateway, set with IPv6. */
  nodeAddressesIPv6?: string[];
  gatewayIPv6?: string;
  dnsServers: string[];
  /** Domains appended to a name without dots, on the nodes and in the clusters' network. */
  searchDomains?: string[];
  /** NTP servers for the nodes. Unset keeps Talos's default ones. */
  timeServers?: string[];
  workloadDatastores: string[];
  workloadBridges: string[];
  bootstrapDatastore: string;
  registryMirrors?: Record<string, string[]>;
  /**
   * Mirrors of the Helm charts by repository host. A mirror serves the same charts under the same
   * digests. The authority is PEM, for mirrors the usual authorities do not sign.
   */
  chartRepositories?: { mirrors?: Record<string, string>; caBundle?: string };
  /**
   * The mirror RKE2 and k3s nodes download their release from in place of GitHub, on GitHub's
   * paths. The authority is PEM, for a mirror the usual authorities do not sign.
   */
  releaseMirror?: { url?: string; caBundle?: string };
  /**
   * The PEM authority of the site's private CA. Every connection that names none of its own trusts it.
   */
  siteCA?: string;
  /** Derived by the server from siteCA, with copies of its roots under the names the hosts' chains give them. Read only. */
  siteBundle?: string;
  /** The IANA time zone of schedules that name none. Empty, UTC. */
  timeZone?: string;
  /** The VM IDs of new clusters' VMs and the VM templates, both ends included. Unset, the next free ID. */
  workloadVMIDRange?: { start: number; end: number };
  /**
   * The proxy downloads go through. The address has no credentials. The server never sends the
   * password, only passwordSet. Sent back, an empty password keeps the saved one and clearPassword
   * removes it.
   */
  proxy?: {
    url: string;
    user?: string;
    password?: string;
    passwordSet?: boolean;
    clearPassword?: boolean;
    noProxy?: string[];
    caBundle?: string;
  };
  controllerImage?: string;
  podSubnets?: string[];
  serviceSubnets?: string[];
  clusterOIDC?: OIDCProvider[];
  /** Proxmox VE HA keeps the clusters' control-plane VMs on separate nodes. */
  proxmoxHA?: boolean;
  /** Those who may create or change a cluster are offered the HA rules' names and nodes without Sys.Audit on /. */
  offerHARules?: boolean;
  backupTargets?: BackupTarget[];
  /** The controller restores clusters' etcd through the Proxmox VE guest agent. */
  etcdRestore?: boolean;
  /** The weekly build of the node OS VM templates. Absent, it runs with its defaults. */
  templateRefresh?: TemplateRefreshSettings;
  /** Clusters have the cloud controller manager's HA rule labels unless they switch them off, with Sys.Audit on / for their token. Absent, they have them. */
  clusterSysAudit?: boolean;
  /** Kubehenge's controller reads nodes' boot logs through their guest agents, with VM.GuestAgent.FileRead and VM.GuestAgent.Audit. Absent, it does. */
  nodeBootLogs?: boolean;
  /** The management cluster's API server logs the changes people make, which the activity page shows. */
  apiAuditLog?: boolean;
  /** More namespaces the interface creates and manages clusters in, beside its own. */
  extraClusterNamespaces?: string[];
  /** The shared Headlamp signs those who may download a cluster's kubeconfig in as cluster-admin. */
  headlampSignIn?: boolean;
  /** The shared Headlamp offers its Helm app catalog and Prometheus charts, with each user's own credentials. */
  headlampActions?: boolean;
}

/** When and where the node OS VM templates are built again. Empty fields take the defaults. */
export interface TemplateRefreshSettings {
  enabled: boolean;
  weekday?: string;
  time?: string;
  timeZone?: string;
  storage?: string;
  /** The Proxmox VE node the build VM runs on. Empty: the first management node. */
  node?: string;
  creatorBuilds?: boolean;
  /** Unset is on. */
  kubeadmPatches?: boolean;
}

/** An S3 store clusters back up to, each under a folder of its own beneath the prefix. */
export interface BackupTarget {
  name: string;
  /** The store's https:// URL, or http:// with allowHTTP. None for AWS S3 itself. */
  endpoint?: string;
  bucket: string;
  region?: string;
  prefix?: string;
  caCertificate?: string;
  /** Keeps the AWS SDK from sending the checksums some stores refuse. */
  noChecksums?: boolean;
  noSSEC?: boolean;
  allowHTTP?: boolean;
}

/** A backup Velero made of a cluster, or is making. */
export interface BackupRun {
  name: string;
  phase: string;
  /** Made by the schedule, rather than asked for. */
  scheduled: boolean;
  /** The Proxmox VE user who asked for it. */
  by?: string;
  started?: string;
  completed?: string;
  expires?: string;
  items: number;
  total: number;
  warnings: number;
  errors: number;
  failure?: string;
  /** Why Velero refused it before it began. */
  refused?: string[];
  /** The cluster whose backup it is, when it is not this cluster's own. */
  from?: string;
  /** Set from the moment its deletion is asked for until Velero has deleted it. */
  deleting?: boolean;
  /** Why Velero did not delete it when last asked to. */
  deleteErrors?: string[];
}

/** A restore of one of a cluster's backups, with how far its volumes have come. */
export interface RestoreRun {
  name: string;
  backup: string;
  phase: string;
  by?: string;
  /** The namespaces it brings back. None for every one. */
  namespaces?: string[];
  excludedNamespaces?: string[];
  /** The kinds it brings back. None for every one. */
  resources?: string[];
  excludedResources?: string[];
  /** Whether the volumes' data comes back too. */
  volumeData: boolean;
  /** The cluster whose backup it restores, when it is not this cluster's own. */
  from?: string;
  started?: string;
  completed?: string;
  items: number;
  total: number;
  warnings: number;
  errors: number;
  failure?: string;
  /** Why Velero refused it before it began. */
  refused?: string[];
  volumes: number;
  volumesDone: number;
  bytesDone: number;
  bytesTotal: number;
}

/** A cluster whose backups this one reads, as its Velero's location for them stands. */
export interface BackupSource {
  cluster: string;
  /** Available once Velero reaches the location. */
  phase?: string;
  message?: string;
  /** Whether the volumes' data of its backups can be restored here. */
  volumeData: boolean;
}

/** What the backups view shows of a cluster. */
export interface ClusterBackups {
  enabled: boolean;
  target?: string;
  /** False while Velero cannot be read, with the reason in message. */
  reachable: boolean;
  message?: string;
  /** The actions Velero's not answering keeps from starting now. */
  blocked?: Blocked;
  /** The backup location's phase: Available once Velero reaches the target. */
  location?: string;
  locationMessage?: string;
  lastBackup?: string;
  backups: BackupRun[];
  restores: RestoreRun[];
  sources: BackupSource[];
  /** What the health page says of the backups: overdue, or the last one failing. */
  attention: Attention[];
  /** VM.Allocate on the cluster's pool. */
  canBackUp: boolean;
  canDelete: boolean;
  /** Sys.Modify on the cluster's pool. */
  canRestore: boolean;
}

/** A restore's warnings, or its errors, by where they arose. */
export interface RestoreMessages {
  velero: string[];
  cluster: string[];
  namespaces: { namespace: string; messages: string[] }[];
  /** How many more there are than are carried. */
  more?: number;
}

/** What a restore is asked for. The lists left empty bring back every namespace and kind. */
export interface RestoreRequest {
  backup: string;
  namespaces?: string[];
  excludedNamespaces?: string[];
  resources?: string[];
  excludedResources?: string[];
  /** Unset brings the volumes' data back. */
  volumeData?: boolean;
}

/** What a finished restore left in its results. */
export interface RestoreResults {
  warnings: RestoreMessages;
  errors: RestoreMessages;
}

/** An etcd snapshot of a cluster, as it is stored in the target. */
export interface EtcdSnapshot {
  name: string;
  time: string;
  kubernetesVersion?: string;
  distribution?: string;
  revision?: number;
  etcdVersion?: string;
  /** Of the snapshot before it was encrypted. */
  sha256?: string;
  size?: number;
  storedSize?: number;
}

/** A removed cluster whose etcd snapshots the backup volume still keeps. */
export interface RemovedCluster {
  namespace: string;
  name: string;
  snapshots: EtcdSnapshot[];
  /** Set while the cluster's backup keys, which the snapshots open with, are kept. */
  keys: boolean;
}

/** How the management cluster's etcd is backed up. */
export interface ManagementBackupSettings {
  target: string;
  everyHours: number;
  keep: number;
  by?: string;
  since?: string;
  /** Public age keys every cluster spec's Secrets are also sealed to, so an offline key opens them. */
  specRecipients?: string[];
}

/** The management cluster's etcd backups, and the targets they may go to. */
export interface ManagementBackups {
  /** specWarning is set by an import whose export is older than the last spec key replacement. */
  specWarning?: string;
  /** specsUnstored are the clusters whose specs could not be stored. */
  specsUnstored?: SpecsUnstored;
  /** unreadableSpecs are the stored specs a key replacement left alone because no known key opens them. */
  unreadableSpecs?: string[];
  settings?: ManagementBackupSettings;
  last?: EtcdSnapshot;
  next?: string;
  error?: string;
  failed?: string;
  taking?: boolean;
  targets: string[];
  keysStored: boolean;
  /** The key is the target's. lastKey tells that only the copy of it is at hand. */
  followsTarget?: boolean;
  lastKey?: boolean;
  /** The targets with a stored key. */
  targetKeys?: string[];
  /** Stands while the management cluster's etcd is not backed up. */
  warning?: { dismissal?: { by: string; at: string; until: string } };
  /** Set when no export of the appliance's state was taken since its backup settings changed. */
  exportDue?: boolean;
  exportedAt?: string;
  /** Set once the appliance holds the recovery key that opens the specs' Secrets. */
  specKey?: boolean;
  /** Set while the appliance can hand out a key that opens snapshots. */
  snapshotKey?: boolean;
  /** Set while a replaced recovery key waits for the last spec to be re-sealed. */
  specKeyPending?: boolean;
  /** The backups on the management cluster's own volume, which need no settings. */
  volume?: {
    claim: string;
    last?: EtcdSnapshot;
    next?: string;
    error?: string;
    failed?: string;
    copy?: { snapshot?: string; bytes: number; cap: number; error?: string };
    export?: { name: string; time: string; bytes: number };
    /** Set where one Proxmox VE host's loss can take the volume. */
    sharesHost?: boolean;
  };
  /** Where the backups are, when the last ran and why one failed. */
  summary?: BackupSummary;
}

export interface ManagementSnapshots {
  snapshots: EtcdSnapshot[];
  error?: string;
}

export interface ManagementBackupRequest {
  target: string;
  everyHours: number;
  keep: number;
  /** Both empty keep a key of the backups' own, or take the target's where there is none. */
  accessKeyID: string;
  secretAccessKey: string;
  useTargetKey?: boolean;
  passphrase: string;
  specRecipients?: string[];
}

export type EtcdRestorePhase =
  | "Preparing"
  | "Fetching"
  | "Stopping"
  | "Restoring"
  | "Starting"
  | "Replacing"
  | "Succeeded"
  | "Failed";

/** How a restore of a cluster's etcd went, or is going. */
export interface EtcdRestoreStatus {
  /** The snapshot restored. Absent when etcd is reset to a control-plane machine's own. */
  snapshot?: string;
  by?: string;
  requestedAt: string;
  phase: EtcdRestorePhase;
  /** etcd is reset to the database of machine, the way out of a single control plane's stalled roll. */
  reset?: boolean;
  /** The cluster's API answered, so etcd had its quorum and the other machines were only replaced. */
  answered?: boolean;
  /** The control-plane machine etcd is restored on, and its node. */
  machine?: string;
  node?: string;
  /** The other control-plane machines, replaced once etcd is back. */
  replaced?: string[];
  /** The snapshot of etcd as it was, taken into the target before the restore stopped or wiped any of it. */
  before?: string;
  /** Why no snapshot of etcd as it was could be taken. */
  noBefore?: string;
  message?: string;
  started: string;
  finished?: string;
}

/** What the backups view shows of a cluster's etcd snapshots. */
export interface ClusterEtcdSnapshots {
  enabled: boolean;
  target?: string;
  schedule?: string;
  timeZone?: string;
  keep?: number;
  /** Set while RKE2's or k3s's servers also upload snapshots of their own to the target. */
  distributionUpload?: boolean;
  last?: EtcdSnapshot;
  condition?: Condition;
  /** A snapshot asked for has not been taken yet. */
  requested: boolean;
  /** Set once a first snapshot is past due and none is there. */
  overdue?: boolean;
  snapshots: EtcdSnapshot[];
  message?: string;
  restore?: EtcdRestoreStatus;
  restoring: boolean;
  /** The controller restores through the guest agent, or a Talos cluster's Talos API. Otherwise the steps are done by hand. */
  automatic: boolean;
  /** VM.Allocate on the cluster's pool. */
  canSnapshot: boolean;
  /** Sys.Modify on the cluster's pool. */
  canRestore: boolean;
}

/** One step of restoring a cluster's etcd by hand. */
export interface EtcdRestoreStep {
  title: string;
  /** Where the command runs: a node, or wherever kubectl reaches the management cluster. */
  where: string;
  command: string;
}

/** The steps that restore a cluster's etcd by hand, from a snapshot or from a control-plane machine's own. */
export interface EtcdRestorePlan {
  snapshot?: EtcdSnapshot;
  distribution: string;
  steps: EtcdRestoreStep[];
  replaced?: string[];
}

/** How a cluster's control plane is recovered from a stalled roll: by the controller, or by hand with the plan's steps. */
export interface ControlPlaneRecovery {
  automatic: boolean;
  plan?: EtcdRestorePlan;
}

export interface Job {
  user: string;
  /** A run the appliance started on its own, as user, in an automatic upgrade. */
  automatic?: boolean;
  kind?: "apply" | "remove" | "template" | "etcd-restore";
  started: string;
  finished?: string;
  state: "running" | "succeeded" | "failed";
  error?: string;
  /** Set when the run was refused for a state older than the management cluster's. */
  stale?: StaleState;
  /** What a removal could not delete, each with where to delete it. */
  leftBehind?: string[];
  // Null until the job writes its first line.
  log?: string[] | null;
  /** How many lines the whole log has, when log holds only the last of them. */
  lines?: number;
  /** The named parts of an apply or a removal and where each stands. Other runs have none. */
  stages?: JobStage[];
}

/** One named part of a run. For the part that changes resources, done of total have changed. */
export interface JobStage {
  name: string;
  state: "done" | "running" | "waiting" | "failed";
  done?: number;
  total?: number;
}

/** Where the interface's certificate came from. */
export type InterfaceCertificateSource = "installer" | "uploaded" | "self-signed" | "appliance-ca" | "acme";

/** The appliance's own CA, which administrators trust once. It may sign only for the names it permits. */
export interface ApplianceCA {
  subject: string;
  fingerprint: string;
  notAfter: string;
  permits: string[];
  pem: string;
}

/** How the ACME server checks that the appliance holds its name. */
export type ACMEProof = "tls-alpn-01" | "http-01" | "dns-01";

/** The ACME setting and how its order stands. It names which secrets are set and never holds one. */
export interface ACMEView {
  /** letsencrypt, letsencrypt-staging or an https address. */
  directory: string;
  email?: string;
  proof: ACMEProof;
  profile?: string;
  externalAccountBinding?: { keyID: string; hmacKeySet: boolean };
  directoryCASet: boolean;
  dnsProvider?: string;
  /** The names of the DNS provider's variables that have a value. */
  dnsCredentialsSet: string[];
  resolvers: string[];
  state: "ordering" | "issued" | "failing";
  /** Whether it stopped trying after a day of failures. */
  givenUp: boolean;
  error?: string;
  errorAt?: string;
  nextAttempt?: string;
  lastSuccess?: string;
  nextRenewal?: string;
  publicName?: string;
}

/** An ACME setting to save. A secret left empty keeps the one saved for the same key ID or provider. */
export interface ACMERequest {
  directory: string;
  proof: ACMEProof;
  email?: string;
  profile?: string;
  directoryCA?: string;
  externalAccountBinding?: { keyID: string; hmacKey: string };
  dnsProvider?: string;
  dnsCredentials?: Record<string, string>;
  resolvers?: string[];
}

/** The certificate the interface serves, as an administrator sees it. */
export interface InterfaceCertificate {
  source: InterfaceCertificateSource;
  subject: string;
  dnsNames?: string[];
  ipAddresses?: string[];
  issuer: string;
  notBefore: string;
  notAfter: string;
  /** SHA-256, upper case, separated by colons. */
  fingerprint: string;
  /** The subject of the certificate, then of each issuer above it. */
  chain: string[];
  incomplete: boolean;
  /** The issuer the chain lacks, when it is incomplete. */
  missingIssuer?: string;
  selfSigned: boolean;
  /** The CA a browser has to trust, for a chain no public CA vouches for. */
  trustedBy?: string;
  publicURL?: string;
  /** Whether the public URL's name leads to this appliance. Absent when it is not known. */
  publicNameResolves?: boolean;
  /** Whether the certificate is valid for the public URL's name or address. */
  publicNameCovered?: boolean;
  /** Why a stored certificate is not served, when one is not. */
  notServed?: string;
  /** False where the interface has nowhere to keep a change. */
  changeable: boolean;
  /** The ACME setting, when the certificate comes from ACME. */
  acme?: ACMEView;
  /** The appliance's own CA, once it has one. */
  applianceCA?: ApplianceCA;
}

/** The answer to a replacement: the new certificate, and those in the files that its chain leaves out. */
export interface InterfaceCertificateReplaced extends InterfaceCertificate {
  leftOut?: string[];
}

/** The apply this appliance's state is from, and the one the management cluster is at. */
export interface StaleState {
  local: number;
  cluster: number;
  /** The releases that wrote this state and the cluster's lease, set when both are known and differ. */
  localRelease?: string;
  clusterRelease?: string;
}

/** A backup target's key: whether one is stored, and the clusters it has not reached. */
export interface TargetKeyState {
  set: boolean;
  old?: string[];
  failing?: string[];
}

/** The keys a save of the settings stores, by target, null removing one. */
export type TargetKeyChanges = Record<string, { accessKeyID: string; secretAccessKey: string } | null>;

export interface SetupStatus {
  targetKeys?: Record<string, TargetKeyState>;
  appliance: boolean;
  ready: boolean;
  allowed: boolean;
  job?: Job;
  /** The appliance's actions that cannot start now, each with why. */
  blocked?: Blocked;
  settings?: ManagementSettings;
  /** Names the saved settings, which a save sends back so another's change is not undone unseen. */
  settingsStamp?: string;
  etcdRestoreOff?: boolean;
  etcdRestoreLeftOff?: boolean;
  /** Whether a Proxmox VE backup job includes the appliance. Absent when not known. */
  backup?: boolean;
  /** How long a browser sign-in lasts unused, and in all. */
  sessionIdleSeconds?: number;
  sessionMaxSeconds?: number;
  /** When the interface's certificate runs out. For administrators only. */
  certificateExpires?: string;
  /** When the management cluster's admin credentials run out. An apply renews them. */
  credentialsExpire?: string;
  /** The appliance's guest ID in Proxmox VE. For administrators only. */
  applianceVMID?: number;
  /** The appliance's addresses moved away from those its certificate is for. For administrators only. */
  addressMoved?: { from: string[]; to: string[] };
  /**
   * The appliance's disk is at least 80 % full, or its copy of the management backups nears its cap
   * or lacks room for the next. For administrators only.
   */
  diskFull?: { usedPercent: number; freeMiB: number; backupCopy?: { mib: number; capMiB: number } };
  /** The settings that were wrong and got their default, for administrators only. */
  settingWarnings?: string[];
  /** The Proxmox VE API's certificate goes unverified (--proxmox-insecure); for administrators only. */
  proxmoxInsecure?: boolean;
  /** An earlier run left its encrypted state. */
  resumes?: boolean;
  /** The actions that open the state ask for its passphrase. The appliance keeps the key otherwise. */
  passphrase?: boolean;
  /** An administrator requires a passphrase to open the state. */
  passphraseRequired?: boolean;
  /** The interface's token for the management cluster ran out, and only the state passphrase gets a new one. */
  tokenRefused?: boolean;
  /** Which release last applied the management cluster, and what applying this one changes. */
  upgrade?: ManagementUpgrade;
  /** The interface reads every API server's log as it is written. For administrators only. */
  activityFollows?: boolean;
  /** Where the saved Site CA is in force. Places whose state is unknown are left out. */
  siteCAPlaces?: SitePlace[];
  /** A management node that refused a host's certificate in the last failed run. */
  siteFault?: string;
  /** The Proxmox VE host's time servers, which the management cluster takes while the settings name none. */
  timeServers?: string[];
  /** The running management cluster's members and the nodes their VMs are on. */
  managementMembers?: ManagementMember[];
  /** The clusters being upgraded, changed or restored now, which an apply or restore would disturb. */
  busyClusters?: string[];
  /** By backup target, what backs up to it, which keeps it from being removed. */
  targetUsers?: Record<string, string[]>;
  /** The Proxmox VE host's proxy address, without credentials, offered as the proxy's default. */
  hostProxy?: string;
}

export interface ManagementMember {
  name: string;
  /** Where the VM is, empty where the member has none. */
  node?: string;
  /** The Proxmox VE cluster no longer lists the node. Left out where the session cannot read its members. */
  removed?: boolean;
}

export interface SitePlace {
  place: string;
  state: string;
}

/** How the management cluster itself is doing. For administrators only. */
export interface ManagementHealth {
  usage?: Usage;
  /** Whether its API answered. error says why not. */
  answers: boolean;
  /** The overall verdict, worked out by the server so that the CLI reads the same. */
  verdict: "Healthy" | "Degraded" | "Down" | "Not answering";
  error?: string;
  nodes?: { name: string; ready: boolean; message?: string; kubelet?: string; os?: string }[];
  /** Set while its etcd is not backed up. */
  backupWarning?: object;
  /** Its deployments: Cluster API's providers, Kubehenge's controller and the cluster's own. */
  controllers?: { namespace: string; name: string; ready: number; wanted: number }[];
  /** Whether the controller reaches the Proxmox VE API from inside the cluster. Unset until it has asked. */
  proxmox?: {
    ok: boolean;
    error?: string;
    blind?: string;
    /** The nodes online in the cluster that do not answer calls forwarded to them, each with Proxmox VE's reason. */
    unreachable?: { node: string; reason: string }[];
    /** Set while the node the controller talks to is in a cluster without quorum. */
    noQuorum?: boolean;
    /** The tokens that are refused, cannot verify the API's certificate or lack a privilege. */
    tokens?: {
      name: string;
      problem: "Refused" | "Certificate" | "Unreachable" | "Privileges";
      /** The cause, named as a cluster's health names it. */
      title: string;
      message: string;
    }[];
    checked: string;
  };
  /** How many of its control-plane nodes' etcd members are healthy. Unset where they cannot be read. */
  etcd?: { healthy: number; members: number };
  /** Information, not a fault: the saved Proxmox VE CA is the API's own certificate, so a renewal breaks the connection. */
  proxmoxNote?: string;
  /** Set while etcd's requests on the management cluster are often slower than a second: its storage is too slow. */
  slowStorage?: { share: number };
  /** VMs in Kubehenge's pools that no cluster owns. Nothing deletes them. */
  unowned?: {
    checked: string;
    vms: { vmid: number; name?: string; node?: string; pool: string }[];
  };
  /** Where the management backups are, when the last ran, and why the last one failed. */
  backups?: BackupSummary;
  specsUnstored?: SpecsUnstored;
}

export interface SpecsUnstored {
  clusters: string[];
  reason: string;
  since: string;
}

export interface BackupSummary {
  where: string[];
  last?: string;
  error?: string;
  /** Set while one Proxmox VE host's loss can take every backup: no bucket target is set. */
  sameHost?: boolean;
}

/** Whether a Proxmox VE node may be rebooted, or why not. */
export interface RebootAnswer {
  node?: string;
  ready: boolean;
  blocker?: string;
  /** A degraded cluster that does not hold this node back. */
  note?: string;
  /** The node does not answer, so nothing is known of what its reboot would break. */
  unknown?: boolean;
}

/** Whether Proxmox VE nodes may be rebooted: the whole, and each node by itself. */
export interface RebootReadiness {
  checked: string;
  ready: boolean;
  blocker?: string;
  nodes: RebootAnswer[];
  answer: RebootAnswer;
}

/** What the setup would run into: errors stop it, warnings do not. */
/** What saving a site CA does to the clusters that inherit it. */
export interface SiteCARoll {
  inherits: number;
  /** Clusters that replace their nodes at once. */
  now: number;
  /** Clusters that wait for their upgrade window, and the first time one opens. */
  windows: number;
  opens?: string;
  /** Clusters that wait for a free place among those rolling. */
  waiting: number;
  /** Clusters that take the management proxy. */
  proxied?: number;
}

/** A root a host presented that the Site CA lacks. */
export interface MissingRoot {
  /** Its common name, else its organisation, else its subject. */
  name: string;
  pem: string;
}

export interface SetupFindings {
  errors: string[];
  warnings: string[];
  missingRoots?: MissingRoot[];
  podRanges?: string[];
  serviceRanges?: string[];
}

/** A component of the management cluster whose version applying the appliance's release changes. */
export interface VersionChange {
  /** The module's name for it, such as talos or cluster_api. */
  component: string;
  from?: string;
  to?: string;
}

export interface ManagementUpgrade {
  /** The release that last applied the management cluster. */
  applied: string;
  /** The appliance's own release. */
  carried: string;
  behind: boolean;
  changes?: VersionChange[];
}

/** Whether the management cluster follows the appliance's upgrades on its own. */
export interface ManagementAutomatic {
  /** There is a management cluster to upgrade. */
  possible: boolean;
  on: boolean;
  by?: string;
  since?: string;
  /** The Proxmox VE user the runs act as. */
  user: string;
  /** The runs cannot open what was kept, as after a restore, until switched on again. */
  keyLost?: boolean;
  /** Proxmox VE no longer takes the kept token. Switching on again makes a new one. */
  refused?: boolean;
  /** Why the last apply could not switch them on. */
  failed?: string;
  /** Why a due run has not started. */
  waiting?: string;
  /** The storage the runs may write VM templates on, beyond the management cluster's own VMs. */
  imageStorage?: string;
  /** Why the token cannot be replaced now. */
  tokenBlocked?: string;
  /** The token a renewal left in Proxmox VE. */
  left?: string;
}

export type UpgradePolicy = "off" | "keep-machines" | "patch";

/** The Kubernetes versions a distribution offers: the newest of each minor, newest first. */
export interface Versions {
  /** What a new cluster may start on: the minor versions Kubernetes still patches. */
  versions: string[];
  /** The minor versions before, only the next step of a cluster already on one. */
  older?: string[];
  /** The one its publisher calls stable. */
  stable?: string;
  /** Why there are none to offer. The version is then typed in. */
  error?: string;
}

/** A VM template in Kubehenge's template pool. */
export interface VMTemplate {
  vmid: number;
  node: string;
  name: string;
  tags: string[];
  /** The template a build is one of. A Talos template's own name. */
  line: string;
  /** The build's tag and when it was made. Absent for a Talos template. */
  build?: string;
  built?: string;
  /** The newest build of its template. */
  newest?: boolean;
  /** Its kernel is older than the previous build's, so no cluster moves to it. */
  older?: boolean;
  /** A template whose tags name no line: no new machine is cloned from it. */
  unused?: boolean;
  /** The clusters that clone from it, comma separated. They keep it from being deleted. */
  inUse?: string;
  /** The operating system its machines run, such as AlmaLinux 10. Absent for a Talos template. */
  nodeOS?: string;
  /** What its clones carry over from it. Absent for a template made before this was recorded. */
  hardware?: TemplateHardware;
  /** What Roll out now does. Absent where no cluster clones from the line. */
  rollout?: TemplateRollout;
}

/** The clusters Roll out now moves to a build, and why it cannot start yet. */
export interface TemplateRollout {
  /** The clusters that move, as namespace/name. */
  clusters: string[];
  why?: string;
}

/** The VM options a template's clones keep. */
export interface TemplateHardware {
  cpuType: string;
  ssd: boolean;
  discard: boolean;
  ioThread: boolean;
  numa: boolean;
}

/** The weekly template build: its schedule, what was asked for, and how the last run went. */
export interface TemplateRefresh {
  weekday: string;
  time: string;
  timeZone: string;
  soakHours: number;
  creatorBuilds: boolean;
  next?: string;
  /** Builds asked for that have not started: "refresh", or a missing template. */
  requested: string[];
  last?: {
    state: "running" | "succeeded" | "failed";
    trigger?: string;
    started?: string;
    finished?: string;
    lines: string[];
    error?: string;
    log: string[];
  };
}

/** A template of the pool on a Proxmox VE node that is down, which leaves it out of the list. */
export interface DownTemplate {
  vmid: number;
  node: string;
  /** Absent where Proxmox VE has no name for a VM on a down node. */
  name?: string;
}

export interface Templates {
  templates: VMTemplate[];
  down?: DownTemplate[];
  /** Templates whose configuration could not be read. */
  unread?: DownTemplate[];
  /** The last template build. */
  job?: Job;
  /** The appliance's actions that cannot start now, each with why. */
  blocked?: Blocked;
  /** The weekly build, when it is on. */
  refresh?: TemplateRefresh;
  /** The node OSes templates can be built of, and those not released yet. */
  nodeOSes?: NodeOS[];
}

/** A pinned release, or one being checked before it is. */
export interface ReleasePin {
  version: string;
  /** SHA-256 of the release's checksum file. */
  file: string;
  /** SHA-256 of its install script. */
  script: string;
  by?: string;
  at?: string;
  /** A cluster that runs the release, which keeps its pin from being removed. */
  inUse?: string;
  /** Whether this Kubehenge ships other digests for the release. */
  differs?: boolean;
}

export interface ReleasePins {
  pins: ReleasePin[];
  /** Whether this interface can read a release to pin it. */
  checks: boolean;
}

/** Whether a cluster creator may have a missing template built, and which builds are under way. */
export interface TemplateBuilds {
  allowed: boolean;
  /** Request keys not started yet, such as rke2-almalinux-10, kubeadm-v1.37.1-almalinux-10 or talos-v1.14.4. */
  requested: string[];
  building: string[];
}

/** A cluster creator's request for a missing template. */
export interface TemplateBuildRequest {
  distribution: string;
  /** For kubeadm, whose templates are of one Kubernetes version each. */
  kubernetesVersion?: string;
  /** For Talos, whose templates are of one Talos release each. */
  talosVersion?: string;
  /** The node OS as one word, such as almalinux-10. Absent, the default. Talos is its own OS and takes none. */
  nodeOS?: string;
}

export interface TemplateRequest {
  distribution: "rke2" | "k3s" | "kubeadm" | "talos";
  kubernetesVersion?: string;
  talosVersion?: string;
  /** The node OS as one word, such as almalinux-10. Absent, the default. Talos is its own OS and takes none. */
  nodeOS?: string;
  node: string;
  storage: string;
  importStorage: string;
  isoStorage?: string;
  /** The hardware the clones keep. Absent, the line's newest build's, else the default. */
  cpuType?: string;
  ssd?: boolean;
  discard?: boolean;
  ioThread?: boolean;
  numa?: boolean;
}

/** What anyone is told of an upgrade, signed in or not. */
export interface UpgradeState {
  /** The release the server runs. */
  version: string;
  state: "idle" | "updating" | "failed";
  /** The release being upgraded to, when known. */
  to?: string;
  /** The updater's step, one of Upgrades.steps. */
  step?: string;
  /** Why a failed upgrade failed, and whether the release before it was put back. */
  error?: string;
  rolledBack?: boolean;
}

export interface Upgrades {
  /** False off an appliance, where the rest is empty. */
  appliance: boolean;
  version: string;
  available: string[];
  error?: string;
  /** The first look for releases is still going on. */
  checking?: boolean;
  warning?: string;
  /** The patch release that waits for a click because it rebuilds cluster machines. */
  rebuilds?: string;
  /** Why the saved automatic upgrade settings could not be read, when they could not. */
  settingsError?: string;
  /** When the releases were last looked for, whether that worked or not. */
  checked?: string;
  /** The parts of an upgrade in order. status.step is one of them. */
  steps: string[];
  /** The hour is in timeZone, an IANA time zone. */
  settings: { policy: UpgradePolicy; hour: number; timeZone: string };
  status?: {
    state: "updating" | "succeeded" | "current" | "failed";
    from?: string;
    to?: string;
    time: string;
    error?: string;
    /** A failed upgrade put the release before back. */
    rolledBack?: boolean;
    /** The step the upgrade is in, or failed in. */
    step?: string;
  };
  /** Absent outside the appliance. */
  management?: ManagementAutomatic;
}

export interface CreateRequest {
  /** One of the session's namespaces. Unset, its first. */
  namespace?: string;
  name: string;
  class: string;
  version: string;
  controlPlaneReplicas: number;
  workerReplicas: number;
  /** Has the cluster autoscaler size the worker pool in place of workerReplicas. */
  workerAutoscaling?: Autoscaling;
  /** Timeouts for the control planes and for the first worker pool, in place of the class's. */
  controlPlaneTimeouts?: NodeTimeouts;
  workerTimeouts?: NodeTimeouts;
  variables: Record<string, unknown>;
  pods?: string[];
  services?: string[];
  /** The cluster's own access key for its backup target, stored before the cluster is made. */
  backupKey?: Record<string, string>;
}

/** The server's proposed defaults for a new cluster. */
export interface ClusterProposal {
  cluster: CreateRequest;
  choices: { field: string; value: string }[];
}

export interface ChangeRequest {
  version?: string;
  /** Stops Cluster API reconciling the cluster, or resumes it. */
  paused?: boolean;
  controlPlaneReplicas?: number;
  workerPools?: Record<string, number>;
  /** Switches autoscaling on for pools by name, or off with null. */
  autoscaling?: Record<string, Autoscaling | null>;
  /** Adds and changes worker pools by name, or deletes one with null. */
  pools?: Record<string, PoolChange | null>;
  /** Replaces all the control planes' timeouts. Those left out are the class's. */
  controlPlaneTimeouts?: NodeTimeouts;
  variables?: Record<string, unknown>;
  /** Names the cluster, which switching CIS hardening off takes. */
  confirm?: string;
}

/** What a change does to a cluster's machines. */
export type Effect = "none" | "scales" | "control-plane" | "workers" | "all";

/** A setting a change sets anew: a variable's name, or version, controlPlaneReplicas, workerPools, pools or autoscaling. */
export interface PlannedChange {
  setting: string;
  effect: Effect;
}

/** What an upgrade would run into inside the cluster, read before it starts. */
export interface UpgradeChecks {
  /** APIs in use that the target version removes. */
  removedAPIs: { api: string; removedIn: string; seen?: string }[];
  /** What they rest on: "requests" dates the last request of each, "gauge" is every use since the API server started. */
  basis: "requests" | "gauge";
  /** Webhooks that reject every request when their backend is down, with a backend one drain can take. */
  webhooks: { kind: "validating" | "mutating"; name: string; service: string; why: string }[];
  /** What could not be read, and why. */
  unchecked: string[];
  /** Every finding as a sentence. */
  lines: string[];
}

/** A change as it would land, checked by the API server without being made. */
export interface Plan {
  cluster: Cluster;
  changes: PlannedChange[];
  /** What to know before applying it, such as a roll of the only control plane. kubectl hears the same. */
  warnings?: string[];
}

/** The autoscaler variable: where the cluster autoscaler runs and how it scales. */
export interface AutoscalerSettings {
  placement?: "management" | "workload";
  expander?: "least-waste" | "most-pods" | "random";
  scaleDownDelayAfterAddMinutes?: number;
  scaleDownUnneededMinutes?: number;
}

/** Blocked holds the actions that cannot start now, by name, each with why in a few words. The server decides. */
export type Blocked = Readonly<Record<string, Block>>;

/** Block is why one action cannot start now, and the page that shows what is in the way, when there is one. */
export interface Block {
  why: string;
  link?: string;
}
