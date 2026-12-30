import reverses from "../../pkg/assist/reverses.json";
import { approved, toDecide, type AssistantRequest, type RequestState, type Thing } from "./requests-api";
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
  change_certificate: ["Replace certificate", "Replace the appliance's certificate"],
  change_credential: ["Change credential"],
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
  pause_or_resume_cluster: ["Pause cluster", "Pause {cluster}"],
  reboot_machine: ["Reboot machine", "Reboot {Machine}"],
  recover_management_cluster: ["Recover cluster", "Recover the management cluster"],
  remove_management_cluster: ["Remove cluster", "Remove the management cluster"],
  recover_control_plane: ["Start recovery", "Recover the control plane of {cluster}"],
  remove_nodes: ["Remove nodes", "Remove nodes from {cluster}"],
  replace_machine: ["Replace machine", "Replace {Machine}"],
  restore_backup: ["Restore backup", "Restore a backup of {cluster}"],
  restore_etcd: ["Restore etcd", "Restore etcd of {cluster}"],
  roll_out_template: ["Roll out template"],
  rotate_deploy_key: ["Rotate key"],
  set_appliance_upgrades: ["Save schedule"],
  set_release_pin: ["Pin release", "Pin a release"],
  silence_alerts: ["Silence alerts", "Silence alerts of {cluster}"],
  snapshot_management_cluster: ["Take snapshot"],
  take_etcd_snapshot: ["Take snapshot", "Take an etcd snapshot of {cluster}"],
  test_notifications: ["Send test"],
  upgrade_appliance: ["Upgrade appliance"],
  upgrade_cluster: ["Upgrade cluster", "Upgrade {cluster} to {version}"],
};

const changed = (q: AssistantRequest, name: string): string | undefined =>
  q.preview.changes?.find((c) => c.name === name)?.new;

// The words of an action that its preview's one change narrows, by the change's name.
const narrowed: Partial<Record<string, [string, string]>> = {
  "change_certificate address": ["Change address", "Change the appliance's address"],
  "change_management_cluster managed by": ["Take over", "Take over the management cluster"],
  "change_management_cluster management cluster backups": ["Save backups", "Set up management backups"],
  "change_management_cluster state": ["Import state", "Import state into this appliance"],
  "set_appliance_upgrades automatic upgrades": ["Turn on", "Turn on automatic upgrades"],
  "set_appliance_upgrades token": ["Replace token", "Replace the upgrade token"],
};

interface Reverse {
  change?: string;
  new: string;
  button: string;
  title: string;
}

const backwards: Partial<Record<string, Reverse[]>> = reverses;

/** reverseOf is the way back a request takes, such as lifting a silence. */
export const reverseOf = (q: AssistantRequest): Reverse | undefined =>
  backwards[q.action ?? ""]?.find(
    (r) =>
      q.preview.changes?.some((c) => (r.change === undefined || c.name === r.change) && (c.new ?? "") === r.new) ===
      true,
  );

function wordsOf(q: AssistantRequest): [string, string?] {
  const back = reverseOf(q);
  if (back !== undefined) {
    return [back.button, back.title];
  }
  const only = q.preview.changes?.length === 1 ? q.preview.changes[0]?.name : undefined;
  if (q.action === "change_management_cluster" && only === "proxmox.token") {
    return ["Change token", "Change the Proxmox VE API token"];
  }
  return narrowed[`${q.action ?? ""} ${only ?? ""}`] ?? actions[q.action ?? ""] ?? ["Approve"];
}

export const buttonWord = (q: AssistantRequest): string => wordsOf(q)[0];

/** delayedWords are a delayed request's run button, its cancel button and what its countdown says. */
export const delayedWords = (q: AssistantRequest): [string, string, string] =>
  q.action === "delete_cluster"
    ? ["Delete now", "Cancel deletion", "Will be deleted in"]
    : [`${buttonWord(q)} now`, "Cancel", "Runs in"];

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
  ` ${toDecide(q) && q.state !== "delayed" ? "asks for" : "for"} ${q.person}, ${age(q.created)} ago`;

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

// The changes the cluster goes on with after the call that started them returns.
const goingOn = new Set([
  "add_nodes",
  "back_up_cluster",
  "build_template",
  "continue_upgrade",
  "create_cluster",
  "defragment_etcd",
  "delete_cluster",
  "reboot_machine",
  "recover_control_plane",
  "recover_management_cluster",
  "remove_nodes",
  "replace_machine",
  "restore_backup",
  "restore_etcd",
  "roll_out_template",
  "snapshot_management_cluster",
  "take_etcd_snapshot",
  "upgrade_cluster",
]);

/** started tells whether a finished request only started what the cluster is still doing. */
export const started = (q: AssistantRequest): boolean =>
  q.state === "done" &&
  reverseOf(q) === undefined &&
  (goingOn.has(q.action ?? "") || (q.preview.effect ?? "none") !== "none");

/** standingOf is where a request stands, in a word. */
export function standingOf(q: AssistantRequest): (typeof states)[RequestState] {
  if (approved(q)) {
    return { state: "progress", text: "Approved" };
  }
  if (q.loses === true && q.state === "refused") {
    return states.cancelled;
  }
  if (q.loses === true && q.state === "done" && !filled(q.by)) {
    return { state: "ok", text: "Ran after 15 minutes, not cancelled" };
  }
  return started(q) ? { state: "ok", text: "Started" } : states[q.state];
}

const fields: Record<string, string> = {
  dnsServers: "DNS servers",
  "proxmox.token": "Proxmox VE API token",
  vlan: "VLAN",
  dnsProvider: "DNS provider",
  keyID: "Key ID",
  tokenId: "API token ID",
  version: "Kubernetes version",
};

/** fieldWord turns a setting's name in the code, such as backups.schedule, into words. */
export function fieldWord(name: string): string {
  // The server writes some names as words, which may hold a version.
  if (name.includes(" ")) {
    return name.charAt(0).toUpperCase() + name.slice(1);
  }
  if (/^keys\[\d+\]$/u.test(name)) {
    return "Key";
  }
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
  if (name === "certificate" && value === "appliance-ca") {
    return "appliance CA";
  }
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
  tick?: { warning: string };
}

const storage = "From your object storage";

const credentials: Partial<Record<string, string>> = {
  "acme-eab": "ACME HMAC key",
  "alerts-email": "Alert mail password",
  "alerts-slack": "Alert Slack webhook",
  "alerts-teams": "Alert Teams webhook",
  "alerts-webhook": "Alert webhook",
  backup: "Backup key",
  bgp: "BGP password",
  dns01: "DNS provider secret",
  "external-alertmanager": "Alertmanager password",
  gitops: "Git login",
  "notify-email": "Notification mail",
  "notify-ntfy": "ntfy notifications",
  "notify-webhook": "Notification webhook",
  "oidc-client": "OIDC client secret",
  "remote-write": "Remote write password",
};

/** credentialWord is a credential's purpose in words. A log output's is named by its cluster. */
export const credentialWord = (purpose: string): string =>
  credentials[purpose] ?? (purpose.startsWith("log-") ? `Log output ${purpose.slice("log-".length)}` : purpose);

const secrets: Record<string, SecretWords> = {
  accessKeyID: { label: "Access key ID", hint: storage, plain: true },
  secretAccessKey: { label: "Secret access key", hint: storage },
  "acme-eab.hmacKey": { label: "ACME HMAC key", hint: "From your certificate authority" },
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
  identity: { label: "Offline recovery key", hint: "The AGE-SECRET-KEY line of your identity file" },
  exportPassphrase: { label: "Export passphrase" },
  "externalAccountBinding.hmacKey": { label: "ACME HMAC key", hint: "From your certificate authority" },
  keyPassphrase: { label: "Key passphrase" },
  newPassphrase: { label: "New state passphrase" },
  "notify-email.from": { label: "Sender address", plain: true },
  "notify-email.password": { label: "Mail password" },
  "notify-email.server": { label: "Mail server", plain: true },
  "notify-email.to": { label: "Recipient address", plain: true },
  "notify-email.unencrypted": {
    label: "Allow unencrypted",
    tick: { warning: "Strongly discouraged. The mail password and messages can be read on the network." },
  },
  "notify-email.username": { label: "Mail user name", plain: true },
  "notify-ntfy.token": { label: "ntfy token" },
  "notify-ntfy.url": { label: "ntfy topic URL" },
  "notify-webhook.url": { label: "Webhook URL" },
  "oidc-client.clientSecret": { label: "OIDC client secret", hint: "From your sign-in provider" },
  privateKey: { label: "Private key" },
  passphrase: { label: "State passphrase" },
  "proxmox.token": { label: "API token secret", hint: "Proxmox VE shows it once, on creation" },
  "proxy.password": { label: "Proxy password" },
  "remote-write.secret": { label: "Remote write password" },
};

// A DNS provider names its own variables, and a log output's login is named by the cluster.
function otherSecret(name: string): SecretWords {
  const output = /^log-(?<output>.+)\.(?<key>username|password|token)$/u.exec(name)?.groups;
  if (output !== undefined) {
    const key = output["key"] === "username" ? "user name" : output["key"];
    return { label: `${output["output"] ?? ""} ${key ?? ""}`, plain: output["key"] === "username" };
  }
  return { label: name.startsWith("dnsCredentials.") ? name.slice("dnsCredentials.".length) : fieldWord(name) };
}

export const secretWords = (name: string): SecretWords => secrets[name] ?? otherSecret(name);

const keys = ["backup.accessKeyID", "backup.secretAccessKey"];

/** mayStayEmpty says whether the server takes the request without this secret. A new cluster's backups may wait for their key. */
export function mayStayEmpty(action: string | undefined, name: string, values: Record<string, string>): boolean {
  const keyLater = action === "create_cluster" && keys.every((k) => (values[k] ?? "") === "");
  return name === "proxy.password" || name === "notify-email.unencrypted" || (keyLater && keys.includes(name));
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
    } else if (kind === "Credential") {
      shown = name.replace(/^\S+/u, credentialWord).replace(/(?<= of )\S+$/u, (ref) => clusterWord(ref, clusters));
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
