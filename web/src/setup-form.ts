import { useEffect, useState } from "react";

import { ApiError, api } from "./api";
import { cleanTargets, targetProblems } from "./BackupTargets";
import {
  choiceOf,
  familiesOf,
  familyNames,
  familyOf,
  gatewayReaches,
  hasFamily,
  isIP,
  isMTU,
  isVLAN,
  maxMTU,
  minMTU,
  list,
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
import { cleanProviders, oidcProblems } from "./OIDCProviders";
import { certificateBundleProblem, sentence } from "./pem";
import type { BackupTarget, ManagementSettings, OIDCProvider } from "./types";
import { filled, minPassphrase, passphraseShort } from "./ui";
import { vmIDRangeOf, vmIDRangeProblem, vmIDRangeVariable } from "./VmidRange";

export const unique = (xs: string[]): string[] => [...new Set(xs)].toSorted();

export const highAvailability = 3;

export const largestCluster = 5;

export const nodeCounts = new Set<number>([1, highAvailability, largestCluster]);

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

export const refreshDefaults = { weekday: "Sun", time: "01:00" };

function refreshSettings(f: SetupForm): NonNullable<ManagementSettings["templateRefresh"]> {
  if (!f.refresh) {
    return { enabled: false };
  }
  const r: NonNullable<ManagementSettings["templateRefresh"]> = {
    enabled: true,
    weekday: f.refreshWeekday,
    time: f.refreshTime || refreshDefaults.time,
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

export function formatMirrors(m: Record<string, string[]> | undefined): string {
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

export function formatChartMirrors(m: Record<string, string> | undefined): string {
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

export function refreshFields(r: ManagementSettings["templateRefresh"]): RefreshFields {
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

export const allSetupSteps = ["Placement", "Network", "Clusters", "Services", "Passphrase", "Review"] as const;

export type SetupStep = (typeof allSetupSteps)[number];

export const stepFields: Record<SetupStep, SetupField[]> = {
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

export const stepOf = (k: SetupField): SetupStep => allSetupSteps.find((s) => stepFields[s].includes(k)) ?? "Placement";

export const advancedFields: Record<SetupStep, SetupField[]> = {
  Placement: ["imageDatastore", "bootstrapDatastore"],
  Network: ["vlan", "mtu", "searchDomains", "timeServers", "timeZone", "vmIDRange", "podSubnets", "serviceSubnets"],
  Clusters: ["refreshTimeZone"],
  Services: [],
  Passphrase: [],
  Review: [],
};

export const companyFields: SetupField[] = [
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

export const familyFields: Record<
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

export type SetupProblems = Partial<Record<SetupField, string>>;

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

export const siteCAFault = "Site CA: ";

export const unreachableNode = /^Node (?<node>\S+) is online but not answering /u;

export const firstSentence = (text: string): string => /^.*?[.!?](?=\s+[A-Z0-9]|$)/su.exec(text)?.[0] ?? text;

export const nodeRows = (text: string, count: number): string[] =>
  Array.from({ length: count }, (_, i) => text.split("\n")[i] ?? "");
