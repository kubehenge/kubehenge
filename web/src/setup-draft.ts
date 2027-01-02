import { useEffect, useEffectEvent, type Dispatch, type SetStateAction, useRef, useState, type RefObject } from "react";

import { api, bridgesOf, dnsOf, timeZoneOf } from "./api";
import { useFreeAddresses } from "./CreateSteps";
import {
  bridgeLabel,
  bridgeRef,
  familiesOf,
  familyOf,
  formatAddress,
  gatewayNetwork,
  list,
  networkOf,
  parseAddress,
  parseCidr,
  sameNetwork,
  type Family,
  type FamilyChoice,
} from "./network";
import { proxyPasswordName, retype, retyped, typedInto, type Plan } from "./plan";
import type { FieldsProps } from "./setup-fields-common";
import {
  unique,
  highAvailability,
  largestCluster,
  nodeCounts,
  type SetupForm,
  settings,
  formOf,
  type SetupField,
  allSetupSteps,
  type SetupStep,
  stepFields,
  stepOf,
  setupFieldProblems,
  type SetupProblems,
  useTimeZoneProblem,
  siteCAFault,
  nodeRows,
} from "./setup-form";
import type {
  Bridge,
  FreeAddresses,
  ManagementSettings,
  NodeDNS,
  PveNode,
  SetupFindings,
  SetupStatus,
  Storage,
} from "./types";
import { errorMessage, filled, timeZones } from "./ui";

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

function choiceNote(nodes: string[], shared: boolean, allNodes: number): string {
  if (nodes.length === 0) {
    return "not found";
  }
  if (shared) {
    return "shared";
  }
  return allNodes > 1 ? `on ${nodes.join(", ")}` : "";
}

const keepOffered = (value: string, choices: string[], ready: boolean): string =>
  !ready || choices.includes(value) ? value : "";

export interface Offered {
  name: string;
  label?: string;
  note: string;
}

const offeredRefreshStorage = (f: SetupForm): string =>
  f.workloadDatastores.includes(f.refreshStorage) ? f.refreshStorage : "";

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

const siteCAFaultsOf = (findings: SetupFindings | undefined): string | undefined => {
  const faults =
    findings?.errors.filter((e) => e.startsWith(siteCAFault)).map((e) => e.slice(siteCAFault.length)) ?? [];
  return faults.length > 0 ? faults.join("\n") : undefined;
};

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

export interface SetupDraft {
  status: SetupStatus;
  manage: boolean;
  fixed: ManagementSettings | undefined;
  typed: SetupForm;
  form: SetupForm;
  effective: SetupForm;
  set: FieldsProps["set"];
  shown: FieldsProps["shown"];
  byField: Partial<Record<SetupField, string>>;
  attempted: ReadonlySet<SetupStep>;
  attempt: (steps: readonly SetupStep[]) => void;
  setupSteps: readonly SetupStep[];
  problemsIn: (s: SetupStep) => boolean;
  complete: boolean;
  findings: SetupFindings | undefined;
  nodes: PveNode[];
  nodeCount: number;
  setNodeCount: (n: number) => void;
  offers: Offers;
  nodeNetworks: Record<Family, string | undefined>;
  dnsOutside: string[];
  clusterStorages: Offered[];
  clusterBridges: Offered[];
  missing: { images: string | undefined; isos: string | undefined };
  sameHost: boolean;
  error: string | undefined;
  setError: (error: string | undefined) => void;
  stamp: RefObject<string | undefined>;
  forgetPassphrase: () => void;
}

export interface Held {
  plan: Plan;
  editing: boolean;
  write: (change: (plan: Plan) => Plan) => void;
}

const startTouched = (typed: Partial<SetupForm>): ReadonlySet<string> => {
  const keys = Object.keys(typed);
  return new Set(keys.some((k) => k.startsWith("workload")) ? [...keys, "workload"] : keys);
};

function useForm(
  status: SetupStatus,
  held: Held | undefined,
): [SetupForm, Dispatch<SetStateAction<SetupForm>>, SetupForm] {
  const [own, setOwn] = useState<SetupForm>(() => formOf(status.settings, status.etcdRestoreLeftOff));
  if (held === undefined) {
    return [own, setOwn, own];
  }
  const saved = { form: formOf(status.settings, status.etcdRestoreLeftOff), settings: status.settings };
  const type: Dispatch<SetStateAction<SetupForm>> = (update) =>
    held.write((p) => typedInto(p, saved, typeof update === "function" ? update : () => update));
  return [{ ...saved.form, ...held.plan.typed }, type, saved.form];
}

function asPlanned(effective: SetupForm, form: SetupForm, typed: Partial<SetupForm>): SetupForm {
  return {
    ...form,
    nodeAddresses: typed.nodeAddresses === undefined ? form.nodeAddresses : effective.nodeAddresses,
    nodeAddresses6: typed.nodeAddresses6 === undefined ? form.nodeAddresses6 : effective.nodeAddresses6,
  };
}

export function useSetupDraft(status: SetupStatus, manage: boolean, held?: Held): SetupDraft {
  const [nodes, setNodes] = useState<PveNode[]>([]);
  const [storages, setStorages] = useState<Storage[]>();
  const [bridgesByNode, setBridgesByNode] = useState<Record<string, Bridge[]>>({});
  const [dnsByNode, setDNSByNode] = useState<Record<string, NodeDNS>>({});
  const [zoneByNode, setZoneByNode] = useState<Record<string, string>>({});
  const [chosenCount, setChosenCount] = useState<number | undefined>(() => savedNodeCount(status.settings));
  const [error, setError] = useState<string>();
  const [form, setForm] = useForm(status, held);
  const stamp = useRef(status.settingsStamp);
  const stepped = !manage;
  const [touched, setTouched] = useState<ReadonlySet<string>>(() => startTouched(held?.plan.typed ?? {}));
  const [attempted, setAttempted] = useState<ReadonlySet<SetupStep>>(new Set());
  const touch = (k: string): void => setTouched((t) => (t.has(k) ? t : new Set([...t, k])));
  const set = <K extends keyof SetupForm>(k: K, v: SetupForm[K]): void => {
    setForm((f) => ({ ...f, [k]: v }));
    touch(k);
    if (k === "workloadDatastores" || k === "workloadBridges") {
      touch("workload");
    }
  };
  useSuggestedVMIDRange(stepped, setForm);
  const fixed = manage && status.ready ? status.settings : undefined;
  const kept = fixed !== undefined;
  const fill = useEffectEvent((update: (f: SetupForm) => SetupForm) => setForm(update));
  useEffect(() => {
    async function loadNodes(): Promise<void> {
      try {
        const n = await api.nodes();
        setNodes(n);
        const chosen = n.filter((x) => x.online).map((x) => x.node);
        const preselected = (chosen.length > 0 ? chosen : n.slice(0, 1).map((x) => x.node)).slice(0, failoverNodes);
        fill((f) => (f.nodes.length > 0 ? f : { ...f, nodes: preselected }));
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
        fill(startFamilies(read, kept));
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
  const want = nodeCountOf(held?.plan.count ?? chosenCount, form.nodes.length);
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
  const defaulted = withDefaults(completed, touched, found);
  const { offers, nodeNetworks, dnsOutside: outsideDNS, gone } = defaulted;
  const effective = held ? asPlanned(defaulted.effective, form, held.plan.typed) : defaulted.effective;
  const asks = status.passphrase === true;
  const setupSteps: readonly SetupStep[] = allSetupSteps.filter(
    (s) => (asks || s !== "Passphrase") && (stepped || s !== "Review"),
  );
  const zoneProblem = useTimeZoneProblem(effective.timeZone);
  const refreshZone = refreshZoneProblem(effective, zoneOf(zoneByNode, form.nodes), status);
  const lost = held === undefined ? [] : retyped(held.plan);
  const byField = {
    ...setupFieldProblems(effective, asks && held === undefined, fixed),
    ...(lost.includes(proxyPasswordName) ? { proxyPassword: retype } : {}),
    ...gone,
    ...(zoneProblem === undefined ? {} : { timeZone: zoneProblem }),
    ...refreshZone,
  };
  const problemsIn = (s: SetupStep): boolean => stepFields[s].some((k) => byField[k] !== undefined);
  const complete = setupSteps.every((s) => !problemsIn(s));
  const checks = held === undefined || held.editing || Object.keys(held.plan.typed).length > 0;
  const findings = usePreflight(complete && checks, effective);
  const setNodeCount = (n: number): void => {
    if (held === undefined) {
      setChosenCount(n);
      return;
    }
    held.write((p) => ({ ...p, count: n }));
    setForm((f) => ({
      ...f,
      nodeAddresses: resize(f.nodeAddresses, n),
      nodeAddresses6: resize(f.nodeAddresses6, n),
    }));
  };
  const siteFaults = siteCAFaultsOf(findings);
  const shown = (k: SetupField): string | undefined =>
    (attempted.has(stepOf(k)) || touched.has(k) || byField[k] === retype ? byField[k] : undefined) ??
    (k === "siteCA" ? siteFaults : undefined);
  const missing = {
    images: missingContent(storages, form.nodes, { content: "import", offered: offers.images }),
    isos: missingContent(storages, form.nodes, { content: "iso", offered: offers.isos }),
  };
  const { clusterStorages, clusterBridges } = clusterChoices(form, found, nodes);

  return {
    status,
    manage,
    fixed,
    typed: form,
    form: completed,
    effective,
    set,
    shown,
    byField,
    attempted,
    attempt: (steps) => setAttempted((a) => new Set([...a, ...steps])),
    setupSteps,
    problemsIn,
    complete,
    findings,
    nodes,
    nodeCount: want,
    setNodeCount,
    offers,
    nodeNetworks,
    dnsOutside: outsideDNS,
    clusterStorages,
    clusterBridges,
    missing,
    sameHost: sharesHost(storages, nodes, form.vmDatastore),
    error,
    setError,
    stamp,
    forgetPassphrase: () => setForm((f) => ({ ...f, passphrase: "" })),
  };
}
