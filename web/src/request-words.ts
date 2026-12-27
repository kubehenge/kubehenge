import type { AssistantRequest, Preview, Thing } from "./requests-api";
import { filled } from "./ui";

const headlines: Record<string, (cluster: string) => string> = {
  abandon_deletion: (c) => `Abandon the deletion of ${c}`,
  add_nodes: (c) => `Add nodes to ${c}`,
  back_up_cluster: (c) => `Back up ${c}`,
  change_lossy_settings: (c) => `Change settings of ${c}`,
  change_settings: (c) => `Change settings of ${c}`,
  change_trusted_settings: (c) => `Change trusted settings of ${c}`,
  continue_upgrade: (c) => `Continue the upgrade of ${c}`,
  create_cluster: (c) => `Create cluster ${c}`,
  defragment_etcd: (c) => `Defragment etcd of ${c}`,
  delete_backup: (c) => `Delete a backup of ${c}`,
  delete_cluster: (c) => `Delete cluster ${c}`,
  recover_control_plane: (c) => `Recover the control plane of ${c}`,
  remove_nodes: (c) => `Remove nodes from ${c}`,
  restore_backup: (c) => `Restore a backup of ${c}`,
  restore_etcd: (c) => `Restore etcd of ${c}`,
  silence_alerts: (c) => `Silence alerts of ${c}`,
  take_etcd_snapshot: (c) => `Take an etcd snapshot of ${c}`,
  upgrade_cluster: (c) => `Upgrade ${c}`,
};

const buttons: Record<string, string> = {
  add_nodes: "Add nodes",
  back_up_cluster: "Back up now",
  change_access: "Change access",
  change_lossy_settings: "Change settings",
  change_management_cluster: "Apply change",
  change_settings: "Change settings",
  change_trusted_settings: "Change settings",
  continue_upgrade: "Continue upgrade",
  create_cluster: "Create cluster",
  delete_backup: "Delete backup",
  delete_cluster: "Delete cluster",
  delete_template: "Delete template",
  remove_nodes: "Remove nodes",
  restore_backup: "Restore backup",
  restore_etcd: "Restore etcd",
  upgrade_appliance: "Upgrade appliance",
  upgrade_cluster: "Upgrade cluster",
};

const destructive = new Set([
  "abandon_deletion",
  "change_lossy_settings",
  "delete_backup",
  "delete_cluster",
  "delete_template",
  "forget_machine",
  "recover_control_plane",
  "remove_nodes",
  "restore_backup",
  "restore_etcd",
]);

export const buttonWord = (action: string | undefined): string => buttons[action ?? ""] ?? "Approve";

export const destroys = (action: string | undefined): boolean => destructive.has(action ?? "");

/** clusterWord is a cluster's name, with its namespace only when another cluster has the same name. */
export function clusterWord(ref: string, known: { namespace: string; name: string }[]): string {
  const name = ref.slice(ref.indexOf("/") + 1);
  return known.filter((c) => c.name === name).length > 1 ? ref : name;
}

export function headline(q: AssistantRequest, clusters: string[]): string {
  if (q.action === "change_management_cluster") {
    return "Change the management cluster";
  }
  const names = clusters.join(", ");
  const said = headlines[q.action ?? ""];
  if (names === "") {
    return q.title;
  }
  if (said === undefined) {
    return `${q.title} on ${names}`;
  }
  const to = q.action === "upgrade_cluster" ? targetOf(q.preview) : undefined;
  return filled(to) ? `${said(names)} to ${to}` : said(names);
}

export const targetOf = (preview: Preview): string | undefined =>
  preview.changes?.find((c) => c.name === "version")?.new;

const fields: Record<string, string> = {
  "proxmox.token": "Proxmox VE API token",
  tokenId: "API token ID",
  version: "Kubernetes version",
};

/** fieldWord turns a setting's name in the code, such as backups.schedule, into words. */
export function fieldWord(name: string): string {
  const known = fields[name] ?? fields[name.slice(name.lastIndexOf(".") + 1)];
  if (known !== undefined) {
    return known;
  }
  const pool = /^pools[.[](?<pool>[^.\]]+)\]?\.(?:.*\.)?(?<field>[^.]+)$/u.exec(name)?.groups;
  if (pool !== undefined) {
    return `Pool ${pool["pool"] ?? ""} ${fieldWord(pool["field"] ?? "").toLowerCase()}`;
  }
  const words = name
    .replace(/(?:Mi|Gi)B$/u, "")
    .replaceAll(/[._]/gu, " ")
    .replaceAll(/(?<=[a-z])[A-Z]/gu, (c) => ` ${c.toLowerCase()}`);
  return words.charAt(0).toUpperCase() + words.slice(1);
}

const perGiB = 1024;

/** valueWord gives a size its unit, which the setting's name in the code carries. */
export function valueWord(name: string, value: string): string {
  const unit = /(?:Mi|Gi)B$/u.exec(name)?.[0];
  if (unit === undefined || !/^\d+$/u.test(value)) {
    return value;
  }
  const size = Number(value);
  return unit === "MiB" && size % perGiB === 0 ? `${size / perGiB} GiB` : `${value} ${unit}`;
}

/** refsWord says cluster legacy where the server's text says clusters/legacy. */
export function refsWord(text: string): string {
  const said = text.replaceAll(/\bclusters\/(?=[a-z0-9])/gu, "cluster ");
  return said.charAt(0).toUpperCase() + said.slice(1);
}

export interface SecretWords {
  label: string;
  hint?: string;
  plain?: boolean;
}

const storage = "From your object storage";

const secrets: Record<string, SecretWords> = {
  "alerts-email.password": { label: "Mail password" },
  "alerts-slack.url": { label: "Slack webhook URL", hint: "From Slack's incoming webhooks" },
  "alerts-teams.url": { label: "Teams webhook URL", hint: "From the Teams channel's workflow" },
  "alerts-webhook.token": { label: "Webhook bearer token" },
  "alerts-webhook.url": { label: "Webhook URL" },
  "backup.accessKeyID": { label: "Access key ID", hint: storage, plain: true },
  "backup.secretAccessKey": { label: "Secret access key", hint: storage },
  "bgp.password": { label: "BGP password", hint: "Set on your router" },
  "dns01.token": { label: "DNS provider secret", hint: "From your DNS provider" },
  "external-alertmanager.secret": { label: "Alertmanager password" },
  "gitops.password": { label: "Git password", hint: "A password or token from your Git server" },
  "gitops.username": { label: "Git user name", plain: true },
  "oidc-client.clientSecret": { label: "OIDC client secret", hint: "From your sign-in provider" },
  "proxmox.token": { label: "API token secret", hint: "Proxmox VE shows it once, on creation" },
  "remote-write.secret": { label: "Remote write password" },
};

export const secretWords = (name: string): SecretWords => secrets[name] ?? { label: fieldWord(name) };

const kindWord = (kind: string): string => kind.replace(/^[A-Z](?=[a-z])/u, (c) => c.toLowerCase());

export interface Group {
  key: string;
  title: string;
  names: string[];
}

/** grouped says one thing by its name, and several of a kind by their number and then their names. */
export function grouped(things: Thing[], clusters: { namespace: string; name: string }[]): Group[] {
  const kinds = new Map<string, string[]>();
  for (const { kind, name } of things) {
    let shown = name;
    if (kind === "Cluster") {
      shown = clusterWord(name, clusters);
    } else if (kind === "Setting") {
      shown = fieldWord(name);
    }
    kinds.set(kind, [...(kinds.get(kind) ?? []), shown]);
  }
  return [...kinds].map(([kind, names]) =>
    names.length === 1
      ? { key: kind, title: `${kind} ${names[0] ?? ""}`, names: [] }
      : { key: kind, title: `${names.length} ${kindWord(kind)}s`, names },
  );
}
