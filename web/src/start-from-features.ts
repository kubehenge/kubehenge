import { alertingOf } from "./Alerting";
import { backupFieldsOf, backupsOf } from "./Backups";
import { certificatesOf } from "./Certificates";
import { upgradePolicy, refreshesNodes, defaultMinutes, defaultStart } from "./ClusterUpgrades";
import type { Form } from "./create-form";
import { egressOf } from "./EgressProxy";
import { etcdQuotaOf } from "./EtcdSize";
import { etcdFieldsOf, etcdSnapshotsOf } from "./EtcdSnapshots";
import { gitOpsOf } from "./GitOps";
import { logsOf } from "./Logs";
import { labelsLines, labelsOf } from "./namespace-labels";
import { mirrorsOf, releaseMirrorOf, trustedOf } from "./NodeSite";
import { oidcProviders } from "./OIDCProviders";
import { podSecurityOf } from "./PodSecurity";
import type { Cluster } from "./types";
import { flag, record, text, texts } from "./values";
import { vmIDRangeOf } from "./VmidRange";

/** Features are the add-ons, security and etcd settings a new cluster takes from another. */
export type Features = Pick<
  Form,
  | "cni"
  | "headlamp"
  | "headlampView"
  | "monitoring"
  | "alerting"
  | "logs"
  | "podSecurity"
  | "cis"
  | "etcdQuotaGiB"
  | "istio"
  | "rancherRegister"
  | "oidc"
  | "etcdSnapshots"
  | "etcdFields"
  | "namespaceLabels"
>;

/** featuresOf reads the features of a cluster's variables v, with base for what v leaves unset. */
export function featuresOf(v: Cluster["variables"], base: Features, inEffect: string): Features {
  const headlamp = record(v["headlamp"]);
  // A cluster that never had etcd snapshots set leaves a new one at the default.
  const etcd = v["etcdSnapshots"] === undefined ? undefined : etcdSnapshotsOf(v["etcdSnapshots"]);
  return {
    cni: text(v["cni"]) ?? "",
    headlamp: flag(headlamp["enabled"]) === true,
    headlampView: text(headlamp["access"]) === "view",
    monitoring: flag(record(v["monitoring"])["enabled"]) === true,
    alerting: alertingOf(v["monitoring"]),
    logs: logsOf(v["logs"]),
    podSecurity: podSecurityOf(v["podSecurity"]),
    cis: flag(v["cis"]) === true,
    etcdQuotaGiB: etcdQuotaOf(v["etcd"]),
    istio: flag(record(v["istio"])["enabled"]) === true,
    rancherRegister: flag(record(v["rancher"])["register"]) !== false,
    oidc: oidcProviders(v["oidc"]),
    etcdSnapshots: etcd?.enabled ?? base.etcdSnapshots,
    etcdFields: etcd === undefined ? base.etcdFields : etcdFieldsOf(etcd, base.etcdFields.timeZone, inEffect),
    namespaceLabels: labelsLines(labelsOf(v["namespaceLabels"])),
  };
}

/** Settings are what a new cluster takes from another beside its features. */
export type Settings = Pick<
  Form,
  | "egress"
  | "registryMirrors"
  | "trustedCAs"
  | "releaseMirror"
  | "releaseMirrorCA"
  | "certificates"
  | "gitops"
  | "volumeSnapshots"
  | "vmIDRange"
  | "backups"
  | "backupFields"
  | "upgradeMode"
  | "nodeImages"
  | "upgradeWindow"
>;

// Only what the policy states and a new cluster's own window would not say.
function windowOf(w: Form["upgradeWindow"], zone: string, inEffect: string): Form["upgradeWindow"] {
  const fresh: Record<string, unknown> = { start: defaultStart, durationMinutes: defaultMinutes, timeZone: zone };
  const stated = Object.entries({ ...w, timeZone: w?.timeZone ?? inEffect });
  return Object.fromEntries(stated.filter(([k, v]) => v !== undefined && v !== fresh[k]));
}

/**
 * settingsOf reads the settings of a cluster's variables v, with base for what v leaves unset. A
 * schedule of v that names no zone runs in inEffect.
 */
export function settingsOf(
  v: Cluster["variables"],
  base: Settings & Pick<Form, "siteZone">,
  inEffect: string,
): Settings {
  const release = releaseMirrorOf(v["releaseMirror"]);
  const backups = v["backups"] === undefined ? undefined : backupsOf(v["backups"]);
  const upgrades = v["upgrades"] === undefined ? undefined : upgradePolicy(v["upgrades"]);
  return {
    egress: egressOf(v["egressProxy"]),
    registryMirrors: mirrorsOf(v["registryMirrors"]),
    trustedCAs: trustedOf(v["trustedCAs"]),
    releaseMirror: release.url,
    releaseMirrorCA: release.caBundle,
    certificates: certificatesOf(v["certificates"]),
    gitops: { ...gitOpsOf(v["gitops"]), hostname: "" },
    volumeSnapshots: flag(record(v["csi"])["volumeSnapshots"]) === true,
    vmIDRange: vmIDRangeOf(v["vmIDRange"]),
    backups: backups?.enabled ?? base.backups,
    backupFields:
      backups === undefined ? base.backupFields : { ...backupFieldsOf(backups, base.siteZone, inEffect), readFrom: [] },
    upgradeMode: upgrades === undefined ? base.upgradeMode : (upgrades.mode ?? "off"),
    nodeImages: upgrades === undefined ? base.nodeImages : refreshesNodes(upgrades),
    upgradeWindow: upgrades === undefined ? base.upgradeWindow : windowOf(upgrades.window, base.siteZone, inEffect),
  };
}

/** notCopied names what c has that a cluster started from it does not get. */
export function notCopied(c: Cluster): string[] {
  const v = c.variables;
  const hostname = (name: string): boolean => text(record(v[name])["hostname"]) !== undefined;
  const on = (name: string): boolean => flag(record(v[name])["enabled"]) === true;
  const lb = record(v["loadBalancer"]);
  const secrets =
    on("backups") ||
    on("etcdSnapshots") ||
    on("certificates") ||
    record(v["monitoring"])["alerting"] !== undefined ||
    ![undefined, "none"].includes(text(record(v["gitops"])["auth"])) ||
    lb["bgp"] !== undefined;
  const rows: [boolean, string][] = [
    [true, "node and load-balancer addresses"],
    [(c.pods ?? []).length + (c.services ?? []).length > 0, "pod and service ranges"],
    [hostname("headlamp"), "Headlamp host name"],
    [hostname("monitoring"), "Grafana host name"],
    [hostname("gitops"), "GitOps host name"],
    [hostname("rancher"), "Rancher install"],
    [on("clusterMesh"), "Cluster Mesh"],
    [text(v["nodeNamePrefix"]) !== undefined, "node name prefix"],
    [flag(record(v["csi"])["datastoreAllocate"]) === true, "Datastore.Allocate"],
    [(texts(record(v["backups"])["readFrom"]) ?? []).length > 0, "backup sources"],
    [c.workerPools.length > 1, "extra worker pools"],
    [secrets, "access keys and passwords"],
  ];
  return rows.flatMap(([has, name]) => (has ? [name] : []));
}
