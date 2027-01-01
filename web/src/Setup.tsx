import {
  Fragment,
  useEffect,
  type Dispatch,
  type SetStateAction,
  useId,
  useLayoutEffect,
  useReducer,
  useRef,
  useState,
  type JSX,
  type ReactNode,
  type RefObject,
} from "react";

import { ApiError, api, bridgesOf, dnsOf, timeZoneOf } from "./api";
import { policyLabel, pollReleases, SetupUpgrades } from "./ApplianceUpgrades";
import { BackupTargets, cleanTargets, targetProblems, targetSummary } from "./BackupTargets";
import { Reason, blockOf, GateButton, Submit } from "./blocked";
import { settingsApplied } from "./consequences";
import { mibPerGiB } from "./create-form";
import { useFreeAddresses } from "./CreateSteps";
import { DiscardDialog, useEditedPrompt } from "./Discard";
import { FamiliesField } from "./Families";
import { Snapshots, VolumeBox } from "./ManagementBackups";
import { SameHostWarning } from "./ManagementHealth";
import { ImportBox, TakeOver } from "./ManagementRecovery";
import { ManagementBehind } from "./ManagementUpgrade";
import { MemberNodes } from "./MemberNodes";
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
import { silentNodes, unreachable, unreachableProblem, useProxmoxNodes } from "./offline-nodes";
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
  ManagementMember,
  ManagementSettings,
  TargetKeyChanges,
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
  Faults,
} from "./ui";
import { vmIDRangeOf, vmIDRangeProblem, vmIDRangeText, vmIDRangeVariable } from "./VmidRange";
import { WizardGroup } from "./WizardGroup";

import "./setup.css";

const unique = (xs: string[]): string[] => [...new Set(xs)].toSorted();

const highAvailability = 3;
const largestCluster = 5;
const nodeCounts = new Set<number>([1, highAvailability, largestCluster]);
const msPerMinute = 60_000;

const scrollSlack = 4;

export interface SetupForm {
  nodes: string[];
  imageDatastore: string;
  vmDatastore: string;
  bridge: string;
  vlan: string;
  mtu: string;
  families: FamilyChoice;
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
  mirrors: string;
  chartMirrors: string;
  chartMirrorCA: string;
  releaseMirror: string;
  releaseMirrorCA: string;
  siteCA: string;
  timeZone: string;
  vmIDRange: string;
  proxyURL: string;
  proxyUser: string;
  proxyPassword: string;
  proxyPasswordSaved: boolean;
  proxyPasswordAction: "keep" | "replace" | "remove";
  proxyExceptions: string;
  proxyCA: string;
  podSubnets: string;
  serviceSubnets: string;
  controllerImage?: string | undefined;
  clusterOIDC: OIDCProvider[];
  proxmoxHA: boolean;
  offerHARules: boolean;
  backupTargets: BackupTarget[];
  etcdRestore: boolean;
  restoreLeftOff: boolean;
  refresh: boolean;
  refreshWeekday: string;
  refreshTime: string;
  refreshTimeZone: string;
  refreshStorage: string;
  refreshNode: string;
  creatorBuilds: boolean;
  kubeadmPatches: boolean;
  clusterSysAudit: boolean;
  nodeBootLogs: boolean;
  apiAuditLog: boolean;
  extraClusterNamespaces: string[];
  headlampSignIn: boolean;
  headlampActions: boolean;
  passphrase: string;
}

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

function linkSettings(f: SetupForm): Pick<ManagementSettings, "vlan" | "mtu"> {
  return { ...(f.vlan ? { vlan: Number(f.vlan) } : {}), ...(f.mtu ? { mtu: Number(f.mtu) } : {}) };
}

function optionalLists(f: SetupForm): Pick<ManagementSettings, "searchDomains" | "timeServers"> {
  const domains = list(f.searchDomains);
  const servers = list(f.timeServers);
  return {
    ...(domains.length > 0 ? { searchDomains: domains } : {}),
    ...(servers.length > 0 ? { timeServers: servers } : {}),
  };
}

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
  if (f.backupTargets.length > 0) {
    s.backupTargets = cleanTargets(f.backupTargets);
  }
  if (!f.etcdRestore && !f.restoreLeftOff) {
    s.etcdRestore = false;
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
  if (!f.headlampSignIn) {
    s.headlampSignIn = false;
  }
  if (!f.headlampActions) {
    s.headlampActions = false;
  }
  return s;
}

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
  | "creatorBuilds"
  | "kubeadmPatches"
>;

function refreshFields(r: ManagementSettings["templateRefresh"]): RefreshFields {
  return {
    refresh: r?.enabled ?? true,
    refreshWeekday: r?.weekday ?? refreshDefaults.weekday,
    refreshTime: r?.time ?? refreshDefaults.time,
    refreshTimeZone: r?.timeZone ?? "",
    refreshStorage: r?.storage ?? "",
    refreshNode: r?.node ?? "",
    creatorBuilds: r?.creatorBuilds === true,
    kubeadmPatches: r?.kubeadmPatches !== false,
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

export function switchedBackOn(f: SetupForm, saved: ManagementSettings | undefined): ManagementSettings {
  const sent = settings(f);
  for (const name of ["etcdRestore", "headlampSignIn", "headlampActions"] as const) {
    if (saved?.[name] === false && f[name]) {
      sent[name] = true;
    }
  }
  return sent;
}

export function formOf(saved: ManagementSettings = unsaved, restoreLeftOff = false): SetupForm {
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
    backupTargets: saved.backupTargets ?? [],
    etcdRestore: !restoreLeftOff && saved.etcdRestore !== false,
    restoreLeftOff,
    ...refreshFields(saved.templateRefresh),
    clusterSysAudit: saved.clusterSysAudit !== false,
    nodeBootLogs: saved.nodeBootLogs !== false,
    apiAuditLog: saved.apiAuditLog !== false,
    extraClusterNamespaces: saved.extraClusterNamespaces ?? [],
    headlampSignIn: saved.headlampSignIn !== false,
    headlampActions: saved.headlampActions !== false,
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
  | "passphrase";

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
  Clusters: ["workload", "refreshTimeZone"],
  Services: ["clusterOIDC", "backupTargets"],
  Passphrase: ["passphrase"],
  Review: [],
};

const stepOf = (k: SetupField): SetupStep => allSetupSteps.find((s) => stepFields[s].includes(k)) ?? "Placement";

const advancedFields: Record<SetupStep, SetupField[]> = {
  Placement: ["imageDatastore", "bootstrapDatastore"],
  Network: ["vlan", "mtu", "searchDomains", "timeServers", "timeZone", "vmIDRange", "podSubnets", "serviceSubnets"],
  Clusters: ["refreshTimeZone"],
  Services: [],
  Passphrase: [],
  Review: [],
};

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

function preferredDisk(storages: Storage[], offered: string[]): string {
  const [best] = storages
    .filter((s) => offered.includes(s.storage) && s.content.includes("images"))
    .toSorted((a, b) => Number(b.shared) - Number(a.shared) || b.avail - a.avail);
  return best?.storage ?? "";
}

function isoOnly(storages: Storage[], names: string[]): string | undefined {
  return names.find((name) => storages.filter((s) => s.storage === name).every((s) => s.content.length === 1));
}

function sharesHost(storages: Storage[] | undefined, nodes: PveNode[], vmDatastore: string): boolean {
  const disk = (storages ?? []).filter((s) => s.storage === vmDatastore);
  if (disk.length === 0 || nodes.length === 0) {
    return false;
  }
  return nodes.length < 2 || !disk.some((s) => s.shared);
}

const sole = (fits: Bridge[]): Bridge | undefined => (fits.length === 1 ? fits[0] : undefined);

function uplink(bridges: Bridge[]): Bridge | undefined {
  const gated = bridges.filter((b) => filled(b.gateway) || filled(b.gateway6));
  return gated.length > 0 ? sole(gated) : sole(bridges.filter((b) => filled(b.cidr) || filled(b.cidr6)));
}

const startFamilies =
  (read: Record<string, Bridge[]>, kept: boolean) =>
  (f: SetupForm): SetupForm =>
    !kept && f.families === "ipv4" && v6Only(uplink(read[f.nodes[0] ?? ""] ?? [])) ? { ...f, families: "ipv6" } : f;

const v6Only = (b: Bridge | undefined): boolean => b !== undefined && filled(b.cidr6) && !filled(b.cidr);

const orElse = (value: string, otherwise: string): string => (value === "" ? otherwise : value);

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

export function setupFieldProblems(
  f: SetupForm,
  asks = false,
  was?: ManagementSettings,
): Partial<Record<SetupField, string>> {
  const p: SetupProblems = {
    ...placementProblems(f),
    ...networkProblems(f, was),
    ...offerProblems(f),
  };
  if (asks && f.passphrase === "") {
    p.passphrase = "Enter the state passphrase.";
  } else if (asks && passphraseShort(f.passphrase)) {
    p.passphrase = `Use at least ${minPassphrase} characters.`;
  }
  return p;
}

type SetupProblems = Partial<Record<SetupField, string>>;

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

const primaryAddresses = (f: SetupForm): string[] =>
  list(f[familyFields[familiesOf(f.families)[0] ?? "IPv4"].addresses]);

interface FamilyNetwork {
  family: Family;
  gateway: Address | undefined;
  network: NodeNetwork | undefined;
}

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

export function proxySummary(proxy: ManagementSettings["proxy"]): string {
  if (!proxy) {
    return "None";
  }
  if (!filled(proxy.user)) {
    return proxy.url;
  }
  return `${proxy.url}, user ${proxy.user}${proxy.passwordSet === true || filled(proxy.password) ? ", password set" : ""}`;
}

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

const releaseMirrorAddress = /^https?:\/\/[A-Za-z0-9._~:[\]-]+(?<path>\/[A-Za-z0-9._~:/[\]-]*[A-Za-z0-9._~:[\]-])?$/u;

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

const applianceAuthorityKiB = 256;

function bundleProblem(bundle: string, maxKiB?: number): string | undefined {
  const problem = certificateBundleProblem(`${bundle.trim()}\n`, maxKiB);
  return problem === undefined ? undefined : `${sentence(problem)}.`;
}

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
        if (current && err instanceof ApiError && err.status === httpUnprocessable) {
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

function SiteCARollNote({ siteCA }: { siteCA: string }): JSX.Element | null {
  const [text, setText] = useState("");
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

function ProxyRollNote({ form }: { form: SetupForm }): JSX.Element | null {
  const [saved] = useReducer(<T,>(first: T) => first, { url: form.proxyURL.trim(), user: form.proxyUser.trim() });
  const changed =
    form.proxyURL.trim() !== saved.url ||
    form.proxyUser.trim() !== saved.user ||
    form.proxyPassword !== "" ||
    form.proxyPasswordAction === "remove";
  const [clusters, setClusters] = useState(0);
  useEffect(() => {
    let current = true;
    async function load(): Promise<void> {
      try {
        const roll = await api.siteCARoll("");
        if (current) {
          setClusters(roll.proxied ?? 0);
        }
      } catch {}
    }
    if (changed) {
      void load();
    }
    return () => {
      current = false;
    };
  }, [changed]);
  if (!changed || clusters === 0) {
    return null;
  }
  return <p className="warning">{`Replaces nodes of ${clusters} ${clusters === 1 ? "cluster" : "clusters"}.`}</p>;
}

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

export function setupProblems(f: SetupForm, asks = false): string[] {
  return Object.values(setupFieldProblems(f, asks));
}

const running = (s: SetupStatus): s is SetupStatus & { job: Job } =>
  s.job !== undefined &&
  (s.job.state === "running" || (s.job.kind !== "remove" && s.job.state === "succeeded" && !s.ready));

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
      <section className="signin-panel not-set-up">
        <h2>Not set up yet</h2>
        <p>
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
  if (!editing && status.settings !== undefined && status.job?.state === "failed" && !status.job.stale) {
    return (
      <>
        <RestoreImported status={status} />
        <FailedSetup status={status} saved={status.settings} onEdit={() => setEditing(true)} onStarted={reloaded} />
      </>
    );
  }
  return (
    <>
      {status.settings !== undefined && <RestoreImported status={status} />}
      <SetupWizard status={status} onStarted={reloaded} />
    </>
  );
}

function RestoreImported({ status }: { status: SetupStatus }): JSX.Element | null {
  const { data } = usePoll(api.managementBackups, pollIdle);
  if (data?.settings === undefined && data?.volume === undefined) {
    return null;
  }
  return (
    <section className="panel setup-run">
      <div className="toolbar">
        <h2>Restore management cluster</h2>
      </div>
      {data.volume !== undefined && <VolumeBox volume={data.volume} sameHost={data.summary?.sameHost === true} />}
      {data.settings !== undefined && <Snapshots blocked={status.blocked} busy={status.busyClusters} />}
    </section>
  );
}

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
              <LogBox lines={log.slice(-logLines)} />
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
        <>
          <p className="muted">
            Management cluster removed {when} by {job.user}
          </p>
          {(job.leftBehind ?? []).map((line) => (
            <p key={line}>{line}</p>
          ))}
        </>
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

function refreshSummary(s: ManagementSettings): string {
  const f = refreshFields(s.templateRefresh);
  if (!f.refresh) {
    return "Off";
  }
  const disks = filled(f.refreshStorage) ? f.refreshStorage : (s.workloadDatastores[0] ?? "first cluster storage");
  const parts = [
    `${weekdayName(f.refreshWeekday)} ${f.refreshTime} ${filled(f.refreshTimeZone) ? f.refreshTimeZone : (s.timeZone ?? "UTC")}`,
    `on ${disks}`,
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

function optInRows(s: ManagementSettings): [string, string][] {
  return [
    ["Proxmox VE HA", onOff(s.proxmoxHA === true)],
    ["HA rule placements", onOff(s.offerHARules === true)],
    ["HA rule labels", onOff(s.clusterSysAudit !== false)],
    ["Nodes' boot logs", onOff(s.nodeBootLogs !== false)],
    ["kubectl changes", onOff(s.apiAuditLog !== false)],
  ];
}

function headlampRows(s: ManagementSettings): [string, string][] {
  return [
    ["Headlamp sign-in", onOff(s.headlampSignIn !== false, "On, as cluster-admin")],
    ["Headlamp actions", onOff(s.headlampActions !== false)],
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

const reviewed = (f: SetupForm): ManagementSettings =>
  f.restoreLeftOff ? { ...settings(f), etcdRestore: false } : settings(f);

function summaryGroups(
  s: ManagementSettings,
  applied: string | undefined,
  restores?: string,
): [string, [string, ReactNode][]][] {
  const groups: [string, [string, ReactNode][]][] = [
    ["Placement", placementRows(s)],
    [
      "Network",
      [
        ...networkRows(s),
        ["Nodes' time zone", s.timeZone ?? "UTC"],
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
        ["etcd restores", restores ?? (s.etcdRestore === false ? "By hand" : "Guest agent")],
        ...(s.controllerImage === undefined
          ? []
          : [["Controller image", s.controllerImage] satisfies [string, string]]),
      ],
    ],
  ];
  if (applied !== undefined) {
    groups[0]?.[1].unshift(["Version", `Kubehenge ${applied}`]);
  }
  return groups;
}

export const pageRows = {
  proxmoxChoices: ["Cluster storages", "Cluster bridges", "VM ID range"],
  proxmoxOptions: ["Proxmox VE HA", "HA rule placements", "HA rule labels", "Nodes' boot logs"],
  naming: ["DNS servers", "Search domains", "Time servers", "Nodes' time zone"],
  company: ["Proxy", "Registry mirrors", "Chart mirrors", "Release mirror"],
  certificates: ["Site CA"],
  headlamp: ["Headlamp sign-in", "Headlamp actions"],
  activity: ["kubectl changes"],
  restores: ["etcd restores"],
  templates: ["Template refresh"],
  ownBox: ["Identity providers", "Backup targets"],
} as const;

const shownElsewhere: ReadonlySet<string> = new Set(Object.values(pageRows).flat());

export function settingRows(status: SetupStatus, names: readonly string[]): [string, ReactNode][] {
  if (status.settings === undefined) {
    return [];
  }
  const rows = new Map(summaryGroups(status.settings, undefined, restoresOff(status)).flatMap(([, r]) => r));
  return names.map((name): [string, ReactNode] => [name, rows.get(name)]);
}

export function extraNamespaceRows(status: SetupStatus): [string, ReactNode][] {
  const extra = status.settings?.extraClusterNamespaces ?? [];
  return extra.length === 0 ? [] : [["Cluster namespaces", ["clusters", ...extra].join(", ")]];
}

const managementGroups = (status: SetupStatus, s: ManagementSettings): ReturnType<typeof summaryGroups> =>
  summaryGroups(s, undefined, restoresOff(status))
    .map(([group, rows]): ReturnType<typeof summaryGroups>[number] => [
      group,
      rows.filter(([name]) => !shownElsewhere.has(name)),
    ])
    .filter(([, rows]) => rows.length > 0);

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

const lockedSteps = (steps: readonly SetupStep[], index: number, problemsIn: (s: SetupStep) => boolean): boolean[] =>
  steps.map((_, i) => i > index && steps.slice(0, i).some((p) => problemsIn(p)));

const stepAt = (steps: readonly SetupStep[], i: number, fallback: SetupStep): SetupStep => steps[i] ?? fallback;

const reviewRanges = (
  on: boolean,
  findings: SetupFindings | undefined,
): { pods: string[]; services: string[] } | undefined =>
  on ? { pods: findings?.podRanges ?? [], services: findings?.serviceRanges ?? [] } : undefined;

const withoutRanges = (found: SetupFindings | undefined): SetupFindings | undefined =>
  found === undefined
    ? undefined
    : {
        errors: found.errors,
        warnings: found.warnings,
        ...(found.missingRoots ? { missingRoots: found.missingRoots } : {}),
      };

function FindingsAt({
  review,
  inline,
  edit = false,
  onServices,
}: {
  review: ReturnType<typeof reviewLayout>;
  inline: boolean;
  edit?: boolean;
  onServices?: () => void;
}): JSX.Element | null {
  return review.inline === inline ? (
    <PreflightFindings findings={review.checks} edit={edit} onServices={onServices} />
  ) : null;
}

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

function chosenRanges(row: string, ranges: { pods: string[]; services: string[] } | undefined): string {
  if (row === "Pod ranges") {
    return ranges?.pods.join(", ") ?? "";
  }
  return row === "Service ranges" ? (ranges?.services.join(", ") ?? "") : "";
}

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

function vmSize({ cores, memoryMiB, diskGiB }: NonNullable<SetupStatus["managementVM"]>): string {
  return `${cores} vCPU, ${memoryMiB / mibPerGiB} GiB memory, ${diskGiB} GiB disk`;
}

const eachVM = (vm: SetupStatus["managementVM"]): string | undefined =>
  vm === undefined ? undefined : `Each VM: ${vmSize(vm)}`;

function ReviewRuns({ vm, count }: { vm: SetupStatus["managementVM"]; count: number }): JSX.Element {
  const { data } = usePoll(api.upgrades, pollReleases);
  return (
    <dl className="summary">
      {vm !== undefined && (
        <>
          <dt>Management VMs</dt>
          <dd>
            {count} × {vmSize(vm)}
          </dd>
        </>
      )}
      {data?.appliance === true && (
        <>
          <dt>Automatic upgrades</dt>
          <dd>{policyLabel(data.settings.policy, data.version)}</dd>
        </>
      )}
    </dl>
  );
}

function ReviewSettings({
  settings: s,
  ranges,
  onGo,
  children,
}: {
  children: ReactNode;
  settings: ManagementSettings;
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
      {children}
      {kept.length > 0 && (
        <details className="advanced">
          <summary>Defaults</summary>
          <dl className="summary">
            {kept.map(({ k, shown }) => (
              <Fragment key={k}>
                <dt>{k}</dt>
                <dd>{shown}</dd>
              </Fragment>
            ))}
          </dl>
        </details>
      )}
    </>
  );
}

function restoresOff(status: SetupStatus): string | undefined {
  if (status.etcdRestoreLeftOff === true) {
    return "By hand, needs VM.GuestAgent.Unrestricted on /";
  }
  return status.etcdRestoreOff === true ? "By hand, on with the next apply" : undefined;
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
  const groups = managementGroups(status, s);
  const cut = (useProxmoxNodes() ?? []).filter((n) => s.nodes.includes(n.node) && unreachable(n));
  const nodeWhy = cut.length === 0 ? undefined : silentNodes(cut);
  const againWhy = applyWhy ?? nodeWhy;
  return (
    <section className="panel">
      <div className="box">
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

function BusyClusters({ names }: { names?: string[] | undefined }): JSX.Element | null {
  return names !== undefined && names.length > 0 ? (
    <p className="warning">Busy clusters: {names.join(", ")}. This may disturb them.</p>
  ) : null;
}

const asSaved = (newest: ManagementSettings): ManagementSettings => newest;

export function ApplyDialog({
  title,
  action,
  settings: s,
  merge = asSaved,
  targetKeys,
  unchanged = false,
  busy: busyNames,
  onClose,
  onStarted,
  children,
}: {
  title: string;
  action: string;
  settings: ManagementSettings;
  merge?: ((newest: ManagementSettings) => ManagementSettings) | undefined;
  targetKeys?: TargetKeyChanges | undefined;
  busy?: string[] | undefined;
  unchanged?: boolean;
  onClose: () => void;
  onStarted: () => void;
  children?: ReactNode;
}): JSX.Element {
  const [passphrase, setPassphrase] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const ask = useStatePassphrase();
  const short = ask && passphraseShort(passphrase);
  const apply = async (): Promise<void> => {
    if (short) {
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      const { settings: newest = s, settingsStamp } = await api.setupStatus();
      await api.setup(merge(newest), passphrase, { stamp: settingsStamp, targetKeys });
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
      <BusyClusters names={busyNames} />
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

function elapsed(started: string, now = Date.now()): string {
  const minutes = Math.max(0, Math.floor((now - new Date(started).getTime()) / msPerMinute));
  if (minutes < 1) {
    return "under a minute";
  }
  return minutes === 1 ? "1 minute" : `${minutes} minutes`;
}

export const logFileName = (job: Job): string => `${job.kind ?? "apply"}-${job.started.replaceAll(":", "-")}.log`;

function LogActions({ job }: { job: Job }): JSX.Element {
  const [copied, setCopied] = useState(false);
  const [error, setError] = useState<string>();
  const text = async (): Promise<string> => {
    let whole = job;
    if (job.lines !== undefined) {
      const status = await api.wholeRunLog();
      if (status.job?.started === job.started) {
        whole = status.job;
      }
    }
    return `${(whole.log ?? []).join("\n")}\n`;
  };
  const blob = async (): Promise<Blob> => new Blob([await text()], { type: "text/plain" });
  const copy = async (): Promise<void> => {
    setError(undefined);
    const log = text();
    const asBlob = async (): Promise<Blob> => new Blob([await log], { type: "text/plain" });
    try {
      // Safari takes the clipboard only at the click, so the item gets the text as a promise.
      if (typeof ClipboardItem === "undefined") {
        await navigator.clipboard.writeText(await log);
      } else {
        const item = asBlob();
        await Promise.all([item, navigator.clipboard.write([new ClipboardItem({ "text/plain": item })])]);
      }
      setCopied(true);
    } catch {
      try {
        await log;
        setError("Log not copied. Download it instead.");
      } catch (err) {
        setError(errorMessage(err));
      }
    }
  };
  const download = async (): Promise<void> => {
    setError(undefined);
    try {
      saveFile(await blob(), logFileName(job));
    } catch (err) {
      setError(errorMessage(err));
    }
  };
  return (
    <>
      <div className="actions">
        <button
          type="button"
          onClick={() => {
            void copy();
          }}
        >
          {copied ? "Copied" : "Copy log"}
        </button>
        <button
          type="button"
          onClick={() => {
            void download();
          }}
        >
          Download log
        </button>
      </div>
      {error !== undefined && (
        <div className="error" role="alert">
          {error}
        </div>
      )}
    </>
  );
}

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

function stageOf(s: JobStage): Stage {
  const stage: Stage = { name: s.name, state: s.state };
  if (s.total !== undefined && s.total > 0) {
    const waits = s.awaits === undefined ? "" : `, ${s.awaits}`;
    stage.note = `${s.done ?? 0} of ${s.total}${waits}`;
  }
  return stage;
}

function LogBox({ lines }: { lines: string[] }): JSX.Element {
  const box = useRef<HTMLPreElement>(null);
  const atEnd = useRef(true);
  useLayoutEffect(() => {
    const b = box.current;
    const toEnd = (): void => {
      if (b && atEnd.current) {
        b.scrollTop = b.scrollHeight;
      }
    };
    toEnd();
    // A box inside closed details has no height until they open.
    const fold = b?.closest("details");
    fold?.addEventListener("toggle", toEnd);
    return () => fold?.removeEventListener("toggle", toEnd);
  });
  return (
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
      {lines.join("\n")}
    </pre>
  );
}

function Progress({ job }: { job: Job }): JSX.Element {
  const log = job.log ?? [];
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
        <LogBox lines={log} />
      </details>
    </section>
  );
}

function choiceNote(nodes: string[], shared: boolean, allNodes: number): string {
  if (nodes.length === 0) {
    return "not found";
  }
  if (shared) {
    return "shared";
  }
  return allNodes > 1 ? `on ${nodes.join(", ")}` : "";
}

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
      hint="Anyone with a kubeconfig gets full rights in Headlamp."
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
      disabled={form.restoreLeftOff}
      onChange={(on) => {
        if (on) {
          onAsk();
        } else {
          set("etcdRestore", false);
        }
      }}
      label="Restore through guest agent"
      hint={form.restoreLeftOff ? "Needs VM.GuestAgent.Unrestricted on /." : "Grants a root shell in every cluster VM."}
    />
  );
}

const offeredRefreshStorage = (f: SetupForm): string =>
  f.workloadDatastores.includes(f.refreshStorage) ? f.refreshStorage : "";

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

function ProxyPassword({ form, set }: FieldsProps): JSX.Element {
  const action = form.proxyPasswordAction;
  if (form.proxyPasswordSaved && action !== "replace") {
    const removing = action === "remove";
    return (
      <Field label="Proxy password">
        {(id) => (
          <div className="secret-state">
            <span className="muted">{removing ? "Removed when you apply" : "Set"}</span>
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
    <Field
      label="Proxy password"
      info="Clusters using this proxy get it. With outside sign-in or an audit webhook on kubeadm or Talos, system pod viewers can read it."
    >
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

export function withRoots(siteCA: string, roots: string[]): string {
  const have = siteCA.trim();
  const added = roots.map((r) => r.trim()).filter((r) => !have.includes(r));
  return `${[have, ...added].filter((r) => r !== "").join("\n")}\n`;
}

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

const anyUsed = (values: string[], shown: FieldsProps["shown"], keys: SetupField[]): boolean =>
  values.some((v) => v.trim() !== "") || keys.some((k) => shown(k) !== undefined);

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
              <ProxyRollNote form={form} />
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

function savedNodeCount(saved: ManagementSettings | undefined): number | undefined {
  const count = saved?.nodeAddresses.length;
  return count !== undefined && nodeCounts.has(count) ? count : undefined;
}

const nodeCountOf = (chosen: number | undefined, pveNodes: number): number =>
  chosen ?? addressesFor(Math.max(1, pveNodes));

const zoneOf = (zones: Record<string, string>, chosen: string[]): string => zones[chosen[0] ?? ""] ?? "";

const addressesToFind = (manage: boolean, count: number): number => (manage ? 0 : count);

function refreshZoneProblem(f: SetupForm, nodeZone: string, status: SetupStatus): SetupProblems {
  const saved = status.settings?.templateRefresh?.timeZone ?? "";
  const known = !f.refresh || [nodeZone, saved, ...timeZones("")].includes(f.refreshTimeZone.trim());
  return known ? {} : { refreshTimeZone: "Choose a time zone from the list." };
}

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
    <h3 id={id} className="visually-hidden" ref={headingRef} tabIndex={-1}>
      {status.settings ? "Edit settings" : "Management cluster"}
    </h3>
  );
}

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
  useEffect(() => {
    const at = window.location.hash.slice(1);
    if (at !== "") {
      const named = CSS.escape(at);
      document.querySelector(`#${named}, .setup-section[aria-label="${named}"]`)?.scrollIntoView({ block: "start" });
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
  const [chosenCount, setChosenCount] = useState<number | undefined>(() => savedNodeCount(status.settings));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [form, setForm] = useState<SetupForm>(() => formOf(status.settings, status.etcdRestoreLeftOff));
  const stamp = useRef(status.settingsStamp);
  const stepped = !manage;
  const [step, setStep] = useState<SetupStep>(() => firstStep(stepped, status));
  const [touched, setTouched] = useState<ReadonlySet<string>>(() => new Set());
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
      gateway: before.effective.gateway,
      prefix: prefixOf(before.nodeNetworks.IPv4),
      gateway6: before.effective.gateway6,
      prefix6: prefixOf(before.nodeNetworks.IPv6),
    },
    addressesToFind(manage, want),
    [],
  );
  const completed = withFreeAddresses({
    form,
    free,
    touched,
    count: want,
    zone: zoneOf(zoneByNode, form.nodes),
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
  const asks = status.passphrase === true;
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
      await api.setup(switchedBackOn(effective, status.settings), form.passphrase, { stamp: stamp.current });
      discard.finish();
      setForm((f) => ({ ...f, passphrase: "" }));
      onStarted();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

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
    members: status.managementMembers,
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
    review: reviewed(effective),
    siteRoots: findings?.missingRoots ?? [],
    sitePlaces: status.siteCAPlaces,
    handleAdvanced: setAdvancedOpen,
    handleGo: setStep,
    handleAskRestore: () => setAskingRestore(true),
    missing,
    sameHost: sharesHost(storages, nodes, form.vmDatastore),
    ranges: review.ranges,
    vm: status.managementVM,
  });

  return (
    <section className="panel" aria-labelledby={headingId}>
      {!manage && (
        <div className="toolbar">
          <h2 id={headingId}>Set up Kubehenge</h2>
          <RestoreOffer status={status} onImported={onStarted} />
        </div>
      )}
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
            <FindingsAt review={review} inline onServices={() => setStep("Services")} />
            {fields[step]}
          </>
        ) : (
          <ManageSections headingId={headingId} steps={setupSteps} bad={problemsIn} fields={fields} />
        )}
        <FindingsAt review={review} inline={false} edit={manage} />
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
          <BusyClusters names={status.busyClusters} />
          <p>{settingsApplied}</p>
          <p className="muted">Takes 10 to 20 minutes.</p>
        </Dialog>
      )}
    </section>
  );
}

const sectionId = (formId: string, step: SetupStep): string => `${formId.replaceAll(":", "")}-${step}`;

const searchDomainsOf = (s: ManagementSettings): string => s.searchDomains?.join(", ") ?? "None";
const timeServersOf = (s: ManagementSettings): string => s.timeServers?.join(", ") ?? "Talos defaults";

const checkDelay = 600;

function usePreflight(complete: boolean, form: SetupForm): SetupFindings | undefined {
  const current = settings(form);
  const key = complete ? JSON.stringify(current) : "";
  const [checked, setChecked] = useState<{ key: string; findings: SetupFindings }>();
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
      } catch {}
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

const siteCAFault = "Site CA: ";

const siteCAFaultsOf = (findings: SetupFindings | undefined): string | undefined => {
  const faults =
    findings?.errors.filter((e) => e.startsWith(siteCAFault)).map((e) => e.slice(siteCAFault.length)) ?? [];
  return faults.length > 0 ? faults.join("\n") : undefined;
};

const unreachableNode = /^Node (?<node>\S+) is online but not answering /u;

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

const firstSentence = (text: string): string => /^.*?[.!?](?=\s+[A-Z0-9]|$)/su.exec(text)?.[0] ?? text;

const nodeCure = (text: string): string => text.slice(firstSentence(text).length).trim() || text;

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

const rangeWarning = /^The (?:pod|service) range /u;

const rangeWarningsOf = (findings: SetupFindings | undefined): string[] =>
  findings?.warnings.filter((w) => rangeWarning.test(w)) ?? [];

export function missingContent(
  storages: Storage[] | undefined,
  nodes: string[],
  { content, offered }: { content: string; offered: string[] },
): string | undefined {
  if (storages === undefined || nodes.length === 0 || offered.length > 0) {
    return undefined;
  }
  const lacking = nodes.filter((n) => !storages.some((s) => s.node === n && s.active && s.content.includes(content)));
  return `No ${content} storage on ${unique(lacking.length > 0 ? lacking : nodes).join(", ")}. Add one under Datacenter, Storage, Edit, Content.`;
}

export function PreflightFindings({
  findings,
  edit = false,
  onServices,
}: {
  findings: SetupFindings | undefined;
  edit?: boolean;
  onServices?: (() => void) | undefined;
}): JSX.Element | null {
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
        <>
          <ul className="warning warning-lines findings-warnings" aria-label="Warnings">
            {findings.warnings.map((m) => (
              <li key={m}>
                <Said text={m} />
                {onServices !== undefined && m.includes("lose every backup") && (
                  <>
                    {" "}
                    <button type="button" className="summary-link" onClick={onServices}>
                      Services
                    </button>
                  </>
                )}
              </li>
            ))}
          </ul>
          {!edit && <p className="muted">Warnings do not stop setup.</p>}
        </>
      )}
    </>
  );
}

const applyProblemOf = (stop: string | undefined, shownProblem: boolean): string | undefined => {
  if (stop !== undefined) {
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

interface Found {
  storages: Storage[] | undefined;
  bridgesByNode: Record<string, Bridge[]>;
  dnsByNode: Record<string, NodeDNS>;
  zoneByNode: Record<string, string>;
  timeServers: string[];
  hostProxy: string | undefined;
  fixed: ManagementSettings | undefined;
  unreachable: string[];
}

interface Offers {
  vmDisks: string[];
  images: string[];
  isos: string[];
  bridges: string[];
}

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
  const fit = (value: string, choices: string[]): string => {
    if (!known || choices.includes(value) || (fixed !== undefined && value !== "")) {
      return value;
    }
    return choices.length === 1 ? (choices[0] ?? "") : "";
  };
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
    },
    offers,
    nodeNetworks,
    dnsOutside: outside,
    gone: goneChoices({ form, offers, storagesKnown: known, bridgesKnown, kept: fixed !== undefined }),
  };
}

function networkFor(cidr: string | undefined, gateway: string, family: Family): string | undefined {
  const bits = parseCidr(cidr ?? "")?.bits;
  if (cidr === undefined) {
    return undefined;
  }
  return (bits === undefined ? undefined : gatewayNetwork(gateway, bits, family)) ?? networkOf(cidr);
}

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

const prefixOf = (network: string | undefined): number => parseCidr(network ?? "")?.bits ?? 0;

function untagged(vlan: string, cidr: string | undefined): string | undefined {
  return filled(vlan) ? undefined : cidr;
}

const failoverNodes = highAvailability;

function addressesFor(nodes: number): number {
  if (nodes <= 1) {
    return nodes;
  }
  return nodes <= highAvailability ? highAvailability : largestCluster;
}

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

const nodeRows = (text: string, count: number): string[] =>
  Array.from({ length: count }, (_, i) => text.split("\n")[i] ?? "");

function resize(text: string, count: number): string {
  const rows = nodeRows(text, count);
  return rows.some((r) => r.trim() !== "") ? rows.join("\n") : "";
}

const freeRun = (range: string | undefined): string[] => list(expandRange(range));

type Suggested = "nodeAddresses" | "nodeAddresses6" | "apiAddress" | "timeZone" | "refreshTimeZone";

function useSuggestedVMIDRange(on: boolean, setForm: Dispatch<SetStateAction<SetupForm>>): void {
  useEffect(() => {
    let current = on;
    async function ask(): Promise<void> {
      try {
        const { range } = await api.vmIDRangeSuggestion();
        if (current && range !== undefined) {
          setForm((f) => (f.vmIDRange === "" ? { ...f, vmIDRange: range } : f));
        }
      } catch {}
    }
    if (on) {
      void ask();
    }
    return () => {
      current = false;
    };
  }, [on, setForm]);
}

function withFreeAddresses(o: {
  form: SetupForm;
  free: FreeAddresses | undefined;
  touched: ReadonlySet<string>;
  count: number;
  zone: string;
}): SetupForm {
  const { form: f, free, touched } = o;
  const fill = (k: Suggested, found: string | undefined): string =>
    f[k] === "" && !touched.has(k) ? (found ?? "") : f[k];
  const primary: Family = familiesOf(f.families)[0] ?? "IPv4";
  const primary6 = primary === "IPv6";
  const taken = (range: string | undefined): string => freeRun(range).slice(0, o.count).join("\n");
  const timeZone = fill("timeZone", o.zone);
  return {
    ...f,
    nodeAddresses: resize(fill("nodeAddresses", taken(free?.addresses)), o.count),
    nodeAddresses6: resize(fill("nodeAddresses6", taken(free?.addresses6)), o.count),
    apiAddress: fill("apiAddress", primary6 ? free?.endpoint6 : free?.endpoint),
    timeZone,
    refreshTimeZone: fill("refreshTimeZone", timeZone || "UTC"),
  };
}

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

function withPrefix(addresses: string, cidr: string | undefined): string {
  const bits = cidr?.split("/")[1];
  if (bits === undefined) {
    return addresses;
  }
  return list(addresses)
    .map((a) => (parseAddress(a) === undefined ? a : `${a}/${bits}`))
    .join("\n");
}

const ownFamilies = (servers: string[], families: FamilyChoice): string[] =>
  servers.filter((s) => familiesOf(families).includes(familyOf(s) ?? "IPv4"));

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
  members: ManagementMember[] | undefined;
  nodeCount: number;
  onNodeCount: (n: number) => void;
  offers: Offers;
  nodeNetworks: Record<Family, string | undefined>;
  dnsOutside: string[];
  clusterStorages: Offered[];
  clusterBridges: Offered[];
  attempted: boolean;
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
  vm: SetupStatus["managementVM"];
}): Record<SetupStep, ReactNode> {
  const { nodes, toggle, fixed, members = [] } = more;
  const advancedProblem = (step: SetupStep): boolean => advancedFields[step].some((k) => shown(k) !== undefined);
  const companyUsed = companyInUse(effective, shown, more.siteRoots);
  return {
    Placement: (
      <>
        {members.length > 0 ? (
          <MemberNodes
            members={members}
            chosen={form.nodes}
            options={nodes.map((n) => ({ node: n.node, label: `${n.node}${nodeNote(n)}`, online: n.online }))}
            onChange={(chosen) => set("nodes", chosen)}
          >
            {Object.entries(more.nodeFaults).map(([node, fault]) => (
              <p key={node} className="field-error" role="alert">
                <Said text={`${node}: ${nodeCure(fault)}`} />
              </p>
            ))}
            <FieldError message={shown("nodes")} />
          </MemberNodes>
        ) : (
          <fieldset className="group node-row">
            <legend>Proxmox VE nodes</legend>
            {nodes.map((n) => (
              <div key={n.node}>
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
                    <Said text={`${n.node}: ${nodeCure(more.nodeFaults[n.node] ?? "")}`} />
                  </p>
                )}
              </div>
            ))}
            <FieldError message={shown("nodes")} />
          </fieldset>
        )}
        <Faults
          label="Node faults"
          problems={nodes
            .filter((n) => unreachable(n) && more.nodeFaults[n.node] === undefined)
            .map((n) => unreachableProblem(n.node, n.fault ?? ""))}
        />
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
          <Field label="Node count" hint={eachVM(more.vm)}>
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
          <RefreshChoice form={effective} set={set} shown={shown} nodes={nodes.map((n) => n.node)} />
          <SysAuditChoice form={form} set={set} />
          <BootLogsChoice form={form} set={set} />
          <AuditLogChoice form={form} set={set} />
        </SetupAdvanced>
      </>
    ),
    Services: (
      <>
        {!more.manage && (
          <>
            <WizardGroup title="Backup targets" id="backup-targets">
              <BackupTargets
                initial={form.backupTargets}
                showAll={more.attempted}
                onChange={(v) => set("backupTargets", v)}
              />
              {more.sameHost && form.backupTargets.length === 0 && <SameHostWarning />}
            </WizardGroup>
            <WizardGroup title="Automatic upgrades" id="automatic-upgrades">
              <SetupUpgrades />
            </WizardGroup>
            <WizardGroup title="Identity providers" id="identity-providers">
              <OIDCProviders
                initial={form.clusterOIDC}
                showAll={more.attempted}
                onChange={(v) => set("clusterOIDC", v)}
              />
            </WizardGroup>
          </>
        )}
        <SetupAdvanced title="Headlamp" note="Sign-in, actions" open={!form.headlampSignIn || !form.headlampActions}>
          <HeadlampChoice form={form} set={set} />
          <HeadlampActionsChoice form={form} set={set} />
        </SetupAdvanced>
        <SetupAdvanced title="Restore" note="Etcd restore" open={!form.etcdRestore}>
          <EtcdRestoreChoice form={form} set={set} onAsk={more.handleAskRestore} />
        </SetupAdvanced>
      </>
    ),
    Passphrase: <PassphraseFields form={form} set={set} shown={shown} />,
    Review: (
      <ReviewSettings settings={more.review} ranges={more.ranges} onGo={more.handleGo}>
        <ReviewRuns vm={more.vm} count={more.nodeCount} />
      </ReviewSettings>
    ),
  };
}

const hintUnlessWrong = (hint: string, error: string | undefined): string | undefined =>
  error === undefined ? hint : undefined;

function nodeAddressHint(family: Family, network: string | undefined): string {
  return network === undefined ? `Like ${familyFields[family].example}` : `In ${network}`;
}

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
