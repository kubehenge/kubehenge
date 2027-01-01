import type { AdminView } from "./admin-views";
import { targetSummary } from "./BackupTargets";
import { rebase, rebaseList, sameValue } from "./draft";
import { formatChartMirrors, formatMirrors, formOf, settings, type SetupField, type SetupForm } from "./setup-form";
import type { ManagementSettings, SetupStatus, TargetKeyChanges } from "./types";
import { weekdayName } from "./ui";
import { vmIDRangeOf, vmIDRangeText } from "./VmidRange";

export type SettingKey = keyof ManagementSettings;

export const settingHome: Record<SettingKey, AdminView> = {
  nodes: "management",
  imageDatastore: "management",
  vmDatastore: "management",
  bootstrapDatastore: "management",
  bridge: "management",
  vlan: "management",
  mtu: "management",
  ipFamilies: "management",
  nodeAddresses: "management",
  apiAddress: "management",
  gateway: "management",
  nodeAddressesIPv6: "management",
  gatewayIPv6: "management",
  podSubnets: "management",
  serviceSubnets: "management",
  controllerImage: "management",
  workloadDatastores: "proxmox",
  workloadBridges: "proxmox",
  workloadVMIDRange: "proxmox",
  proxmoxHA: "proxmox",
  offerHARules: "proxmox",
  clusterSysAudit: "proxmox",
  nodeBootLogs: "proxmox",
  dnsServers: "network",
  searchDomains: "network",
  timeServers: "network",
  timeZone: "network",
  proxy: "network",
  registryMirrors: "network",
  chartRepositories: "network",
  releaseMirror: "network",
  siteCA: "certificates",
  siteBundle: "certificates",
  clusterOIDC: "access",
  headlampSignIn: "access",
  headlampActions: "access",
  extraClusterNamespaces: "access",
  apiAuditLog: "activity",
  backupTargets: "backups",
  etcdRestore: "backups",
  templateRefresh: "templates",
};

interface Setting {
  name: string;
  box: string;
  fields: (keyof SetupForm & SetupField)[] | (keyof SetupForm)[];
}

const of = (name: string, box: string, ...fields: (keyof SetupForm)[]): Setting => ({ name, box, fields });

export const settingFacts: Record<SettingKey, Setting> = {
  nodes: of("Nodes", "placement", "nodes"),
  vmDatastore: of("VM disks", "placement", "vmDatastore"),
  imageDatastore: of("Node images", "placement", "imageDatastore"),
  bootstrapDatastore: of("ISO storage", "placement", "bootstrapDatastore"),
  bridge: of("Bridge", "addresses", "bridge"),
  vlan: of("VLAN tag", "addresses", "vlan"),
  mtu: of("MTU", "addresses", "mtu"),
  ipFamilies: of("IP families", "addresses", "families"),
  nodeAddresses: of("Node addresses", "addresses", "nodeAddresses"),
  apiAddress: of("API address", "addresses", "apiAddress"),
  gateway: of("Gateway", "addresses", "gateway"),
  nodeAddressesIPv6: of("IPv6 node addresses", "addresses", "nodeAddresses6"),
  gatewayIPv6: of("IPv6 gateway", "addresses", "gateway6"),
  podSubnets: of("Pod ranges", "addresses", "podSubnets"),
  serviceSubnets: of("Service ranges", "addresses", "serviceSubnets"),
  controllerImage: of("Controller image", "placement", "controllerImage"),
  workloadDatastores: of("Cluster storages", "available", "workloadDatastores"),
  workloadBridges: of("Cluster bridges", "available", "workloadBridges"),
  workloadVMIDRange: of("VM ID range", "available", "vmIDRange"),
  proxmoxHA: of("Proxmox VE HA", "options", "proxmoxHA"),
  offerHARules: of("HA rule placements", "options", "offerHARules"),
  clusterSysAudit: of("HA rule labels", "options", "clusterSysAudit"),
  nodeBootLogs: of("Nodes' boot logs", "options", "nodeBootLogs"),
  dnsServers: of("DNS servers", "naming", "dnsServers"),
  searchDomains: of("Search domains", "naming", "searchDomains"),
  timeServers: of("Time servers", "naming", "timeServers"),
  timeZone: of("Nodes' time zone", "naming", "timeZone"),
  proxy: of(
    "Proxy",
    "proxy",
    "proxyURL",
    "proxyUser",
    "proxyPassword",
    "proxyPasswordSaved",
    "proxyPasswordAction",
    "proxyExceptions",
    "proxyCA",
  ),
  registryMirrors: of("Registry mirrors", "mirrors", "mirrors"),
  chartRepositories: of("Chart mirrors", "mirrors", "chartMirrors", "chartMirrorCA"),
  releaseMirror: of("Release mirror", "mirrors", "releaseMirror", "releaseMirrorCA"),
  siteCA: of("Site CA", "site-ca", "siteCA"),
  siteBundle: of("Site CA", "site-ca"),
  clusterOIDC: of("Identity providers", "identity-providers", "clusterOIDC"),
  headlampSignIn: of("Headlamp sign-in", "headlamp", "headlampSignIn"),
  headlampActions: of("Headlamp actions", "headlamp", "headlampActions"),
  extraClusterNamespaces: of("Cluster namespaces", "headlamp", "extraClusterNamespaces"),
  apiAuditLog: of("kubectl changes", "activity", "apiAuditLog"),
  backupTargets: of("Backup targets", "backup-targets", "backupTargets"),
  etcdRestore: of("etcd restores", "restores", "etcdRestore"),
  templateRefresh: of(
    "Template refresh",
    "refresh",
    "refresh",
    "refreshWeekday",
    "refreshTime",
    "refreshTimeZone",
    "refreshStorage",
    "refreshNode",
    "creatorBuilds",
    "kubeadmPatches",
  ),
};

// oxlint-disable-next-line typescript/no-unsafe-type-assertion -- the record is typed by these keys
export const settingKeys = Object.keys(settingFacts) as SettingKey[];

const onUnlessSaid = new Set<SettingKey>([
  "etcdRestore",
  "headlampSignIn",
  "headlampActions",
  "clusterSysAudit",
  "nodeBootLogs",
  "apiAuditLog",
]);

const listed = (entries: string[]): string => entries.filter((x) => x !== "").join(", ") || "None";

const certificate = (pem: string | undefined): string => (pem === undefined ? "None" : "Set");

function proxyText({ proxy: p }: ManagementSettings): string {
  return p === undefined ? "None" : [p.user, p.url].filter((x) => x !== undefined && x !== "").join("@");
}

function refreshText({ templateRefresh: r }: ManagementSettings): string {
  if (r?.enabled === false) {
    return "Off";
  }
  const day = r?.weekday === undefined ? "" : weekdayName(r.weekday);
  return `${day} ${r?.time ?? ""} ${r?.timeZone ?? ""}`.trim() || "Weekly";
}

const texts: Partial<Record<SettingKey, (s: ManagementSettings) => string>> = {
  proxy: proxyText,
  registryMirrors: (s) => listed(formatMirrors(s.registryMirrors).split("\n")),
  chartRepositories: (s) => listed(formatChartMirrors(s.chartRepositories?.mirrors).split("\n")),
  releaseMirror: (s) => s.releaseMirror?.url ?? "GitHub",
  siteCA: (s) => certificate(s.siteCA),
  siteBundle: (s) => certificate(s.siteBundle),
  workloadVMIDRange: (s) =>
    s.workloadVMIDRange ? vmIDRangeText(vmIDRangeOf(s.workloadVMIDRange), "") : "Next free ID",
  clusterOIDC: (s) => listed((s.clusterOIDC ?? []).map((p) => p.issuerURL)),
  backupTargets: (s) => listed((s.backupTargets ?? []).map((t) => targetSummary(t))),
  templateRefresh: refreshText,
};

function textOf(key: SettingKey, s: ManagementSettings): string {
  const text = texts[key];
  if (text !== undefined) {
    return text(s);
  }
  const value = s[key];
  if (typeof value === "boolean" || onUnlessSaid.has(key)) {
    return (value ?? true) === true ? "On" : "Off";
  }
  return listed((Array.isArray(value) ? value : [value ?? ""]).map(String));
}

export interface Change {
  key: SettingKey;
  name: string;
  now: string;
  after: string;
}

export function changes(saved: ManagementSettings, form: SetupForm, leftOff?: boolean): Change[] {
  const now = settings(formOf(saved, leftOff));
  const after = settings(form);
  return settingKeys
    .filter((key) => !sameValue(now[key], after[key]))
    .map((key) => {
      const was = textOf(key, now);
      const next = textOf(key, after);
      return { key, name: settingFacts[key].name, now: was, after: next === was ? "Changed" : next };
    });
}

export const nowText = textOf;

export interface Plan {
  opened?: ManagementSettings | undefined;
  typed: Partial<SetupForm>;
  count?: number | undefined;
  keys: TargetKeyChanges;
  theirs: SettingKey[];
  retype: string[];
  sent?: ManagementSettings | undefined;
  sentStamp?: string | undefined;
  rev?: number | undefined;
}

export const emptyPlan: Plan = { typed: {}, keys: {}, theirs: [], retype: [] };

export function typedInto(
  plan: Plan,
  saved: { form: SetupForm; settings: ManagementSettings | undefined },
  update: (f: SetupForm) => SetupForm,
): Plan {
  const before = { ...saved.form, ...plan.typed };
  const next = update(before);
  const typed = { ...plan.typed };
  // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- the keys of a SetupForm
  const touched = (Object.keys(next) as (keyof SetupForm)[]).filter((k) => next[k] !== before[k]);
  for (const k of touched) {
    if (sameValue(next[k], saved.form[k])) {
      delete typed[k];
    } else {
      Object.assign(typed, { [k]: next[k] });
    }
  }
  return touched.length === 0 ? plan : { ...plan, typed, opened: plan.opened ?? saved.settings };
}

export const proxyPasswordName = "Proxy password";

export const retype = "Type it again";

export function withoutSecrets(plan: Plan): Plan {
  const { proxyPassword: password, ...typed } = plan.typed;
  const lost = new Set(plan.retype);
  if (password !== undefined && password !== "") {
    lost.add(proxyPasswordName);
  }
  const keys: TargetKeyChanges = {};
  for (const [name, values] of Object.entries(plan.keys)) {
    if (values === null) {
      keys[name] = null;
    } else {
      lost.add(`Key for ${name}`);
    }
  }
  const sent = plan.sent && { ...plan.sent };
  if (sent?.proxy !== undefined) {
    sent.proxy = { ...sent.proxy };
    delete sent.proxy.password;
  }
  return { ...plan, typed, keys, retype: [...lost], sent };
}

export function retyped(plan: Plan): string[] {
  return plan.retype.filter((name) =>
    name === proxyPasswordName
      ? (plan.typed.proxyPassword ?? "") === "" &&
        (plan.typed.proxyPasswordAction === "replace" ||
          (plan.typed.proxyPasswordAction !== "remove" && plan.opened?.proxy?.passwordSet !== true))
      : !Object.keys(plan.keys).some((k) => name === `Key for ${k}`),
  );
}

export function without(plan: Plan, key: SettingKey): Plan {
  const typed = { ...plan.typed };
  for (const field of settingFacts[key].fields) {
    delete typed[field];
  }
  const next = { ...plan, typed, theirs: plan.theirs.filter((k) => k !== key), rev: (plan.rev ?? 0) + 1 };
  if (key === "backupTargets") {
    next.keys = {};
  }
  if (key === "nodeAddresses" || key === "nodes") {
    delete next.count;
  }
  return next;
}

const stripped = (s: ManagementSettings | undefined): ManagementSettings => {
  const out = settings(formOf(s));
  if (out.proxy !== undefined) {
    const { password: _, passwordSet: __, clearPassword: ___, ...proxy } = out.proxy;
    out.proxy = proxy;
  }
  return out;
};

function arrived(plan: Plan, status: SetupStatus, latest: ManagementSettings): Plan {
  const written = plan.sent !== undefined && plan.sentStamp !== status.settingsStamp;
  if (!written || !sameValue(stripped(plan.sent), stripped(latest))) {
    return plan;
  }
  const typed = { ...plan.typed };
  delete typed.proxyPassword;
  delete typed.proxyPasswordAction;
  return { ...plan, typed, keys: {}, retype: [], sent: undefined, opened: plan.opened ?? latest };
}

function mergedLists(typed: Partial<SetupForm>, opened: ManagementSettings, latest: ManagementSettings) {
  const clashed: SettingKey[] = [];
  const next = { ...typed };
  if (next.backupTargets !== undefined) {
    const { merged, clashes } = rebaseList(
      { opened: opened.backupTargets ?? [], typed: next.backupTargets, saved: latest.backupTargets ?? [] },
      (t) => t.name,
    );
    next.backupTargets = merged;
    if (clashes.length > 0) {
      clashed.push("backupTargets");
    }
  }
  if (next.clusterOIDC !== undefined) {
    const { merged, clashes } = rebaseList(
      { opened: opened.clusterOIDC ?? [], typed: next.clusterOIDC, saved: latest.clusterOIDC ?? [] },
      (p) => p.issuerURL,
    );
    next.clusterOIDC = merged;
    if (clashes.length > 0) {
      clashed.push("clusterOIDC");
    }
  }
  return { typed: next, clashed };
}

const lists = new Set<SettingKey>(["backupTargets", "clusterOIDC"]);

export function settle(plan: Plan, status: SetupStatus): { plan: Plan; clashes: SettingKey[] } {
  const latest = status.settings;
  if (latest === undefined || plan.opened === undefined) {
    return { plan, clashes: [] };
  }
  const here = arrived(plan, status, latest);
  if (here === plan && sameValue(plan.opened, latest)) {
    return { plan, clashes: [] };
  }
  const { opened } = plan;
  const was = settings(formOf(opened));
  const mine = settings({ ...formOf(opened), ...here.typed });
  const { clashes } = rebase(was, mine, settings(formOf(latest)));
  const reverted = settingKeys.filter((key) => sameValue(was[key], mine[key]));
  let typed = { ...here.typed };
  for (const key of reverted) {
    for (const field of settingFacts[key].fields) {
      delete typed[field];
    }
  }
  const joined = mergedLists(typed, opened, latest);
  ({ typed } = joined);
  const found = [...settingKeys.filter((key) => clashes.includes(key) && !lists.has(key)), ...joined.clashed];
  const now = settings(formOf(latest));
  const after = settings({ ...formOf(latest), ...typed });
  for (const key of settingKeys.filter((k) => sameValue(now[k], after[k]))) {
    for (const field of settingFacts[key].fields) {
      delete typed[field];
    }
  }
  const open = Object.keys(typed).length > 0 || Object.keys(here.keys).length > 0;
  const theirs = [...new Set([...here.theirs, ...found])].filter((key) => !sameValue(now[key], after[key]));
  return {
    plan: {
      ...here,
      typed,
      theirs,
      opened: open ? latest : undefined,
      count: open ? here.count : undefined,
      retype: open ? here.retype : [],
      rev: (here.rev ?? 0) + 1,
    },
    clashes: found,
  };
}
