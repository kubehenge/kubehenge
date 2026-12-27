import { toDecide, type AssistantRequest, type RequestState, type Thing } from "./requests-api";
import type { ClusterRef } from "./types";
import { age, filled } from "./ui";

/** clusterWord is a cluster's name, with its namespace only when another cluster has the same name. */
export function clusterWord(ref: string, known: { namespace: string; name: string }[]): string {
  const name = ref.slice(ref.indexOf("/") + 1);
  return known.filter((c) => c.name === name).length > 1 ? ref : name;
}

// Each action's button and title. A title's {marks} are filled from the request, and an action or
// a mark that is not here reads as the action's own title with "Approve".
const actions: Record<string, [string, string?]> = {
  abandon_deletion: ["Abandon deletion", "Abandon the deletion of {cluster}"],
  add_appliance_backup: ["Back up appliance"],
  add_nodes: ["Add nodes", "Add nodes to {cluster}"],
  back_up_cluster: ["Back up now", "Back up {cluster}"],
  build_template: ["Build template"],
  change_access: ["Change access"],
  change_lossy_settings: ["Change settings", "Change settings of {cluster}"],
  change_management_cluster: ["Apply change", "Change the management cluster"],
  change_settings: ["Change settings", "Change settings of {cluster}"],
  change_trusted_settings: ["Change settings", "Change trusted settings of {cluster}"],
  continue_upgrade: ["Continue upgrade", "Continue the upgrade of {cluster}"],
  cordon_machine: ["Cordon machine", "Cordon {Machine}"],
  create_cluster: ["Create cluster", "Create cluster {cluster}"],
  defragment_etcd: ["Defragment etcd", "Defragment etcd of {cluster}"],
  delete_backup: ["Delete backup", "Delete backup {Backup}"],
  delete_cluster: ["Delete cluster", "Delete cluster {cluster}"],
  delete_template: ["Delete template"],
  forget_machine: ["Forget machine", "Forget {Machine}"],
  reboot_machine: ["Reboot machine", "Reboot {Machine}"],
  recover_control_plane: ["Start recovery", "Recover the control plane of {cluster}"],
  remove_nodes: ["Remove nodes", "Remove nodes from {cluster}"],
  replace_machine: ["Replace machine", "Replace {Machine}"],
  restore_backup: ["Restore backup", "Restore a backup of {cluster}"],
  restore_etcd: ["Restore etcd", "Restore etcd of {cluster}"],
  roll_out_template: ["Roll out template"],
  rotate_deploy_key: ["Rotate key"],
  set_appliance_upgrades: ["Save schedule"],
  silence_alerts: ["Silence alerts", "Silence alerts of {cluster}"],
  snapshot_management_cluster: ["Take snapshot"],
  take_etcd_snapshot: ["Take snapshot", "Take an etcd snapshot of {cluster}"],
  test_notifications: ["Send test"],
  upgrade_appliance: ["Upgrade appliance"],
  upgrade_cluster: ["Upgrade cluster", "Upgrade {cluster} to {version}"],
};

const changed = (q: AssistantRequest, name: string): string | undefined =>
  q.preview.changes?.find((c) => c.name === name)?.new;

function wordsOf(q: AssistantRequest): [string, string?] {
  if (q.action === "cordon_machine" && changed(q, "cordoned") === "false") {
    return ["Uncordon machine", "Uncordon {Machine}"];
  }
  const only = q.preview.changes?.length === 1 ? q.preview.changes[0]?.name : undefined;
  if (q.action === "change_management_cluster" && only === "proxmox.token") {
    return ["Change token", "Change the Proxmox VE API token"];
  }
  return actions[q.action ?? ""] ?? ["Approve"];
}

export const buttonWord = (q: AssistantRequest): string => wordsOf(q)[0];

export function headline(q: AssistantRequest, clusters: ClusterRef[]): string {
  const names = (q.clusters ?? []).map((ref) => clusterWord(ref, clusters)).join(", ");
  const things = [...(q.preview.lost ?? []), ...(q.preview.touched ?? [])];
  const marks: Record<string, string | undefined> = { cluster: names, version: changed(q, "version") };
  let unfilled = false;
  const said = wordsOf(q)[1]?.replaceAll(/\{(?<mark>\w+)\}/gu, (_, mark: string) => {
    const value = marks[mark] ?? things.find((t) => t.kind === mark)?.name;
    unfilled ||= !filled(value);
    return value ?? "";
  });
  if (said !== undefined && !unfilled) {
    return said;
  }
  return names === "" ? q.title : `${q.title} on ${names}`;
}

/** destroys tells whether the change loses something, as the server's preview says. */
export const destroys = (q: AssistantRequest): boolean => (q.preview.lost?.length ?? 0) > 0;

/** upgradeRisk tells whether an upgrade's checks found something that may fail. */
export const upgradeRisk = (q: AssistantRequest): boolean =>
  q.preview.warnings?.some((w) => w.code === "unaccepted-findings" && w.stops === true) ?? false;

/** asker says who asks while the request is open, and for whom it was once it is not. */
export const asker = (q: AssistantRequest): string =>
  ` ${toDecide(q) ? "asks for" : "for"} ${q.person}, ${age(q.created)} ago`;

export const states: Record<RequestState, { state: "warning" | "progress" | "ok" | "error" | "idle"; text: string }> = {
  waiting: { state: "warning", text: "Waiting" },
  delayed: { state: "progress", text: "Delayed" },
  acting: { state: "progress", text: "Running" },
  done: { state: "ok", text: "Done" },
  failed: { state: "error", text: "Failed" },
  refused: { state: "idle", text: "Refused" },
  withdrawn: { state: "idle", text: "Withdrawn" },
  cancelled: { state: "idle", text: "Cancelled" },
  outdated: { state: "warning", text: "Outdated" },
  unknown: { state: "warning", text: "Unknown" },
};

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
  passphrase: { label: "State passphrase" },
  "proxmox.token": { label: "API token secret", hint: "Proxmox VE shows it once, on creation" },
  "proxy.password": { label: "Proxy password" },
  "remote-write.secret": { label: "Remote write password" },
};

export const secretWords = (name: string): SecretWords => secrets[name] ?? { label: fieldWord(name) };

const keys = ["backup.accessKeyID", "backup.secretAccessKey"];

/** mayStayEmpty says whether the server takes the request without this secret. A new cluster's backups may wait for their key. */
export function mayStayEmpty(action: string | undefined, name: string, values: Record<string, string>): boolean {
  const keyLater = action === "create_cluster" && keys.every((k) => (values[k] ?? "") === "");
  return name === "proxy.password" || (keyLater && keys.includes(name));
}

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
