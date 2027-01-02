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
  headlamp?: number;
  canCreate?: boolean;
  canTrust?: boolean;
  namespace?: string;
  namespaces?: string[];
  canUseTargetKeys?: boolean;
  targetKeys?: Record<string, boolean>;
  version?: string;
}

export interface ClusterRef {
  namespace: string;
  name: string;
}

export interface NotificationSent {
  kind: string;
  at?: string;
  title?: string;
  error?: string;
}

export interface ApiToken {
  name: string;
  comment?: string;
  expires?: string;
  privsep: boolean;
}

export interface ApiTokens {
  user: string;
  readOnly?: string;
  tokens: ApiToken[];
}

export interface CreatedApiToken {
  id: string;
  secret: string;
  privsep: boolean;
  expires?: string;
}

export interface StoredCredential {
  purpose: string;
  set: boolean;
  resourceVersion?: string;
  setBy?: string;
  setAt?: string;
  canChange: boolean;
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
  noTemplate?: string;
  blocked?: Blocked;
  nodeOSes?: NodeOSChoice[];
  controlPlaneTimeouts?: NodeTimeouts;
  workerTimeouts?: NodeTimeouts;
  releaseMirror?: string;
  searchDomains?: string[];
  registryMirrors?: { registry: string; endpoints: string[] }[];
  siteCA?: boolean;
}

export interface NodeTimeouts {
  nodeDrainTimeoutSeconds?: number;
  nodeVolumeDetachTimeoutSeconds?: number;
  nodeDeletionTimeoutSeconds?: number;
}

export interface NodeOSRef {
  family: string;
  release: string;
  fips?: boolean;
}

export interface NodeOS extends NodeOSRef {
  title: string;
  cpuType: string;
  mac: string;
  default?: boolean;
  unreleased?: string;
}

export interface NodeOSChoice extends NodeOS {
  noTemplate?: string;
}

export interface AddonChange {
  addon: string;
  chart: string;
  from: string;
  to: string;
}

export interface AddonChanges {
  opens: string;
  changes: AddonChange[];
}

export interface Condition {
  type: string;
  status: string;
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

export interface Autoscaling {
  min: number;
  max: number;
}

export interface WorkerPool {
  name: string;
  class: string;
  replicas: number;
  autoscaling?: Autoscaling;
  machine?: MachineSize;
  timeouts?: NodeTimeouts;
  nodes?: unknown;
}

export interface MachineSize {
  cores: number;
  memoryMiB: number;
  diskGiB: number;
}

export interface PoolChange {
  add?: boolean;
  replicas?: number;
  machine?: MachineSize | null;
  timeouts?: NodeTimeouts;
  nodes?: NodesVariable | null;
}

export interface NodesVariable {
  labels: { key: string; value: string }[];
  taints: { key: string; value?: string; effect: string }[];
}

export interface RefusedPod {
  namespace: string;
  name: string;
  reasons: string;
}

export interface PodSecurityCheck {
  checked: number;
  truncated: boolean;
  refused: RefusedPod[];
  skipped?: string;
}

export interface Machine {
  name: string;
  silenced?: Silence;
  blocked?: Blocked;
  node?: string;
  proxmoxNode?: string;
  notReporting?: boolean;
  vm?: string;
  vmid?: number;
  role: "control-plane" | "worker";
  pool?: string;
  version?: string;
  phase: string;
  state?: string;
  ready: boolean;
  waiting?: string;
  replacing?: boolean;
  held?: string;
  heldUntil?: string;
  stalled?: string;
  forgetRefused?: string;
  addresses?: string[];
  created: string;
  talos?: string;
  console?: string;
  reboot?: boolean;
}

export interface HealthSection<T> {
  items: T[];
  error?: string;
  truncated?: boolean;
}

export type Severity = "error" | "warning" | "progress";

export interface Silence {
  until?: string;
  change?: boolean;
  auto?: boolean;
}

export interface Attention {
  severity: Severity;
  silenced?: Silence;
  section: string;
  what: string;
  message?: string;
  since?: string;
  fingerprint?: string;
  pod?: { namespace: string; name: string };
  machine?: string;
  accept?: string;
  docs?: string;
  command?: string;
}

export interface HealthVM {
  id: number;
  node: string;
  status: string;
  cpu: number;
  cores: number;
  memory: number;
  maxMemory: number;
  uptime: number;
  load?: (number | null)[];
}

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
  joined: boolean;
  memoryUse?: MemoryUse;
  ready: boolean;
  down?: boolean;
  silent?: boolean;
  since?: string;
  message?: string;
  pressure?: string[];
  unschedulable?: boolean;
  leaving?: boolean;
  taints?: string[];
  kubelet?: string;
  cpu?: { requested: number; allocatable: number };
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
  autoscalerDown?: string;
}

export interface HealthCheck {
  name: string;
  expected: number;
  healthy: number;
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
  first?: string;
  last: string;
  action?: string;
  folded?: HealthEvent[];
}

export interface ActivityEntry {
  assistant?: string;
  at: string;
  user: string;
  what: string;
  cluster?: string;
  failed?: boolean;
  details?: Record<string, string>;
  changes?: ValueChange[];
  more?: number;
}

export interface ValueChange {
  name: string;
  was: string;
  is: string;
  cut?: boolean;
}

export interface Activity {
  since: string;
  entries: ActivityEntry[];
  error?: string;
  events: HealthSection<HealthEvent>;
}

export interface FleetHealth {
  namespace: string;
  name: string;
  read: string;
  verdict: ClusterHealth["verdict"];
  workload?: string;
  attention: Attention[];
  silenced?: Silence;
  more?: number;
  problems?: number;
  failingPods?: number;
  backups?: { last?: string };
}

export interface ProblemRequest {
  step: string;
  error: string;
}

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
  from?: string;
  to?: string;
  what: string;
  state: "running" | "stalled" | "succeeded" | "failed";
  phase?: string;
  by?: string;
  started?: string;
  finished?: string;
  error?: string;
  steps?: RunStep[];
  settings?: string[];
  action?: "apply" | "remove" | "etcd-restore";
  restore?: RestoreRequest;
  template?: TemplateRequest;
  snapshot?: string;
  release?: string;
  eventsSince?: string;
}

export interface RunStep {
  name: string;
  state: "done" | "running" | "waiting" | "failed";
  detail?: string;
  at?: string;
  how?: string;
  machines?: RunMachine[];
}

export interface RunMachine {
  name: string;
  role: "control-plane" | "worker";
  pool?: string;
  proxmoxNode?: string;
  vmid?: number;
  console?: string;
  state: string;
  waiting?: string;
  since: string;
}

export interface FiringAlert {
  name: string;
  title: string;
  severity: "error" | "warning";
  namespace?: string;
  summary?: string;
  since: string;
  silenced?: boolean;
}

export interface ClusterHealth {
  read: string;
  applianceNode?: string;
  verdict: "healthy" | "changing" | "degraded" | "unreachable";
  attention: Attention[];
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
  alerts?: HealthSection<FiringAlert>;
  vms?: string;
  logs: boolean;
}

export interface VeleroLog {
  lines: string[];
  more?: boolean;
}

export interface PodLogs {
  container: string;
  previous: boolean;
  lines: string[];
}

export interface BootLogSection {
  name: string;
  lines?: string[];
  error?: string;
}

export interface BootLog {
  asked: boolean;
  log?: {
    read: string;
    error?: string;
    sections?: BootLogSection[];
  };
}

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
  running?: string;
  generation: number;
  paused?: boolean;
  silenced?: Silence;
  changing?: boolean;
  created: string;
  createdBy?: string;
  autoUpgraded?: string;
  deleting: boolean;
  phase: string;
  available: boolean;
  controllerError?: string;
  stalled?: string;
  conditions: Condition[];
  endpoint?: string;
  pods?: string[];
  services?: string[];
  controlPlane: Replicas;
  workers: Replicas;
  workerPools: WorkerPool[];
  controlPlaneTimeouts?: NodeTimeouts;
  variables: Record<string, unknown>;
  pool: string;
  allowed: { change: boolean; kubeconfig: boolean };
  blocked?: Blocked;
  machines?: Machine[];
  hosts?: string[];
  usage?: Usage;
  volumeNodes?: string[];
  headlamp?: string;
  webInterfaces?: { name: string; url: string }[];
  mesh?: MeshPeer[];
  nodeImage?: NodeImage;
  nodeOS?: NodeOS;
  gitops?: GitOpsKeys;
  talos?: TalosStatus;
  addonChanges?: AddonChanges;
  etcd?: EtcdSizes;
  recovery?: EtcdRestoreStatus;
  deletion?: DeletionStatus;
  deletedAt?: string;
}

export interface DeletionStatus {
  waiting?: { kind: string; name: string; finalizers?: string[]; reason?: string }[];
  mayLeave?: string[];
  abandoned?: string;
  leftBehind?: string[];
}

export interface TalosStatus {
  version: string;
  image?: string;
  upgrading?: string;
  upgraded?: string;
  failed?: string;
  waiting?: string;
  held?: string;
}

export interface EtcdMember {
  name: string;
  leader?: boolean;
  learner?: boolean;
  dbSize: number;
  dbSizeInUse: number;
  quotaPercent?: number;
  alarms?: string[];
  errors?: string[];
}

export interface EtcdSizes {
  read: string;
  quotaBytes: number;
  members: EtcdMember[];
  error?: string;
  warning?: string;
  defrag?: { at: string; members: string[]; error?: string };
  requested?: boolean;
}

export interface TalosReleases {
  templates: string[];
  releases: string[];
  default: string;
  kubernetes: Record<string, string[]>;
  error?: string;
}

export interface NodeImage {
  refreshes: boolean;
  since: string;
  builds: { template: string; build: string; built: string }[];
  last?: string;
  next?: { build?: string; due: string };
  skipped?: string;
}

export interface GitOpsKeys {
  deployKey?: string;
  deployKeyFingerprint?: string;
  deployKeyUrl?: string;
  hostKeys?: string[];
  newHostKeys?: string[];
  keyState?: string;
}

export interface DeployKeyState {
  deployKey: string;
  deployKeyFingerprint: string;
  state: "accepted" | "waiting" | "unknown";
  problem?: string;
}

export interface MeshPeer {
  name: string;
  refused?: string;
}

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
  active: boolean;
  avail: number;
  total: number;
  usable: boolean;
  type?: string;
  sparse?: boolean;
  preallocation?: string;
}

export interface PveNode {
  node: string;
  online: boolean;
  fault?: string;
  memory?: number;
  maxMemory?: number;
}

export interface HARule {
  rule: string;
  comment?: string;
  nodes: string[];
  negative?: boolean;
  strict?: boolean;
  allowed: string[];
}

export interface DatacenterFirewall {
  state: "on" | "off" | "unknown";
}

export interface HARules {
  readable: boolean;
  offered?: boolean;
  rules: HARule[];
}

export interface Bridge {
  bridge: string;
  node: string;
  vlanAware: boolean;
  comment?: string;
  cidr?: string;
  gateway?: string;
  cidr6?: string;
  gateway6?: string;
  mtu?: number;
  zone?: string;
  alias?: string;
  usable: boolean;
}

export interface FreeAddresses {
  network?: string;
  endpoint?: string;
  addresses?: string;
  full?: boolean;
  network6?: string;
  endpoint6?: string;
  addresses6?: string;
  full6?: boolean;
  answering: string[];
}

export interface CreateCheck {
  manifest: string;
  warnings?: string[];
}

export interface NodeDNS {
  servers: string[];
  search: string;
}

export interface ManagementSettings {
  nodes: string[];
  imageDatastore: string;
  vmDatastore: string;
  bridge: string;
  vlan?: number;
  mtu?: number;
  ipFamilies?: string[];
  nodeAddresses: string[];
  apiAddress: string;
  gateway: string;
  nodeAddressesIPv6?: string[];
  gatewayIPv6?: string;
  dnsServers: string[];
  searchDomains?: string[];
  timeServers?: string[];
  workloadDatastores: string[];
  workloadBridges: string[];
  bootstrapDatastore: string;
  registryMirrors?: Record<string, string[]>;
  chartRepositories?: { mirrors?: Record<string, string>; caBundle?: string };
  releaseMirror?: { url?: string; caBundle?: string };
  siteCA?: string;
  siteBundle?: string;
  timeZone?: string;
  workloadVMIDRange?: { start: number; end: number };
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
  proxmoxHA?: boolean;
  offerHARules?: boolean;
  backupTargets?: BackupTarget[];
  etcdRestore?: boolean;
  templateRefresh?: TemplateRefreshSettings;
  clusterSysAudit?: boolean;
  nodeBootLogs?: boolean;
  apiAuditLog?: boolean;
  extraClusterNamespaces?: string[];
  headlampSignIn?: boolean;
  headlampActions?: boolean;
}

export interface TemplateRefreshSettings {
  enabled: boolean;
  weekday?: string;
  time?: string;
  timeZone?: string;
  storage?: string;
  node?: string;
  creatorBuilds?: boolean;
  kubeadmPatches?: boolean;
}

export interface BackupTarget {
  name: string;
  endpoint?: string;
  bucket: string;
  region?: string;
  prefix?: string;
  caCertificate?: string;
  noChecksums?: boolean;
  noSSEC?: boolean;
  allowHTTP?: boolean;
}

export interface BackupRun {
  name: string;
  phase: string;
  scheduled: boolean;
  by?: string;
  started?: string;
  completed?: string;
  expires?: string;
  items: number;
  total: number;
  warnings: number;
  errors: number;
  failure?: string;
  refused?: string[];
  from?: string;
  deleting?: boolean;
  deleteErrors?: string[];
}

export interface RestoreRun {
  name: string;
  backup: string;
  phase: string;
  by?: string;
  namespaces?: string[];
  excludedNamespaces?: string[];
  resources?: string[];
  excludedResources?: string[];
  volumeData: boolean;
  from?: string;
  started?: string;
  completed?: string;
  items: number;
  total: number;
  warnings: number;
  errors: number;
  failure?: string;
  refused?: string[];
  volumes: number;
  volumesDone: number;
  bytesDone: number;
  bytesTotal: number;
}

export interface BackupSource {
  cluster: string;
  phase?: string;
  message?: string;
  volumeData: boolean;
}

export interface ClusterBackups {
  enabled: boolean;
  target?: string;
  reachable: boolean;
  message?: string;
  blocked?: Blocked;
  location?: string;
  locationMessage?: string;
  lastBackup?: string;
  backups: BackupRun[];
  restores: RestoreRun[];
  sources: BackupSource[];
  attention: Attention[];
  canBackUp: boolean;
  canDelete: boolean;
  canRestore: boolean;
}

export interface RestoreMessages {
  velero: string[];
  cluster: string[];
  namespaces: { namespace: string; messages: string[] }[];
  more?: number;
}

export interface RestoreRequest {
  backup: string;
  namespaces?: string[];
  excludedNamespaces?: string[];
  resources?: string[];
  excludedResources?: string[];
  volumeData?: boolean;
}

export interface RestoreResults {
  warnings: RestoreMessages;
  errors: RestoreMessages;
}

export interface EtcdSnapshot {
  name: string;
  time: string;
  kubernetesVersion?: string;
  distribution?: string;
  revision?: number;
  etcdVersion?: string;
  sha256?: string;
  size?: number;
  storedSize?: number;
}

export interface RemovedCluster {
  namespace: string;
  name: string;
  snapshots: EtcdSnapshot[];
  keys: boolean;
}

export interface ManagementBackupSettings {
  target: string;
  everyHours: number;
  keep: number;
  by?: string;
  since?: string;
  specRecipients?: string[];
}

export interface ManagementBackups {
  settingsStamp?: string;
  specWarning?: string;
  specsUnstored?: SpecsUnstored;
  unreadableSpecs?: string[];
  settings?: ManagementBackupSettings;
  last?: EtcdSnapshot;
  next?: string;
  error?: string;
  failed?: string;
  taking?: boolean;
  targets: string[];
  keysStored: boolean;
  followsTarget?: boolean;
  lastKey?: boolean;
  targetKeys?: string[];
  warning?: { dismissal?: { by: string; at: string; until: string } };
  exportDue?: boolean;
  exportedAt?: string;
  specKey?: boolean;
  snapshotKey?: boolean;
  specKeyPending?: boolean;
  volume?: {
    claim: string;
    last?: EtcdSnapshot;
    next?: string;
    error?: string;
    failed?: string;
    copy?: { snapshot?: string; bytes: number; cap: number; error?: string };
    export?: { name: string; time: string; bytes: number };
    sharesHost?: boolean;
  };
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

export interface EtcdRestoreStatus {
  snapshot?: string;
  by?: string;
  requestedAt: string;
  phase: EtcdRestorePhase;
  reset?: boolean;
  answered?: boolean;
  machine?: string;
  node?: string;
  replaced?: string[];
  before?: string;
  noBefore?: string;
  message?: string;
  started: string;
  finished?: string;
}

export interface ClusterEtcdSnapshots {
  enabled: boolean;
  target?: string;
  schedule?: string;
  timeZone?: string;
  keep?: number;
  distributionUpload?: boolean;
  last?: EtcdSnapshot;
  condition?: Condition;
  requested: boolean;
  overdue?: boolean;
  snapshots: EtcdSnapshot[];
  message?: string;
  restore?: EtcdRestoreStatus;
  restoring: boolean;
  automatic: boolean;
  canSnapshot: boolean;
  canRestore: boolean;
}

export interface EtcdRestoreStep {
  title: string;
  where: string;
  command: string;
}

export interface EtcdRestorePlan {
  snapshot?: EtcdSnapshot;
  distribution: string;
  steps: EtcdRestoreStep[];
  replaced?: string[];
}

export interface ControlPlaneRecovery {
  automatic: boolean;
  plan?: EtcdRestorePlan;
}

export interface Job {
  user: string;
  automatic?: boolean;
  kind?: "apply" | "remove" | "template" | "etcd-restore";
  started: string;
  finished?: string;
  state: "running" | "succeeded" | "failed";
  error?: string;
  stale?: StaleState;
  leftBehind?: string[];
  log?: string[] | null;
  lines?: number;
  stages?: JobStage[];
}

export interface JobStage {
  name: string;
  state: "done" | "running" | "waiting" | "failed";
  done?: number;
  total?: number;
  awaits?: string;
}

export type InterfaceCertificateSource = "installer" | "uploaded" | "self-signed" | "appliance-ca" | "acme";

export interface ApplianceCA {
  subject: string;
  fingerprint: string;
  notAfter: string;
  permits: string[];
  pem: string;
}

export type ACMEProof = "tls-alpn-01" | "http-01" | "dns-01";

export interface ACMEView {
  directory: string;
  email?: string;
  proof: ACMEProof;
  profile?: string;
  externalAccountBinding?: { keyID: string; hmacKeySet: boolean };
  directoryCASet: boolean;
  dnsProvider?: string;
  dnsCredentialsSet: string[];
  resolvers: string[];
  state: "ordering" | "issued" | "failing";
  givenUp: boolean;
  error?: string;
  errorAt?: string;
  nextAttempt?: string;
  lastSuccess?: string;
  nextRenewal?: string;
  publicName?: string;
}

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

export interface InterfaceCertificate {
  source: InterfaceCertificateSource;
  subject: string;
  dnsNames?: string[];
  ipAddresses?: string[];
  issuer: string;
  notBefore: string;
  notAfter: string;
  fingerprint: string;
  chain: string[];
  incomplete: boolean;
  missingIssuer?: string;
  selfSigned: boolean;
  trustedBy?: string;
  publicURL?: string;
  publicNameResolves?: boolean;
  publicNameCovered?: boolean;
  notServed?: string;
  changeable: boolean;
  acme?: ACMEView;
  applianceCA?: ApplianceCA;
}

export interface InterfaceCertificateReplaced extends InterfaceCertificate {
  leftOut?: string[];
}

export interface StaleState {
  local: number;
  cluster: number;
  localRelease?: string;
  clusterRelease?: string;
}

export interface TargetKeyState {
  set: boolean;
  old?: string[];
  failing?: string[];
}

export type TargetKeyChanges = Record<string, { accessKeyID: string; secretAccessKey: string } | null>;

export interface SetupStatus {
  targetKeys?: Record<string, TargetKeyState>;
  appliance: boolean;
  ready: boolean;
  allowed: boolean;
  job?: Job;
  blocked?: Blocked;
  settings?: ManagementSettings;
  settingsStamp?: string;
  settingsUnapplied?: boolean;
  etcdRestoreOff?: boolean;
  etcdRestoreLeftOff?: boolean;
  backup?: boolean;
  sessionIdleSeconds?: number;
  sessionMaxSeconds?: number;
  certificateExpires?: string;
  credentialsExpire?: string;
  applianceVMID?: number;
  addressMoved?: { from: string[]; to: string[] };
  diskFull?: { usedPercent: number; freeMiB: number; backupCopy?: { mib: number; capMiB: number } };
  settingWarnings?: string[];
  proxmoxInsecure?: boolean;
  resumes?: boolean;
  passphrase?: boolean;
  passphraseRequired?: boolean;
  tokenRefused?: boolean;
  upgrade?: ManagementUpgrade;
  activityFollows?: boolean;
  siteCAPlaces?: SitePlace[];
  siteFault?: string;
  managementVM?: { cores: number; memoryMiB: number; diskGiB: number };
  timeServers?: string[];
  managementMembers?: ManagementMember[];
  busyClusters?: string[];
  targetUsers?: Record<string, string[]>;
  hostProxy?: string;
}

export interface ManagementMember {
  name: string;
  node?: string;
  removed?: boolean;
}

export interface SitePlace {
  place: string;
  state: string;
}

export interface ManagementHealth {
  usage?: Usage;
  applianceNode?: string;
  answers: boolean;
  verdict: "Healthy" | "Degraded" | "Down" | "Not answering";
  error?: string;
  nodes?: { name: string; ready: boolean; message?: string; kubelet?: string; os?: string }[];
  backupWarning?: object;
  controllers?: { namespace: string; name: string; ready: number; wanted: number; starting?: boolean }[];
  proxmox?: {
    ok: boolean;
    error?: string;
    blind?: string;
    unreachable?: { node: string; reason: string }[];
    noQuorum?: boolean;
    tokens?: {
      name: string;
      problem: "Refused" | "Certificate" | "Unreachable" | "Privileges";
      title: string;
      message: string;
    }[];
    checked: string;
  };
  etcd?: { healthy: number; members: number };
  proxmoxNote?: string;
  slowStorage?: { share: number };
  unowned?: {
    checked: string;
    vms: { vmid: number; name?: string; node?: string; pool: string }[];
  };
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
  sameHost?: boolean;
}

export interface RebootAnswer {
  node?: string;
  ready: boolean;
  blocker?: string;
  note?: string;
  unknown?: boolean;
}

export interface RebootReadiness {
  checked: string;
  ready: boolean;
  blocker?: string;
  nodes: RebootAnswer[];
  answer: RebootAnswer;
}

export interface SiteCARoll {
  inherits: number;
  now: number;
  windows: number;
  opens?: string;
  waiting: number;
  proxied?: number;
}

export interface MissingRoot {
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

export interface VersionChange {
  component: string;
  from?: string;
  to?: string;
}

export interface ManagementUpgrade {
  applied: string;
  carried: string;
  behind: boolean;
  changes?: VersionChange[];
}

export interface ManagementAutomatic {
  possible: boolean;
  on: boolean;
  by?: string;
  since?: string;
  user: string;
  keyLost?: boolean;
  refused?: boolean;
  failed?: string;
  waiting?: string;
  imageStorage?: string;
  tokenBlocked?: string;
  left?: string;
}

export type UpgradePolicy = "off" | "keep-machines" | "patch";

export interface Versions {
  versions: string[];
  older?: string[];
  stable?: string;
  error?: string;
}

export interface VMTemplate {
  vmid: number;
  node: string;
  name: string;
  tags: string[];
  line: string;
  build?: string;
  built?: string;
  newest?: boolean;
  older?: boolean;
  unused?: boolean;
  inUse?: string;
  nodeOS?: string;
  hardware?: TemplateHardware;
  rollout?: TemplateRollout;
}

export interface TemplateRollout {
  clusters: string[];
  why?: string;
}

export interface TemplateHardware {
  cpuType: string;
  ssd: boolean;
  discard: boolean;
  ioThread: boolean;
  numa: boolean;
}

export interface TemplateRefresh {
  weekday: string;
  time: string;
  timeZone: string;
  soakHours: number;
  creatorBuilds: boolean;
  next?: string;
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

export interface DownTemplate {
  vmid: number;
  node: string;
  name?: string;
}

export interface Templates {
  templates: VMTemplate[];
  down?: DownTemplate[];
  unread?: DownTemplate[];
  job?: Job;
  blocked?: Blocked;
  refresh?: TemplateRefresh;
  nodeOSes?: NodeOS[];
}

export type PluginAction = "update" | "retry" | "rollback" | "hold" | "unhold";

export type PluginUpdates = "ask" | "all" | "never";

export interface Plugin {
  name: string;
  title: string;
  description?: string;
  state: string;
  tone: "ok" | "running" | "warn" | "error";
  version?: string;
  previous?: string;
  heldAt?: string;
  available?: string;
  rollBack?: string;
  clusters: { cluster: string; version?: string }[];
  unseen?: number;
  stopped?: { version: string; cluster: string; release: string; reason: string }[];
  message?: string;
  on?: string;
  look?: string;
  actions: PluginAction[];
  updates?: PluginUpdates;
  note?: string;
  outside?: boolean;
  source?: string;
  addon?: boolean;
  schema?: SettingsSchema;
}

export interface SettingsSchema {
  type?: string;
  title?: string;
  description?: string;
  default?: unknown;
  enum?: unknown[];
  items?: SettingsSchema;
  properties?: Record<string, SettingsSchema>;
  "x-kubehenge-secret"?: boolean;
}

export interface PluginIndexListed {
  name: string;
  url: string;
  read?: string;
  message?: string;
}

export interface PluginOffer {
  name: string;
  publisher: string;
  version: string;
  index: string;
}

export interface PluginSource {
  index?: string;
  file?: string;
  signature?: string;
  publicKey?: string;
  version?: string;
  sha256?: string;
}

export interface PluginReview {
  name: string;
  title: string;
  version: string;
  publisher: string;
  source: string;
  warning: string;
  namespaces: string[];
  roles: string[];
  privileged: string[];
  hosts: string[];
  sha256: string;
  replaces?: string;
  keyChanged?: boolean;
}

export interface PluginList {
  plugins: Plugin[];
  indexes?: PluginIndexListed[];
  offers?: PluginOffer[];
  index?: { read?: string; failed: boolean; error?: string };
  blocked?: string;
}

export interface ReleasePin {
  version: string;
  file: string;
  script: string;
  by?: string;
  at?: string;
  inUse?: string;
  differs?: boolean;
}

export interface ReleasePins {
  pins: ReleasePin[];
  checks: boolean;
}

export interface TemplateBuilds {
  allowed: boolean;
  requested: string[];
  building: string[];
}

export interface TemplateBuildRequest {
  distribution: string;
  kubernetesVersion?: string;
  talosVersion?: string;
  nodeOS?: string;
}

export interface TemplateRequest {
  distribution: "rke2" | "k3s" | "kubeadm" | "talos";
  kubernetesVersion?: string;
  talosVersion?: string;
  nodeOS?: string;
  node: string;
  storage: string;
  importStorage: string;
  isoStorage?: string;
  cpuType?: string;
  ssd?: boolean;
  discard?: boolean;
  ioThread?: boolean;
  numa?: boolean;
}

export interface UpgradeState {
  version: string;
  state: "idle" | "updating" | "failed";
  to?: string;
  step?: string;
  error?: string;
  rolledBack?: boolean;
}

export interface Upgrades {
  appliance: boolean;
  version: string;
  available: string[];
  error?: string;
  checking?: boolean;
  warning?: string;
  rebuilds?: string;
  settingsError?: string;
  checked?: string;
  steps: string[];
  settings: { policy: UpgradePolicy; hour: number; timeZone: string };
  settingsStamp?: string;
  status?: {
    state: "updating" | "succeeded" | "current" | "failed";
    from?: string;
    to?: string;
    time: string;
    error?: string;
    rolledBack?: boolean;
    step?: string;
  };
  management?: ManagementAutomatic;
}

export interface CreateRequest {
  namespace?: string;
  name: string;
  class: string;
  version: string;
  controlPlaneReplicas: number;
  workerReplicas: number;
  workerAutoscaling?: Autoscaling;
  controlPlaneTimeouts?: NodeTimeouts;
  workerTimeouts?: NodeTimeouts;
  variables: Record<string, unknown>;
  pods?: string[];
  services?: string[];
  backupKey?: Record<string, string>;
}

export interface ClusterProposal {
  cluster: CreateRequest;
  choices: { field: string; value: string }[];
}

export interface ChangeRequest {
  version?: string;
  paused?: boolean;
  controlPlaneReplicas?: number;
  workerPools?: Record<string, number>;
  autoscaling?: Record<string, Autoscaling | null>;
  pools?: Record<string, PoolChange | null>;
  controlPlaneTimeouts?: NodeTimeouts;
  variables?: Record<string, unknown>;
  confirm?: string;
}

export type Effect = "none" | "scales" | "control-plane" | "workers" | "all";

export interface PlannedChange {
  setting: string;
  effect: Effect;
}

export interface UpgradeChecks {
  removedAPIs: { api: string; removedIn: string; seen?: string }[];
  basis: "requests" | "gauge";
  webhooks: { kind: "validating" | "mutating"; name: string; service: string; why: string }[];
  unchecked: string[];
  lines: string[];
}

export interface Plan {
  cluster: Cluster;
  changes: PlannedChange[];
  warnings?: string[];
}

export interface AutoscalerSettings {
  placement?: "management" | "workload";
  expander?: "least-waste" | "most-pods" | "random";
  scaleDownDelayAfterAddMinutes?: number;
  scaleDownUnneededMinutes?: number;
}

export type Blocked = Readonly<Record<string, Block>>;

export interface Block {
  why: string;
  link?: string;
}
