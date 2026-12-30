import { hasKeptPlan } from "./staging-context";
import type { Attention, Block, Cluster } from "./types";
import { filled } from "./ui";
import { flag, record, text } from "./values";

export function issuesFromCA(c: Cluster): boolean {
  const v = record(c.variables["certificates"]);
  return flag(v["enabled"]) === true && text(v["issuer"]) === "ca";
}

export type Intent =
  | "scale"
  | "upgrade"
  | "kubeconfig"
  | "talosconfig"
  | "delete"
  | "pause"
  | "resume"
  | "bundle"
  | "ca"
  | "addPool"
  | "backUp"
  | "etcdSnapshot"
  | "restore"
  | "review"
  | EditIntent;

export const editIntents = [
  ["nodeOS", "Node OS"],
  ["placement", "Placement"],
  ["hostOutage", "Wait for node"],
  ["vmIDRange", "VM ID range"],
  ["headlamp", "Headlamp"],
  ["monitoring", "Monitoring"],
  ["logs", "Logs"],
  ["podSecurity", "Pod security"],
  ["cis", "CIS hardening"],
  ["clusterMesh", "Cluster Mesh"],
  ["loadBalancer", "Load balancer"],
  ["rancher", "Rancher"],
  ["gitops", "GitOps"],
  ["egressProxy", "Egress proxy"],
  ["registryMirrors", "Registry mirrors"],
  ["trustedCAs", "Trusted CAs"],
  ["releaseMirror", "Release mirror"],
  ["firewall", "Firewall"],
  ["upgrades", "Automatic upgrades"],
  ["certificates", "Certificates"],
  ["namespaceLabels", "Namespace labels"],
  ["talos", "Talos release"],
  ["etcd", "etcd size"],
  ["nodeCustomisation", "Node customisation"],
  ["oidc", "Identity providers"],
  ["backups", "Backups"],
  ["etcdSnapshots", "etcd snapshots"],
  ["autoscaler", "Autoscaler"],
] as const;

export type EditIntent = (typeof editIntents)[number][0];

export const isEdit = (intent: Intent): intent is EditIntent => editIntents.some(([i]) => i === intent);

export interface ClusterAction {
  intent: Intent;
  label: string;
  blocked?: Block | undefined;
}

export const backsUp = (c: Cluster): boolean => flag(record(c.variables["backups"])["enabled"]) === true;

export function clusterActions(c: Cluster): ClusterAction[] {
  const can = c.allowed.change && !c.deleting;
  const actions: ClusterAction[] = [];
  if (can) {
    actions.push(
      { intent: "scale", label: "Scale" },
      { intent: "upgrade", label: "Upgrade" },
      c.paused === true ? { intent: "resume", label: "Resume" } : { intent: "pause", label: "Pause" },
      { intent: "addPool", label: "Add pool" },
    );
    if (backsUp(c)) {
      actions.push({ intent: "backUp", label: "Back up now" }, { intent: "restore", label: "Restore from backup" });
    }
    if (flag(record(c.variables["etcdSnapshots"])["enabled"]) === true) {
      actions.push({ intent: "etcdSnapshot", label: "Take etcd snapshot" });
    }
    if (hasKeptPlan(c)) {
      actions.push({ intent: "review", label: "Review plan" });
    }
  }
  if (c.allowed.kubeconfig && c.available) {
    actions.push({ intent: "kubeconfig", label: "Download kubeconfig" });
  }
  if (c.allowed.kubeconfig && c.distribution === "talos") {
    actions.push({ intent: "talosconfig", label: "Download talosconfig" });
  }
  if (c.allowed.kubeconfig) {
    actions.push({ intent: "bundle", label: "Download support bundle" });
  }
  if (c.allowed.kubeconfig && issuesFromCA(c)) {
    actions.push({ intent: "ca", label: "Download CA certificate" });
  }
  if (can) {
    actions.push({ intent: "delete", label: "Delete" });
    for (const [intent, label] of editIntents) {
      if (intent !== "talos" || c.distribution === "talos") {
        actions.push({ intent, label: `Edit ${label}` });
      }
    }
  }
  return actions.map((a) => ({ intent: a.intent, label: a.label, blocked: c.blocked?.[a.intent] }));
}

export const views = [
  { path: "", label: "Summary" },
  { path: "health", label: "Health" },
  { path: "machines", label: "Machines" },
  { path: "backups", label: "Backups" },
  { path: "options", label: "Options" },
  { path: "activity", label: "Activity" },
] as const;

export type View = (typeof views)[number]["path"];

export const clusterPath = (namespace: string, name: string, view: View = ""): string =>
  `/clusters/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}${view ? `/${view}` : ""}`;

export function attentionFix(
  c: { namespace: string; name: string },
  a: Attention,
): { view: View; to: string } | undefined {
  if (filled(a.machine)) {
    return {
      view: "machines",
      to: `${clusterPath(c.namespace, c.name, "machines")}?machine=${encodeURIComponent(a.machine)}`,
    };
  }
  return a.section === "backups" ? { view: "backups", to: clusterPath(c.namespace, c.name, "backups") } : undefined;
}

export const intentPath = (c: Cluster, intent: Intent): string => `${clusterPath(c.namespace, c.name)}?do=${intent}`;

export const clonePath = (c: Pick<Cluster, "namespace" | "name">): string =>
  `/clusters/new?from=${encodeURIComponent(`${c.namespace}/${c.name}`)}`;

export const docsHome = "https://kubehenge.dev/docs";

export function headlampURL(port: number, cluster?: string): string {
  const host = location.hostname.includes(":") ? `[${location.hostname}]` : location.hostname;
  return `https://${host}:${port}/${filled(cluster) ? `kubehenge/open/${encodeURIComponent(cluster)}` : ""}`;
}
