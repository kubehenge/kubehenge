import {
  Fragment,
  useEffect,
  type Dispatch,
  type SetStateAction,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type JSX,
  type ReactNode,
  type RefObject,
} from "react";

import { ApiError, api, bridgesOf, dnsOf, timeZoneOf } from "./api";
import { BackupTargets, cleanTargets, targetProblems, targetSummary } from "./BackupTargets";
import { Reason, blockOf, GateButton, Submit } from "./blocked";
import { useFreeAddresses } from "./CreateSteps";
import { DiscardDialog, useEditedPrompt } from "./Discard";
import { FamiliesField } from "./Families";
import { SameHostWarning } from "./ManagementHealth";
import { ImportBox, TakeOver } from "./ManagementRecovery";
import { ManagementBehind } from "./ManagementUpgrade";
import {
  bridgeLabel,
  bridgeRef,
  choiceOf,
  familiesOf,
  familyFieldLabel,
  familyLabels,
  familyNames,
  familyOf,
  formatAddress,
  gatewayNetwork,
  gatewayReaches,
  hasFamily,
  isIP,
  isMTU,
  isVLAN,
  maxMTU,
  minMTU,
  list,
  networkOf,
  parseAddress,
  parseCidr,
  rangeProblem,
  reservedAddresses,
  sameNetwork,
  searchDomainsProblem,
  type Address,
  type Family,
  type FamilyChoice,
} from "./network";
import { unreachable, useProxmoxNodes } from "./offline-nodes";
import { OIDCProviders, cleanProviders, oidcProblems } from "./OIDCProviders";
import { certificateBundleProblem, sentence } from "./pem";
import { nodeFault, nodeNote } from "./Placement";
import { RunStages, type Stage } from "./RunStages";
import { SectionNav, StepBar, SetupAdvanced, SwitchRow, type StepState } from "./SetupParts";
import type {
  BackupTarget,
  Bridge,
  FreeAddresses,
  Job,
  JobStage,
  ManagementSettings,
  MissingRoot,
  NodeDNS,
  OIDCProvider,
  PveNode,
  SetupFindings,
  SetupStatus,
  SitePlace,
  SiteCARoll,
  Storage,
} from "./types";
import {
  dateTime,
  Choice,
  Detail,
  Dialog,
  ErrorBox,
  Field,
  Info,
  type FieldAria,
  errorMessage,
  filled,
  logLines,
  minPassphrase,
  passphraseShort,
  pollIdle,
  pollRunning,
  saveFile,
  Said,
  Status,
  timeZones,
  usePoll,
  weekdayName,
  weekdays,
  Skeleton,
  ReadError,
  useOpenAtTop,
  useStatePassphrase,
} from "./ui";
import { vmIDRangeOf, vmIDRangeProblem, vmIDRangeText, vmIDRangeVariable } from "./VmidRange";
import { WizardGroup } from "./WizardGroup";

import "./setup.css";

const unique = (xs: string[]): string[] => [...new Set(xs)].toSorted();

// A management cluster has one node, or three or five for high availability.
const highAvailability = 3;
const largestCluster = 5;
const nodeCounts = new Set<number>([1, highAvailability, largestCluster]);
const msPerMinute = 60_000;

// Within this many pixels of its end, the log counts as read to the end.
const scrollSlack = 4;

export interface SetupForm {
  nodes: string[];
  imageDatastore: string;
  vmDatastore: string;
  bridge: string;
  vlan: string;
  // Empty: the bridge's.
  mtu: string;
  families: FamilyChoice;
  // One per line. The IPv4 ones and gateway count only with IPv4, the IPv6 ones only with IPv6.
  nodeAddresses: string;
  nodeAddresses6: string;
  apiAddress: string;
  gateway: string;
  gateway6: string;
  dnsServers: string;
  searchDomains: string;
  timeServers: string;
  workloadDatastores: string[];
  workloadBridges: string[];
  bootstrapDatastore: string;
  // registry=endpoint, one per line.
  mirrors: string;
  // host=address, one per line, for charts.
  chartMirrors: string;
  // PEM certificates of the chart mirrors' authority.
  chartMirrorCA: string;
  // The address the RKE2 and k3s releases come from in place of GitHub.
  releaseMirror: string;
  // PEM certificates of the release mirror's authority.
  releaseMirrorCA: string;
  // PEM certificates of the site's private CA, the default of every connection with none of its own.
  siteCA: string;
  // The IANA time zone of schedules that name none.
  timeZone: string;
  // The VM IDs of new clusters' VMs and the VM templates, as start-end.
  vmIDRange: string;
  // The address alone, with no user name or password.
  proxyURL: string;
  proxyUser: string;
  // Typed anew. A saved password never reaches the page.
  proxyPassword: string;
  // Whether the server holds a password, and what the form does with it.
  proxyPasswordSaved: boolean;
  proxyPasswordAction: "keep" | "replace" | "remove";
  // Comma or line separated.
  proxyExceptions: string;
  // PEM certificates.
  proxyCA: string;
  podSubnets: string;
  serviceSubnets: string;
  // Kept from the last run. Not edited here.
  controllerImage?: string | undefined;
  clusterOIDC: OIDCProvider[];
  proxmoxHA: boolean;
  offerHARules: boolean;
  clusterDatastoreAllocate: boolean;
  backupTargets: BackupTarget[];
  etcdRestore: boolean;
  // The weekly build of the node OS VM templates.
  refresh: boolean;
  refreshWeekday: string;
  refreshTime: string;
  refreshTimeZone: string;
  // Empty: the first storage for clusters.
  refreshStorage: string;
  // Empty: the first management node.
  refreshNode: string;
  // Empty: the first cluster bridge.
  refreshBridge: string;
  // Empty: untagged.
  refreshVLAN: string;
  refreshAddress: string;
  refreshGateway: string;
  refreshDNS: string;
  creatorBuilds: boolean;
  kubeadmPatches: boolean;
  clusterSysAudit: boolean;
  nodeBootLogs: boolean;
  apiAuditLog: boolean;
  // Set through the CLI or kubectl, which the form keeps as they are.
  extraClusterNamespaces: string[];
  headlampSignIn: boolean;
  headlampActions: boolean;
  passphrase: string;
}

// When the refresh runs unless the settings say otherwise, as the module has it.
const refreshDefaults = { weekday: "Sun", time: "01:00" };

function refreshSettings(f: SetupForm): NonNullable<ManagementSettings["templateRefresh"]> {
  if (!f.refresh) {
    return { enabled: false };
  }
  const r: NonNullable<ManagementSettings["templateRefresh"]> = {
    enabled: true,
    weekday: f.refreshWeekday,
    time: f.refreshTime,
    timeZone: f.refreshTimeZone.trim() || f.timeZone.trim() || "UTC",
  };
  if (f.refreshStorage) {
    r.storage = f.refreshStorage;
  }
  if (f.refreshNode) {
    r.node = f.refreshNode;
  }
  if (f.refreshBridge) {
    r.bridge = f.refreshBridge;
  }
  if (f.refreshVLAN) {
    r.vlan = Number(f.refreshVLAN);
  }
  if (f.refreshAddress) {
    r.address = f.refreshAddress;
    r.gateway = f.refreshGateway;
    if (list(f.refreshDNS).length > 0) {
      r.dns = list(f.refreshDNS);
    }
  }
  if (f.creatorBuilds) {
    r.creatorBuilds = true;
  }
  if (!f.kubeadmPatches) {
    r.kubeadmPatches = false;
  }
  return r;
}

const mirrorLines = (text: string): string[] =>
  text
    .split("\n")
    .map((l) => l.trim())
    .filter(Boolean);

function parseMirrors(text: string): Record<string, string[]> {
  const out: Record<string, string[]> = {};
  for (const line of mirrorLines(text)) {
    const [registry, endpoint] = line.split("=").map((x) => x.trim());
    if (filled(registry) && filled(endpoint)) {
      (out[registry] ??= []).push(endpoint);
    }
  }
  return out;
}

function formatMirrors(m: Record<string, string[]> | undefined): string {
  return Object.entries(m ?? {})
    .flatMap(([registry, endpoints]) => endpoints.map((e) => `${registry}=${e}`))
    .join("\n");
}

function parseChartMirrors(text: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const line of mirrorLines(text)) {
    const at = line.indexOf("=");
    const host = line.slice(0, Math.max(at, 0)).trim();
    const address = line.slice(at + 1).trim();
    if (at > 0 && filled(host) && filled(address)) {
      out[host] = address;
    }
  }
  return out;
}

function formatChartMirrors(m: Record<string, string> | undefined): string {
  return Object.entries(m ?? {})
    .map(([host, address]) => `${host}=${address}`)
    .join("\n");
}

// releaseMirror is the release mirror the form names, if it names one.
function releaseMirror(f: SetupForm): ManagementSettings["releaseMirror"] {
  if (!filled(f.releaseMirror) && !filled(f.releaseMirrorCA)) {
    return undefined;
  }
  const out: NonNullable<ManagementSettings["releaseMirror"]> = {};
  if (filled(f.releaseMirror)) {
    out.url = f.releaseMirror.trim();
  }
  if (filled(f.releaseMirrorCA)) {
    out.caBundle = `${f.releaseMirrorCA.trim()}\n`;
  }
  return out;
}

// chartRepositories is the chart mirrors the form names, if it names any.
function chartRepositories(f: SetupForm): ManagementSettings["chartRepositories"] {
  const mirrors = parseChartMirrors(f.chartMirrors);
  const hasMirrors = Object.keys(mirrors).length > 0;
  if (!hasMirrors && !filled(f.chartMirrorCA)) {
    return undefined;
  }
  const out: NonNullable<ManagementSettings["chartRepositories"]> = {};
  if (hasMirrors) {
    out.mirrors = mirrors;
  }
  if (filled(f.chartMirrorCA)) {
    out.caBundle = `${f.chartMirrorCA.trim()}\n`;
  }
  return out;
}

// proxySettings is the proxy the form names, if it names an address.
function proxySettings(f: SetupForm): ManagementSettings["proxy"] {
  if (!filled(f.proxyURL)) {
    return undefined;
  }
  const proxy: NonNullable<ManagementSettings["proxy"]> = { url: f.proxyURL.trim() };
  if (filled(f.proxyUser)) {
    proxy.user = f.proxyUser.trim();
    if (f.proxyPasswordAction === "remove") {
      proxy.clearPassword = true;
    } else if ((f.proxyPasswordAction === "replace" || !f.proxyPasswordSaved) && f.proxyPassword !== "") {
      proxy.password = f.proxyPassword;
    }
  }
  if (list(f.proxyExceptions).length > 0) {
    proxy.noProxy = list(f.proxyExceptions);
  }
  if (filled(f.proxyCA)) {
    proxy.caBundle = `${f.proxyCA.trim()}\n`;
  }
  return proxy;
}

/** outboundSettings are the settings for how the management cluster reaches registries, chart mirrors and the internet, and its subnets. */
function outboundSettings(f: SetupForm): Partial<ManagementSettings> {
  const s: Partial<ManagementSettings> = {};
  const mirrors = parseMirrors(f.mirrors);
  if (Object.keys(mirrors).length > 0) {
    s.registryMirrors = mirrors;
  }
  const charts = chartRepositories(f);
  if (charts) {
    s.chartRepositories = charts;
  }
  const release = releaseMirror(f);
  if (release) {
    s.releaseMirror = release;
  }
  if (filled(f.siteCA)) {
    s.siteCA = `${f.siteCA.trim()}\n`;
  }
  if (filled(f.timeZone)) {
    s.timeZone = f.timeZone.trim();
  }
  if (filled(f.vmIDRange)) {
    s.workloadVMIDRange = vmIDRangeVariable(f.vmIDRange);
  }
  const proxy = proxySettings(f);
  if (proxy) {
    s.proxy = proxy;
  }
  if (list(f.podSubnets).length > 0) {
    s.podSubnets = list(f.podSubnets);
  }
  if (list(f.serviceSubnets).length > 0) {
    s.serviceSubnets = list(f.serviceSubnets);
  }
  return s;
}

/** linkSettings holds the optional numbers of the management VMs' interface: set ones only. */
function linkSettings(f: SetupForm): Pick<ManagementSettings, "vlan" | "mtu"> {
  return { ...(f.vlan ? { vlan: Number(f.vlan) } : {}), ...(f.mtu ? { mtu: Number(f.mtu) } : {}) };
}

// The lists the settings leave out when empty, where the module has a default for them.
function optionalLists(f: SetupForm): Pick<ManagementSettings, "searchDomains" | "timeServers"> {
  const domains = list(f.searchDomains);
  const servers = list(f.timeServers);
  return {
    ...(domains.length > 0 ? { searchDomains: domains } : {}),
    ...(servers.length > 0 ? { timeServers: servers } : {}),
  };
}

// familySettings are each family's node addresses and gateway, the IPv4 ones empty without IPv4.
// The families are named where they are not IPv4 alone.
function familySettings(
  f: SetupForm,
): Pick<ManagementSettings, "ipFamilies" | "nodeAddresses" | "gateway" | "nodeAddressesIPv6" | "gatewayIPv6"> {
  const v4 = hasFamily(f.families, "IPv4");
  return {
    ...(f.families === "ipv4" ? {} : { ipFamilies: familyNames(f.families) }),
    nodeAddresses: v4 ? list(f.nodeAddresses) : [],
    gateway: v4 ? f.gateway : "",
    ...(hasFamily(f.families, "IPv6") ? { nodeAddressesIPv6: list(f.nodeAddresses6), gatewayIPv6: f.gateway6 } : {}),
  };
}

export function settings(f: SetupForm): ManagementSettings {
  const s: ManagementSettings = {
    nodes: f.nodes,
    imageDatastore: f.imageDatastore,
    vmDatastore: f.vmDatastore,
    bridge: f.bridge,
    ...familySettings(f),
    apiAddress: f.apiAddress,
    dnsServers: list(f.dnsServers),
    ...optionalLists(f),
    workloadDatastores: f.workloadDatastores,
    workloadBridges: f.workloadBridges,
    bootstrapDatastore: f.bootstrapDatastore,
    ...linkSettings(f),
    ...outboundSettings(f),
  };
  if (filled(f.controllerImage)) {
    s.controllerImage = f.controllerImage;
  }
  if (f.clusterOIDC.length > 0) {
    s.clusterOIDC = cleanProviders(f.clusterOIDC);
  }
  if (f.proxmoxHA) {
    s.proxmoxHA = true;
  }
  if (f.offerHARules) {
    s.offerHARules = true;
  }
  if (f.clusterDatastoreAllocate) {
    s.clusterDatastoreAllocate = true;
  }
  if (f.backupTargets.length > 0) {
    s.backupTargets = cleanTargets(f.backupTargets);
  }
  if (f.etcdRestore) {
    s.etcdRestore = true;
  }
  s.templateRefresh = refreshSettings(f);
  if (!f.clusterSysAudit) {
    s.clusterSysAudit = false;
  }
  if (!f.nodeBootLogs) {
    s.nodeBootLogs = false;
  }
  if (!f.apiAuditLog) {
    s.apiAuditLog = false;
  }
  if (f.extraClusterNamespaces.length > 0) {
    s.extraClusterNamespaces = f.extraClusterNamespaces;
  }
  if (f.headlampSignIn) {
    s.headlampSignIn = true;
  }
  if (f.headlampActions) {
    s.headlampActions = true;
  }
  return s;
}

// What a first run starts from: nothing chosen, but Proxmox VE's own local storage for the Talos
// and cloud-init images.
const unsaved: ManagementSettings = {
  nodes: [],
  imageDatastore: "local",
  vmDatastore: "",
  bridge: "",
  nodeAddresses: [],
  apiAddress: "",
  gateway: "",
  dnsServers: [],
  workloadDatastores: [],
  workloadBridges: [],
  bootstrapDatastore: "local",
};

type RefreshFields = Pick<
  SetupForm,
  | "refresh"
  | "refreshWeekday"
  | "refreshTime"
  | "refreshTimeZone"
  | "refreshStorage"
  | "refreshNode"
  | "refreshBridge"
  | "refreshVLAN"
  | "refreshAddress"
  | "refreshGateway"
  | "refreshDNS"
  | "creatorBuilds"
  | "kubeadmPatches"
>;

// refreshFields fills the refresh's fields. Settings that name no refresh have it on, with every
// default.
function refreshFields(r: ManagementSettings["templateRefresh"]): RefreshFields {
  return {
    refresh: r?.enabled ?? true,
    refreshWeekday: r?.weekday ?? refreshDefaults.weekday,
    refreshTime: r?.time ?? refreshDefaults.time,
    refreshTimeZone: r?.timeZone ?? "",
    refreshStorage: r?.storage ?? "",
    ...refreshPlacementFields(r),
    refreshAddress: r?.address ?? "",
    refreshGateway: r?.gateway ?? "",
    refreshDNS: (r?.dns ?? []).join(", "),
    creatorBuilds: r?.creatorBuilds === true,
    kubeadmPatches: r?.kubeadmPatches !== false,
  };
}

function refreshPlacementFields(
  r: ManagementSettings["templateRefresh"],
): Pick<SetupForm, "refreshNode" | "refreshBridge" | "refreshVLAN"> {
  return {
    refreshNode: r?.node ?? "",
    refreshBridge: r?.bridge ?? "",
    refreshVLAN: r?.vlan !== undefined && r.vlan > 0 ? String(r.vlan) : "",
  };
}

const chartFields = (saved: ManagementSettings): Pick<SetupForm, "chartMirrors" | "chartMirrorCA"> => ({
  chartMirrors: formatChartMirrors(saved.chartRepositories?.mirrors),
  chartMirrorCA: saved.chartRepositories?.caBundle ?? "",
});

const releaseFields = (saved: ManagementSettings): Pick<SetupForm, "releaseMirror" | "releaseMirrorCA"> => ({
  releaseMirror: saved.releaseMirror?.url ?? "",
  releaseMirrorCA: saved.releaseMirror?.caBundle ?? "",
});

const positive = (n: number | undefined): string => (n !== undefined && n > 0 ? String(n) : "");
const joined = (values: string[] | undefined): string => (values ?? []).join(", ");

const networkFields = (
  saved: ManagementSettings,
): Pick<SetupForm, "vlan" | "mtu" | "families" | "nodeAddresses6" | "gateway6" | "searchDomains" | "timeServers"> => ({
  vlan: positive(saved.vlan),
  mtu: positive(saved.mtu),
  families: choiceOf(saved.ipFamilies),
  nodeAddresses6: (saved.nodeAddressesIPv6 ?? []).join("\n"),
  gateway6: saved.gatewayIPv6 ?? "",
  searchDomains: joined(saved.searchDomains),
  timeServers: joined(saved.timeServers),
});

const proxyFields = (
  saved: ManagementSettings,
): Pick<
  SetupForm,
  | "proxyURL"
  | "proxyUser"
  | "proxyPassword"
  | "proxyPasswordSaved"
  | "proxyPasswordAction"
  | "proxyExceptions"
  | "proxyCA"
> => ({
  proxyURL: saved.proxy?.url ?? "",
  proxyUser: saved.proxy?.user ?? "",
  proxyPassword: "",
  proxyPasswordSaved: saved.proxy?.passwordSet === true,
  proxyPasswordAction: "keep",
  proxyExceptions: joined(saved.proxy?.noProxy),
  proxyCA: saved.proxy?.caBundle ?? "",
});

/** formOf fills the form from saved settings, or with nothing chosen yet. */
export function formOf(saved: ManagementSettings = unsaved): SetupForm {
  return {
    nodes: saved.nodes,
    imageDatastore: saved.imageDatastore,
    vmDatastore: saved.vmDatastore,
    bridge: saved.bridge,
    nodeAddresses: saved.nodeAddresses.join("\n"),
    apiAddress: saved.apiAddress,
    gateway: saved.gateway,
    dnsServers: saved.dnsServers.join(", "),
    ...networkFields(saved),
    workloadDatastores: saved.workloadDatastores,
    workloadBridges: saved.workloadBridges,
    bootstrapDatastore: saved.bootstrapDatastore,
    mirrors: formatMirrors(saved.registryMirrors),
    ...chartFields(saved),
    ...releaseFields(saved),
    siteCA: saved.siteCA ?? "",
    timeZone: saved.timeZone ?? "",
    vmIDRange: vmIDRangeOf(saved.workloadVMIDRange),
    ...proxyFields(saved),
    podSubnets: (saved.podSubnets ?? []).join(", "),
    serviceSubnets: (saved.serviceSubnets ?? []).join(", "),
    controllerImage: saved.controllerImage,
    clusterOIDC: saved.clusterOIDC ?? [],
    proxmoxHA: saved.proxmoxHA === true,
    offerHARules: saved.offerHARules === true,
    clusterDatastoreAllocate: saved.clusterDatastoreAllocate === true,
    backupTargets: saved.backupTargets ?? [],
    etcdRestore: saved.etcdRestore === true,
    ...refreshFields(saved.templateRefresh),
    clusterSysAudit: saved.clusterSysAudit !== false,
    nodeBootLogs: saved.nodeBootLogs !== false,
    apiAuditLog: saved.apiAuditLog !== false,
    extraClusterNamespaces: saved.extraClusterNamespaces ?? [],
    headlampSignIn: saved.headlampSignIn === true,
    headlampActions: saved.headlampActions === true,
    passphrase: "",
  };
}

export type SetupField =
  | "nodes"
  | "imageDatastore"
  | "vmDatastore"
  | "bridge"
  | "vlan"
  | "mtu"
  | "nodeAddresses"
  | "nodeAddresses6"
  | "apiAddress"
  | "gateway"
  | "gateway6"
  | "dnsServers"
  | "searchDomains"
  | "timeServers"
  | "workload"
  | "bootstrapDatastore"
  | "clusterOIDC"
  | "backupTargets"
  | "mirrors"
  | "chartMirrors"
  | "chartMirrorCA"
  | "releaseMirror"
  | "releaseMirrorCA"
  | "siteCA"
  | "timeZone"
  | "vmIDRange"
  | "proxyURL"
  | "proxyUser"
  | "proxyPassword"
  | "proxyExceptions"
  | "proxyCA"
  | "podSubnets"
  | "serviceSubnets"
  | "refreshTimeZone"
  | "refreshVLAN"
  | "refreshAddress"
  | "refreshGateway"
  | "refreshDNS"
  | "passphrase";

// The first run's steps, in order. The Administration page shows them all at once, each a section.
const allSetupSteps = ["Placement", "Network", "Clusters", "Services", "Passphrase", "Review"] as const;
type SetupStep = (typeof allSetupSteps)[number];

const stepFields: Record<SetupStep, SetupField[]> = {
  Placement: ["nodes", "vmDatastore", "imageDatastore", "bootstrapDatastore"],
  Network: [
    "bridge",
    "vlan",
    "mtu",
    "nodeAddresses",
    "nodeAddresses6",
    "apiAddress",
    "gateway",
    "gateway6",
    "dnsServers",
    "searchDomains",
    "timeServers",
    "podSubnets",
    "serviceSubnets",
    "mirrors",
    "chartMirrors",
    "chartMirrorCA",
    "releaseMirror",
    "releaseMirrorCA",
    "siteCA",
    "timeZone",
    "vmIDRange",
    "proxyURL",
    "proxyUser",
    "proxyPassword",
    "proxyExceptions",
    "proxyCA",
  ],
  Clusters: ["workload", "refreshTimeZone", "refreshVLAN", "refreshAddress", "refreshGateway", "refreshDNS"],
  Services: ["clusterOIDC", "backupTargets"],
  Passphrase: ["passphrase"],
  Review: [],
};

const stepOf = (k: SetupField): SetupStep => allSetupSteps.find((s) => stepFields[s].includes(k)) ?? "Placement";

// What each step keeps behind its Advanced group: a problem in one opens the group.
const advancedFields: Record<SetupStep, SetupField[]> = {
  Placement: ["imageDatastore", "bootstrapDatastore"],
  Network: ["vlan", "mtu", "searchDomains", "timeServers", "timeZone", "vmIDRange", "podSubnets", "serviceSubnets"],
  Clusters: ["refreshTimeZone", "refreshVLAN", "refreshAddress", "refreshGateway", "refreshDNS"],
  Services: [],
  Passphrase: [],
  Review: [],
};

// The fields of the company network group: the proxy, the CA and the mirrors.
const companyFields: SetupField[] = [
  "mirrors",
  "chartMirrors",
  "chartMirrorCA",
  "releaseMirror",
  "releaseMirrorCA",
  "siteCA",
  "proxyURL",
  "proxyUser",
  "proxyPassword",
  "proxyExceptions",
  "proxyCA",
];

// preferredDisk is the storage for the management cluster's disks a first run starts from: a shared
// one, which lets its VMs move between nodes, else the one with the most room.
function preferredDisk(storages: Storage[], offered: string[]): string {
  const [best] = storages
    .filter((s) => offered.includes(s.storage) && s.content.includes("images"))
    .toSorted((a, b) => Number(b.shared) - Number(a.shared) || b.avail - a.avail);
  return best?.storage ?? "";
}

// isoOnly is a storage that allows nothing but ISO images. Cluster API takes full control of the
// storage it keeps cloud-init ISOs on, so one of its own is the fit, and the first run starts there
// instead of on one that also holds disks or backups.
function isoOnly(storages: Storage[], names: string[]): string | undefined {
  return names.find((name) => storages.filter((s) => s.storage === name).every((s) => s.content.length === 1));
}

// sharesHost tells whether one Proxmox VE host's loss can take the backup volume, as the module
// decides it: the VM disks' storage is a node's own, or the cluster has one node. It is false while
// either is unread.
function sharesHost(storages: Storage[] | undefined, nodes: PveNode[], vmDatastore: string): boolean {
  const disk = (storages ?? []).filter((s) => s.storage === vmDatastore);
  if (disk.length === 0 || nodes.length === 0) {
    return false;
  }
  return nodes.length < 2 || !disk.some((s) => s.shared);
}

// uplink is the bridge a node reaches its gateway through, or else one it has an address on.
// Two that fit equally are a tie, so none is chosen and the select offers both.
const sole = (fits: Bridge[]): Bridge | undefined => (fits.length === 1 ? fits[0] : undefined);

function uplink(bridges: Bridge[]): Bridge | undefined {
  const gated = bridges.filter((b) => filled(b.gateway) || filled(b.gateway6));
  return gated.length > 0 ? sole(gated) : sole(bridges.filter((b) => filled(b.cidr) || filled(b.cidr6)));
}

// startFamilies is a first run's address families: IPv6 where the first node's uplink has no IPv4 network.
const startFamilies =
  (read: Record<string, Bridge[]>, kept: boolean) =>
  (f: SetupForm): SetupForm =>
    !kept && f.families === "ipv4" && v6Only(uplink(read[f.nodes[0] ?? ""] ?? [])) ? { ...f, families: "ipv6" } : f;

// v6Only tells whether a bridge has an IPv6 network and no IPv4 one.
const v6Only = (b: Bridge | undefined): boolean => b !== undefined && filled(b.cidr6) && !filled(b.cidr);

const orElse = (value: string, otherwise: string): string => (value === "" ? otherwise : value);

// The fields and words of each family's node network.
const familyFields: Record<
  Family,
  {
    addresses: "nodeAddresses" | "nodeAddresses6";
    gateway: "gateway" | "gateway6";
    saved: "nodeAddresses" | "nodeAddressesIPv6";
    example: string;
    reserved: string;
  }
> = {
  IPv4: {
    addresses: "nodeAddresses",
    gateway: "gateway",
    saved: "nodeAddresses",
    example: "192.0.2.11/24",
    reserved: "a network or broadcast address",
  },
  IPv6: {
    addresses: "nodeAddresses6",
    gateway: "gateway6",
    saved: "nodeAddressesIPv6",
    example: "2001:db8::11/64",
    reserved: "its network's own address",
  },
};

interface NodeNetwork {
  ip: Address;
  bits: number;
  taken: bigint[];
}

// nodeNetwork checks one family's node addresses against each other and the gateway, as the
// appliance does: one network, the gateway in it, no address taken twice. It returns the network
// or the problem.
function nodeNetwork(addresses: string[], gateway: Address | undefined, family: Family): NodeNetwork | string {
  const wrongCount = "Enter 1, 3 or 5 addresses.";
  if (!nodeCounts.has(addresses.length)) {
    return wrongCount;
  }
  const taken: bigint[] = [];
  let first: { ip: Address; bits: number } | undefined;
  for (const a of addresses) {
    const parsed = parseCidr(a);
    if (parsed === undefined || parsed.bits === 0 || parsed.address.family !== family) {
      return `${a} is not in the form ${familyFields[family].example}.`;
    }
    const { address: ip, bits: n } = parsed;
    if (reservedAddresses(ip, n).includes(ip.value)) {
      return `${a} is ${familyFields[family].reserved}.`;
    }
    if (taken.includes(ip.value)) {
      return `${a} is listed twice.`;
    }
    if (gateway !== undefined && !gatewayReaches(ip, n, gateway)) {
      return `${a} is outside the gateway's network.`;
    }
    if (first && (first.bits !== n || !sameNetwork(ip, first.ip, n))) {
      return `Put ${a} in the same network as ${addresses[0]}.`;
    }
    first ??= { ip, bits: n };
    taken.push(ip.value);
  }
  return first ? { ...first, taken } : wrongCount;
}

// setupFieldProblems says, by field, what keeps the settings from being applied. The passphrase is
// asked only where the state needs one (asks). A management cluster that exists (was) keeps its
// nodes' addresses, as the appliance insists.
export function setupFieldProblems(
  f: SetupForm,
  asks = false,
  was?: ManagementSettings,
): Partial<Record<SetupField, string>> {
  const p: SetupProblems = {
    ...placementProblems(f),
    ...networkProblems(f, was),
    ...offerProblems(f),
    ...refreshProblems(f),
  };
  if (asks && f.passphrase === "") {
    p.passphrase = "Enter the state passphrase.";
  } else if (asks && passphraseShort(f.passphrase)) {
    p.passphrase = `Use at least ${minPassphrase} characters.`;
  }
  return p;
}

type SetupProblems = Partial<Record<SetupField, string>>;

// placementProblems are those of where the management cluster's VMs go.
function placementProblems(f: SetupForm): SetupProblems {
  const p: SetupProblems = {};
  const addresses = primaryAddresses(f);
  if (f.nodes.length === 0) {
    p.nodes = "Choose at least one Proxmox VE node.";
  } else if (addresses.length > 0 && f.nodes.length > addresses.length) {
    p.nodes = "Choose no more nodes than addresses.";
  }
  if (!f.vmDatastore) {
    p.vmDatastore = "Choose a storage.";
  }
  if (!f.imageDatastore) {
    p.imageDatastore = "Choose a storage.";
  }
  if (!f.bootstrapDatastore) {
    p.bootstrapDatastore = "Choose a storage.";
  }
  if (!f.bridge) {
    p.bridge = "Choose a bridge.";
  }
  if (f.vlan && !isVLAN(f.vlan)) {
    p.vlan = "A whole number from 1 to 4094.";
  }
  if (f.mtu && !isMTU(f.mtu)) {
    p.mtu = `A whole number from ${minMTU} to ${maxMTU}.`;
  }
  return p;
}

// primaryAddresses are the node addresses of the primary family, one per node.
const primaryAddresses = (f: SetupForm): string[] =>
  list(f[familyFields[familiesOf(f.families)[0] ?? "IPv4"].addresses]);

// What a family's node network gives the API address check: its gateway and network, where valid.
interface FamilyNetwork {
  family: Family;
  gateway: Address | undefined;
  network: NodeNetwork | undefined;
}

// familyNetwork checks one family's node addresses and gateway. A management cluster that exists
// (was) keeps its nodes' addresses, as the appliance insists.
function familyNetwork(
  f: SetupForm,
  family: Family,
  was: ManagementSettings | undefined,
): { problems: SetupProblems; net: FamilyNetwork } {
  const keys = familyFields[family];
  const p: SetupProblems = {};
  const addresses = list(f[keys.addresses]);
  const typed = parseAddress(f[keys.gateway]);
  const gateway = typed?.family === family ? typed : undefined;
  if (gateway === undefined) {
    p[keys.gateway] = `Enter an ${family} address.`;
  }
  const network = nodeNetwork(addresses, gateway, family);
  if (typeof network === "string") {
    p[keys.addresses] = network;
  }
  const kept = was?.[keys.saved] ?? [];
  if (kept.some((a, i) => addresses[i] !== a)) {
    p[keys.addresses] = `Keep ${kept.join(", ")} first and add new addresses after.`;
  }
  return { problems: p, net: { family, gateway, network: typeof network === "string" ? undefined : network } };
}

// apiAddressProblem holds the API address to the primary family's network.
function apiAddressProblem(apiAddress: string, primary: FamilyNetwork): string | undefined {
  const ip = parseAddress(apiAddress);
  if (ip?.family !== primary.family) {
    return `Enter an ${primary.family} address.`;
  }
  if (ip.value === primary.gateway?.value || primary.network?.taken.includes(ip.value) === true) {
    return "Use an unused address, not a node's or the gateway's.";
  }
  if (primary.network !== undefined && !sameNetwork(ip, primary.network.ip, primary.network.bits)) {
    return "Use an address in the nodes' network.";
  }
  return undefined;
}

// dnsProblem holds the DNS servers to the families: each of one of them, and one of each.
function dnsProblem(servers: string[], families: readonly Family[]): string | undefined {
  if (servers.length === 0) {
    return "Enter at least one DNS server.";
  }
  const got = servers.map((d) => familyOf(d));
  if (got.includes(undefined)) {
    return "Enter IP addresses only.";
  }
  const [only] = families;
  if (families.length === 1 && got.some((g) => g !== only)) {
    return `Enter ${only} addresses only.`;
  }
  const lacking = families.find((family) => !got.includes(family));
  return lacking === undefined ? undefined : `Add an ${lacking} DNS server too.`;
}

// networkProblems are those of the management cluster's addresses, for each of its families.
function networkProblems(f: SetupForm, was: ManagementSettings | undefined): SetupProblems {
  const families = familiesOf(f.families);
  const checked = families.map((family) => familyNetwork(f, family, was));
  const p: SetupProblems = {};
  for (const c of checked) {
    Object.assign(p, c.problems);
  }
  const [primary] = checked;
  const apiProblem = primary === undefined ? undefined : apiAddressProblem(f.apiAddress, primary.net);
  if (apiProblem !== undefined) {
    p.apiAddress = apiProblem;
  }
  // Node i takes the i-th address of each family.
  if (
    families.length > 1 &&
    p.nodeAddresses6 === undefined &&
    list(f.nodeAddresses6).length !== list(f.nodeAddresses).length
  ) {
    p.nodeAddresses6 = "Enter as many IPv6 as IPv4 addresses.";
  }
  const dns = dnsProblem(list(f.dnsServers), families);
  if (dns !== undefined) {
    p.dnsServers = dns;
  }
  const domains = searchDomainsProblem(list(f.searchDomains));
  if (domains !== undefined) {
    p.searchDomains = domains;
  }
  if (list(f.timeServers).some((t) => /[\s/:]/u.test(t) && !isIP(t))) {
    p.timeServers = "Enter host names or IP addresses only.";
  }
  return p;
}

/** proxySummary is the proxy as the review shows it: the address and user, never a password. */
export function proxySummary(proxy: ManagementSettings["proxy"]): string {
  if (!proxy) {
    return "None";
  }
  if (!filled(proxy.user)) {
    return proxy.url;
  }
  return `${proxy.url}, user ${proxy.user}${proxy.passwordSet === true || filled(proxy.password) ? ", password set" : ""}`;
}

// proxyProblems are those of the proxy's address, user, exceptions and certificate authority. The
// errors never repeat what was typed, which may be a password.
function proxyProblems(f: SetupForm): SetupProblems {
  const p: SetupProblems = {};
  if (!filled(f.proxyURL)) {
    if (list(f.proxyExceptions).length > 0 || filled(f.proxyCA) || filled(f.proxyUser)) {
      p.proxyURL = "Enter the proxy address.";
    }
    return p;
  }
  if (f.proxyURL.includes("@")) {
    p.proxyURL = "Leave the user name and password out. They have fields of their own.";
  } else if (!/^https?:\/\/[^\s/?#]+\/?$/u.test(f.proxyURL.trim())) {
    p.proxyURL = "Use an http:// or https:// address without a path.";
  }
  if (!filled(f.proxyUser) && f.proxyPassword !== "") {
    p.proxyUser = "Enter the user name for the password.";
  }
  const wrong = list(f.proxyExceptions).find((e) => !/^[\w*.:/[\]-]+$/u.test(e));
  if (wrong !== undefined) {
    p.proxyExceptions = `${wrong} is no host, domain, address or network.`;
  }
  const caProblem = filled(f.proxyCA) ? bundleProblem(f.proxyCA, applianceAuthorityKiB) : undefined;
  if (caProblem !== undefined) {
    p.proxyCA = caProblem;
  }
  return p;
}

// badMirror is the first line of the registry mirrors that is no registry=endpoint.
function badMirror(mirrors: string): string | undefined {
  return mirrorLines(mirrors).find((line) => {
    const [registry, endpoint, ...rest] = line.split("=").map((x) => x.trim());
    return (
      rest.length > 0 ||
      !filled(registry) ||
      /[\s/]/u.test(registry) ||
      !/^https?:\/\/[^\s/]+(?:\/\S*)?$/u.test(endpoint ?? "")
    );
  });
}

// badChartMirror is the first line of the chart mirrors that is no host=address with an oci://,
// https:// or http:// address that has no credentials and no trailing slash.
function badChartMirror(mirrors: string): string | undefined {
  return mirrorLines(mirrors).find((line) => {
    const at = line.indexOf("=");
    if (at < 1) {
      return true;
    }
    const host = line.slice(0, at).trim();
    const address = line.slice(at + 1).trim();
    return (
      !filled(host) ||
      /[\s/@=]/u.test(host) ||
      !/^(?:oci|https?):\/\/[^\s/@?#=]+(?:\/[^\s@?#]*[^\s/@?#])?$/u.test(address)
    );
  });
}

// chartMirrorProblems are those of the chart mirrors and their certificate authority.
function chartMirrorProblems(f: SetupForm): SetupProblems {
  const p: SetupProblems = {};
  const bad = badChartMirror(f.chartMirrors);
  if (bad !== undefined) {
    p.chartMirrors = `${bad} is not in the form host=oci://mirror.example/path.`;
  }
  if (filled(f.chartMirrorCA)) {
    const problem =
      mirrorLines(f.chartMirrors).length === 0
        ? "Add a chart mirror first."
        : bundleProblem(f.chartMirrorCA, applianceAuthorityKiB);
    if (problem !== undefined) {
      p.chartMirrorCA = problem;
    }
  }
  return p;
}

// releaseMirrorAddress is an http(s):// address that a node's command line carries as it is.
const releaseMirrorAddress = /^https?:\/\/[A-Za-z0-9._~:[\]-]+(?<path>\/[A-Za-z0-9._~:/[\]-]*[A-Za-z0-9._~:[\]-])?$/u;

// releaseMirrorProblems are those of the release mirror and its certificate authority.
function releaseMirrorProblems(f: SetupForm): SetupProblems {
  const p: SetupProblems = {};
  const address = f.releaseMirror.trim();
  if (address !== "" && !releaseMirrorAddress.test(address)) {
    p.releaseMirror = "Use an http:// or https:// address with no trailing slash, query or credentials.";
  }
  if (filled(f.releaseMirrorCA)) {
    const problem = bundleProblem(f.releaseMirrorCA);
    if (problem !== undefined) {
      p.releaseMirrorCA = problem;
    } else if (address === "") {
      p.releaseMirrorCA = "Add a release mirror first.";
    } else if (!address.startsWith("https://")) {
      p.releaseMirrorCA = "A certificate needs an https:// mirror.";
    }
  }
  return p;
}

// siteDefaultProblems are those of the site CA and the VM ID range. The server judges the time zone,
// with its own time zone database, as useTimeZoneProblem asks it.
function siteDefaultProblems(f: SetupForm): SetupProblems {
  const p: SetupProblems = {};
  const range = vmIDRangeProblem(f.vmIDRange);
  if (range !== undefined) {
    p.vmIDRange = range;
  }
  const problem = filled(f.siteCA) ? bundleProblem(f.siteCA) : undefined;
  if (problem !== undefined) {
    p.siteCA = problem;
  }
  return p;
}

// bundleProblem is what the server says of the layout of a bundle as it is saved, as an error.
// The appliance's limit of the proxy's and the chart mirrors' authorities.
const applianceAuthorityKiB = 256;

function bundleProblem(bundle: string, maxKiB?: number): string | undefined {
  const problem = certificateBundleProblem(`${bundle.trim()}\n`, maxKiB);
  return problem === undefined ? undefined : `${sentence(problem)}.`;
}

// useTimeZoneProblem asks the server whether it knows the time zone, once the typing has paused.
// Empty is no problem: the schedules then stay in UTC.
export function useTimeZoneProblem(timeZone: string): string | undefined {
  const zone = timeZone.trim();
  const [verdict, setVerdict] = useState<{ zone: string; problem: string | undefined }>();
  useEffect(() => {
    let current = true;
    async function ask(): Promise<void> {
      if (zone === "") {
        return;
      }
      try {
        await api.timeZoneCheck(zone);
        if (current) {
          setVerdict({ zone, problem: undefined });
        }
      } catch (err) {
        // Only a refusal is a verdict. A failure to answer leaves the zone unjudged, as saving judges it.
        if (current && err instanceof ApiError && err.status === httpUnprocessable) {
          // A field error carries no request id, which only ErrorBox shows.
          setVerdict({ zone, problem: err.message });
        }
      }
    }
    const timer = window.setTimeout(() => {
      void ask();
    }, timeZoneAskDelayMs);
    return () => {
      current = false;
      window.clearTimeout(timer);
    };
  }, [zone]);
  return verdict?.zone === zone ? verdict.problem : undefined;
}

const timeZoneAskDelayMs = 400;
const httpUnprocessable = 422;

/** siteCARollText says what saving a site CA does to the clusters, empty where nothing changes. */
export function siteCARollText(roll: SiteCARoll): string {
  const total = roll.now + roll.windows + roll.waiting;
  if (total === 0) {
    return "";
  }
  const parts = [
    ...(roll.now > 0 ? [`${roll.now} now`] : []),
    ...(roll.windows > 0 ? [`${roll.windows} at window`] : []),
    ...(roll.waiting > 0 ? [`${roll.waiting} queued`] : []),
  ];
  return `Replaces nodes (${parts.join(", ")}).`;
}

// SiteCARollNote tells, before the site CA is saved, how many clusters take it and when.
function SiteCARollNote({ siteCA }: { siteCA: string }): JSX.Element | null {
  const [text, setText] = useState("");
  // Clearing a site CA that was there replaces the nodes of the clusters that hold it too.
  const complete = siteCA.includes("-----END CERTIFICATE-----");
  const blank = siteCA.trim() === "";
  const [wasFilled, setWasFilled] = useState(!blank);
  if (!blank && !wasFilled) {
    setWasFilled(true);
  }
  const candidate = complete ? `${siteCA.trim()}\n` : "";
  const asks = complete || (blank && wasFilled);
  useEffect(() => {
    let current = true;
    async function load(): Promise<void> {
      try {
        const roll = asks ? await api.siteCARoll(candidate) : undefined;
        if (current) {
          setText(roll === undefined ? "" : siteCARollText(roll));
        }
      } catch {
        // Saving says what is wrong with the authority.
        if (current) {
          setText("");
        }
      }
    }
    void load();
    return () => {
      current = false;
    };
  }, [asks, candidate]);
  return text === "" ? null : <div>{text}</div>;
}

// offerProblems are those of what the management cluster offers the clusters it makes.
function offerProblems(f: SetupForm): SetupProblems {
  const p: SetupProblems = {};
  if (f.workloadDatastores.length === 0) {
    p.workload = "Choose at least one storage.";
  } else if (f.workloadBridges.length === 0) {
    p.workload = "Choose at least one bridge.";
  }
  const oidc = oidcProblems(f.clusterOIDC);
  if (oidc.length > 0) {
    p.clusterOIDC = oidc.join(" ");
  }
  const targets = targetProblems(f.backupTargets);
  if (targets.length > 0) {
    p.backupTargets = targets.join(" ");
  }
  const bad = badMirror(f.mirrors);
  if (bad !== undefined) {
    p.mirrors = `${bad} is not in the form ghcr.io=https://mirror.example:5000.`;
  }
  Object.assign(p, chartMirrorProblems(f), releaseMirrorProblems(f), siteDefaultProblems(f), proxyProblems(f));
  for (const key of ["podSubnets", "serviceSubnets"] as const) {
    const wrong = list(f[key]).find((r) => rangeProblem(r) !== undefined);
    if (wrong !== undefined) {
      p[key] = `${wrong} is not a network address like 10.244.0.0/16.`;
    }
  }
  return p;
}

// refreshProblems are those of the static network of the VM that prepares a template's image.
function refreshProblems(f: SetupForm): SetupProblems {
  const p: SetupProblems = {};
  if (!f.refresh) {
    return p;
  }
  if (f.refreshVLAN && !isVLAN(f.refreshVLAN)) {
    p.refreshVLAN = "A whole number from 1 to 4094.";
  }
  const dns = list(f.refreshDNS);
  if (!f.refreshAddress) {
    if (f.refreshGateway || dns.length > 0) {
      p.refreshAddress = "Enter an address, or clear gateway and DNS for DHCP.";
    }
    return p;
  }
  const build = parseCidr(f.refreshAddress);
  if (build === undefined) {
    p.refreshAddress = "Enter an address like 192.0.2.50/24 or 2001:db8::50/64.";
    return p;
  }
  const gateway = parseAddress(f.refreshGateway);
  if (gateway === undefined || !gatewayReaches(build.address, build.bits, gateway)) {
    p.refreshGateway = "Enter a gateway in the build address's network.";
  }
  if (dns.some((d) => !isIP(d))) {
    p.refreshDNS = "Enter IP addresses only.";
  }
  return p;
}

export function setupProblems(f: SetupForm, asks = false): string[] {
  return Object.values(setupFieldProblems(f, asks));
}

// running tells whether the page has to follow a run: one going on, or an apply that succeeded
// and waits for the interface to switch to the new cluster. A removal that succeeded is over.
const running = (s: SetupStatus): s is SetupStatus & { job: Job } =>
  s.job !== undefined &&
  (s.job.state === "running" || (s.job.kind !== "remove" && s.job.state === "succeeded" && !s.ready));

// Setup is the appliance's first run: it creates the management cluster with the signed-in
// administrator's Proxmox VE session.
export function Setup({ onReady }: { onReady?: () => void }): JSX.Element {
  const read = usePoll(api.setupStatus, (s) => (s && running(s) ? pollRunning : pollIdle));
  const { data: status, error, reload } = read;
  const [editing, setEditing] = useState(false);
  const ready = status?.ready;
  useEffect(() => {
    if (ready === true) {
      onReady?.();
    }
  }, [ready, onReady]);

  if (!status) {
    return (
      <section className="panel">
        <ReadError read={read} />
        {!filled(error) && <Skeleton rows={6} />}
      </section>
    );
  }
  if (!status.allowed) {
    return (
      <section className="panel">
        <div className="toolbar">
          <h2>Not set up yet</h2>
        </div>
        <p className="pad">
          Ask a Proxmox VE user with the Administrator role on the root path <code>/</code> to set it up.
        </p>
      </section>
    );
  }
  if (running(status)) {
    return <Progress job={status.job} />;
  }
  const reloaded = (): void => {
    void reload();
  };
  // A first run that failed shows the failure with the way on, not the wizard from its start.
  if (!editing && status.settings !== undefined && status.job?.state === "failed" && !status.job.stale) {
    return <FailedSetup status={status} saved={status.settings} onEdit={() => setEditing(true)} onStarted={reloaded} />;
  }
  return <SetupWizard status={status} onStarted={reloaded} />;
}

// FailedSetup is the first run after it failed: Retry runs the saved settings again, Edit settings
// goes back to the wizard.
function FailedSetup({
  status,
  saved,
  onEdit,
  onStarted,
}: {
  status: SetupStatus;
  saved: ManagementSettings;
  onEdit: () => void;
  onStarted: () => void;
}): JSX.Element {
  const [retrying, setRetrying] = useState(false);
  return (
    <section className="panel setup-run">
      <div className="toolbar">
        <h2>Set up Kubehenge</h2>
      </div>
      <div className="pad">
        <LastRun
          status={status}
          manage={false}
          onTakenOver={onStarted}
          onRetry={() => setRetrying(true)}
          onEdit={onEdit}
        />
      </div>
      {retrying && (
        <ApplyDialog
          title="Retry setup"
          action="Retry"
          settings={saved}
          onClose={() => setRetrying(false)}
          onStarted={onStarted}
        />
      )}
    </section>
  );
}

// ManagementCluster is the management cluster's part of the Administration page: its settings, and
// applying them again, which brings it to what this appliance carries or repairs it.
export function ManagementCluster({
  status,
  reload,
  editing,
  onEditing: setEditing,
}: {
  status: SetupStatus;
  reload: () => Promise<void>;
  editing: boolean;
  onEditing: (editing: boolean) => void;
}): JSX.Element {
  const editHeading = useRef<HTMLHeadingElement>(null);
  // The form opens where the summary was, with the cursor on its heading.
  useEffect(() => {
    if (editing) {
      editHeading.current?.focus();
    }
  }, [editing]);
  if (running(status)) {
    return <Progress job={status.job} />;
  }
  const started = (): void => {
    setEditing(false);
    void reload();
  };
  if (editing || !status.settings) {
    return (
      <SetupWizard
        status={status}
        manage
        headingRef={editHeading}
        onStarted={started}
        onCancel={status.settings ? () => setEditing(false) : undefined}
      />
    );
  }
  return (
    <ManagedSummary status={status} settings={status.settings} onEdit={() => setEditing(true)} onStarted={started} />
  );
}

function FailedRun({
  job,
  when,
  onRetry,
  onEdit,
}: {
  job: Job;
  when: string;
  onRetry?: (() => void) | undefined;
  onEdit?: (() => void) | undefined;
}): JSX.Element {
  const log = job.log ?? [];
  return (
    <div className="error failure" role="alert">
      <div className="failure-head">
        <Status state="error" text={job.automatic === true ? "Automatic upgrade failed" : "Last run failed"} />
        <span className="release-time">{when}</span>
        {onRetry !== undefined && (
          <button type="button" className="primary" onClick={onRetry}>
            Retry
          </button>
        )}
        {onEdit !== undefined && (
          <button type="button" onClick={onEdit}>
            Edit settings
          </button>
        )}
      </div>
      {job.automatic === true && <p>It retries at the next upgrade hour.</p>}
      {(filled(job.error) || log.length > 0) && (
        <Detail>
          {filled(job.error) && <p>{job.error}</p>}
          {log.length > 0 && (
            <>
              <LogActions job={job} />
              <pre className="log">{log.slice(-logLines).join("\n")}</pre>
            </>
          )}
        </Detail>
      )}
    </div>
  );
}

function LastRun({
  status,
  manage,
  onTakenOver,
  onRetry,
  onEdit,
}: {
  status: SetupStatus;
  manage: boolean;
  onTakenOver: () => void;
  onRetry?: () => void;
  onEdit?: () => void;
}) {
  const { job } = status;
  if (!job) {
    return null;
  }
  const when = dateTime(job.finished ?? job.started);
  return (
    <>
      {filled(status.siteFault) && (
        <div className="error" role="alert">
          {status.siteFault}
        </div>
      )}
      {manage && job.state === "succeeded" && job.kind !== "remove" && (
        <p>
          <Status state="ok" text="Applied" />{" "}
          <span className="muted">
            {job.automatic === true ? `${when} by automatic upgrade` : `${when} by ${job.user}`}
          </span>
        </p>
      )}
      {job.state === "succeeded" && job.kind === "remove" && (
        <p className="muted">
          Management cluster removed {when} by {job.user}
        </p>
      )}
      {job.state === "failed" && job.stale && (
        <div className="error" role="alert">
          A newer state changed the management cluster. This appliance's state is from apply {job.stale.local}.
          <TakeOver stale={job.stale} onDone={onTakenOver} />
        </div>
      )}
      {job.state === "failed" && !job.stale && <FailedRun job={job} when={when} onRetry={onRetry} onEdit={onEdit} />}
    </>
  );
}

// refreshSummary says when and where the templates are built again.
function refreshSummary(s: ManagementSettings): string {
  const f = refreshFields(s.templateRefresh);
  if (!f.refresh) {
    return "Off";
  }
  const disks = filled(f.refreshStorage) ? f.refreshStorage : (s.workloadDatastores[0] ?? "first cluster storage");
  const parts = [
    `${weekdayName(f.refreshWeekday)} ${f.refreshTime} ${filled(f.refreshTimeZone) ? f.refreshTimeZone : (s.timeZone ?? "UTC")}`,
    `on ${disks}`,
    filled(f.refreshAddress) ? f.refreshAddress : "DHCP",
  ];
  if (f.creatorBuilds) {
    parts.push("creators may request builds");
  }
  if (!f.kubeadmPatches) {
    parts.push("no kubeadm patch builds");
  }
  return parts.join(", ");
}

const onOff = (on: boolean, detail = "On"): string => (on ? detail : "Off");

// optInRows summarise the choices, each off by default, that let Kubehenge or the clusters do more
// in Proxmox VE than their pools allow.
function optInRows(s: ManagementSettings): [string, string][] {
  return [
    ["Proxmox VE HA", onOff(s.proxmoxHA === true)],
    ["HA rule placements", onOff(s.offerHARules === true)],
    ["CSI plugin", onOff(s.clusterDatastoreAllocate === true)],
    ["HA rule labels", onOff(s.clusterSysAudit !== false)],
    ["Nodes' boot logs", onOff(s.nodeBootLogs !== false)],
    ["kubectl changes", onOff(s.apiAuditLog !== false)],
  ];
}

function headlampRows(s: ManagementSettings): [string, string][] {
  return [
    ["Headlamp sign-in", onOff(s.headlampSignIn === true, "On, as cluster-admin")],
    ["Headlamp actions", onOff(s.headlampActions === true)],
  ];
}

const releaseMirrorSummary = (s: ManagementSettings): string => s.releaseMirror?.url ?? "GitHub";

function chartMirrorsSummary(s: ManagementSettings): string {
  const mirrors = s.chartRepositories?.mirrors;
  return mirrors ? formatChartMirrors(mirrors).split("\n").join(", ") : "None";
}

function placementRows(s: ManagementSettings): [string, string][] {
  return [
    ["Proxmox VE nodes", s.nodes.join(", ")],
    ["VM disks", s.vmDatastore],
    ["Talos image", s.imageDatastore],
    ["Cloud-init images", s.bootstrapDatastore],
  ];
}

function networkRows(s: ManagementSettings): [string, string][] {
  return [
    ["Bridge", s.vlan !== undefined && s.vlan > 0 ? `${s.bridge}, VLAN ${s.vlan}` : s.bridge],
    ...addressRows(s),
    ["DNS servers", s.dnsServers.join(", ")],
  ];
}

const noneOr = (items: string[] | undefined): string => (items && items.length > 0 ? items.join(", ") : "None");

/** summaryGroups are the saved settings under the setup form's own groups, each setting shown. */
function summaryGroups(s: ManagementSettings, applied: string | undefined): [string, [string, ReactNode][]][] {
  // The groups of the setup form, so that a saved setting is found where it is changed.
  const groups: [string, [string, ReactNode][]][] = [
    ["Placement", placementRows(s)],
    [
      "Network",
      [
        ...networkRows(s),
        ["Time zone", s.timeZone ?? "UTC"],
        ["MTU", s.mtu !== undefined && s.mtu > 0 ? String(s.mtu) : "Bridge's"],
        ["Search domains", searchDomainsOf(s)],
        ["Time servers", timeServersOf(s)],
        ["VM ID range", s.workloadVMIDRange ? vmIDRangeText(vmIDRangeOf(s.workloadVMIDRange), "") : "Next free ID"],
        ["Registry mirrors", s.registryMirrors ? formatMirrors(s.registryMirrors).split("\n").join(", ") : "None"],
        ["Chart mirrors", chartMirrorsSummary(s)],
        ["Release mirror", releaseMirrorSummary(s)],
        ["Site CA", filled(s.siteCA ?? "") ? "Set" : "None"],
        ["Proxy", proxySummary(s.proxy)],
        ["Pod ranges", s.podSubnets?.join(", ") ?? "Automatic"],
        ["Service ranges", s.serviceSubnets?.join(", ") ?? "Automatic"],
      ],
    ],
    [
      "Clusters",
      [
        ["Cluster storages", s.workloadDatastores.join(", ")],
        ["Cluster bridges", s.workloadBridges.join(", ")],
        ["Template refresh", refreshSummary(s)],
      ],
    ],
    [
      "Services",
      [
        ...optInRows(s),
        ...headlampRows(s),
        ["Identity providers", noneOr(s.clusterOIDC?.map((p) => p.issuerURL))],
        [
          "Backup targets",
          s.backupTargets !== undefined && s.backupTargets.length > 0
            ? s.backupTargets.map((t) => targetSummary(t)).join(", ")
            : "None",
        ],
        ["etcd restores", s.etcdRestore === true ? "Guest agent" : "By hand"],
      ],
    ],
  ];
  if (applied !== undefined) {
    groups[0]?.[1].unshift(["Version", `Kubehenge ${applied}`]);
  }
  return groups;
}

// SummaryGroups lists settings under the setup form's groups, a definition list each.
function SummaryGroups({ groups }: { groups: [string, [string, ReactNode][]][] }): JSX.Element {
  return (
    <>
      {groups.map(([group, rows]) => (
        <Fragment key={group}>
          <h4>{group}</h4>
          <dl className="summary">
            {rows.map(([k, v]) => (
              <Fragment key={k}>
                <dt>{k}</dt>
                <dd>{v}</dd>
              </Fragment>
            ))}
          </dl>
        </Fragment>
      ))}
    </>
  );
}

// stepStates is how each step shows in the step bar: the one open, one with a problem the person has seen,
// and one passed with none.
function stepStates(
  steps: readonly SetupStep[],
  index: number,
  problems: { seen: ReadonlySet<SetupStep>; in: (s: SetupStep) => boolean },
): StepState[] {
  return steps.map((s, i): StepState => {
    if (i === index) {
      return "current";
    }
    if (problems.seen.has(s) && problems.in(s)) {
      return "error";
    }
    return i < index && !problems.in(s) ? "done" : "todo";
  });
}

// lockedSteps are the steps out of reach, those after one that has a problem, past the one open.
const lockedSteps = (steps: readonly SetupStep[], index: number, problemsIn: (s: SetupStep) => boolean): boolean[] =>
  steps.map((_, i) => i > index && steps.slice(0, i).some((p) => problemsIn(p)));

const stepAt = (steps: readonly SetupStep[], i: number, fallback: SetupStep): SetupStep => steps[i] ?? fallback;

// reviewRanges are the ranges the check chose, shown on the review's rows of a stepped setup.
const reviewRanges = (
  on: boolean,
  findings: SetupFindings | undefined,
): { pods: string[]; services: string[] } | undefined =>
  on ? { pods: findings?.podRanges ?? [], services: findings?.serviceRanges ?? [] } : undefined;

// withoutRanges leaves the ranges to the review's rows, so that they show once.
const withoutRanges = (found: SetupFindings | undefined): SetupFindings | undefined =>
  found === undefined
    ? undefined
    : {
        errors: found.errors,
        warnings: found.warnings,
        ...(found.missingRoots ? { missingRoots: found.missingRoots } : {}),
      };

// FindingsAt shows the check's findings where reviewLayout puts them: above the review or below the step.
function FindingsAt({
  review,
  inline,
}: {
  review: ReturnType<typeof reviewLayout>;
  inline: boolean;
}): JSX.Element | null {
  return review.inline === inline ? <PreflightFindings findings={review.checks} /> : null;
}

// reviewLayout says where the check's findings show. The stepped setup's review leads with them and
// shows the ranges once, on their rows, so the findings leave them out.
function reviewLayout(
  stepped: boolean,
  reviewing: boolean,
  findings: SetupFindings | undefined,
): { inline: boolean; checks: SetupFindings | undefined; ranges: ReturnType<typeof reviewRanges> } {
  const listed = reviewFindings(reviewing, stepped, findings);
  const inline = stepped && reviewing;
  return {
    inline,
    checks: withoutRanges(listed),
    ranges: reviewRanges(inline, findings),
  };
}

// chosenRanges is what the check chose for a row of the review, empty for any other row.
function chosenRanges(row: string, ranges: { pods: string[]; services: string[] } | undefined): string {
  if (row === "Pod ranges") {
    return ranges?.pods.join(", ") ?? "";
  }
  return row === "Service ranges" ? (ranges?.services.join(", ") ?? "") : "";
}

// ReviewSettings is the first run's last step: what was set, each group named for its step, then the
// settings that keep their default in one block.
// From any step but the last one, a valid form jumps to the review, so a site that keeps every
// pre-filled value reaches Create in two clicks.
function SkipToReview({
  stepped,
  complete,
  following,
  steps,
  onGo,
}: {
  stepped: boolean;
  complete: boolean;
  following: SetupStep | undefined;
  steps: readonly SetupStep[];
  onGo: (step: SetupStep) => void;
}): ReactNode {
  const last = steps.at(-1);
  if (!stepped || !complete || following === undefined || last === undefined || following === last) {
    return null;
  }
  return (
    <button type="button" onClick={() => onGo(last)}>
      Skip to review
    </button>
  );
}

function ReviewSettings({
  settings: s,
  ranges,
  onGo,
}: {
  settings: ManagementSettings;
  /** The ranges the check chose where none is set, so a row never says only Automatic. */
  ranges?: { pods: string[]; services: string[] } | undefined;
  onGo: (step: SetupStep) => void;
}): JSX.Element {
  const base = settings(formOf());
  const defaults = new Map(
    summaryGroups(base, undefined).flatMap(([group, rows]) =>
      rows.map(([k, v]): [string, ReactNode] => [`${group}/${k}`, v]),
    ),
  );
  const all = summaryGroups(s, undefined);
  // A setting that follows another one shows once, under the one it follows.
  const follows: Record<string, string> = { "Cluster storages": "VM disks", "Cluster bridges": "Bridge" };
  const shownBefore = new Map(all.flatMap(([, rows]) => rows.map(([k, v]): [string, ReactNode] => [k, v])));
  const groups = all.map(([group, listed]) => ({
    group,
    rows: listed
      .filter(([k, v]) => follows[k] === undefined || shownBefore.get(follows[k]) !== v)
      .map(([k, v]) => {
        const found = chosenRanges(k, ranges);
        const shown = v === "Automatic" && found !== "" ? found : v;
        return { k, shown, kept: v === defaults.get(`${group}/${k}`) };
      }),
  }));
  const kept = groups.flatMap(({ rows }) => rows.filter((r) => r.kept));
  return (
    <>
      {groups.map(({ group, rows }) => {
        const own = rows.filter((r) => !r.kept);
        const step = allSetupSteps.find((x) => x === group);
        return own.length === 0 ? null : (
          <Fragment key={group}>
            <h4>
              {step === undefined ? (
                group
              ) : (
                <button type="button" className="summary-link" onClick={() => onGo(step)}>
                  {group}
                </button>
              )}
            </h4>
            <dl className="summary">
              {own.map(({ k, shown }) => (
                <Fragment key={k}>
                  <dt>{k}</dt>
                  <dd>{shown}</dd>
                </Fragment>
              ))}
            </dl>
          </Fragment>
        );
      })}
      {kept.length > 0 && (
        <>
          <h4>Defaults</h4>
          <dl className="summary dense">
            {kept.map(({ k, shown }) => (
              <div key={k}>
                <dt>{k}</dt>
                <dd>{shown}</dd>
              </div>
            ))}
          </dl>
        </>
      )}
    </>
  );
}

function ManagedSummary({
  status,
  settings: s,
  onEdit,
  onStarted,
}: {
  status: SetupStatus;
  settings: ManagementSettings;
  onEdit: () => void;
  onStarted: () => void;
}) {
  const [applying, setApplying] = useState(false);
  const applyBlock = blockOf(status.blocked, "apply");
  const applyWhy = applyBlock?.why;
  const groups = summaryGroups(s, undefined);
  const cut = (useProxmoxNodes() ?? []).filter((n) => s.nodes.includes(n.node) && unreachable(n));
  const nodeWhy = cut.length === 0 ? undefined : `${cut.map((n) => n.node).join(", ")} not reachable`;
  const againWhy = applyWhy ?? nodeWhy;
  return (
    <section className="panel">
      <div className="box">
        <h3>Management cluster</h3>
        <ManagementBehind status={status} onStarted={onStarted} />
        <LastRun status={status} manage onTakenOver={onStarted} onRetry={() => setApplying(true)} />
        <div className="summary-head">
          <dl className="summary">
            {status.upgrade?.applied !== undefined && (
              <>
                <dt>Version</dt>
                <dd>Kubehenge {status.upgrade.applied}</dd>
              </>
            )}
            <dt>Nodes</dt>
            <dd>{s.nodes.join(", ")}</dd>
            <dt>API address</dt>
            <dd>{s.apiAddress}</dd>
            <dt>Cluster storages</dt>
            <dd>{s.workloadDatastores.join(", ")}</dd>
          </dl>
          <div className="actions">
            <GateButton type="button" reason={applyWhy} onClick={onEdit}>
              Edit
            </GateButton>
            <GateButton type="button" reason={againWhy} onClick={() => setApplying(true)}>
              Apply again…
            </GateButton>
            <Info about="Apply again">
              Runs the saved settings again and brings the management cluster to this release.
            </Info>
            <Reason block={applyBlock ?? (nodeWhy === undefined ? undefined : { why: nodeWhy })} />
          </div>
        </div>
        <details className="detail settings-fold fold">
          <summary>All settings</summary>
          <SummaryGroups groups={groups} />
        </details>
      </div>
      {applying && (
        <ApplyDialog
          title="Apply settings again"
          action="Apply"
          settings={s}
          busy={status.busyClusters}
          onClose={() => setApplying(false)}
          onStarted={onStarted}
        >
          <p>Runs the saved settings again and brings the management cluster to this release. Clusters keep running.</p>
        </ApplyDialog>
      )}
    </section>
  );
}

// ApplyDialog applies the saved settings again as they are, given the state passphrase where one is
// required. What it brings goes above the passphrase.
export function ApplyDialog({
  title,
  action,
  settings: s,
  unchanged = false,
  busy: busyNames,
  onClose,
  onStarted,
  children,
}: {
  title: string;
  action: string;
  settings: ManagementSettings;
  /** The clusters being changed now, which an apply may disturb. */
  busy?: string[] | undefined;
  /** Nothing differs from what is saved, so there is nothing to apply. */
  unchanged?: boolean;
  onClose: () => void;
  onStarted: () => void;
  children?: ReactNode;
}): JSX.Element {
  const [passphrase, setPassphrase] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const ask = useStatePassphrase();
  const busyClusters = busyNames ?? [];
  const short = ask && passphraseShort(passphrase);
  const apply = async (): Promise<void> => {
    if (short) {
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      await api.setup(s, passphrase);
      onStarted();
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <Dialog
      title={title}
      onClose={onClose}
      onSubmit={() => {
        void apply();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={busy || short || unchanged}>
            {action}
          </button>
        </>
      }
    >
      {busyClusters.length > 0 && (
        <p className="warning">Busy clusters: {busyClusters.join(", ")}. This may disturb them.</p>
      )}
      {children}
      <p className="muted">Takes 10 to 20 minutes.</p>
      {ask && (
        <Field label="State passphrase">
          {(id) => (
            <input
              id={id}
              type="password"
              autoComplete="current-password"
              value={passphrase}
              onChange={(e) => setPassphrase(e.target.value)}
            />
          )}
        </Field>
      )}
      <ErrorBox message={error} />
    </Dialog>
  );
}

// elapsed says how long ago a run started, in whole minutes.
function elapsed(started: string, now = Date.now()): string {
  const minutes = Math.max(0, Math.floor((now - new Date(started).getTime()) / msPerMinute));
  if (minutes < 1) {
    return "under a minute";
  }
  return minutes === 1 ? "1 minute" : `${minutes} minutes`;
}

/** logFileName names a job's saved log after its kind and start, without the colons Windows refuses. */
export const logFileName = (job: Job): string => `${job.kind ?? "apply"}-${job.started.replaceAll(":", "-")}.log`;

// LogActions copies the log the page has, or saves it as a file, for a bug report.
function LogActions({ job }: { job: Job }): JSX.Element {
  const [copied, setCopied] = useState(false);
  const text = `${(job.log ?? []).join("\n")}\n`;
  const copy = async (): Promise<void> => {
    await navigator.clipboard.writeText(text);
    setCopied(true);
  };
  return (
    <div className="actions">
      <button
        type="button"
        onClick={() => {
          void copy();
        }}
      >
        {copied ? "Copied" : "Copy log"}
      </button>
      <button type="button" onClick={() => saveFile(new Blob([text], { type: "text/plain" }), logFileName(job))}>
        Download log
      </button>
    </div>
  );
}

// CancelRun stops the run under way once the user has confirmed. The run then ends as failed, and
// running it again carries on from the state OpenTofu saved.
function CancelRun({ job }: { job: Job }): JSX.Element {
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const cancel = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await api.cancelManagement();
      setAsking(false);
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <>
      <button type="button" disabled={busy} onClick={() => setAsking(true)}>
        {busy ? "Cancelling…" : "Cancel"}
      </button>
      {asking && (
        <Dialog
          title={job.kind === "remove" ? "Cancel the removal?" : "Cancel the apply?"}
          onClose={() => setAsking(false)}
          onSubmit={() => {
            void cancel();
          }}
          actions={
            <>
              <button type="button" onClick={() => setAsking(false)}>
                Keep running
              </button>
              <button type="submit" className="danger" disabled={busy}>
                Cancel run
              </button>
            </>
          }
        >
          <p>The run stops once its current step is saved. Apply again to carry on.</p>
          <ErrorBox message={error} />
        </Dialog>
      )}
    </>
  );
}

// stageOf is a run's stage as the list draws it: the part that changes resources shows its count.
function stageOf(s: JobStage): Stage {
  const stage: Stage = { name: s.name, state: s.state };
  if (s.total !== undefined && s.total > 0) {
    stage.note = `${s.done ?? 0} of ${s.total}`;
  }
  return stage;
}

function Progress({ job }: { job: Job }): JSX.Element {
  const log = job.log ?? [];
  const box = useRef<HTMLPreElement>(null);
  // The log follows new lines as long as the reader has not scrolled up to read.
  const atEnd = useRef(true);
  useLayoutEffect(() => {
    const b = box.current;
    if (b && atEnd.current) {
      b.scrollTop = b.scrollHeight;
    }
  });
  return (
    <section className="panel setup-run">
      <div className="toolbar">
        <h2>{job.kind === "remove" ? "Removing the management cluster" : "Applying the management cluster"}</h2>
        <span className="spacer" />
        <span className="muted">
          {job.automatic === true ? "Started automatically" : `Started by ${job.user}`} {elapsed(job.started)} ago
        </span>
        <CancelRun job={job} />
      </div>
      <div className="pad" aria-live="polite">
        <RunStages label="Steps" stages={(job.stages ?? []).map((s) => stageOf(s))} />
        {(job.stages ?? []).length === 0 && <p className="muted">Starting…</p>}
      </div>
      <details className="detail progress-log">
        <summary>Log</summary>
        {job.lines !== undefined && (
          <p className="muted">
            Last {log.length} of {job.lines} lines
          </p>
        )}
        <LogActions job={job} />
        <pre
          ref={box}
          className="confirm log"
          // oxlint-disable-next-line jsx-a11y/prefer-tag-over-role -- a log that scrolls takes the focus so the keyboard can read it in every browser
          role="region"
          // oxlint-disable-next-line jsx-a11y/no-noninteractive-tabindex -- same
          tabIndex={0}
          aria-label="Log"
          onScroll={(e) => {
            const b = e.currentTarget;
            atEnd.current = b.scrollTop + b.clientHeight >= b.scrollHeight - scrollSlack;
          }}
        >
          {log.join("\n")}
        </pre>
      </details>
    </section>
  );
}

// choiceNote says where a storage or bridge clusters may use is: shared, on some nodes, or no
// longer found at all.
function choiceNote(nodes: string[], shared: boolean, allNodes: number): string {
  if (nodes.length === 0) {
    return "not found";
  }
  if (shared) {
    return "shared";
  }
  return allNodes > 1 ? `on ${nodes.join(", ")}` : "";
}

/**
 * addressRows are the address families, where not IPv4 alone, and each family's node addresses and
 * gateway around the API address.
 */
export function addressRows(s: ManagementSettings): [string, string][] {
  const families = choiceOf(s.ipFamilies);
  const v4 = hasFamily(families, "IPv4");
  const v6 = hasFamily(families, "IPv6");
  const label = (plain: string, family: Family): string => familyFieldLabel(plain, family, familiesOf(families).length);
  const rows: [string, string | undefined][] = [
    ["Address families", families === "ipv4" ? undefined : familyLabels[families]],
    [label("Node addresses", "IPv4"), v4 ? s.nodeAddresses.join(", ") : undefined],
    [label("Node addresses", "IPv6"), v6 ? (s.nodeAddressesIPv6 ?? []).join(", ") : undefined],
    ["API address", s.apiAddress],
    [label("Gateway", "IPv4"), v4 ? s.gateway : undefined],
    [label("Gateway", "IPv6"), v6 ? s.gatewayIPv6 : undefined],
  ];
  return rows.filter((r): r is [string, string] => r[1] !== undefined);
}

// keepOffered keeps a choice once the choices are known only if it is among them.
const keepOffered = (value: string, choices: string[], ready: boolean): string =>
  !ready || choices.includes(value) ? value : "";

type Toggle = (k: "nodes" | "workloadDatastores" | "workloadBridges", v: string, on: boolean) => void;

interface FieldsProps {
  form: SetupForm;
  set: <K extends keyof SetupForm>(k: K, v: SetupForm[K]) => void;
  shown: (k: SetupField) => string | undefined;
}

function FieldError({ message }: { message: string | undefined }): JSX.Element | null {
  return message === undefined ? null : <p className="field-error">{message}</p>;
}

interface Offered {
  name: string;
  /** What the choice reads as, where that is not its name. */
  label?: string;
  note: string;
}

function WorkloadChoices({
  form,
  storages,
  bridges,
  problem,
  onToggle,
}: {
  form: SetupForm;
  storages: Offered[];
  bridges: Offered[];
  problem: string | undefined;
  onToggle: Toggle;
}): JSX.Element {
  const ids = useId();
  return (
    <div className="choice-columns">
      <fieldset className="choices">
        <legend>Storages</legend>
        {storages.map(({ name, note }, i) => (
          <label key={name} className="check">
            <input
              type="checkbox"
              aria-describedby={note ? `${ids}-storage-${i}` : undefined}
              checked={form.workloadDatastores.includes(name)}
              onChange={(e) => onToggle("workloadDatastores", name, e.target.checked)}
            />{" "}
            {name}
            {note && (
              <span className="muted" id={`${ids}-storage-${i}`} aria-hidden="true">
                ({note})
              </span>
            )}
          </label>
        ))}
      </fieldset>
      <fieldset className="choices">
        <legend>Bridges</legend>
        {bridges.map(({ name, label, note }, i) => (
          <label key={name} className="check">
            <input
              type="checkbox"
              aria-describedby={note ? `${ids}-bridge-${i}` : undefined}
              checked={form.workloadBridges.includes(name)}
              onChange={(e) => onToggle("workloadBridges", name, e.target.checked)}
            />{" "}
            {label ?? name}
            {note && (
              <span className="muted" id={`${ids}-bridge-${i}`} aria-hidden="true">
                ({note})
              </span>
            )}
          </label>
        ))}
      </fieldset>
      <FieldError message={problem} />
    </div>
  );
}

function HAChoice({ form, set }: Omit<FieldsProps, "shown">): JSX.Element {
  return (
    <SwitchRow
      checked={form.proxmoxHA}
      onChange={(on) => set("proxmoxHA", on)}
      label="Spread control-plane VMs"
      about="Proxmox VE HA"
      info="Needs shared storage and Sys.Console on /. VMs restart on another node if theirs fails."
    />
  );
}

function HARulesChoice({ form, set }: Omit<FieldsProps, "shown">): JSX.Element {
  return (
    <SwitchRow
      checked={form.offerHARules}
      onChange={(on) => set("offerHARules", on)}
      label="Offer HA node-affinity rules"
      hint="Cluster creators see each rule's name and nodes."
    />
  );
}

function HeadlampChoice({ form, set }: Omit<FieldsProps, "shown">): JSX.Element {
  return (
    <SwitchRow
      checked={form.headlampSignIn}
      onChange={(on) => set("headlampSignIn", on)}
      label="Sign in as cluster-admin"
      hint="Kubeconfig holders open clusters in Headlamp as cluster-admin."
    />
  );
}

function HeadlampActionsChoice({ form, set }: Omit<FieldsProps, "shown">): JSX.Element {
  return (
    <SwitchRow
      checked={form.headlampActions}
      onChange={(on) => set("headlampActions", on)}
      label="Helm and Prometheus charts"
      hint="Users manage Helm releases with their own cluster credentials."
    />
  );
}

function EtcdRestoreChoice({ form, set, onAsk }: Omit<FieldsProps, "shown"> & { onAsk: () => void }): JSX.Element {
  return (
    <SwitchRow
      checked={form.etcdRestore}
      onChange={(on) => {
        if (on) {
          onAsk();
        } else {
          set("etcdRestore", false);
        }
      }}
      label="Restore through guest agent"
      hint="Grants a root shell in every cluster VM."
    />
  );
}

function DatastoreAllocateChoice({ form, set }: Omit<FieldsProps, "shown">): JSX.Element {
  return (
    <SwitchRow
      checked={form.clusterDatastoreAllocate}
      onChange={(on) => set("clusterDatastoreAllocate", on)}
      label="Offer newest CSI release"
      about="CSI plugin"
      hint="Needs Datastore.Allocate on a storage only that cluster uses."
    />
  );
}

// offeredRefreshStorage sends template disks the clusters may no longer use back to the first that
// they may.
const offeredRefreshStorage = (f: SetupForm): string =>
  f.workloadDatastores.includes(f.refreshStorage) ? f.refreshStorage : "";

// refreshBridges are the bridges the build VM may attach to: the clusters' and the management VMs'.
const refreshBridges = (f: SetupForm): string[] => unique([...f.workloadBridges, ...(f.bridge ? [f.bridge] : [])]);

// offeredRefreshBridge sends a build bridge that is no longer offered back to the first cluster bridge.
const offeredRefreshBridge = (f: SetupForm): string =>
  refreshBridges(f).includes(f.refreshBridge) ? f.refreshBridge : "";

function RefreshChoice({ form, set, shown, nodes }: FieldsProps & { nodes: string[] }): JSX.Element {
  const buildNodes = unique([...form.nodes, ...nodes, ...(form.refreshNode ? [form.refreshNode] : [])]);
  const zonesId = useId();
  return (
    <fieldset className="group">
      <legend>Template refresh</legend>
      <label className="check">
        <input type="checkbox" checked={form.refresh} onChange={(e) => set("refresh", e.target.checked)} /> Rebuild VM
        templates weekly
      </label>
      <Info about="template refresh">
        Clusters switch to a build a day after it appears, in their upgrade window. The two newest stay.
      </Info>
      {form.refresh && (
        <>
          <Field label="Day">
            {(id) => (
              <select id={id} value={form.refreshWeekday} onChange={(e) => set("refreshWeekday", e.target.value)}>
                {weekdays.map((d) => (
                  <option key={d} value={d}>
                    {weekdayName(d)}
                  </option>
                ))}
              </select>
            )}
          </Field>
          <Field label="Time">
            {(id) => (
              <input
                id={id}
                type="time"
                value={form.refreshTime}
                onChange={(e) => set("refreshTime", e.target.value || refreshDefaults.time)}
              />
            )}
          </Field>
          <Field
            label="Time zone"
            hint={
              shown("refreshTimeZone") === undefined
                ? `Empty follows the site time zone, ${form.timeZone || "UTC"}`
                : undefined
            }
            error={shown("refreshTimeZone")}
          >
            {(id) => (
              <input
                id={id}
                list={zonesId}
                placeholder={form.timeZone || "UTC"}
                autoComplete="off"
                spellCheck={false}
                value={form.refreshTimeZone}
                onChange={(e) => set("refreshTimeZone", e.target.value)}
              />
            )}
          </Field>
          <datalist id={zonesId}>
            {timeZones(form.refreshTimeZone).map((z) => (
              <option key={z} value={z}>
                {z}
              </option>
            ))}
          </datalist>
          <Field label="Template disks">
            {(id) => (
              <select id={id} value={form.refreshStorage} onChange={(e) => set("refreshStorage", e.target.value)}>
                <option value="">{form.workloadDatastores[0] ?? "First cluster storage"}</option>
                {form.workloadDatastores.slice(1).map((d) => (
                  <option key={d} value={d}>
                    {d}
                  </option>
                ))}
              </select>
            )}
          </Field>
          <Field label="Build node">
            {(id) => (
              <select id={id} value={form.refreshNode} onChange={(e) => set("refreshNode", e.target.value)}>
                <option value="">{form.nodes[0] ?? "First management node"}</option>
                {buildNodes
                  .filter((n) => n !== form.nodes[0])
                  .map((n) => (
                    <option key={n} value={n}>
                      {n}
                    </option>
                  ))}
              </select>
            )}
          </Field>
          <Field label="Build bridge">
            {(id) => (
              <select id={id} value={form.refreshBridge} onChange={(e) => set("refreshBridge", e.target.value)}>
                <option value="">{form.workloadBridges[0] ?? "First cluster bridge"}</option>
                {refreshBridges(form)
                  .filter((b) => b !== form.workloadBridges[0])
                  .map((b) => (
                    <option key={b} value={b}>
                      {b}
                    </option>
                  ))}
              </select>
            )}
          </Field>
          <Field label="Build VLAN" error={shown("refreshVLAN")}>
            {(id) => (
              <input
                id={id}
                inputMode="numeric"
                value={form.refreshVLAN}
                onChange={(e) => set("refreshVLAN", e.target.value.trim())}
              />
            )}
          </Field>
          <Field label="Build address" hint="Empty for DHCP, or like 192.0.2.50/24" error={shown("refreshAddress")}>
            {(id) => (
              <input
                id={id}
                value={form.refreshAddress}
                onChange={(e) => set("refreshAddress", e.target.value.trim())}
              />
            )}
          </Field>
          {form.refreshAddress && (
            <>
              <Field label="Build gateway" error={shown("refreshGateway")}>
                {(id) => (
                  <input
                    id={id}
                    value={form.refreshGateway}
                    onChange={(e) => set("refreshGateway", e.target.value.trim())}
                  />
                )}
              </Field>
              <Field label="Build DNS servers" error={shown("refreshDNS")}>
                {(id) => <input id={id} value={form.refreshDNS} onChange={(e) => set("refreshDNS", e.target.value)} />}
              </Field>
            </>
          )}
          <label className="check">
            <input
              type="checkbox"
              checked={form.creatorBuilds}
              onChange={(e) => set("creatorBuilds", e.target.checked)}
            />{" "}
            Let creators request builds
          </label>
          <Info about="build requests">
            Cluster creators can build a missing template while creating. Off, only administrators build templates.
          </Info>
          <label className="check">
            <input
              type="checkbox"
              checked={form.kubeadmPatches}
              onChange={(e) => set("kubeadmPatches", e.target.checked)}
            />{" "}
            Build kubeadm patches
          </label>
          <Info about="kubeadm patches">
            Builds the newest patch of each Kubernetes version in use and the next one. Off, clusters get only versions
            you build.
          </Info>
        </>
      )}
    </fieldset>
  );
}

function SysAuditChoice({ form, set }: Omit<FieldsProps, "shown">): JSX.Element {
  const hint = useId();
  return (
    <fieldset className="group">
      <legend>HA rule labels</legend>
      <label className="check">
        <input
          type="checkbox"
          checked={form.clusterSysAudit}
          aria-describedby={hint}
          onChange={(e) => set("clusterSysAudit", e.target.checked)}
        />{" "}
        Label nodes' HA rules
      </label>
      <Info about="HA rule labels">
        Clusters can read firewall rules, backup jobs and HA settings, not guests or storage. Each cluster can switch it
        off.
      </Info>
      <p className="hint" id={hint}>
        Read-only, through Sys.Audit on / for each cluster.
      </p>
    </fieldset>
  );
}

function BootLogsChoice({ form, set }: Omit<FieldsProps, "shown">): JSX.Element {
  const hint = useId();
  return (
    <fieldset className="group">
      <legend>Nodes&apos; boot logs</legend>
      <label className="check">
        <input
          type="checkbox"
          checked={form.nodeBootLogs}
          aria-describedby={hint}
          onChange={(e) => set("nodeBootLogs", e.target.checked)}
        />{" "}
        Explain failed joins
      </label>
      <Info about="Nodes' boot logs">
        Shows why a kubeadm, RKE2 or k3s node does not join. Talos nodes show their logs either way.
      </Info>
      <p className="hint" id={hint}>
        Through VM.GuestAgent.FileRead and VM.GuestAgent.Audit on the pool.
      </p>
    </fieldset>
  );
}

function AuditLogChoice({ form, set }: Omit<FieldsProps, "shown">): JSX.Element {
  return (
    <fieldset className="group">
      <legend>kubectl changes</legend>
      <label className="check">
        <input type="checkbox" checked={form.apiAuditLog} onChange={(e) => set("apiAuditLog", e.target.checked)} /> List
        with their user
      </label>
      <Info about="kubectl changes">
        Lists kubectl, GitOps and CLI changes on Activity with their user. Costs 1 GiB of log per API server, and needs
        pod log access.
      </Info>
    </fieldset>
  );
}

// EtcdRestoreConfirm asks before the restore token is granted. It stands outside the setup form,
// whose submit would otherwise apply the settings along with the dialog's.
function EtcdRestoreConfirm({
  open,
  onClose,
  onConfirm,
}: {
  open: boolean;
  onClose: () => void;
  onConfirm: () => void;
}): JSX.Element | null {
  if (!open) {
    return null;
  }
  return (
    <Dialog
      title="Allow guest agent restores"
      onClose={onClose}
      onSubmit={onConfirm}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="danger">
            Allow
          </button>
        </>
      }
    >
      <p>
        Kubehenge gets VM.GuestAgent.Unrestricted on the clusters&apos; pool. Whoever holds that token has a root shell
        in every cluster VM.
      </p>
      <p className="hint">Takes effect when you apply the settings.</p>
    </Dialog>
  );
}

/**
 * ProxyPassword takes the proxy's password. A saved one is only shown as set, with a way to replace
 * or remove it, as the interface's other stored secrets are: it never comes back to the page.
 */
function ProxyPassword({ form, set }: FieldsProps): JSX.Element {
  const action = form.proxyPasswordAction;
  if (form.proxyPasswordSaved && action !== "replace") {
    const removing = action === "remove";
    return (
      <Field label="Proxy password">
        {(id) => (
          <div className="secret-state">
            <span className="muted">{removing ? "Removed when you apply" : "Set"}</span>
            {/* The label's own name would hide what the button does, so each button names itself. */}
            <button
              id={id}
              type="button"
              aria-label={removing ? "Keep proxy password" : "Replace proxy password"}
              onClick={() => set("proxyPasswordAction", removing ? "keep" : "replace")}
            >
              {removing ? "Keep" : "Replace"}
            </button>
            {!removing && (
              <button
                type="button"
                aria-label="Remove proxy password"
                onClick={() => set("proxyPasswordAction", "remove")}
              >
                Remove
              </button>
            )}
          </div>
        )}
      </Field>
    );
  }
  return (
    <Field label="Proxy password">
      {(id) => (
        <div className="secret-state">
          <input
            id={id}
            type="password"
            autoComplete="new-password"
            spellCheck={false}
            value={form.proxyPassword}
            onChange={(e) => set("proxyPassword", e.target.value)}
          />
          {form.proxyPasswordSaved && (
            <button
              type="button"
              aria-label="Cancel replacing proxy password"
              onClick={() => {
                set("proxyPassword", "");
                set("proxyPasswordAction", "keep");
              }}
            >
              Cancel
            </button>
          )}
        </div>
      )}
    </Field>
  );
}

// withRoots is the Site CA with each root the hosts presented appended, none twice.
export function withRoots(siteCA: string, roots: string[]): string {
  const have = siteCA.trim();
  const added = roots.map((r) => r.trim()).filter((r) => !have.includes(r));
  return `${[have, ...added].filter((r) => r !== "").join("\n")}\n`;
}

// Optional keeps the fields most sites leave empty behind one disclosure. It opens while one of them
// holds a value or an error, and stays open once the reader has opened it.
function Optional({ used, flat = false, children }: { used: boolean; flat?: boolean; children: ReactNode }): ReactNode {
  const [opened, setOpened] = useState(false);
  if (flat) {
    return children;
  }
  return (
    <details className="advanced" open={opened || used} onToggle={(e) => setOpened(e.currentTarget.open)}>
      <summary>Optional</summary>
      {children}
    </details>
  );
}

// anyUsed tells whether any of the fields has a value or shows a problem.
const anyUsed = (values: string[], shown: FieldsProps["shown"], keys: SetupField[]): boolean =>
  values.some((v) => v.trim() !== "") || keys.some((k) => shown(k) !== undefined);

// SiteFields are what a proxied or offline site fills first: the site's time zone and CA, the mirrors
// and the proxy. Each group keeps what most sites leave empty under Optional.
const siteLegend = { all: "Site", site: "Time and IDs", company: "CA" } as const;

export function SiteFields({
  form,
  set,
  shown,
  siteRoots,
  places,
  part = "all",
}: FieldsProps & {
  siteRoots?: MissingRoot[];
  places?: SitePlace[] | undefined;
  /** "site" is the time zone and VM IDs, "company" the CA, mirrors and proxy as one flat list. */
  part?: "all" | "site" | "company";
}): JSX.Element {
  const flat = part === "company";
  return (
    <>
      <fieldset className="group">
        <legend>{siteLegend[part]}</legend>
        {part !== "company" && (
          <>
            <Field
              label="Time zone"
              info="New clusters take their snapshot, backup and upgrade times in this zone. A cluster's own zone wins."
              error={shown("timeZone")}
            >
              {(id) => <input id={id} value={form.timeZone} onChange={(e) => set("timeZone", e.target.value)} />}
            </Field>
            <Field
              label="VM ID range"
              hint="Like 100000-100999"
              info="VM IDs for new clusters and VM templates. Keep the range clear of the management VMs, 10000 to 99998 by default."
              error={shown("vmIDRange")}
            >
              {(id) => <input id={id} value={form.vmIDRange} onChange={(e) => set("vmIDRange", e.target.value)} />}
            </Field>
          </>
        )}
        {part !== "site" && (
          <Optional flat={flat} used={anyUsed([form.siteCA], shown, ["siteCA"]) || (siteRoots?.length ?? 0) > 0}>
            <Field
              label="Site CA"
              hint={
                <>
                  PEM, root only.
                  <SiteCARollNote siteCA={form.siteCA} />
                  {siteRoots?.map((root) => (
                    <button
                      key={root.pem}
                      type="button"
                      onClick={() => set("siteCA", withRoots(form.siteCA, [root.pem]))}
                    >
                      Add {root.name}
                    </button>
                  ))}
                </>
              }
              info="Trusted wherever no other CA is set, management cluster included. Proxmox VE does not use it."
              error={shown("siteCA")}
            >
              {(id) => (
                <textarea id={id} rows={3} value={form.siteCA} onChange={(e) => set("siteCA", e.target.value)} />
              )}
            </Field>
            {places && places.length > 0 && (
              <ul className="muted" aria-label="Site CA in force">
                {places.map((p) => (
                  <li key={p.place}>
                    {p.place}: {p.state}
                  </li>
                ))}
              </ul>
            )}
          </Optional>
        )}
      </fieldset>
      {part !== "site" && (
        <>
          <fieldset className="group">
            <legend>Mirrors</legend>
            <Optional
              flat={flat}
              used={anyUsed(
                [form.mirrors, form.chartMirrors, form.chartMirrorCA, form.releaseMirror, form.releaseMirrorCA],
                shown,
                ["mirrors", "chartMirrors", "chartMirrorCA", "releaseMirror", "releaseMirrorCA"],
              )}
            >
              <Field
                label="Registry mirrors"
                hint="One per line, like ghcr.io=https://mirror.example:5000"
                error={shown("mirrors")}
              >
                {(id) => (
                  <textarea id={id} rows={2} value={form.mirrors} onChange={(e) => set("mirrors", e.target.value)} />
                )}
              </Field>
              <Field
                label="Chart mirrors"
                hint="One per line, like ghcr.io=oci://mirror.example/ghcr"
                info="Registry mirrors do not cover charts. Use oci:// for OCI charts and https:// for chart repositories."
                error={shown("chartMirrors")}
              >
                {(id) => (
                  <textarea
                    id={id}
                    rows={2}
                    value={form.chartMirrors}
                    onChange={(e) => set("chartMirrors", e.target.value)}
                  />
                )}
              </Field>
              <Field label="Chart mirror certificate" hint="PEM" error={shown("chartMirrorCA")}>
                {(id) => (
                  <textarea
                    id={id}
                    rows={3}
                    value={form.chartMirrorCA}
                    onChange={(e) => set("chartMirrorCA", e.target.value)}
                  />
                )}
              </Field>
              <Field
                label="Release mirror"
                hint="Like https://mirror.example/github"
                info="RKE2 and k3s nodes download releases from it instead of GitHub. It must copy GitHub's paths."
                error={shown("releaseMirror")}
              >
                {(id) => (
                  <input id={id} value={form.releaseMirror} onChange={(e) => set("releaseMirror", e.target.value)} />
                )}
              </Field>
              <Field label="Release mirror certificate" error={shown("releaseMirrorCA")}>
                {(id) => (
                  <textarea
                    id={id}
                    rows={3}
                    value={form.releaseMirrorCA}
                    onChange={(e) => set("releaseMirrorCA", e.target.value)}
                  />
                )}
              </Field>
            </Optional>
          </fieldset>
          <fieldset className="group">
            <legend>Proxy</legend>
            <Optional
              flat={flat}
              used={
                anyUsed(
                  [form.proxyURL, form.proxyUser, form.proxyPassword, form.proxyExceptions, form.proxyCA],
                  shown,
                  ["proxyURL", "proxyUser", "proxyPassword", "proxyExceptions", "proxyCA"],
                ) || form.proxyPasswordSaved
              }
            >
              <Field label="Proxy address" hint="Like http://proxy.example:3128" error={shown("proxyURL")}>
                {(id) => <input id={id} value={form.proxyURL} onChange={(e) => set("proxyURL", e.target.value)} />}
              </Field>
              <Field label="Proxy user" error={shown("proxyUser")}>
                {(id) => (
                  <input
                    id={id}
                    autoComplete="off"
                    value={form.proxyUser}
                    onChange={(e) => set("proxyUser", e.target.value)}
                  />
                )}
              </Field>
              <ProxyPassword form={form} set={set} shown={shown} />
              <Field
                label="Proxy exceptions"
                hint="Kubehenge adds Proxmox VE, the node network and API servers."
                error={shown("proxyExceptions")}
              >
                {(id) => (
                  <input
                    id={id}
                    value={form.proxyExceptions}
                    onChange={(e) => set("proxyExceptions", e.target.value)}
                  />
                )}
              </Field>
              <Field label="Proxy certificate" error={shown("proxyCA")}>
                {(id) => (
                  <textarea id={id} rows={3} value={form.proxyCA} onChange={(e) => set("proxyCA", e.target.value)} />
                )}
              </Field>
            </Optional>
          </fieldset>
        </>
      )}
    </>
  );
}

// AdvancedFields are what hardly anyone changes: the ranges of pods and Services.
export function AdvancedFields({
  form,
  set,
  shown,
  fixed,
  open,
  warnings,
  onOpen,
  bare = false,
}: FieldsProps & {
  fixed: boolean;
  bare?: boolean;
  open: boolean;
  warnings: string[];
  onOpen: (open: boolean) => void;
}): JSX.Element {
  const rangeHint = fixed ? undefined : "Empty picks a free range";
  const about = (label: string): JSX.Element[] =>
    warnings
      .filter((w) => w.startsWith(`The ${label} range`))
      .map((w) => (
        <output key={w} className="field-warning">
          {w}
        </output>
      ));
  const body = (
    <>
      <Field label="Pod ranges" hint={rangeHint} error={shown("podSubnets")}>
        {(id) => (
          <input id={id} readOnly={fixed} value={form.podSubnets} onChange={(e) => set("podSubnets", e.target.value)} />
        )}
      </Field>
      {about("pod")}
      <Field label="Service ranges" hint={rangeHint} error={shown("serviceSubnets")}>
        {(id) => (
          <input
            id={id}
            readOnly={fixed}
            value={form.serviceSubnets}
            onChange={(e) => set("serviceSubnets", e.target.value)}
          />
        )}
      </Field>
      {about("service")}
    </>
  );
  if (bare) {
    return body;
  }
  return (
    <details className="advanced" open={open} onToggle={(e) => onOpen(e.currentTarget.open)}>
      <summary>Advanced</summary>
      {body}
    </details>
  );
}

// PassphraseFields asks for the passphrase of a state that needs one: one an administrator
// requires, or one made before the appliance kept the state's key.
function PassphraseFields({ form, set, shown }: FieldsProps): JSX.Element {
  return (
    <>
      <Field label="State passphrase" hint={`At least ${minPassphrase} characters.`} error={shown("passphrase")}>
        {(id) => (
          <input
            id={id}
            type="password"
            autoComplete="current-password"
            value={form.passphrase}
            onChange={(e) => set("passphrase", e.target.value)}
          />
        )}
      </Field>
      <p className="muted">Lost, it cannot be recovered. Keep it in a password manager.</p>
    </>
  );
}

// savedNodeCount is the node count a saved setup has, when it is one the code allows.
function savedNodeCount(saved: ManagementSettings | undefined): number | undefined {
  const count = saved?.nodeAddresses.length;
  return count !== undefined && nodeCounts.has(count) ? count : undefined;
}

// savedTouched are the fields a saved setup has answered, which no default replaces: a saved template
// build, DHCP included, is never given a suggested address.
const savedTouched = (saved: ManagementSettings | undefined): string[] =>
  saved?.templateRefresh === undefined ? [] : ["refreshAddress"];

// nodeCountOf is the node count chosen, else what the Proxmox VE nodes chosen suit.
const nodeCountOf = (chosen: number | undefined, pveNodes: number): number =>
  chosen ?? addressesFor(Math.max(1, pveNodes));

// zoneOf is the time zone of the first node chosen, empty where it was not read.
const zoneOf = (zones: Record<string, string>, chosen: string[]): string => zones[chosen[0] ?? ""] ?? "";

// addressesToFind is how many free addresses the setup asks for: none on the Administration page, else
// the nodes' and one more for the template build.
const addressesToFind = (manage: boolean, count: number): number => (manage ? 0 : count + 1);

// refreshZoneProblem is the template refresh's time zone when it is none the browser lists or one of
// the extra ones, which it may not list: the node's and the saved one.
function refreshZoneProblem(f: SetupForm, nodeZone: string, status: SetupStatus): SetupProblems {
  const saved = status.settings?.templateRefresh?.timeZone ?? "";
  const known = !f.refresh || [nodeZone, saved, ...timeZones("")].includes(f.refreshTimeZone.trim());
  return known ? {} : { refreshTimeZone: "Choose a time zone from the list." };
}

// Restore is offered in the panel's head of a first run, while nothing has been saved.
function RestoreOffer({ status, onImported }: { status: SetupStatus; onImported: () => void }): ReactNode {
  return status.settings === undefined ? <ImportBox onImported={onImported} /> : null;
}

function firstStep(stepped: boolean, status: SetupStatus): SetupStep {
  return stepped && status.settings !== undefined && status.passphrase !== true ? "Review" : "Placement";
}

function CreateHint({ show, id }: { show: boolean; id: string }): JSX.Element | null {
  return show ? (
    <p id={id} className="hint">
      Fix the errors above to create.
    </p>
  ) : null;
}

function ManageHeading({
  manage,
  id,
  headingRef,
  status,
}: {
  manage: boolean;
  id: string;
  headingRef: RefObject<HTMLHeadingElement | null> | undefined;
  status: SetupStatus;
}): JSX.Element | null {
  if (!manage) {
    return null;
  }
  return (
    <h3 id={id} ref={headingRef} tabIndex={-1}>
      {status.settings ? "Edit settings" : "Management cluster"}
    </h3>
  );
}

// ManageSections lists every section of the settings on one page, with a nav that follows the scroll.
function ManageSections({
  headingId,
  steps,
  bad,
  fields,
}: {
  headingId: string;
  steps: readonly SetupStep[];
  bad: (s: SetupStep) => boolean;
  fields: Record<SetupStep, ReactNode>;
}): JSX.Element {
  // A link from another page may name a group inside a section.
  useEffect(() => {
    const at = window.location.hash.slice(1);
    if (at !== "") {
      document.querySelector(`#${CSS.escape(at)}`)?.scrollIntoView({ block: "start" });
    }
  }, []);
  return (
    <div className="setup-body">
      <SectionNav sections={steps.map((s) => ({ id: sectionId(headingId, s), label: s, bad: bad(s) }))} />
      <div className="setup-sections">
        {steps.map((s) => (
          <section key={s} id={sectionId(headingId, s)} className="setup-section" aria-label={s}>
            <h4>{s}</h4>
            {fields[s]}
          </section>
        ))}
      </div>
    </div>
  );
}

function SetupWizard({
  status,
  manage = false,
  headingRef,
  onStarted,
  onCancel,
}: {
  status: SetupStatus;
  manage?: boolean;
  headingRef?: RefObject<HTMLHeadingElement | null>;
  onStarted: () => void;
  onCancel?: (() => void) | undefined;
}): JSX.Element {
  const [nodes, setNodes] = useState<PveNode[]>([]);
  const [storages, setStorages] = useState<Storage[]>();
  const [bridgesByNode, setBridgesByNode] = useState<Record<string, Bridge[]>>({});
  const [dnsByNode, setDNSByNode] = useState<Record<string, NodeDNS>>({});
  const [zoneByNode, setZoneByNode] = useState<Record<string, string>>({});
  // How many node addresses are asked for, until one is chosen what the chosen Proxmox VE nodes suit.
  const [chosenCount, setChosenCount] = useState<number | undefined>(() => savedNodeCount(status.settings));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [form, setForm] = useState<SetupForm>(() => formOf(status.settings));
  // The stamp of the settings the form was filled from, which stays as the status is read again.
  const stamp = useRef(status.settingsStamp);
  // The first run goes step by step. The Administration page shows every step at once.
  const stepped = !manage;
  // A first run that failed has its settings saved, so it opens on the review, not on the first step.
  const [step, setStep] = useState<SetupStep>(() => firstStep(stepped, status));
  // A field's problem shows once it has been changed, or after Next or the run was asked for on its
  // step.
  // A saved template build, DHCP included, is never replaced by a suggested address.
  const [touched, setTouched] = useState<ReadonlySet<string>>(() => new Set(savedTouched(status.settings)));
  const [attempted, setAttempted] = useState<ReadonlySet<SetupStep>>(new Set());
  const [askingRestore, setAskingRestore] = useState(false);
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const touch = (k: string): void => setTouched((t) => (t.has(k) ? t : new Set([...t, k])));
  const set = <K extends keyof SetupForm>(k: K, v: SetupForm[K]): void => {
    setForm((f) => ({ ...f, [k]: v }));
    touch(k);
  };
  useSuggestedVMIDRange(stepped, setForm);
  const wizardRef = useRef<HTMLFormElement>(null);
  const stepHeadingRef = useRef<HTMLHeadingElement>(null);
  const stepsRef = useRef<HTMLElement>(null);
  const headingId = useId();
  useOpenAtTop(step, stepsRef, stepHeadingRef);
  // Edit settings holds 65 fields, so a tab or a cluster clicked by mistake asks before it drops them.
  const discard = useEditedPrompt(form, manage);

  const fixed = manage && status.ready ? status.settings : undefined;
  const kept = fixed !== undefined;
  useEffect(() => {
    async function loadNodes(): Promise<void> {
      try {
        const n = await api.nodes();
        setNodes(n);
        const chosen = n.filter((x) => x.online).map((x) => x.node);
        const preselected = (chosen.length > 0 ? chosen : n.slice(0, 1).map((x) => x.node)).slice(0, failoverNodes);
        setForm((f) => (f.nodes.length > 0 ? f : { ...f, nodes: preselected }));
        const read: Record<string, Bridge[]> = {};
        await Promise.all(
          n
            .filter((x) => x.online)
            .map(async ({ node }) => {
              const [b, d, z] = await Promise.all([bridgesOf(node), dnsOf(node), timeZoneOf(node)]);
              read[node] = b;
              setBridgesByNode((all) => ({ ...all, [node]: b }));
              setDNSByNode((all) => ({ ...all, [node]: d }));
              setZoneByNode((all) => ({ ...all, [node]: z }));
            }),
        );
        // A first run on an IPv6-only network starts on IPv6, as the node's uplink answers.
        setForm(startFamilies(read, kept));
      } catch (err) {
        setError(errorMessage(err));
      }
    }
    async function loadStorages(): Promise<void> {
      try {
        setStorages(await api.storages());
      } catch (err) {
        setStorages([]);
        setError(errorMessage(err));
      }
    }
    void loadNodes();
    void loadStorages();
  }, [kept]);

  const found: Found = {
    storages,
    bridgesByNode,
    dnsByNode,
    zoneByNode,
    timeServers: status.timeServers ?? [],
    hostProxy: status.hostProxy,
    fixed,
    unreachable: nodes.filter((n) => !n.online).map((n) => n.node),
  };
  const before = withDefaults(form, touched, found);
  const want = nodeCountOf(chosenCount, form.nodes.length);
  const free = useFreeAddresses(
    {
      node: form.nodes[0],
      bridge: before.effective.bridge,
      vlan: form.vlan,
      families: form.families,
      // The search looks in the gateway's network, at the prefix length a bare node address takes,
      // so what it fills is in the gateway's network. Until it answers for a changed gateway,
      // nothing is filled.
      gateway: before.effective.gateway,
      prefix: prefixOf(before.nodeNetworks.IPv4),
      gateway6: before.effective.gateway6,
      prefix6: prefixOf(before.nodeNetworks.IPv6),
    },
    // One more than the nodes take, for the template build's address.
    addressesToFind(manage, want),
    [],
  );
  const completed = withFreeAddresses({
    form,
    free,
    touched,
    count: want,
    zone: zoneOf(zoneByNode, form.nodes),
    network: before.effective,
    networks: before.nodeNetworks,
  });
  const { effective, offers, nodeNetworks, dnsOutside: outsideDNS, gone } = withDefaults(completed, touched, found);
  const toggle: Toggle = (k, v, on) => {
    setForm((f) => {
      const now = k === "nodes" ? f.nodes : effective[k];
      return { ...f, [k]: on ? [...now, v] : now.filter((x) => x !== v) };
    });
    touch(k);
    if (k !== "nodes") {
      touch("workload");
    }
  };
  // The passphrase is asked only where the state needs one.
  const asks = status.passphrase === true;
  // The Administration page shows its settings in the sections already, so it has no review.
  const setupSteps: readonly SetupStep[] = allSetupSteps.filter(
    (s) => (asks || s !== "Passphrase") && (stepped || s !== "Review"),
  );
  const zoneProblem = useTimeZoneProblem(effective.timeZone);
  const refreshZone = refreshZoneProblem(effective, zoneOf(zoneByNode, form.nodes), status);
  const byField = {
    ...setupFieldProblems(effective, asks, fixed),
    ...gone,
    ...(zoneProblem === undefined ? {} : { timeZone: zoneProblem }),
    ...refreshZone,
  };
  const problemsIn = (s: SetupStep): boolean => stepFields[s].some((k) => byField[k] !== undefined);
  const index = setupSteps.indexOf(step);
  const following = setupSteps[index + 1];
  const previous = setupSteps[index - 1];

  // Proxmox VE is asked about the settings once they are complete: on the last step, or at once on
  // the Administration page.
  const complete = setupSteps.every((s) => !problemsIn(s));
  const reviewing = complete && (!stepped || following === undefined);
  const findings = usePreflight(complete, effective);
  const siteFaults = siteCAFaultsOf(findings);
  const shown = (k: SetupField): string | undefined =>
    (attempted.has(stepOf(k)) || touched.has(k) ? byField[k] : undefined) ?? (k === "siteCA" ? siteFaults : undefined);
  const blocked = stopsRun(reviewing, findings);
  const blockedId = useId();
  const applyProblem = applyProblemOf(
    blocked ? findings?.errors[0] : undefined,
    setupSteps.some((s) => stepFields[s].some((k) => shown(k) !== undefined)),
  );
  const [confirming, setConfirming] = useState(false);
  const missing = {
    images: missingContent(storages, form.nodes, { content: "import", offered: offers.images }),
    isos: missingContent(storages, form.nodes, { content: "iso", offered: offers.isos }),
  };

  const { clusterStorages, clusterBridges } = clusterChoices(form, found, nodes);

  const start = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await api.setup(settings(effective), form.passphrase, stamp.current);
      discard.finish();
      setForm((f) => ({ ...f, passphrase: "" }));
      onStarted();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  // reveal shows every problem of the steps, opening Advanced where one is, and puts the cursor on the
  // first once the step shown has been laid out.
  const reveal = (steps: readonly SetupStep[]): void => {
    setAttempted((a) => new Set([...a, ...steps]));
    if (Object.values(advancedFields).some((ks) => ks.some((k) => byField[k] !== undefined))) {
      setAdvancedOpen(true);
    }
    requestAnimationFrame(() => wizardRef.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus());
  };
  const submit = (): void => {
    if (busy || blocked) {
      return;
    }
    if (stepped && following !== undefined) {
      if (problemsIn(step)) {
        reveal([step]);
      } else {
        setStep(following);
      }
      return;
    }
    const wrong = setupSteps.find((s) => problemsIn(s));
    if (wrong === undefined) {
      if (manage) {
        setConfirming(true);
      } else {
        void start();
      }
      return;
    }
    if (stepped) {
      setStep(wrong);
    }
    reveal(setupSteps);
  };
  const review = reviewLayout(stepped, reviewing, findings);
  const fields = setupFields({
    form: completed,
    effective,
    set,
    shown,
    nodes,
    toggle,
    fixed,
    nodeCount: want,
    onNodeCount: setChosenCount,
    offers,
    nodeNetworks,
    dnsOutside: outsideDNS,
    clusterStorages,
    clusterBridges,
    attempted: attempted.has("Services"),
    manage,
    advancedOpen,
    rangeWarnings: rangeWarningsOf(findings),
    storageFaults: {
      vmDatastore: storageFaultsOf(findings, effective.vmDatastore, "images"),
      imageDatastore: storageFaultsOf(findings, effective.imageDatastore, "import"),
      bootstrapDatastore: storageFaultsOf(findings, effective.bootstrapDatastore, "iso"),
    },
    sharedNodes: sharedNodesOf(findings),
    nodeFaults: nodeFaultsOf(stepped, findings),
    review: settings(effective),
    siteRoots: findings?.missingRoots ?? [],
    sitePlaces: status.siteCAPlaces,
    handleAdvanced: setAdvancedOpen,
    handleGo: setStep,
    handleAskRestore: () => setAskingRestore(true),
    missing,
    sameHost: sharesHost(storages, nodes, form.vmDatastore),
    ranges: review.ranges,
  });

  return (
    <section className="panel" aria-labelledby={headingId}>
      {/* On the Administration page it is one section among others, headed as they are. */}
      {!manage && (
        <div className="toolbar">
          <h2 id={headingId}>Set up Kubehenge</h2>
          <RestoreOffer status={status} onImported={onStarted} />
        </div>
      )}
      {/* A form, so that password managers offer to keep the new passphrase. */}
      <form
        className={manage ? "box setup-manage" : "wizard setup"}
        ref={wizardRef}
        noValidate
        onSubmit={(e) => {
          e.preventDefault();
          submit();
        }}
      >
        <ManageHeading manage={manage} id={headingId} headingRef={headingRef} status={status} />
        <LastRun status={status} manage={manage} onTakenOver={onStarted} />
        {stepped ? (
          <>
            <StepBar
              steps={setupSteps}
              navRef={stepsRef}
              states={stepStates(setupSteps, index, { seen: attempted, in: problemsIn })}
              locked={lockedSteps(setupSteps, index, problemsIn)}
              onGo={(i) => setStep(stepAt(setupSteps, i, step))}
            />
            <h3 ref={stepHeadingRef} tabIndex={-1} className="visually-hidden">
              {step}
            </h3>
            <FindingsAt review={review} inline />
            {fields[step]}
          </>
        ) : (
          <ManageSections headingId={headingId} steps={setupSteps} bad={problemsIn} fields={fields} />
        )}
        <FindingsAt review={review} inline={false} />
        <ErrorBox message={error} focus />
        <div className={stepped ? "actions" : "actions actions-sticky"}>
          <CreateHint show={blocked && !manage} id={blockedId} />
          {onCancel && (
            <button type="button" onClick={onCancel}>
              Cancel
            </button>
          )}
          {previous !== undefined && (
            <button type="button" onClick={() => setStep(previous)}>
              Back
            </button>
          )}
          <SkipToReview stepped={stepped} complete={complete} following={following} steps={setupSteps} onGo={setStep} />
          <SetupSubmit
            manage={manage}
            busy={busy}
            blocked={blocked}
            blockedId={blockedId}
            problem={applyProblem}
            label={submitLabel(manage, following === undefined)}
          />
        </div>
      </form>
      <EtcdRestoreConfirm
        open={askingRestore}
        onClose={() => setAskingRestore(false)}
        onConfirm={() => {
          set("etcdRestore", true);
          setAskingRestore(false);
        }}
      />
      <DiscardDialog discard={discard} title="Discard changes" />
      {confirming && (
        <Dialog
          title="Apply management cluster"
          onClose={() => setConfirming(false)}
          onSubmit={() => {
            setConfirming(false);
            void start();
          }}
          actions={
            <>
              <button type="button" onClick={() => setConfirming(false)}>
                Cancel
              </button>
              <button type="submit" className="primary">
                Apply
              </button>
            </>
          }
        >
          <p>Applies the settings and brings the management cluster to them. Clusters keep running.</p>
          <p className="muted">Takes 10 to 20 minutes.</p>
        </Dialog>
      )}
    </section>
  );
}

// sectionId is the address of a section on the Administration page, unique among its forms.
const sectionId = (formId: string, step: SetupStep): string => `${formId.replaceAll(":", "")}-${step}`;

const searchDomainsOf = (s: ManagementSettings): string => s.searchDomains?.join(", ") ?? "None";
const timeServersOf = (s: ManagementSettings): string => s.timeServers?.join(", ") ?? "Talos defaults";

// checkDelay waits for typing to stop before Proxmox VE is asked, as the answer probes addresses.
const checkDelay = 600;

// usePreflight asks what the settings would run into, once typing has stopped. Its findings belong to
// the settings they were read for, so a change hides them until the next answer. Without settings
// nothing is asked.
function usePreflight(complete: boolean, form: SetupForm): SetupFindings | undefined {
  const current = settings(form);
  const key = complete ? JSON.stringify(current) : "";
  const [checked, setChecked] = useState<{ key: string; findings: SetupFindings }>();
  // The check reads the settings the key stands for, so that only a change of the key restarts it.
  const latest = useRef(current);
  useEffect(() => {
    latest.current = current;
  });
  useEffect(() => {
    let stale = false;
    async function check(): Promise<void> {
      try {
        const answer = await api.setupCheck(latest.current);
        if (!stale) {
          setChecked({ key, findings: answer });
        }
      } catch {
        // The run itself refuses what the check would have said.
      }
    }
    const timer =
      key === ""
        ? undefined
        : setTimeout(() => {
            void check();
          }, checkDelay);
    return () => {
      stale = true;
      clearTimeout(timer);
    };
  }, [key]);
  return checked?.key === key ? checked.findings : undefined;
}

// stopsRun tells whether the run would refuse these settings, on the last step, where errors are
// listed. Warnings never stop it.
// The faults of the hosts' chains against the Site CA show beside its field, one per line, without
// the label they open with. Where every section shows at once, the list of errors leaves them out.
const siteCAFault = "Site CA: ";

const siteCAFaultsOf = (findings: SetupFindings | undefined): string | undefined => {
  const faults =
    findings?.errors.filter((e) => e.startsWith(siteCAFault)).map((e) => e.slice(siteCAFault.length)) ?? [];
  return faults.length > 0 ? faults.join("\n") : undefined;
};

// A node that is up but not reachable through the cluster shows under its own row in Placement.
const unreachableNode = /^Node (?<node>\S+) is online but not reachable /u;

const nodeFaultsOf = (stepped: boolean, findings: SetupFindings | undefined): Record<string, string> =>
  stepped ? {} : nodeFaultsIn(findings);

const nodeFaultsIn = (findings: SetupFindings | undefined): Record<string, string> =>
  Object.fromEntries(
    (findings?.errors ?? []).flatMap((e) => {
      const node = unreachableNode.exec(e)?.groups?.["node"];
      return node === undefined ? [] : [[node, e]];
    }),
  );

const withoutSiteCAFaults = (findings: SetupFindings | undefined): SetupFindings | undefined =>
  findings === undefined
    ? undefined
    : {
        ...findings,
        errors: findings.errors.filter((e) => !e.startsWith(siteCAFault) && !unreachableNode.test(e)),
      };

// firstSentence is a reason up to its first full stop, so the line beside Apply never ends mid-sentence.
const firstSentence = (text: string): string => /^.*?[.!?](?=\s+[A-Z0-9]|$)/su.exec(text)?.[0] ?? text;

// nodeCure is a node fault without its first sentence, which the line beside Apply already says.
const nodeCure = (text: string): string => text.slice(firstSentence(text).length).trim() || text;

// The stepped setup keeps the Site CA's faults in the list, since its field sits on another step.
const reviewFindings = (
  reviewing: boolean,
  stepped: boolean,
  findings: SetupFindings | undefined,
): SetupFindings | undefined => {
  if (!reviewing) {
    return undefined;
  }
  return stepped ? findings : withoutSiteCAFaults(findings);
};

// The findings of the Placement step show beside its fields as soon as the check has them: a storage's
// faults beside the field that chose it, for the content type that field needs, and the warning that
// management VMs share nodes beside the nodes.
const lacksContent = /lacks the (?<content>\S+) content type/u;

function storageFaultsOf(findings: SetupFindings | undefined, name: string, content: string): string | undefined {
  const faults =
    findings?.errors.filter(
      (e) => e.startsWith(`Storage ${name} `) && (lacksContent.exec(e)?.groups?.["content"] ?? content) === content,
    ) ?? [];
  return faults.length > 0 ? faults.join("\n") : undefined;
}

const sharedNodes = /^\d+ management VMs? share /u;

const sharedNodesOf = (findings: SetupFindings | undefined): string[] =>
  findings?.warnings.filter((w) => sharedNodes.test(w)) ?? [];

const stopsRun = (reviewing: boolean, findings: SetupFindings | undefined): boolean =>
  reviewing && (findings?.errors.length ?? 0) > 0;

// rangeWarning matches the pre-flight warnings that belong beside the pod and service range fields.
const rangeWarning = /^The (?:pod|service) range /u;

const rangeWarningsOf = (findings: SetupFindings | undefined): string[] =>
  findings?.warnings.filter((w) => rangeWarning.test(w)) ?? [];

// missingContent says which nodes lack a storage with the content type and how to add one, where the
// wizard has none to offer. It is undefined while the storages are unread or any is offered.
export function missingContent(
  storages: Storage[] | undefined,
  nodes: string[],
  { content, offered }: { content: string; offered: string[] },
): string | undefined {
  if (storages === undefined || nodes.length === 0 || offered.length > 0) {
    return undefined;
  }
  const lacking = nodes.filter((n) => !storages.some((s) => s.node === n && s.active && s.content.includes(content)));
  return `No ${content} storage on ${(lacking.length > 0 ? lacking : nodes).join(", ")}. Add one under Datacenter, Storage, Edit, Content.`;
}

// PreflightFindings lists what Proxmox VE would refuse or what is likely a mistake, and the pod and
// service ranges the cluster gets.
export function PreflightFindings({ findings }: { findings: SetupFindings | undefined }): JSX.Element | null {
  if (findings === undefined) {
    return null;
  }
  const pods = findings.podRanges ?? [];
  const services = findings.serviceRanges ?? [];
  return (
    <>
      {(pods.length > 0 || services.length > 0) && (
        <dl className="summary findings-ranges">
          <dt>Pod ranges</dt>
          <dd className="mono">{pods.join(", ")}</dd>
          <dt>Service ranges</dt>
          <dd className="mono">{services.join(", ")}</dd>
        </dl>
      )}
      {findings.errors.length > 0 && (
        <ul className="health-short findings findings-errors" role="alert" aria-label="Errors">
          {findings.errors.map((m) => (
            <li key={m}>
              <Said text={m} />
            </li>
          ))}
        </ul>
      )}
      {findings.warnings.length > 0 && (
        <ul className="warning warning-lines findings-warnings" aria-label="Warnings">
          {findings.warnings.map((m) => (
            <li key={m}>
              <Said text={m} />
            </li>
          ))}
        </ul>
      )}
    </>
  );
}

// Edit settings shows every field, so a problem it shows stops Apply and says so.
const applyProblemOf = (stop: string | undefined, shownProblem: boolean): string | undefined => {
  if (stop !== undefined) {
    // A parenthesis is the cause, which the node row shows.
    return firstSentence(stop).replace(/\s*\([^)]*\)/u, "") || "Fix the errors above to apply.";
  }
  return shownProblem ? "Fix what is marked above." : undefined;
};

function SetupSubmit({
  manage,
  busy,
  blocked,
  blockedId,
  problem,
  label,
}: {
  manage: boolean;
  busy: boolean;
  blocked: boolean;
  blockedId: string;
  problem: string | undefined;
  label: string;
}): JSX.Element {
  if (manage) {
    return (
      <Submit busy={busy} problem={problem}>
        {label}
      </Submit>
    );
  }
  return (
    <button type="submit" className="primary" disabled={busy || blocked} aria-describedby={blockedId}>
      {label}
    </button>
  );
}

const submitLabel = (manage: boolean, last: boolean): string => {
  if (manage) {
    return "Apply";
  }
  return last ? "Create management cluster" : "Next";
};

// What the setup has read of Proxmox VE: storages are undefined until read, a node is missing from
// the bridges and DNS servers until its own are. Fixed is what a running management cluster was made
// with, whose network and disks stay as they are.
interface Found {
  storages: Storage[] | undefined;
  bridgesByNode: Record<string, Bridge[]>;
  dnsByNode: Record<string, NodeDNS>;
  zoneByNode: Record<string, string>;
  // The Proxmox VE host's own time servers, none where it uses only the public pools.
  timeServers: string[];
  // The Proxmox VE host's proxy address, empty where it has none.
  hostProxy: string | undefined;
  fixed: ManagementSettings | undefined;
  // The chosen nodes that do not answer. What they have cannot be read, so it cannot narrow the choices.
  unreachable: string[];
}

// Where the management cluster may go: the storages and bridges every chosen node has.
interface Offers {
  vmDisks: string[];
  images: string[];
  isos: string[];
  bridges: string[];
}

/**
 * withDefaults is the form as it is checked and sent. The management cluster's storages and bridge
 * must be on every node it runs on. Once the choices are known, a preset that is not among them
 * gives way, a default storage to the first that fits and a choice made for other nodes to none, so
 * nothing is sent that the page does not show. Where nothing is chosen yet, it starts from what the
 * first chosen node says of itself: the bridge it reaches its gateway through, that gateway, its DNS
 * servers, and the roomiest storage, which clusters are offered too. A field the user has emptied
 * stays empty.
 */
function withDefaults(
  form: SetupForm,
  touched: ReadonlySet<string>,
  found: Found,
): {
  effective: SetupForm;
  offers: Offers;
  nodeNetworks: Record<Family, string | undefined>;
  dnsOutside: string[];
  gone: Partial<Record<SetupField, string>>;
} {
  const { fixed } = found;
  const all = found.storages ?? [];
  const known = found.storages !== undefined;
  const reached = form.nodes.filter((n) => !found.unreachable.includes(n));
  const onEveryNode = (c: string): string[] =>
    unique(all.filter((s) => s.content.includes(c)).map((s) => s.storage)).filter((name) =>
      reached.every((n) => all.some((s) => s.node === n && s.storage === name && s.content.includes(c))),
    );
  const bridges = unique(Object.values(found.bridgesByNode).flatMap((b) => b.map((x) => bridgeRef(x)))).filter((ref) =>
    reached.every((n) => (found.bridgesByNode[n] ?? []).some((b) => bridgeRef(b) === ref)),
  );
  const bridgesKnown = reached.every((n) => found.bridgesByNode[n] !== undefined);
  // A management cluster that exists keeps what it was set up with. A choice that no longer fits is
  // marked, never swapped for another.
  // Of several that fit equally none is chosen, and the select offers them.
  const fit = (value: string, choices: string[]): string => {
    if (!known || choices.includes(value) || (fixed !== undefined && value !== "")) {
      return value;
    }
    return choices.length === 1 ? (choices[0] ?? "") : "";
  };
  // The preset, Proxmox VE's local storage, gives way to the one shared storage of ISO images, else
  // to a storage of ISO images alone, until chosen. Several shared ones are left to the user. A VM
  // that moves nodes needs its ISO on both.
  const startIso = (value: string): string => {
    if (fixed !== undefined || touched.has("bootstrapDatastore") || value !== "local") {
      return value;
    }
    const shared = onEveryNode("iso").filter(
      (name) =>
        reached.length > 0 &&
        reached.every((n) => all.some((s) => s.node === n && s.storage === name && s.shared && s.active)),
    );
    if (shared.length > 1) {
      return "";
    }
    return shared[0] ?? isoOnly(all, onEveryNode("iso")) ?? value;
  };
  const offers = {
    vmDisks: onEveryNode("images"),
    images: onEveryNode("import"),
    isos: onEveryNode("iso"),
    bridges,
  };

  const [first = ""] = form.nodes;
  const home = (found.bridgesByNode[first] ?? []).filter((b) => bridges.includes(bridgeRef(b)));
  const vmDatastore = fixed
    ? fixed.vmDatastore
    : keepOffered(orElse(form.vmDatastore, preferredDisk(all, offers.vmDisks)), offers.vmDisks, known);
  const uplinkBridge = uplink(home);
  const bridge = chosenBridge(form.bridge, uplinkBridge, { bridges, known: bridgesKnown, kept: fixed !== undefined });
  const onBridge = home.find((b) => bridgeRef(b) === bridge);
  const detect = (
    k: "gateway" | "gateway6" | "dnsServers" | "searchDomains" | "timeServers" | "proxyURL",
    value: string,
  ): string => (form[k] === "" && !touched.has(k) && fixed === undefined ? value : form[k]);
  const untouchedNone = (k: "workloadDatastores" | "workloadBridges", value: string): string[] =>
    form[k].length === 0 && !touched.has(k) && value !== "" ? [value] : form[k];
  const gateway = detect("gateway", onBridge?.gateway ?? "");
  const gateway6 = detect("gateway6", onBridge?.gateway6 ?? "");
  const dnsServers = detect("dnsServers", ownFamilies(found.dnsByNode[first]?.servers ?? [], form.families).join(", "));
  const { nodeNetworks, outside } = networksOf(onBridge, { gateway, gateway6 }, list(dnsServers));
  return {
    effective: {
      ...form,
      vmDatastore,
      imageDatastore: fit(form.imageDatastore, offers.images),
      bootstrapDatastore: fit(startIso(form.bootstrapDatastore), offers.isos),
      bridge,
      nodeAddresses: withPrefix(form.nodeAddresses, untagged(form.vlan, onBridge?.cidr)),
      nodeAddresses6: withPrefix(form.nodeAddresses6, untagged(form.vlan, onBridge?.cidr6)),
      gateway,
      gateway6,
      dnsServers,
      searchDomains: detect("searchDomains", found.dnsByNode[first]?.search ?? ""),
      timeServers: detect("timeServers", found.timeServers.join(", ")),
      proxyURL: detect("proxyURL", found.hostProxy ?? ""),
      workloadDatastores: untouchedNone("workloadDatastores", vmDatastore),
      workloadBridges: untouchedNone("workloadBridges", bridge),
      refreshStorage: offeredRefreshStorage(form),
      refreshBridge: offeredRefreshBridge(form),
    },
    offers,
    nodeNetworks,
    dnsOutside: outside,
    gone: goneChoices({ form, offers, storagesKnown: known, bridgesKnown, kept: fixed !== undefined }),
  };
}

// networkFor is a family's nodes' network: the gateway's, at the prefix length of the bridge's network,
// which a changed gateway moves, else the bridge's own.
function networkFor(cidr: string | undefined, gateway: string, family: Family): string | undefined {
  const bits = parseCidr(cidr ?? "")?.bits;
  if (cidr === undefined) {
    return undefined;
  }
  return (bits === undefined ? undefined : gatewayNetwork(gateway, bits, family)) ?? networkOf(cidr);
}

// networksOf are the nodes' networks of the bridge and gateways chosen, and the DNS servers outside them.
function networksOf(
  onBridge: Bridge | undefined,
  gateways: { gateway: string; gateway6: string },
  servers: string[],
): { nodeNetworks: Record<Family, string | undefined>; outside: string[] } {
  const nodeNetworks = {
    IPv4: networkFor(onBridge?.cidr, gateways.gateway, "IPv4"),
    IPv6: networkFor(onBridge?.cidr6, gateways.gateway6, "IPv6"),
  };
  const bridgeNetworks = {
    IPv4: onBridge?.cidr === undefined ? undefined : networkOf(onBridge.cidr),
    IPv6: onBridge?.cidr6 === undefined ? undefined : networkOf(onBridge.cidr6),
  };
  return { nodeNetworks, outside: dnsOutside(servers, nodeNetworks, bridgeNetworks) };
}

// dnsOutside names the DNS servers outside a family's nodes' network, where a changed gateway moved
// the network from the bridge's. They stay in place, so it only warns.
function dnsOutside(
  servers: string[],
  networks: Record<Family, string | undefined>,
  bridges: Record<Family, string | undefined>,
): string[] {
  return (["IPv4", "IPv6"] as const).flatMap((family) => {
    const network = networks[family];
    const parsed = parseCidr(network ?? "");
    if (network === undefined || parsed === undefined || network === bridges[family]) {
      return [];
    }
    const outside = servers.filter((s) => {
      const a = parseAddress(s);
      return a?.family === family && !sameNetwork(a, parsed.address, parsed.bits);
    });
    return outside.length > 0 ? [`Outside ${network}: ${outside.join(", ")}`] : [];
  });
}

// prefixOf is a network's prefix length, 0 where there is none.
const prefixOf = (network: string | undefined): number => parseCidr(network ?? "")?.bits ?? 0;

// untagged is the bridge's network for node addresses, which a VLAN's tagged network is not.
function untagged(vlan: string, cidr: string | undefined): string | undefined {
  return filled(vlan) ? undefined : cidr;
}

// A first run offers the management cluster up to this many Proxmox VE nodes, so that it survives
// the loss of one.
const failoverNodes = highAvailability;

// addressesFor is how many node addresses the management cluster takes for the nodes chosen.
function addressesFor(nodes: number): number {
  if (nodes <= 1) {
    return nodes;
  }
  return nodes <= highAvailability ? highAvailability : largestCluster;
}

// expandRange lists the addresses of a range such as 192.0.2.11-192.0.2.13, one per line.
function expandRange(range: string | undefined): string {
  const [from, to = from] = (range ?? "").split("-");
  const first = parseAddress(from ?? "");
  const last = parseAddress(to ?? "");
  if (first === undefined || last === undefined || last.value < first.value) {
    return "";
  }
  const count = Number(last.value - first.value) + 1;
  return Array.from({ length: count }, (_, i) =>
    formatAddress({ family: first.family, value: first.value + BigInt(i) }),
  ).join("\n");
}

// nodeRows are the rows of a list of addresses, one per line, as many as there are nodes.
const nodeRows = (text: string, count: number): string[] =>
  Array.from({ length: count }, (_, i) => text.split("\n")[i] ?? "");

// resize holds a list of addresses to as many rows as there are nodes, empty where none is filled.
function resize(text: string, count: number): string {
  const rows = nodeRows(text, count);
  return rows.some((r) => r.trim() !== "") ? rows.join("\n") : "";
}

const freeRun = (range: string | undefined): string[] => list(expandRange(range));

type Suggested =
  | "nodeAddresses"
  | "nodeAddresses6"
  | "apiAddress"
  | "timeZone"
  | "refreshTimeZone"
  | "refreshAddress"
  | "refreshGateway"
  | "refreshDNS";

// useSuggestedVMIDRange offers a first run a block of VM IDs that no guest holds, since empty means
// no range, and clusters' VMs then take IDs among everyone else's. The block is an editable default.
function useSuggestedVMIDRange(on: boolean, setForm: Dispatch<SetStateAction<SetupForm>>): void {
  useEffect(() => {
    let current = on;
    async function ask(): Promise<void> {
      try {
        const { range } = await api.vmIDRangeSuggestion();
        if (current && range !== undefined) {
          setForm((f) => (f.vmIDRange === "" ? { ...f, vmIDRange: range } : f));
        }
      } catch {
        // No range is offered, and the field stays empty.
      }
    }
    if (on) {
      void ask();
    }
    return () => {
      current = false;
    };
  }, [on, setForm]);
}

// withFreeAddresses fills what was not typed from what Proxmox VE and the earlier answers offer: the
// node addresses, the API address and the template build's address from those found free on the
// gateway's network, the build's gateway and DNS servers from the network's, and the time zone, the
// build's too, from the first node's. Only the addresses left over are asked for. The range found has one address more
// than the nodes take, which is the build's.
function withFreeAddresses(o: {
  form: SetupForm;
  free: FreeAddresses | undefined;
  touched: ReadonlySet<string>;
  count: number;
  zone: string;
  network: SetupForm;
  networks: Record<Family, string | undefined>;
}): SetupForm {
  const { form: f, free, touched } = o;
  const fill = (k: Suggested, found: string | undefined): string =>
    f[k] === "" && !touched.has(k) ? (found ?? "") : f[k];
  const primary: Family = familiesOf(f.families)[0] ?? "IPv4";
  const primary6 = primary === "IPv6";
  const taken = (range: string | undefined): string => freeRun(range).slice(0, o.count).join("\n");
  const { gateway, gateway6 } = o.network;
  const buildFree = freeRun(primary6 ? free?.addresses6 : free?.addresses)[o.count];
  const refreshAddress = fill(
    "refreshAddress",
    buildFree === undefined || (primary6 ? gateway6 : gateway) === ""
      ? undefined
      : withPrefix(buildFree, o.networks[primary]),
  );
  const build = refreshAddress !== "";
  const timeZone = fill("timeZone", o.zone);
  const buildGateway = parseCidr(refreshAddress)?.address.family === "IPv6" ? gateway6 : gateway;
  return {
    ...f,
    nodeAddresses: resize(fill("nodeAddresses", taken(free?.addresses)), o.count),
    nodeAddresses6: resize(fill("nodeAddresses6", taken(free?.addresses6)), o.count),
    apiAddress: fill("apiAddress", primary6 ? free?.endpoint6 : free?.endpoint),
    timeZone,
    refreshTimeZone: fill("refreshTimeZone", timeZone || "UTC"),
    refreshAddress,
    refreshGateway: build ? fill("refreshGateway", buildGateway) : f.refreshGateway,
    refreshDNS: build ? fill("refreshDNS", o.network.dnsServers) : f.refreshDNS,
  };
}

// chosenBridge is the bridge the management cluster uses. One that exists keeps its own, offered or
// not. A first run keeps the one chosen while it is offered, else the node's uplink.
function chosenBridge(
  chosen: string,
  uplinkBridge: Bridge | undefined,
  found: { bridges: string[]; known: boolean; kept: boolean },
): string {
  if (found.kept) {
    return chosen;
  }
  return keepOffered(orElse(chosen, uplinkBridge ? bridgeRef(uplinkBridge) : ""), found.bridges, found.known);
}

// goneChoices marks what a management cluster that exists was set up with and the nodes no longer
// offer, by field.
function goneChoices(o: {
  form: SetupForm;
  offers: Offers;
  storagesKnown: boolean;
  bridgesKnown: boolean;
  kept: boolean;
}): Partial<Record<SetupField, string>> {
  const gone: Partial<Record<SetupField, string>> = {};
  const check = (
    field: "imageDatastore" | "bootstrapDatastore" | "bridge",
    choices: string[],
    known: boolean,
  ): void => {
    if (o.kept && known && o.form[field] !== "" && !choices.includes(o.form[field])) {
      gone[field] = `${o.form[field]} is not offered here. Choose another.`;
    }
  };
  check("imageDatastore", o.offers.images, o.storagesKnown);
  check("bootstrapDatastore", o.offers.isos, o.storagesKnown);
  check("bridge", o.offers.bridges, o.bridgesKnown);
  return gone;
}

// withPrefix gives each node address typed without a prefix length the one of the network the bridge
// has, as the create wizard does. Anything else stays as typed, for its own error.
function withPrefix(addresses: string, cidr: string | undefined): string {
  const bits = cidr?.split("/")[1];
  if (bits === undefined) {
    return addresses;
  }
  return list(addresses)
    .map((a) => (parseAddress(a) === undefined ? a : `${a}/${bits}`))
    .join("\n");
}

// ownFamilies are the servers of the families chosen, those a node lists of another left out.
const ownFamilies = (servers: string[], families: FamilyChoice): string[] =>
  servers.filter((s) => familiesOf(families).includes(familyOf(s) ?? "IPv4"));

// clusterChoices are the storages and bridges clusters may be offered, any node's, each with where
// it is. One chosen before that is no longer found stays, said to be gone.
function clusterChoices(
  form: SetupForm,
  found: Found,
  nodes: PveNode[],
): { clusterStorages: Offered[]; clusterBridges: Offered[] } {
  const all = found.storages ?? [];
  const onlineNodes = nodes.filter((n) => n.online).length;
  const clusterStorages = unique([
    ...all.filter((s) => s.content.includes("images")).map((s) => s.storage),
    ...(found.storages === undefined ? [] : form.workloadDatastores),
  ]).map((name) => {
    const here = all.filter((s) => s.storage === name && s.content.includes("images"));
    return {
      name,
      note: choiceNote(
        unique(here.map((s) => s.node)),
        here.some((s) => s.shared),
        onlineNodes,
      ),
    };
  });
  const bridgesLoaded = Object.keys(found.bridgesByNode).length >= onlineNodes && onlineNodes > 0;
  const clusterBridges = unique([
    ...Object.values(found.bridgesByNode).flatMap((b) => b.map((x) => bridgeRef(x))),
    ...(bridgesLoaded ? form.workloadBridges : []),
  ]).map((name) => {
    const on = Object.entries(found.bridgesByNode)
      .filter(([, b]) => b.some((x) => bridgeRef(x) === name))
      .map(([n]) => n)
      .toSorted();
    const listed = Object.values(found.bridgesByNode)
      .flat()
      .find((x) => bridgeRef(x) === name);
    return { name, label: listed ? bridgeLabel(listed) : name, note: choiceNote(on, false, onlineNodes) };
  });
  return { clusterStorages, clusterBridges };
}

// setupFields lays out the setup's fields by step.
// companyInUse tells whether the company network group holds a value or a problem, so it opens.
function companyInUse(form: SetupForm, shown: FieldsProps["shown"], roots: MissingRoot[]): boolean {
  const values = [
    form.mirrors,
    form.chartMirrors,
    form.chartMirrorCA,
    form.releaseMirror,
    form.releaseMirrorCA,
    form.siteCA,
    form.proxyURL,
    form.proxyUser,
    form.proxyExceptions,
    form.proxyCA,
  ];
  return (
    companyFields.some((k) => shown(k) !== undefined) ||
    values.some((v) => v.trim() !== "") ||
    form.proxyPasswordSaved ||
    roots.length > 0
  );
}

function setupFields({
  form,
  effective,
  set,
  shown,
  ...more
}: {
  form: SetupForm;
  effective: SetupForm;
  set: FieldsProps["set"];
  shown: FieldsProps["shown"];
  nodes: PveNode[];
  toggle: Toggle;
  fixed: ManagementSettings | undefined;
  nodeCount: number;
  onNodeCount: (n: number) => void;
  offers: Offers;
  nodeNetworks: Record<Family, string | undefined>;
  dnsOutside: string[];
  clusterStorages: Offered[];
  clusterBridges: Offered[];
  attempted: boolean;
  /** The settings of a management cluster that exists, whose lists are edited on their own pages. */
  manage: boolean;
  advancedOpen: boolean;
  rangeWarnings: string[];
  storageFaults: Record<"vmDatastore" | "imageDatastore" | "bootstrapDatastore", string | undefined>;
  sharedNodes: string[];
  nodeFaults: Record<string, string>;
  review: ManagementSettings;
  siteRoots: MissingRoot[];
  sitePlaces: SitePlace[] | undefined;
  handleAdvanced: (open: boolean) => void;
  handleGo: (step: SetupStep) => void;
  handleAskRestore: () => void;
  missing: { images: string | undefined; isos: string | undefined };
  sameHost: boolean;
  ranges: { pods: string[]; services: string[] } | undefined;
}): Record<SetupStep, ReactNode> {
  const { nodes, toggle, fixed } = more;
  const advancedProblem = (step: SetupStep): boolean => advancedFields[step].some((k) => shown(k) !== undefined);
  const companyUsed = companyInUse(effective, shown, more.siteRoots);
  return {
    Placement: (
      <>
        <fieldset className="group node-row">
          <legend>Proxmox VE nodes</legend>
          {nodes.map((n) => (
            <Fragment key={n.node}>
              <label className="check" title={nodeFault(n.node, n.fault)}>
                <input
                  type="checkbox"
                  disabled={!n.online && !form.nodes.includes(n.node)}
                  checked={form.nodes.includes(n.node)}
                  onChange={(e) => toggle("nodes", n.node, e.target.checked)}
                />{" "}
                {n.node}
                {!n.online && more.nodeFaults[n.node] === undefined && <span className="muted">{nodeNote(n)}</span>}
              </label>
              {more.nodeFaults[n.node] !== undefined && (
                <p className="field-error" role="alert">
                  <Said text={nodeCure(more.nodeFaults[n.node] ?? "")} />
                </p>
              )}
            </Fragment>
          ))}
          <FieldError message={shown("nodes")} />
        </fieldset>
        {more.sharedNodes.map((w) => (
          <output key={w} className="field-warning">
            {w}
          </output>
        ))}
        <Field label="VM disks" error={shown("vmDatastore") ?? more.storageFaults.vmDatastore}>
          {(id) =>
            fixed ? (
              <input id={id} readOnly value={fixed.vmDatastore} />
            ) : (
              <Choice
                id={id}
                value={effective.vmDatastore}
                options={more.offers.vmDisks}
                onChoose={(v) => set("vmDatastore", v)}
              />
            )
          }
        </Field>
        <SetupAdvanced
          open={
            more.advancedOpen ||
            advancedProblem("Placement") ||
            more.missing.images !== undefined ||
            more.missing.isos !== undefined ||
            more.storageFaults.imageDatastore !== undefined ||
            more.storageFaults.bootstrapDatastore !== undefined
          }
          title="Images"
          note="Talos image, cloud-init images"
        >
          <Field
            label="Talos image"
            error={more.missing.images ?? shown("imageDatastore") ?? more.storageFaults.imageDatastore}
          >
            {(id) => (
              <Choice
                id={id}
                value={effective.imageDatastore}
                options={more.offers.images}
                onChoose={(v) => set("imageDatastore", v)}
              />
            )}
          </Field>
          <Field
            label="Cloud-init images"
            error={more.missing.isos ?? shown("bootstrapDatastore") ?? more.storageFaults.bootstrapDatastore}
          >
            {(id) => (
              <Choice
                id={id}
                value={effective.bootstrapDatastore}
                options={more.offers.isos}
                onChoose={(v) => set("bootstrapDatastore", v)}
              />
            )}
          </Field>
        </SetupAdvanced>
      </>
    ),
    Network: (
      <>
        <WizardGroup title="Addresses">
          <Field label="Bridge" error={shown("bridge")}>
            {(id) => (
              <select id={id} value={effective.bridge} onChange={(e) => set("bridge", e.target.value)}>
                <option value="" disabled>
                  Choose…
                </option>
                {effective.bridge !== "" && !more.offers.bridges.includes(effective.bridge) && (
                  <option value={effective.bridge}>{effective.bridge}</option>
                )}
                {more.offers.bridges.map((b) => (
                  <option key={b} value={b}>
                    {more.clusterBridges.find((c) => c.name === b)?.label ?? b}
                  </option>
                ))}
              </select>
            )}
          </Field>
          <FamiliesField
            value={form.families}
            hint={undefined}
            fixed={fixed !== undefined}
            onChoose={(choice) => {
              set("families", choice);
            }}
          />
          <Field label="Node count">
            {(id) => (
              <select id={id} value={more.nodeCount} onChange={(e) => more.onNodeCount(Number(e.target.value))}>
                {[...nodeCounts].map((n) => (
                  <option key={n} value={n} disabled={n < (fixed?.nodeAddresses.length ?? 0)}>
                    {n}
                  </option>
                ))}
              </select>
            )}
          </Field>
          {familiesOf(form.families).map((family, _, shownFamilies) => (
            <FamilyAddressFields
              key={family}
              count={more.nodeCount}
              family={family}
              shownFamilies={shownFamilies.length}
              form={form}
              effective={effective}
              set={set}
              shown={shown}
              fixed={fixed !== undefined}
              network={more.nodeNetworks[family]}
            />
          ))}
          <Field
            label="API address"
            hint={fixed ? undefined : hintUnlessWrong("A free address in the nodes' network", shown("apiAddress"))}
            error={shown("apiAddress")}
          >
            {(id) => (
              <input
                id={id}
                readOnly={fixed !== undefined}
                value={form.apiAddress}
                onChange={(e) => set("apiAddress", e.target.value.trim())}
              />
            )}
          </Field>
        </WizardGroup>
        <WizardGroup title="DNS">
          <Field label="DNS servers" error={shown("dnsServers")}>
            {(id) => <input id={id} value={effective.dnsServers} onChange={(e) => set("dnsServers", e.target.value)} />}
          </Field>
          {more.dnsOutside.map((w) => (
            <output key={w} className="field-warning">
              {w}
            </output>
          ))}
        </WizardGroup>
        <SetupAdvanced
          open={more.advancedOpen || more.rangeWarnings.length > 0 || advancedProblem("Network")}
          onOpen={more.handleAdvanced}
          title="Network details"
          note="VLAN, MTU, time, VM IDs, ranges"
        >
          <Field label="VLAN tag" error={shown("vlan")}>
            {(id) => (
              <input
                id={id}
                inputMode="numeric"
                value={form.vlan}
                onChange={(e) => set("vlan", e.target.value.trim())}
              />
            )}
          </Field>
          <Field label="MTU" error={shown("mtu")}>
            {(id) => (
              <input id={id} inputMode="numeric" value={form.mtu} onChange={(e) => set("mtu", e.target.value.trim())} />
            )}
          </Field>
          <Field label="Search domains" error={shown("searchDomains")}>
            {(id) => (
              <input id={id} value={effective.searchDomains} onChange={(e) => set("searchDomains", e.target.value)} />
            )}
          </Field>
          <Field label="Time servers" hint="Empty for Talos defaults" error={shown("timeServers")}>
            {(id) => (
              <input id={id} value={effective.timeServers} onChange={(e) => set("timeServers", e.target.value)} />
            )}
          </Field>
          <SiteFields form={form} set={set} shown={shown} part="site" />
          <AdvancedFields
            bare
            form={form}
            set={set}
            shown={shown}
            fixed={fixed !== undefined}
            open
            warnings={more.rangeWarnings}
            onOpen={more.handleAdvanced}
          />
        </SetupAdvanced>
        <SetupAdvanced title="Company network" open={companyUsed} note="Proxy, CA, mirrors">
          <SiteFields
            form={effective}
            set={set}
            shown={shown}
            siteRoots={more.siteRoots}
            places={more.sitePlaces}
            part="company"
          />
        </SetupAdvanced>
      </>
    ),
    Clusters: (
      <>
        <WizardGroup title="Available to clusters">
          <WorkloadChoices
            form={effective}
            storages={more.clusterStorages}
            bridges={more.clusterBridges}
            problem={shown("workload")}
            onToggle={toggle}
          />
          <HAChoice form={form} set={set} />
          <HARulesChoice form={form} set={set} />
        </WizardGroup>
        <SetupAdvanced title="Cluster options" open={advancedProblem("Clusters")} note="Updates, labels, logs">
          <DatastoreAllocateChoice form={form} set={set} />
          <RefreshChoice form={effective} set={set} shown={shown} nodes={nodes.map((n) => n.node)} />
          <SysAuditChoice form={form} set={set} />
          <BootLogsChoice form={form} set={set} />
          <AuditLogChoice form={form} set={set} />
        </SetupAdvanced>
      </>
    ),
    Services: (
      <>
        <WizardGroup title="Headlamp">
          <HeadlampChoice form={form} set={set} />
          <HeadlampActionsChoice form={form} set={set} />
        </WizardGroup>
        {!more.manage && (
          <>
            <WizardGroup title="Identity providers" id="identity-providers">
              <OIDCProviders
                initial={form.clusterOIDC}
                showAll={more.attempted}
                onChange={(v) => set("clusterOIDC", v)}
              />
            </WizardGroup>
            <WizardGroup title="Backup targets" id="backup-targets">
              <BackupTargets
                initial={form.backupTargets}
                showAll={more.attempted}
                onChange={(v) => set("backupTargets", v)}
              />
              {more.sameHost && form.backupTargets.length === 0 && <SameHostWarning />}
            </WizardGroup>
          </>
        )}
        <SetupAdvanced title="Restore" note="Etcd restore" open={form.etcdRestore}>
          <EtcdRestoreChoice form={form} set={set} onAsk={more.handleAskRestore} />
        </SetupAdvanced>
      </>
    ),
    Passphrase: <PassphraseFields form={form} set={set} shown={shown} />,
    Review: <ReviewSettings settings={more.review} ranges={more.ranges} onGo={more.handleGo} />,
  };
}

// hintUnlessWrong is a field's hint while it has no error, which then says what to do instead.
const hintUnlessWrong = (hint: string, error: string | undefined): string | undefined =>
  error === undefined ? hint : undefined;

// nodeAddressHint says how many node addresses to give, and in which network where the bridge's is
// known.
function nodeAddressHint(family: Family, network: string | undefined): string {
  return network === undefined ? `Like ${familyFields[family].example}` : `In ${network}`;
}

// NodeRows are the node addresses, a row for each node. Only the first row carries the field's id
// and its error, so that the label and the focus on a problem reach it.
function NodeRows({
  id,
  aria,
  label,
  rows,
  onChange,
}: {
  id: string;
  aria: FieldAria;
  label: string;
  rows: string[];
  onChange: (rows: string[]) => void;
}): JSX.Element {
  return (
    <div className="address-rows">
      {rows.map((row, i) => {
        const first = i === 0;
        return (
          <div className="address-row" key={`${label}${i + 1}`}>
            <span className="muted" aria-hidden="true">
              Node {i + 1}
            </span>
            <input
              id={first ? id : undefined}
              aria-invalid={first ? aria["aria-invalid"] : undefined}
              aria-describedby={first ? aria["aria-describedby"] : undefined}
              aria-label={first ? undefined : `Node ${i + 1} ${label}`}
              value={row}
              onChange={(e) => onChange(rows.map((r, j) => (j === i ? e.target.value.trim() : r)))}
            />
          </div>
        );
      })}
    </div>
  );
}

// FamilyAddressFields are one family's node addresses and gateway. Their labels name the family
// where both families show.
function FamilyAddressFields({
  family,
  shownFamilies,
  form,
  effective,
  set,
  shown,
  fixed,
  network,
  count,
}: FieldsProps & {
  count: number;
  family: Family;
  shownFamilies: number;
  effective: SetupForm;
  fixed: boolean;
  network: string | undefined;
}): JSX.Element {
  const keys = familyFields[family];
  return (
    <>
      <Field
        label={familyFieldLabel("Node addresses", family, shownFamilies)}
        hint={nodeAddressHint(family, network)}
        error={shown(keys.addresses)}
      >
        {(id, aria) => (
          <NodeRows
            id={id}
            aria={aria}
            label={family}
            rows={nodeRows(form[keys.addresses], count)}
            onChange={(rows) => set(keys.addresses, rows.join("\n"))}
          />
        )}
      </Field>
      <Field label={familyFieldLabel("Gateway", family, shownFamilies)} error={shown(keys.gateway)}>
        {(id) => (
          <input
            id={id}
            readOnly={fixed}
            value={effective[keys.gateway]}
            onChange={(e) => set(keys.gateway, e.target.value.trim())}
          />
        )}
      </Field>
    </>
  );
}
