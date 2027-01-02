import { useEffect, useId, useState, type JSX } from "react";

import { api } from "./api";
import {
  ago,
  backupDeleted,
  backupTitle,
  deletable,
  outcome,
  phaseStatus,
  restorable,
  running,
  when,
} from "./backup-runs";
import { GateButton, Reason, Submit, reasonOf } from "./blocked";
import { CredentialField, type CredentialKey } from "./CredentialField";
import { useFleet } from "./fleet";
import { RestoreDialog, RestoredNotice, RestoresTable, ResultsDialog, SpecExport, useRestoring } from "./Restores";
import type {
  BackupRun,
  BackupSource,
  Block,
  Blocked,
  Cluster,
  ClusterBackups,
  ClusterClass,
  RestoreRun,
} from "./types";
import {
  dateOnly,
  Detail,
  Dialog,
  ErrorBox,
  Field,
  Info,
  ReadError,
  RowMenu,
  Status,
  age,
  browserZone,
  type SiteZone,
  siteZone,
  scheduleTime,
  zoneInEffect,
  ReadDialog,
  errorMessage,
  filled,
  pollCache,
  pollIdle,
  pollRunning,
  Said,
  sentence,
  sole,
  ZoneField,
  zoneProblem,
  stageLabel,
  useChange,
  usePoll,
  useClasses,
  type Poll,
  Skeleton,
  Toast,
  useSwitched,
} from "./ui";
import { oneOf, quantity, record, records, text, texts } from "./values";

const backupsCache = pollCache<ClusterBackups>();

export const defaultSchedule = "0 2 * * *";
export const defaultRetentionDays = 7;
const maxRetentionDays = 3650;
const maxScheduleLength = 128;
const maxBackupSources = 10;

export const backupVolumeChoices = ["all", "annotated"] as const;
export type BackupVolumes = (typeof backupVolumeChoices)[number];

export const backupTargetsAnnotation = "kubehenge.dev/backup-targets";

export const backupKeys: CredentialKey[] = [
  { key: "accessKeyID", label: "Access key ID", plain: true },
  { key: "secretAccessKey", label: "Secret access key" },
];

export const backupsHint = "Everything except system and add-on workloads, with volume data";

export function backupCredentialHint(namespace: string | undefined, name: string, target?: OfferedTarget): string {
  const prefix = target?.prefix?.replaceAll(/^\/+|\/+$/gu, "");
  const own = `${filled(namespace) ? namespace : "<namespace>"}.${filled(name) ? name : "<name>"}/`;
  return `Limit it to the folder ${filled(prefix) ? `${prefix}/` : ""}${own}`;
}

export const noTargets = "No backup targets until an administrator adds one";

export interface BackupsValue {
  enabled: boolean;
  target?: string;
  schedule?: string;
  timeZone?: string;
  retentionDays?: number;
  volumes?: BackupVolumes;
  existingSecret?: string;
  sharedCredential?: boolean;
  readFrom?: string[];
  secondTarget?: string;
}

export function backupsOf(v: unknown): BackupsValue {
  const r = record(v);
  const out: BackupsValue = { enabled: r["enabled"] === true };
  for (const k of ["target", "schedule", "timeZone", "existingSecret", "secondTarget"] as const) {
    const s = text(r[k]);
    if (filled(s)) {
      out[k] = s;
    }
  }
  if (r["sharedCredential"] === true) {
    out.sharedCredential = true;
  }
  const days = quantity(r["retentionDays"]);
  if (days !== undefined) {
    out.retentionDays = days;
  }
  if (oneOf(backupVolumeChoices, r["volumes"])) {
    out.volumes = r["volumes"];
  }
  const sources = texts(r["readFrom"]) ?? [];
  if (sources.length > 0) {
    out.readFrom = sources;
  }
  return out;
}

export interface OfferedTarget {
  name: string;
  bucket: string;
  endpoint?: string;
  prefix?: string;
}

export function classTargets(c: ClusterClass | undefined): OfferedTarget[] {
  let listed: unknown;
  try {
    listed = JSON.parse(c?.annotations?.[backupTargetsAnnotation] ?? "[]");
  } catch {
    return [];
  }
  return records(listed).flatMap((r) => {
    const name = text(r["name"]);
    const bucket = text(r["bucket"]);
    if (!filled(name) || !filled(bucket)) {
      return [];
    }
    const t: OfferedTarget = { name, bucket };
    const endpoint = text(r["endpoint"]);
    if (filled(endpoint)) {
      t.endpoint = endpoint;
    }
    const prefix = text(r["prefix"]);
    if (filled(prefix)) {
      t.prefix = prefix;
    }
    return [t];
  });
}

export function targetPlace(t: OfferedTarget): string {
  if (!filled(t.endpoint)) {
    return `${t.bucket} in AWS S3`;
  }
  return `${t.bucket} at ${URL.canParse(t.endpoint) ? new URL(t.endpoint).host : t.endpoint}`;
}

export const targetText = (t: OfferedTarget): string => `bucket ${targetPlace(t)}`;

export function useClassTargets(className: string): {
  targets: OfferedTarget[] | undefined;
  read: Poll<ClusterClass[]>;
} {
  const read = useClasses();
  const targets = read.data === undefined ? undefined : classTargets(read.data.find((c) => c.name === className));
  return { targets, read };
}

const weekdayNames = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];
const lastMinute = 59;
const lastHour = 23;
const daysPerWeek = 7;

const descriptors: Record<string, string> = {
  "@hourly": "Every hour",
  "@daily": "Every day at 00:00",
  "@midnight": "Every day at 00:00",
  "@weekly": "Every Sunday at 00:00",
  "@monthly": "On the first of every month at 00:00",
  "@yearly": "Every 1 January at 00:00",
  "@annually": "Every 1 January at 00:00",
};

const twoDigits = (n: number): string => String(n).padStart(2, "0");

export function scheduleText(schedule: string): string {
  const s = schedule.trim().replaceAll(/\s+/gu, " ");
  const named = descriptors[s];
  if (named !== undefined) {
    return named;
  }
  const at = /^(?<m>\d{1,2}) (?<h>\d{1,2}) \* \* (?<d>\*|[0-7](?:,[0-7])*)$/u.exec(s)?.groups;
  if (at !== undefined) {
    const m = Number(at["m"]);
    const h = Number(at["h"]);
    if (m <= lastMinute && h <= lastHour) {
      const time = `${twoDigits(h)}:${twoDigits(m)}`;
      const days = at["d"] ?? "*";
      if (days === "*") {
        return `Every day at ${time}`;
      }
      const names = [...new Set(days.split(",").map((d) => weekdayNames[Number(d) % daysPerWeek] ?? d))];
      return `Every ${names.join(", ")} at ${time}`;
    }
  }
  const hourly = /^(?<m>\d{1,2}) \* \* \* \*$/u.exec(s)?.groups;
  if (hourly !== undefined && Number(hourly["m"]) <= lastMinute) {
    return `Every hour at minute ${Number(hourly["m"])}`;
  }
  const hours = /^(?<m>\d{1,2}) \*\/(?<n>\d{1,2}) \* \* \*$/u.exec(s)?.groups;
  if (hours !== undefined && Number(hours["m"]) <= lastMinute && Number(hours["n"]) >= 1) {
    return `Every ${Number(hours["n"])} hours from 00:${twoDigits(Number(hours["m"]))}`;
  }
  return `Cron ${s}`;
}

export function scheduleProblem(schedule: string): string | undefined {
  const s = schedule.trim();
  if (!s) {
    return "Enter a schedule, such as 0 2 * * *";
  }
  if (s.length > maxScheduleLength) {
    return `Schedule must be ${maxScheduleLength} characters or less`;
  }
  if (/^(?:CRON_)?TZ=/u.test(s)) {
    return "Set the time zone in its own field";
  }
  if (s.startsWith("@")) {
    return /^@(?:yearly|annually|monthly|weekly|daily|midnight|hourly|every \S+)$/u.test(s)
      ? undefined
      : "Use @hourly, @daily, @weekly, @monthly, @yearly or 5 fields";
  }
  if (!/^[\d*,/?A-Za-z-]+(?: +[\d*,/?A-Za-z-]+){4}$/u.test(s)) {
    return "Enter 5 fields: minute hour day month weekday";
  }
  return undefined;
}

export function scheduleHint(schedule: string): string {
  const read = scheduleText(schedule);
  return scheduleProblem(schedule) === undefined && !read.startsWith("Cron ") ? read : "minute hour day month weekday";
}

export interface BackupFields {
  target: string;
  schedule: string;
  timeZone: string;
  retention: string;
  volumes: BackupVolumes;
  readFrom: string[];
  secondTarget: string;
}

export const newBackupFields = (zone = browserZone()): BackupFields => ({
  target: "",
  schedule: defaultSchedule,
  timeZone: zone,
  retention: String(defaultRetentionDays),
  volumes: "all",
  readFrom: [],
  secondTarget: "",
});

export function backupFieldsOf(b: BackupsValue, zone = browserZone(), inEffect = "UTC"): BackupFields {
  return {
    target: b.target ?? "",
    schedule: b.schedule ?? defaultSchedule,
    timeZone: b.timeZone ?? (b.enabled ? inEffect : zone),
    retention: String(b.retentionDays ?? defaultRetentionDays),
    volumes: b.volumes ?? "all",
    readFrom: b.readFrom ?? [],
    secondTarget: b.secondTarget ?? "",
  };
}

export const storeTarget = "services";

export const outsideTargets = (targets: OfferedTarget[]): OfferedTarget[] =>
  targets.filter((t) => t.name !== storeTarget);

export const needsKey = (f: BackupFields): boolean => f.target !== storeTarget || filled(f.secondTarget);

export const keyTarget = (f: BackupFields): string => (f.target === storeTarget ? f.secondTarget : f.target);

export function chooseTarget(f: BackupFields, target: string, targets: OfferedTarget[]): BackupFields {
  if (target === storeTarget) {
    return { ...f, target, secondTarget: sole(outsideTargets(targets).map((t) => t.name)) ?? "" };
  }
  return { ...f, target, secondTarget: f.target === storeTarget ? "" : f.secondTarget };
}

export function withTarget(f: BackupFields, targets: OfferedTarget[]): BackupFields {
  if (filled(f.target)) {
    return f;
  }
  const outside = outsideTargets(targets);
  const offered = outside.length > 0 ? outside : targets;
  return chooseTarget(f, sole(offered.map((t) => t.name)) ?? "", targets);
}

export function StoreOnlyWarning({ value, off = false }: { value: BackupFields; off?: boolean }): JSX.Element | null {
  return off || needsKey(value) ? null : <p className="warning">Losing the services cluster loses these backups</p>;
}

export type BackupField = "target" | "secondTarget" | "schedule" | "timeZone" | "retention";

function sameBucket(targets: OfferedTarget[], first: string, second: string): boolean {
  const places = new Map(
    targets.map((t) => [
      t.name,
      JSON.stringify([
        (t.endpoint ?? "").toLowerCase().replace(/\/+$/u, ""),
        t.bucket,
        (t.prefix ?? "").replaceAll(/^\/+|\/+$/gu, ""),
      ]),
    ]),
  );
  return places.has(first) && places.get(first) === places.get(second);
}

export function backupProblems(
  f: BackupFields,
  targets: OfferedTarget[],
  held: { kept?: string | undefined; snapshots?: string | undefined } = {},
): Partial<Record<BackupField, string>> {
  const p: Partial<Record<BackupField, string>> = {};
  const target = targetProblem(f.target, targets, held.kept);
  if (target !== undefined) {
    p.target = target;
  } else if (filled(held.snapshots) && f.target !== held.snapshots && f.target !== storeTarget) {
    p.target = "Use the snapshots' target";
  }
  if (filled(f.secondTarget) && f.secondTarget === f.target) {
    p.secondTarget = "Choose another target";
  } else if (sameBucket(targets, f.target, f.secondTarget)) {
    p.secondTarget = "Same bucket as the first target";
  }
  const schedule = scheduleProblem(f.schedule);
  if (schedule !== undefined) {
    p.schedule = schedule;
  }
  const zone = zoneProblem(f.timeZone);
  if (zone !== undefined) {
    p.timeZone = zone;
  }
  const days = Number(f.retention);
  if (!/^\d+$/u.test(f.retention) || days < 1 || days > maxRetentionDays) {
    p.retention = `A whole number from 1 to ${maxRetentionDays}`;
  }
  return p;
}

export function targetProblem(target: string, targets: OfferedTarget[], kept?: string): string | undefined {
  if (targets.length === 0 && !filled(kept)) {
    return noTargets;
  }
  if (!filled(target)) {
    return "Choose a target";
  }
  if (target !== kept && !targets.some((t) => t.name === target)) {
    return "Choose one of the offered targets";
  }
  return undefined;
}

export function backupsVariable(f: BackupFields, existingSecret?: string, shared?: boolean): BackupsValue {
  const v: BackupsValue = {
    enabled: true,
    target: f.target,
    schedule: f.schedule.trim(),
    timeZone: f.timeZone,
    retentionDays: Number(f.retention),
    volumes: f.volumes,
  };
  if (filled(existingSecret)) {
    v.existingSecret = existingSecret;
  }
  if (shared === true) {
    v.sharedCredential = true;
  }
  if (f.readFrom.length > 0) {
    v.readFrom = f.readFrom.toSorted();
  }
  // Left out, the server picks the second target for the store's backups, and empty says none.
  if (filled(f.secondTarget) || f.target === storeTarget) {
    v.secondTarget = f.secondTarget;
  }
  return v;
}

const daysText = (n: number): string => (n === 1 ? "1 day" : `${n} days`);

export function backupsText(b: BackupsValue, inEffect = "UTC"): string {
  if (!b.enabled) {
    return "Off";
  }
  const f = backupFieldsOf(b, undefined, inEffect);
  const reads = f.readFrom.length > 0 ? `, reading those of ${f.readFrom.join(", ")}` : "";
  const to = filled(f.secondTarget) ? `${f.target} and ${f.secondTarget}` : f.target;
  return `${scheduleText(f.schedule)}${f.timeZone === "" ? "" : ` (${f.timeZone})`}, kept ${daysText(Number(f.retention))}, to ${to}${reads}`;
}

export function BackupSourcesField({
  namespace,
  self,
  target,
  value,
  creating,
  onChange,
}: {
  namespace: string;
  self: string;
  target: string;
  value: string[];
  creating: boolean;
  onChange: (sources: string[]) => void;
}): JSX.Element {
  const [clusters, setClusters] = useState<Cluster[]>();
  const [error, setError] = useState<string>();
  useEffect(() => {
    async function load(): Promise<void> {
      try {
        setClusters(await api.clusters());
      } catch (err) {
        setError(errorMessage(err));
      }
    }
    void load();
  }, []);
  const backingUp = (clusters ?? []).filter((c) => {
    const b = backupsOf(c.variables["backups"]);
    return c.namespace === namespace && c.name !== self && b.enabled && [b.target, b.secondTarget].includes(target);
  });
  const offered = new Set(backingUp.map((c) => c.name));
  const names = [...new Set([...offered, ...value])].toSorted();
  const full = value.length >= maxBackupSources;
  return (
    <fieldset className="group bare">
      <legend>
        Restore from other clusters{" "}
        <Info about="restoring from other clusters">
          {creating
            ? "Needs Sys.Modify on each one's pool. Volume data comes back for the first one picked."
            : "Needs Sys.Modify on each one's pool. Volume data comes back only with a shared repository key."}
        </Info>
      </legend>
      {clusters === undefined && !filled(error) && <p className="muted">Loading…</p>}
      {clusters !== undefined && names.length === 0 && (
        <p className="muted">No other cluster here backs up to {filled(target) ? target : "this target"}</p>
      )}
      {names.map((name) => {
        const named = value.includes(name);
        return (
          <label key={name} className="check">
            <input
              type="checkbox"
              checked={named}
              disabled={!named && full}
              onChange={(e) => onChange(e.target.checked ? [...value, name] : value.filter((x) => x !== name))}
            />{" "}
            {name}
            {clusters !== undefined && !offered.has(name) && (
              <span className="muted"> (no longer backs up to {target})</span>
            )}
          </label>
        );
      })}
      {full && <p className="muted">At most {maxBackupSources} clusters.</p>}
      <ErrorBox message={error} />
    </fieldset>
  );
}

const schedulePresets: [string, string][] = [
  ["0 */12 * * *", "Every 12 hours"],
  ["0 2 * * 0", "Weekly, Sunday at 02:00"],
];
const customPreset = "custom";
const dailyPreset = "daily";

export function dailyTime(schedule: string): string | undefined {
  const at = /^(?<m>\d{1,2}) (?<h>\d{1,2}) \* \* \*$/u.exec(schedule.trim().replaceAll(/\s+/gu, " "))?.groups;
  if (at === undefined || Number(at["m"]) > lastMinute || Number(at["h"]) > lastHour) {
    return undefined;
  }
  return `${twoDigits(Number(at["h"]))}:${twoDigits(Number(at["m"]))}`;
}

interface ScheduledTarget {
  target: string;
  schedule: string;
  timeZone: string;
}

export const volumeTarget = "@volume";

export const volumeName = "Backup volume";

export function TargetScheduleFields({
  value,
  update,
  targets,
  problems,
  volume = false,
}: {
  value: ScheduledTarget;
  update: (patch: Partial<ScheduledTarget>) => void;
  targets: OfferedTarget[];
  problems: { target?: string | undefined; schedule?: string | undefined; timeZone?: string | undefined };
  volume?: boolean;
}): JSX.Element {
  const listed = targets.some((t) => t.name === value.target) || (volume && value.target === volumeTarget);
  const daily = dailyTime(value.schedule);
  const [custom, setCustom] = useState(
    daily === undefined && !schedulePresets.some(([cron]) => cron === value.schedule),
  );
  let scheduleChoice = daily === undefined ? value.schedule : dailyPreset;
  if (custom) {
    scheduleChoice = customPreset;
  }
  return (
    <>
      <Field label="Target" error={problems.target}>
        {(id) => (
          <select id={id} value={value.target} onChange={(e) => update({ target: e.target.value })}>
            <option value="" disabled>
              Choose…
            </option>
            {volume && <option value={volumeTarget}>{volumeName}</option>}
            {targets.map((t) => (
              <option key={t.name} value={t.name}>
                {t.name}: {targetText(t)}
              </option>
            ))}
            {filled(value.target) && !listed && (
              <option value={value.target}>{value.target} (no longer offered)</option>
            )}
          </select>
        )}
      </Field>
      <Field label="Schedule">
        {(id) => (
          <select
            id={id}
            value={scheduleChoice}
            onChange={(e) => {
              setCustom(e.target.value === customPreset);
              if (e.target.value === dailyPreset) {
                update({ schedule: daily ?? defaultSchedule });
              } else if (e.target.value !== customPreset) {
                update({ schedule: e.target.value });
              }
            }}
          >
            <option value={dailyPreset}>Daily</option>
            {schedulePresets.map(([cron, name]) => (
              <option key={cron} value={cron}>
                {name}
              </option>
            ))}
            <option value={customPreset}>Custom</option>
          </select>
        )}
      </Field>
      {!custom && daily !== undefined && (
        <Field label="Time">
          {(id) => (
            <input
              id={id}
              type="time"
              value={daily}
              onChange={(e) => {
                const [h, m] = e.target.value.split(":").map(Number);
                if (h !== undefined && m !== undefined) {
                  update({ schedule: `${m} ${h} * * *` });
                }
              }}
            />
          )}
        </Field>
      )}
      {custom && (
        <Field label="Cron schedule" hint={scheduleHint(value.schedule)} error={problems.schedule}>
          {(id) => (
            <input
              id={id}
              value={value.schedule}
              spellCheck={false}
              onChange={(e) => update({ schedule: e.target.value })}
            />
          )}
        </Field>
      )}
      <ZoneField value={value.timeZone} error={problems.timeZone} onChange={(timeZone) => update({ timeZone })} />
    </>
  );
}

export function BackupFieldset({
  value,
  onChange,
  targets,
  problems,
}: {
  value: BackupFields;
  onChange: (f: BackupFields) => void;
  targets: OfferedTarget[];
  problems: Partial<Record<BackupField, string | undefined>>;
}): JSX.Element {
  const update = (patch: Partial<BackupFields>): void => {
    const next = { ...value, ...patch };
    onChange(
      patch.target === undefined ? next : chooseTarget({ ...next, target: value.target }, patch.target, targets),
    );
  };
  return (
    <>
      <TargetScheduleFields value={value} update={update} targets={targets} problems={problems} />
      <Field label="Days to keep" error={problems.retention}>
        {(id) => (
          <input
            id={id}
            type="number"
            min={1}
            max={maxRetentionDays}
            value={value.retention}
            onChange={(e) => update({ retention: e.target.value })}
          />
        )}
      </Field>
      <Field label="Volumes">
        {(id) => (
          <select
            id={id}
            value={value.volumes}
            onChange={(e) => {
              const v = e.target.value;
              if (oneOf(backupVolumeChoices, v)) {
                update({ volumes: v });
              }
            }}
          >
            <option value="all">All except temporary</option>
            <option value="annotated">Only volumes you mark</option>
          </select>
        )}
      </Field>
    </>
  );
}

export function BackupsDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const read = useClasses();
  return (
    <ReadDialog title="Edit backups" read={read} onClose={onClose}>
      {(classes) => (
        <BackupsForm
          cluster={c}
          zone={siteZone(classes)}
          targets={offeredTo(c, classTargets(classes.find((x) => x.name === c.class)))}
          classesRead={read}
          onClose={onClose}
        />
      )}
    </ReadDialog>
  );
}

const offeredTo = (c: Cluster, targets: OfferedTarget[]): OfferedTarget[] =>
  c.variables["servicesHost"] === undefined ? targets : outsideTargets(targets);

function submitReason(s: {
  enabled: boolean;
  target: string;
  stored: boolean;
  keySet: boolean | undefined;
}): string | undefined {
  const wanted = s.enabled && s.target !== storeTarget && !s.stored;
  return wanted && s.keySet === false ? "Store the access key first" : undefined;
}

function BackupsMaster({
  checked,
  none,
  onChange,
}: {
  checked: boolean;
  none: boolean;
  onChange: (on: boolean) => void;
}): JSX.Element {
  const hint = useId();
  return (
    <>
      <div className="check-row">
        <label className="check">
          <input
            type="checkbox"
            checked={checked}
            disabled={none}
            aria-describedby={none ? hint : undefined}
            onChange={(e) => onChange(e.target.checked)}
          />{" "}
          Back up with Velero
        </label>
        <Info about="backups">{backupsHint}</Info>
      </div>
      {none && (
        <p className="hint" id={hint}>
          {noTargets}
        </p>
      )}
    </>
  );
}

function useSharedKey(current: BackupsValue, target: string, ownKeySet: boolean | undefined) {
  const session = usePoll(api.session, pollIdle).data;
  const [shared, setShared] = useState(current.sharedCredential === true);
  const [typingOwn, setTypingOwn] = useState(false);
  const targetKeys = session?.targetKeys;
  return {
    shared,
    typingOwn,
    mayShare: session?.canUseTargetKeys === true,
    keySet: shared ? targetKeys && targetKeys[target] === true : ownKeySet,
    share: (v: boolean): void => {
      setShared(v);
      setTypingOwn(!v);
    },
  };
}

function BackupsForm({
  cluster: c,
  zone,
  targets,
  classesRead,
  onClose,
}: {
  cluster: Cluster;
  zone: SiteZone;
  targets: OfferedTarget[];
  classesRead: Poll<ClusterClass[]>;
  onClose: () => void;
}): JSX.Element {
  const current = backupsOf(c.variables["backups"]);
  const switched = useSwitched();
  const [enabled, setEnabled] = useState(switched?.on ?? (current.enabled || targets.length > 0));
  const [typed, setTyped] = useState<BackupFields>(() => backupFieldsOf(current, zone.start, zone.inEffect));
  const { busy, error, send } = useChange(c, onClose);
  const [keySet, setKeySet] = useState<boolean>();
  const fields = withTarget(typed, targets);
  const access = useSharedKey(current, keyTarget(fields), keySet);
  const kept = current.enabled ? current.target : undefined;
  const etcd = record(c.variables["etcdSnapshots"]);
  const snapshots = etcd["enabled"] === true && fields.target !== kept ? text(etcd["target"]) : undefined;
  const problems = enabled ? backupProblems(fields, targets, { kept, snapshots }) : {};
  const next: BackupsValue = enabled
    ? backupsVariable(fields, current.existingSecret, access.shared)
    : { ...current, enabled: false };
  const before: BackupsValue = current.enabled
    ? backupsVariable(backupFieldsOf(current), current.existingSecret, current.sharedCredential)
    : current;
  const changed = JSON.stringify(next) !== JSON.stringify(before);
  const none = targets.length === 0 && !current.enabled;
  const gateReason = submitReason({
    enabled,
    target: fields.target,
    stored: filled(current.existingSecret),
    keySet: access.keySet,
  });
  return (
    <Dialog
      title={current.enabled ? "Edit backups" : "Set up backups"}
      onClose={onClose}
      onSubmit={() => {
        void send({ variables: { backups: next } });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} unchanged={!changed} problem={gateReason ?? Object.keys(problems).length > 0}>
            {stageLabel}
          </Submit>
        </>
      }
    >
      {switched === null && <BackupsMaster checked={enabled} none={none} onChange={setEnabled} />}
      {enabled && needsKey(fields) && (
        <BackupKey
          cluster={c}
          existingSecret={current.existingSecret}
          target={targets.find((t) => t.name === keyTarget(fields))}
          onRead={(read, set) => setKeySet(read ? set : undefined)}
          shared={access.shared}
          typing={access.typingOwn}
          mayShare={access.mayShare}
          onShared={(v) => access.share(v)}
        />
      )}
      {enabled && <BackupFieldset value={fields} onChange={setTyped} targets={targets} problems={problems} />}
      {enabled && (
        <SecondTargetFields
          cluster={c}
          value={fields}
          targets={targets}
          shared={access.shared}
          problem={problems.secondTarget}
          onChange={setTyped}
        />
      )}
      {enabled && filled(fields.target) && (
        <BackupSourcesField
          namespace={c.namespace}
          self={c.name}
          target={fields.target}
          value={fields.readFrom}
          creating={false}
          onChange={(readFrom) => setTyped({ ...fields, readFrom })}
        />
      )}
      <StoreOnlyWarning value={fields} off={!enabled} />
      <RemovalWarning current={current} enabled={enabled} second={fields.secondTarget} />
      <ReadError read={classesRead} />
      <ErrorBox message={error} />
    </Dialog>
  );
}

function BackupKey({
  cluster: c,
  existingSecret,
  target,
  onRead,
  shared,
  typing,
  mayShare,
  onShared,
}: {
  cluster: Cluster;
  existingSecret: string | undefined;
  target: OfferedTarget | undefined;
  onRead: (read: boolean, set: boolean) => void;
  shared: boolean;
  typing: boolean;
  mayShare: boolean;
  onShared: (shared: boolean) => void;
}): JSX.Element {
  if (filled(existingSecret)) {
    return <p className="hint">Access key: Secret {existingSecret} in velero</p>;
  }
  if (shared) {
    return (
      <Field label="Access key">
        {() => (
          <span className="state-row">
            <span className="muted">Target's key</span>
            <button type="button" onClick={() => onShared(false)}>
              Set own key
            </button>
          </span>
        )}
      </Field>
    );
  }
  return (
    <div className="flat">
      <CredentialField
        label="Access key"
        purpose="backup"
        cluster={c}
        keys={backupKeys}
        hint={backupCredentialHint(c.namespace, c.name, target)}
        setLabel="Set key"
        startOpen={typing}
        onRead={onRead}
      />
      {mayShare && (
        <div className="actions">
          <button type="button" onClick={() => onShared(true)}>
            Use target's key
          </button>
        </div>
      )}
    </div>
  );
}

function RemovalWarning({
  current,
  enabled,
  second,
}: {
  current: BackupsValue;
  enabled: boolean;
  second: string;
}): JSX.Element | null {
  if (current.enabled && !enabled) {
    return <p className="warning">Removes Velero. Backups stay in the target.</p>;
  }
  const removed = current.secondTarget;
  return enabled && filled(removed) && removed !== second ? (
    <p className="warning">Stops the schedule to {removed}. Its stored backups stay and no longer expire.</p>
  ) : null;
}

function SecondTargetFields({
  cluster: c,
  value,
  targets,
  shared,
  problem,
  onChange,
}: {
  cluster: Cluster;
  value: BackupFields;
  targets: OfferedTarget[];
  shared: boolean;
  problem: string | undefined;
  onChange: (f: BackupFields) => void;
}): JSX.Element | null {
  const second = value.secondTarget;
  const ownKey = filled(second) && second !== storeTarget && value.target !== storeTarget;
  const offered = targets.map((t) => t.name).filter((name) => name !== value.target);
  const names = [...new Set([...offered, ...(filled(second) ? [second] : [])])];
  if (names.length === 0) {
    return null;
  }
  return (
    <>
      <Field label="Second target" error={problem}>
        {(id) => (
          <select id={id} value={second} onChange={(e) => onChange({ ...value, secondTarget: e.target.value })}>
            <option value="">None</option>
            {names.map((name) => (
              <option key={name} value={name}>
                {name}
              </option>
            ))}
          </select>
        )}
      </Field>
      {ownKey && shared && <Field label="Second access key">{() => <span className="muted">Target's key</span>}</Field>}
      {ownKey && !shared && (
        <CredentialField
          label="Second access key"
          purpose="backup-second"
          cluster={c}
          keys={backupKeys}
          hint={backupCredentialHint(
            c.namespace,
            c.name,
            targets.find((t) => t.name === second),
          )}
          setLabel="Set key"
        />
      )}
    </>
  );
}

const poolName = (pool: string): string => pool.replace(/^\/pool\//u, "");

function readersOf(c: Cluster, clusters: Cluster[] | null | undefined): string[] {
  return (clusters ?? [])
    .filter((o) => {
      const b = backupsOf(o.variables["backups"]);
      return o.namespace === c.namespace && b.enabled && (b.readFrom ?? []).includes(c.name);
    })
    .map((o) => o.name)
    .toSorted();
}

const gate = (block: Block | undefined, why: string | undefined): Block | undefined =>
  block ?? (why === undefined ? undefined : { why });

const unreadBackups = "Backups not read.";

function BackupsOff({
  cluster: c,
  can,
  onEdit,
}: {
  cluster: Cluster;
  can: boolean;
  onEdit: (a: "backups") => void;
}): JSX.Element {
  const { targets } = useClassTargets(c.class);
  const why = targets?.length === 0 ? noTargets : reasonOf(c.blocked, "options");
  return (
    <div className="box backups-off">
      <p>
        <Status state="warning" text="Backups are off" />
      </p>
      <SpecExport cluster={c}>
        <GateButton className="primary" disabled={!can} reason={why} onClick={() => onEdit("backups")}>
          Set up backups…
        </GateButton>
        <Reason block={why === undefined ? undefined : { why }} />
      </SpecExport>
    </div>
  );
}

export function BackupsView({
  cluster: c,
  can,
  onEdit,
}: {
  cluster: Cluster;
  can: boolean;
  onEdit: (a: "backups") => void;
}): JSX.Element {
  const read = usePoll(
    () => api.backups(c.namespace, c.name),
    (d) => (running(d) ? pollRunning : pollIdle),
    { cache: backupsCache, key: `${c.namespace}/${c.name}` },
  );
  const { data: v, error, reload } = read;
  const fleet = useFleet();
  const { opened: openedRestore, open: openRestore, close: closeRestore } = useRestoring();
  const [deleting, setDeleting] = useState<BackupRun>();
  const [results, setResults] = useState<RestoreRun>();
  const [restoredInto, setRestoredInto] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [actionError, setActionError] = useState<string>();
  const settings = backupsOf(c.variables["backups"]);

  if (!v) {
    return (
      <div className="box">
        <ReadError read={read} />
        {!filled(error) && <Skeleton />}
      </div>
    );
  }
  if (!v.enabled) {
    return <BackupsOff cluster={c} can={can} onEdit={onEdit} />;
  }

  const waits = { ...v.blocked, ...c.blocked };
  const refused = refusals(v, poolName(c.pool), waits);
  const { noRestore, noDelete } = refused;
  const noBackUp = waits["backUp"]?.why ?? (error === undefined ? refused.noBackUp : unreadBackups);
  const backUpBlock = gate(waits["backUp"], noBackUp ?? (v.reachable ? undefined : "Waiting for Velero"));
  const restoreBlock = gate(waits["restore"], noRestore);
  const deleteBlock = gate(waits["deleteBackup"], noDelete);
  const more = filled(v.message) && v.message.replace(/\.$/u, "") !== backUpBlock?.why;
  const backUp = async (): Promise<void> => {
    setBusy(true);
    setActionError(undefined);
    try {
      await api.backUp(c.namespace, c.name);
      await reload();
    } catch (err) {
      setActionError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  const own = v.backups.filter((b) => b.from === undefined);
  const readers = readersOf(c, fleet?.clusters);
  const opened = openedRestore(own, restoreBlock === undefined);

  return (
    <>
      <div className="box">
        {v.attention.map((a) => (
          <p key={a.what} className={a.severity === "error" ? "error" : "warning"}>
            {a.what}. {a.message}
          </p>
        ))}
        <BackupsSummary view={v} settings={settings} readers={readers} unread={error !== undefined} />
        {more && <p className="warning">{v.message}</p>}
        <SpecExport cluster={c}>
          <GateButton
            disabled={busy}
            reason={backUpBlock?.why}
            onClick={() => {
              void backUp();
            }}
          >
            Back up now
          </GateButton>
          <Reason block={backUpBlock} />
        </SpecExport>
        {filled(restoredInto) && <RestoredNotice namespace={c.namespace} into={restoredInto} />}
        <Toast what="Back up failed" message={actionError} onDismiss={() => setActionError(undefined)} />
        <ReadError read={read} />
      </div>

      {ownTables(v, own).map((t) => (
        <BackupsTable
          key={t.title}
          title={t.title}
          view={v}
          backups={t.backups}
          restoreBlock={restoreBlock}
          deleteBlock={deleteBlock}
          unread={error !== undefined}
          onRestore={openRestore}
          onDelete={setDeleting}
        />
      ))}
      {v.sources.map((s) => (
        <BackupsTable
          key={s.cluster}
          title={`Backups of ${s.cluster}`}
          view={v}
          backups={v.backups.filter((b) => b.from === s.cluster)}
          restoreBlock={restoreBlock}
          unread={error !== undefined}
          onRestore={openRestore}
        />
      ))}
      {v.restores.length > 0 && <RestoresTable restores={v.restores} onResults={setResults} />}

      {opened !== undefined && (
        <RestoreDialog
          cluster={c}
          backup={opened}
          volumeData={volumeDataOf(v, opened)}
          readers={opened.from === undefined ? readers : []}
          onClose={closeRestore}
          onDone={(into) => {
            closeRestore();
            setRestoredInto(into === c.name ? undefined : into);
            void reload();
          }}
        />
      )}
      {deleting !== undefined && (
        <DeleteBackupDialog
          cluster={c}
          backup={deleting}
          onClose={() => setDeleting(undefined)}
          onDone={() => {
            setDeleting(undefined);
            void reload();
          }}
        />
      )}
      {results !== undefined && <ResultsDialog cluster={c} restore={results} onClose={() => setResults(undefined)} />}
    </>
  );
}

function ownTables(v: ClusterBackups, own: BackupRun[]): { title: string; backups: BackupRun[] }[] {
  if (!filled(v.secondTarget)) {
    return [{ title: "Backups", backups: own }];
  }
  const current = [v.target, v.secondTarget];
  const earlier = own.filter((b) => !current.includes(b.target));
  return [
    ...current.map((target) => ({
      title: `Backups in ${target ?? ""}`,
      backups: own.filter((b) => b.target === target),
    })),
    ...(earlier.length > 0 ? [{ title: "Earlier backups", backups: earlier }] : []),
  ];
}

function refusals(
  v: ClusterBackups,
  pool: string,
  blocked: Blocked | undefined,
): { noBackUp: string | undefined; noRestore: string | undefined; noDelete: string | undefined } {
  return {
    noBackUp: v.canBackUp ? undefined : `Backing up needs VM.Allocate on pool ${pool}.`,
    noRestore: blocked?.["restore"]?.why ?? (v.canRestore ? undefined : `Restoring needs Sys.Modify on pool ${pool}.`),
    noDelete:
      blocked?.["deleteBackup"]?.why ??
      (v.canDelete ? undefined : `Deleting a backup needs VM.Allocate on pool ${pool}.`),
  };
}

const volumeDataOf = (v: ClusterBackups, b: BackupRun): boolean =>
  b.from === undefined || v.sources.some((s) => s.cluster === b.from && s.volumeData);

function sourceState(s: BackupSource): "ok" | "error" | "progress" {
  if (s.phase === "Available") {
    return "ok";
  }
  return s.phase === "Unavailable" ? "error" : "progress";
}

function BackupsSummary({
  view: v,
  settings,
  readers,
  unread,
}: {
  view: ClusterBackups;
  settings: BackupsValue;
  readers: string[];
  unread: boolean;
}): JSX.Element {
  const read = useClasses();
  const inEffect = zoneInEffect(read);
  const zone = settings.timeZone ?? (read.data === undefined ? undefined : siteZone(read.data).inEffect);
  const seen = v.reachable && !unread;
  const last = (at: string | undefined): string => {
    if (at !== undefined) {
      return `${scheduleTime(at, zone)} (${age(at)} ago)`;
    }
    return seen ? "None yet" : "Unknown";
  };
  const schedule = (
    <>
      <dt>Schedule</dt>
      <dd>{backupsText(settings, inEffect)}</dd>
    </>
  );
  const two = filled(v.secondTarget);
  return (
    <>
      {two && (
        <>
          <dl className="summary">{schedule}</dl>
          <dl className="summary backup-target">
            <TargetRows
              target={v.target}
              statusLabel="Status"
              seen={seen}
              location={v.location}
              message={v.locationMessage}
              last={last(v.lastBackup)}
            />
          </dl>
          <dl className="summary backup-target">
            <TargetRows
              target={v.secondTarget}
              statusLabel="Status"
              seen={seen}
              location={v.secondLocation}
              message={v.secondLocationMessage}
              last={last(v.secondLastBackup)}
            />
          </dl>
        </>
      )}
      <dl className="summary">
        {!two && (
          <TargetRows
            target={v.target}
            statusLabel="Target status"
            seen={seen}
            location={v.location}
            message={v.locationMessage}
            last={last(v.lastBackup)}
          >
            {schedule}
          </TargetRows>
        )}
        {v.sources.length > 0 && (
          <>
            <dt>Reads the backups of</dt>
            <dd>
              {v.sources.map((s) => (
                <div key={s.cluster}>
                  <Status state={sourceState(s)} text={s.cluster} />
                  <span className="muted">
                    {" "}
                    {s.volumeData ? "with their volumes' data" : "their resources only, not their volumes' data"}
                  </span>
                  {filled(s.message) && (
                    <div className="hint message">
                      <Said text={sentence(s.message)} />
                    </div>
                  )}
                </div>
              ))}
            </dd>
          </>
        )}
        {readers.length > 0 && (
          <>
            <dt>Read by</dt>
            <dd>{readers.join(", ")}</dd>
          </>
        )}
      </dl>
    </>
  );
}

function TargetRows({
  target,
  statusLabel,
  seen,
  location,
  message,
  last,
  children,
}: {
  target: string | undefined;
  statusLabel: string;
  seen: boolean;
  location: string | undefined;
  message: string | undefined;
  last: string;
  children?: JSX.Element;
}): JSX.Element {
  return (
    <>
      <dt>Target</dt>
      <dd>{target ?? ""}</dd>
      {children}
      <dt>{statusLabel}</dt>
      <dd>
        <TargetStatus read={seen} location={location} message={message} />
      </dd>
      <dt>Last scheduled backup</dt>
      <dd>{last}</dd>
    </>
  );
}

function TargetStatus({
  read,
  location,
  message,
}: {
  read: boolean;
  location: string | undefined;
  message: string | undefined;
}): JSX.Element {
  const state = location === "Available" ? "Reachable" : (location ?? "Not checked yet");
  return (
    <>
      {read ? (
        <Status state={location === "Available" ? "ok" : "error"} text={state} />
      ) : (
        <Status state="idle" text="Unknown" />
      )}
      {filled(message) && <Detail>{sentence(message)}</Detail>}
    </>
  );
}

function BackupsTable({
  title,
  view: v,
  backups,
  restoreBlock,
  deleteBlock,
  unread,
  onRestore,
  onDelete,
}: {
  title: string;
  view: ClusterBackups;
  backups: BackupRun[];
  restoreBlock: Block | undefined;
  deleteBlock?: Block | undefined;
  unread: boolean;
  onRestore: (backup: BackupRun) => void;
  onDelete?: (backup: BackupRun) => void;
}): JSX.Element {
  const why = (refusal: Block | undefined, done: boolean): string | undefined =>
    unread ? unreadBackups : (refusal?.why ?? (done ? undefined : "Backup not finished"));
  const standing = unread ? undefined : (restoreBlock ?? deleteBlock);
  return (
    <div className="box scroll">
      <h3>{title}</h3>
      <p className="muted">Restore brings back workloads and volumes.</p>
      {standing !== undefined && (
        <p>
          <Reason block={standing} />
        </p>
      )}
      <table className="grid stack-wide backups">
        <thead>
          <tr>
            <th>Name</th>
            <th>Started</th>
            <th>Status</th>
            <th>Expires</th>
            <th>
              <span className="visually-hidden">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {backups.length === 0 && (
            <tr>
              <td colSpan={5} className="muted">
                {v.reachable ? "No backups yet" : "Waiting for Velero"}
              </td>
            </tr>
          )}
          {backups.map((b) => {
            const s = b.deleting === true ? phaseStatus("Deleting") : phaseStatus(b.phase);
            const said = outcome(b);
            return (
              <tr key={b.name}>
                <td className="nowrap">
                  <span className="id" title={b.name}>
                    {backupTitle(b.name)}
                  </span>
                </td>
                <td data-label="Started" className="started">
                  <span title={when(b.started)}>{ago(b.started)}</span>
                  {(b.scheduled || filled(b.by)) && (
                    <div className="hint message">{b.scheduled ? "By the schedule" : `By ${b.by}`}</div>
                  )}
                </td>
                <td data-label="Status" className="run-state">
                  <Status state={s.state} text={s.text} />
                  {b.items < b.total && (
                    <div className="hint">
                      {b.items} of {b.total} items
                    </div>
                  )}
                  {said && <div className="hint message">{said}</div>}
                  {(b.refused ?? []).map((m) => (
                    <div key={m} className="hint message">
                      {sentence(m)}
                    </div>
                  ))}
                  {(b.deleteErrors ?? []).map((m) => (
                    <div key={m} className="hint message">
                      {sentence(`Not deleted: ${m}`)}
                    </div>
                  ))}
                </td>
                <td data-label="Expires" className="nowrap">
                  {b.expires === undefined ? "" : dateOnly(b.expires)}
                </td>
                <td className="row-action">
                  <RowMenu label={`Actions for ${backupTitle(b.name)}`}>
                    <GateButton
                      reason={why(restoreBlock, restorable(b) && b.deleting !== true)}
                      ariaLabel={`Restore ${backupTitle(b.name)}`}
                      onClick={() => onRestore(b)}
                    >
                      Restore…
                    </GateButton>
                    {onDelete !== undefined && (
                      <GateButton
                        className="danger"
                        reason={why(deleteBlock, deletable(b))}
                        ariaLabel={`Delete ${backupTitle(b.name)}`}
                        onClick={() => onDelete(b)}
                      >
                        Delete…
                      </GateButton>
                    )}
                  </RowMenu>
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

function DeleteBackupDialog({
  cluster: c,
  backup: b,
  onClose,
  onDone,
}: {
  cluster: Cluster;
  backup: BackupRun;
  onClose: () => void;
  onDone: () => void;
}): JSX.Element {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const remove = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await api.deleteBackup(c.namespace, c.name, { backup: b.name, confirm: b.name });
      onDone();
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <Dialog
      title={`Delete ${backupTitle(b.name)}`}
      onClose={onClose}
      onSubmit={() => {
        void remove();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="danger" disabled={busy}>
            Delete backup
          </button>
        </>
      }
    >
      <p>{backupDeleted}</p>
      <ErrorBox message={error} />
    </Dialog>
  );
}
