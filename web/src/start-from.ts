import {
  firewallOf,
  networkFieldsOf,
  newForm,
  nodeCustomisationOf,
  storageClassesVariable,
  withClass,
  withSiteZone,
  type Form,
  type Machine,
  type StorageClassRow,
} from "./create-form";
import { graceOf, graceVariable } from "./HostOutage";
import { loadBalancerOf } from "./LoadBalancer";
import { nodeOSKey } from "./node-os";
import { nodesOf } from "./node-settings";
import { entryOf } from "./NodeTimeouts";
import { placeOf } from "./Placement";
import { featuresOf, settingsOf } from "./start-from-features";
import type { Cluster, ClusterClass, Versions } from "./types";
import { flag, quantity, record, text, texts } from "./values";

/** clusterKey names a cluster across namespaces. */
export const clusterKey = (c: Pick<Cluster, "namespace" | "name">): string => `${c.namespace}/${c.name}`;

// numbersOf are the numbers a version is made of, in order: v1.37.1+rke2r1 is 1, 37, 1, 2, 1.
const numbersOf = (v: string): number[] => (v.match(/\d+/gu) ?? []).map(Number);

// compareVersions orders two versions by their numbers.
function compareVersions(a: string, b: string): number {
  const x = numbersOf(a);
  const y = numbersOf(b);
  for (let i = 0; i < Math.max(x.length, y.length); i++) {
    const d = (x[i] ?? 0) - (y[i] ?? 0);
    if (d !== 0) {
      return d;
    }
  }
  return 0;
}

/**
 * withOfferedVersion lets a copied version the wizard no longer offers give way to the nearest
 * newer one offered, or else the stable one, with a note saying so. It leaves a form that copies
 * nothing, or offers no list, as it is.
 */
export function withOfferedVersion(f: Form, offered: Versions | undefined): Form {
  const stable = offered?.stable ?? offered?.versions[0];
  if (f.from === "" || stable === undefined || f.version === "" || offered?.versions.includes(f.version) === true) {
    return f;
  }
  const name = f.from.split("/").at(-1) ?? f.from;
  const newer = offered?.versions.filter((v) => compareVersions(v, f.version) > 0).toSorted(compareVersions)[0];
  const use = newer ?? stable;
  return { ...f, version: use, versionNote: `${name}'s ${f.version} is not offered. Using ${use}` };
}

/** startable are the clusters a new one may start from, the newest first. */
export const startable = (clusters: Cluster[]): Cluster[] =>
  clusters.filter((c) => !c.deleting).toSorted((a, b) => b.created.localeCompare(a.created));

/**
 * startKeys are what a new cluster takes from the one it starts from. The rest each cluster has to
 * itself: its name, addresses, ranges, host names, credentials and Cluster Mesh peers, and the CSI
 * plugin's Datastore.Allocate, which no two clusters hold on one storage.
 */
export const startKeys: ReadonlySet<keyof Form> = new Set<keyof Form>([
  "className",
  "version",
  "nodeOS",
  "controlPlaneReplicas",
  "workerReplicas",
  "workerAutoscale",
  "workerMax",
  "controlPlaneTimeouts",
  "workerTimeouts",
  "bridge",
  "vlan",
  "mtu",
  "queues",
  "securityGroups",
  "firewall",
  "firewallServing",
  "firewallPorts",
  "families",
  "prefix",
  "gateway",
  // The IPv6 gateway is left out: one the other cluster has is taken all the same, and where it
  // has none the bridge's fills it.
  "prefix6",
  "dnsServers",
  "searchDomains",
  "ntpServers",
  "loadBalancer",
  "loadBalancerMode",
  "loadBalancerAsn",
  "loadBalancerPeers",
  "loadBalancerRouterID",
  "loadBalancerAuthenticated",
  "storage",
  "storageClasses",
  "place",
  "hostOutageGrace",
  "proxmoxHA",
  "haGroups",
  "controlPlaneMachine",
  "workerMachine",
  "workerNodes",
  "nodeCustomisation",
  "cni",
  "headlamp",
  "headlampView",
  "monitoring",
  "alerting",
  "logs",
  "podSecurity",
  "cis",
  "etcdQuotaGiB",
  "istio",
  "rancherRegister",
  "oidc",
  "etcdSnapshots",
  "etcdFields",
  "namespaceLabels",
  "egress",
  "registryMirrors",
  "trustedCAs",
  "releaseMirror",
  "releaseMirrorCA",
  "certificates",
  "gitops",
  "volumeSnapshots",
  "vmIDRange",
  "backups",
  "backupFields",
  "upgradeMode",
  "nodeImages",
  "upgradeWindow",
]);

function storageClassesOf(v: unknown): StorageClassRow[] {
  return Array.isArray(v)
    ? v.map((row) => ({ name: text(record(row)["name"]) ?? "", storage: text(record(row)["storage"]) ?? "" }))
    : [];
}

function machineOf(v: unknown, fallback: Machine): Machine {
  const r = record(v);
  return {
    cores: quantity(r["cores"]) ?? fallback.cores,
    memoryMiB: quantity(r["memoryMiB"]) ?? fallback.memoryMiB,
    diskGiB: quantity(r["diskGiB"]) ?? fallback.diskGiB,
  };
}

/**
 * fromCluster is a new cluster's form set up as c is, keeping the name and namespace already
 * entered, and the version while the distribution stays: its versions are not offered again.
 * inEffect is the zone a schedule of c naming none runs in.
 */
export function fromCluster(
  c: Cluster,
  given: Pick<Form, "name" | "namespace" | "className" | "version"> &
    Partial<Pick<Form, "newNamespace" | "typedNamespace" | "siteZone">> & { cls?: ClusterClass | undefined },
  inEffect = "UTC",
): Form {
  const fresh = newForm();
  const entered = { newNamespace: false, typedNamespace: "", siteZone: fresh.siteZone, ...given };
  const v = c.variables;
  const { podSecurity } = withClass(fresh, given.cls, () => false);
  const base = { ...withSiteZone(fresh, entered.siteZone), podSecurity };
  const lb = loadBalancerOf(v["loadBalancer"]);
  // A cluster that never set the firewall variable has the class's default, which is on.
  const fw = v["firewall"] === undefined ? undefined : firewallOf(v["firewall"]);
  const autoscaling = c.workerPools.find((p) => p.autoscaling !== undefined)?.autoscaling;
  return {
    ...base,
    from: clusterKey(c),
    name: entered.name,
    namespace: entered.namespace,
    newNamespace: entered.newNamespace,
    typedNamespace: entered.typedNamespace,
    className: c.class,
    version: c.version,
    nodeOS: c.nodeOS === undefined ? "" : nodeOSKey(c.nodeOS),
    controlPlaneReplicas: c.controlPlane.desired,
    workerReplicas: autoscaling?.min ?? c.workers.desired,
    workerAutoscale: autoscaling !== undefined,
    workerMax: autoscaling?.max ?? base.workerMax,
    controlPlaneTimeouts: entryOf(c.controlPlaneTimeouts ?? {}),
    workerTimeouts: entryOf(c.workerPools[0]?.timeouts ?? {}),
    ...networkFieldsOf(v["network"], base),
    securityGroups: (texts(v["securityGroups"]) ?? []).join(", "),
    firewall: fw?.on ?? base.firewall,
    firewallServing: fw?.serving ?? base.firewallServing,
    firewallPorts: fw?.ports ?? base.firewallPorts,
    loadBalancer: lb.implementation,
    loadBalancerMode: lb.mode,
    loadBalancerAsn: lb.asn,
    loadBalancerPeers: lb.peers,
    loadBalancerRouterID: lb.routerID,
    loadBalancerAuthenticated: lb.authenticated,
    loadBalancerPicked: true,
    storage: text(v["storage"]) ?? "",
    storageClasses: storageClassesOf(v[storageClassesVariable]),
    place: placeOf(texts(v["allowedNodes"])),
    hostOutageGrace: graceOf(v[graceVariable]),
    proxmoxHA: flag(v["proxmoxHA"]) !== false,
    haGroups: flag(record(v["ccm"])["haGroups"]) !== false,
    controlPlaneMachine: machineOf(v["controlPlaneMachine"], base.controlPlaneMachine),
    workerMachine: machineOf(v["workerMachine"], base.workerMachine),
    workerNodes: nodesOf(v["workerNodes"]),
    nodeCustomisation: nodeCustomisationOf(v["nodeCustomisation"]),
    ...featuresOf(v, base, inEffect),
    ...settingsOf(v, base, inEffect),
  };
}
