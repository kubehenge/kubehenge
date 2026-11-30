import { useId, useState, type JSX } from "react";

import { api, etcdSnapshotURL } from "./api";
import {
  backupCredentialHint,
  backupKeys,
  backupsOf,
  scheduleProblem,
  scheduleText,
  targetProblem,
  TargetScheduleFields,
  classTargets,
  volumeName,
  volumeTarget,
  type OfferedTarget,
} from "./Backups";
import { GateButton, Reason, reasonOf } from "./blocked";
import type { OptionRow } from "./ClusterOptions";
import { CredentialField } from "./CredentialField";
import { RemovedSnapshots } from "./RemovedSnapshots";
import type {
  Cluster,
  ClusterClass,
  ClusterEtcdSnapshots,
  EtcdRestorePlan,
  EtcdRestoreStatus,
  EtcdSnapshot,
} from "./types";
import {
  dateTime,
  Detail,
  Dialog,
  ErrorBox,
  Field,
  Info,
  ReadError,
  Status,
  age,
  browserZone,
  type SiteZone,
  siteZone,
  ReadDialog,
  useClasses,
  useOnce,
  type Poll,
  bytes,
  distributionName,
  errorMessage,
  filled,
  pollCache,
  pollIdle,
  pollRunning,
  Said,
  sentence,
  stageLabel,
  useChange,
  usePoll,
  Skeleton,
  type Health,
} from "./ui";
import { quantity, record, text } from "./values";

const snapshotsCache = pollCache<ClusterEtcdSnapshots>();

/** The chart's defaults for a cluster's etcd snapshots. */
export const defaultEtcdSchedule = "0 */12 * * *";
export const defaultEtcdKeep = 14;
const maxEtcdKeep = 1000;

export const etcdSnapshotsInfo = "Encrypted copies of the cluster's state, without volume data.";

const etcdRestoreUse = "For lost quorum or corrupted state. Restore a backup to bring back applications.";

/** A cluster's etcdSnapshots variable. */
export interface EtcdSnapshotsValue {
  enabled: boolean;
  target?: string;
  schedule?: string;
  timeZone?: string;
  keep?: number;
  distributionUpload?: boolean;
}

/** uploadsItself says whether a distribution can upload etcd snapshots of its own. */
export const uploadsItself = (distribution: string): boolean => distribution === "rke2" || distribution === "k3s";

/** uploadHint names what the distribution's own upload grants: the target's key, readable in the cluster. */
export const uploadHint = "Cluster admins can read the cluster's own access key";

/** etcdSnapshotsOf reads a cluster's etcdSnapshots variable. Unset, snapshots are off. */
export function etcdSnapshotsOf(v: unknown): EtcdSnapshotsValue {
  const r = record(v);
  const out: EtcdSnapshotsValue = { enabled: r["enabled"] === true };
  if (r["distributionUpload"] === true) {
    out.distributionUpload = true;
  }
  for (const k of ["target", "schedule", "timeZone"] as const) {
    const s = text(r[k]);
    if (filled(s)) {
      out[k] = s;
    }
  }
  const keep = quantity(r["keep"]);
  if (keep !== undefined) {
    out.keep = keep;
  }
  return out;
}

/** The snapshot settings as typed. */
export interface EtcdSnapshotFields {
  target: string;
  schedule: string;
  timeZone: string;
  keep: string;
  upload: boolean;
}

/** etcdFieldsOf are the fields of a cluster's settings. What it leaves unset is the chart's default. */
export function etcdFieldsOf(v: EtcdSnapshotsValue, zone = browserZone(), inEffect = "UTC"): EtcdSnapshotFields {
  return {
    target: v.target ?? (v.enabled ? volumeTarget : ""),
    schedule: v.schedule ?? defaultEtcdSchedule,
    // What is in effect: inEffect when snapshots name none. Snapshots switched on start in zone.
    timeZone: v.timeZone ?? (v.enabled ? inEffect : zone),
    keep: String(v.keep ?? defaultEtcdKeep),
    upload: v.distributionUpload === true,
  };
}

export type EtcdSnapshotField = "target" | "schedule" | "keep";

/** sameTargetProblem is what snapshots and backups on different targets get: one access key reaches one store. */
export const sameTargetProblem = "Use the backups' target";

/**
 * etcdProblems says, by field, what Kubehenge would refuse. kept is the target set already.
 * backups is the target of the backups that are on, which the snapshots share their access key with.
 */
export function etcdProblems(
  f: EtcdSnapshotFields,
  targets: OfferedTarget[],
  held: { kept?: string | undefined; backups?: string | undefined } = {},
): Partial<Record<EtcdSnapshotField, string>> {
  const p: Partial<Record<EtcdSnapshotField, string>> = {};
  // The backup volume takes no access key, so it shares none with the backups.
  const target = f.target === volumeTarget ? undefined : targetProblem(f.target, targets, held.kept);
  if (target !== undefined) {
    p.target = target;
  } else if (f.target !== volumeTarget && filled(held.backups) && f.target !== held.backups) {
    p.target = sameTargetProblem;
  }
  const schedule = scheduleProblem(f.schedule);
  if (schedule !== undefined) {
    p.schedule = schedule;
  }
  const keep = Number(f.keep);
  if (!/^\d+$/u.test(f.keep) || keep < 1 || keep > maxEtcdKeep) {
    p.keep = `A whole number from 1 to ${maxEtcdKeep}`;
  }
  return p;
}

/** toTarget says whether a chosen target is a bucket, which needs an access key. */
export const toTarget = (target: string): boolean => filled(target) && target !== volumeTarget;

/** etcdSnapshotsVariable is the variable the fields set. No target is the backup volume. */
export const etcdSnapshotsVariable = (f: EtcdSnapshotFields): EtcdSnapshotsValue => ({
  enabled: true,
  ...(toTarget(f.target) ? { target: f.target } : {}),
  schedule: f.schedule.trim(),
  timeZone: f.timeZone,
  keep: Number(f.keep),
  ...(f.upload ? { distributionUpload: true } : {}),
});

/** etcdSnapshotsText sums up a cluster's etcd snapshots. */
export function etcdSnapshotsText(v: EtcdSnapshotsValue, distribution = ""): string {
  if (!v.enabled) {
    return "Off";
  }
  const f = etcdFieldsOf(v);
  const upload = f.upload ? `, plus ${distributionName(distribution)}'s own` : "";
  const to = toTarget(f.target) ? f.target : "the backup volume";
  return `${scheduleText(f.schedule)} (${f.timeZone}), keeps ${f.keep}, to ${to}${upload}`;
}

/** etcdSnapshotsRows is the Options view's row of a cluster's etcd snapshots, where its class offers a target. */
export function etcdSnapshotsRows(c: Cluster, offered: boolean): OptionRow<"etcdSnapshots">[] {
  const v = etcdSnapshotsOf(c.variables["etcdSnapshots"]);
  if (!v.enabled && !offered) {
    return [];
  }
  return [
    {
      label: "etcd snapshots",
      help: "Regular copies of the control plane's database",
      value: etcdSnapshotsText(v, c.distribution),
      group: "Maintenance",
      action: "etcdSnapshots",
      name: "etcd snapshots",
    },
  ];
}

/**
 * withEtcdTarget starts from the target the cluster's backups use, or the one there is, or else the
 * backup volume. A target chosen, the volume too, stays.
 */
export function withEtcdTarget(
  f: EtcdSnapshotFields,
  targets: OfferedTarget[],
  backups: string | undefined,
): EtcdSnapshotFields {
  if (filled(f.target)) {
    return f;
  }
  const chosen = backups !== undefined && targets.some((t) => t.name === backups) ? backups : targets[0]?.name;
  return { ...f, target: chosen ?? volumeTarget };
}

/** EtcdSnapshotFieldset edits a cluster's etcd snapshot settings. problems are those to show. */
export function EtcdSnapshotFieldset({
  value,
  onChange,
  targets,
  problems,
  distribution,
}: {
  value: EtcdSnapshotFields;
  onChange: (f: EtcdSnapshotFields) => void;
  targets: OfferedTarget[];
  problems: Partial<Record<EtcdSnapshotField, string | undefined>>;
  distribution: string;
}): JSX.Element {
  const uploadHintId = useId();
  const update = (patch: Partial<EtcdSnapshotFields>): void => onChange({ ...value, ...patch });
  return (
    <>
      <TargetScheduleFields value={value} update={update} targets={targets} problems={problems} volume />
      <Field label="Snapshots to keep" error={problems.keep}>
        {(id) => (
          <input
            id={id}
            type="number"
            min={1}
            max={maxEtcdKeep}
            value={value.keep}
            onChange={(e) => update({ keep: e.target.value })}
          />
        )}
      </Field>
      {uploadsItself(distribution) && (
        <>
          <label className="check">
            <input
              type="checkbox"
              checked={value.upload}
              aria-describedby={uploadHintId}
              onChange={(e) => update({ upload: e.target.checked })}
            />{" "}
            Also take {distributionName(distribution)} snapshots
          </label>
          <Info about={`${distributionName(distribution)} snapshots`}>
            A shared key also reaches other clusters&apos; backups. {distributionName(distribution)} snapshots are
            unencrypted, restored by hand, and changing this replaces control-plane nodes.
          </Info>
          <p className="hint" id={uploadHintId}>
            {uploadHint}
          </p>
        </>
      )}
    </>
  );
}

/** EtcdSnapshotsDialog switches a cluster's etcd snapshots on or off and changes how they run. */
export function EtcdSnapshotsDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const read = useClasses();
  return (
    <ReadDialog title="Edit etcd snapshots" read={read} onClose={onClose}>
      {(classes) => (
        <EtcdSnapshotsForm
          cluster={c}
          zone={siteZone(classes)}
          targets={classTargets(classes.find((x) => x.name === c.class))}
          classesRead={read}
          onClose={onClose}
        />
      )}
    </ReadDialog>
  );
}

function EtcdSnapshotsForm({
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
  const current = etcdSnapshotsOf(c.variables["etcdSnapshots"]);
  const [enabled, setEnabled] = useState(current.enabled);
  const [typed, setTyped] = useState<EtcdSnapshotFields>(() => etcdFieldsOf(current, zone.start, zone.inEffect));
  const { busy, error, send } = useChange(c, onClose);
  const backups = backupsOf(c.variables["backups"]);
  const fields = withEtcdTarget(typed, targets, backups.enabled ? backups.target : undefined);
  const kept = current.enabled ? current.target : undefined;
  // A cluster already on two targets is refused only once it changes one of them.
  const shared = backups.enabled && fields.target !== kept ? backups.target : undefined;
  const problems = enabled ? etcdProblems(fields, targets, { kept, backups: shared }) : {};
  // The distribution's upload shares the snapshots' settings, so it goes off with them.
  const { distributionUpload: _, ...rest } = current;
  const next: EtcdSnapshotsValue = enabled ? etcdSnapshotsVariable(fields) : { ...rest, enabled: false };
  const before: EtcdSnapshotsValue = current.enabled ? etcdSnapshotsVariable(etcdFieldsOf(current)) : current;
  const changed = JSON.stringify(next) !== JSON.stringify(before);
  return (
    <Dialog
      title="Edit etcd snapshots"
      onClose={onClose}
      onSubmit={() => {
        void send({ variables: { etcdSnapshots: next } });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={busy || !changed || Object.keys(problems).length > 0}>
            {stageLabel}
          </button>
        </>
      }
    >
      <label className="check">
        <input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /> Take etcd snapshots
      </label>
      <Info about="etcd snapshots">{etcdSnapshotsInfo}</Info>
      {enabled && (
        <>
          <EtcdSnapshotFieldset
            value={fields}
            onChange={setTyped}
            targets={targets}
            problems={problems}
            distribution={c.distribution}
          />
          <CredentialField
            label="Access key"
            purpose="backup"
            cluster={c}
            keys={backupKeys}
            hint={backupCredentialHint(
              c.namespace,
              c.name,
              targets.find((t) => t.name === fields.target),
            )}
          />
        </>
      )}
      {current.enabled && !enabled && (
        <p className="warning">Stops snapshots. Existing ones stay and can be restored.</p>
      )}
      <ReadError read={classesRead} />
      <ErrorBox message={error} />
    </Dialog>
  );
}

const when = (iso: string | undefined, zone?: string): string => (iso === undefined ? "" : dateTime(iso, zone));

const poolName = (pool: string): string => pool.replace(/^\/pool\//u, "");

const minorOf = (v: string | undefined): string | undefined => /^v?(?<m>\d+\.\d+)/u.exec(v ?? "")?.groups?.["m"];

/** restoreProblem says why a cluster cannot be restored from a snapshot, as the controller would say it. */
export function restoreProblem(c: Cluster, s: EtcdSnapshot): string | undefined {
  if (filled(s.distribution) && s.distribution !== c.distribution) {
    return `Snapshot is of ${distributionName(s.distribution)}, not ${distributionName(c.distribution)}`;
  }
  const want = minorOf(s.kubernetesVersion);
  const have = minorOf(c.version);
  if (want !== undefined && have !== undefined && want !== have) {
    return `Snapshot is of Kubernetes ${want}, not ${have}`;
  }
  return undefined;
}

/** restoreState says how far a restore or a reset is, in the words of the step it is at. */
export function restoreState(r: EtcdRestoreStatus): { state: Health; text: string } {
  const node = r.node ?? "node";
  switch (r.phase) {
    case "Succeeded": {
      return { state: "ok", text: r.reset === true ? "Recovered" : "Restored" };
    }
    case "Failed": {
      return { state: "error", text: "Failed" };
    }
    case "Preparing": {
      return { state: "progress", text: "Preparing" };
    }
    case "Fetching": {
      return { state: "progress", text: r.reset === true ? `Copying etcd off ${node}` : `Copying snapshot to ${node}` };
    }
    case "Stopping": {
      return { state: "progress", text: "Stopping control plane" };
    }
    case "Restoring": {
      return { state: "progress", text: r.reset === true ? `Resetting etcd on ${node}` : `Restoring etcd on ${node}` };
    }
    case "Starting": {
      return { state: "progress", text: "Starting control plane" };
    }
    case "Replacing": {
      break;
    }
  }
  return { state: "progress", text: "Replacing control-plane nodes" };
}

function snapshotState(v: ClusterEtcdSnapshots, unread: boolean): { state: Health | "idle"; text: string } {
  if (v.condition === undefined) {
    if (!v.enabled) {
      return { state: "idle", text: "Off" };
    }
    // Without a read of the snapshots or their target, none taken is not known.
    if (unread) {
      return { state: "idle", text: "Unknown" };
    }
    return {
      state: "idle",
      text: filled(v.message) ? `${filled(v.target) ? v.target : volumeName} not readable` : "None yet",
    };
  }
  return v.condition.status === "True" ? { state: "ok", text: "Taken" } : { state: "error", text: "Failed" };
}

/** EtcdSnapshotsView lists a cluster's etcd snapshots, takes one and restores from one. */
export function EtcdSnapshotsView({
  cluster: c,
  can,
  onEdit,
}: {
  cluster: Cluster;
  can: boolean;
  onEdit: (a: "etcdSnapshots") => void;
}): JSX.Element {
  const read = usePoll(
    () => api.etcdSnapshots(c.namespace, c.name),
    (d) => (d !== undefined && (d.requested || d.restoring) ? pollRunning : pollIdle),
    { cache: snapshotsCache, key: `${c.namespace}/${c.name}` },
  );
  const { data: v, error, reload } = read;
  const [restoring, setRestoring] = useState<EtcdSnapshot>();
  const [busy, setBusy] = useState(false);
  const [actionError, setActionError] = useState<string>();

  if (!v) {
    return (
      <div className="box">
        <h3>etcd snapshots</h3>
        <ReadError read={read} />
        {!filled(error) && <Skeleton />}
      </div>
    );
  }

  const pool = poolName(c.pool);
  const noRead = error === undefined ? undefined : "Snapshots not read.";
  const noSnapshot = noRead ?? (v.canSnapshot ? undefined : `Taking snapshots needs VM.Allocate on pool ${pool}.`);
  const noRestore = v.canRestore ? undefined : `Download and restore need Sys.Modify on pool ${pool}.`;
  const snapshotWhy = reasonOf(c.blocked, "etcdSnapshot") ?? noSnapshot;
  const take = async (): Promise<void> => {
    setBusy(true);
    setActionError(undefined);
    try {
      await api.takeEtcdSnapshot(c.namespace, c.name);
      await reload();
    } catch (err) {
      setActionError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <>
      <div className="box">
        <h3>etcd snapshots</h3>
        <p className="muted">Restores the cluster's state, not its volumes.</p>
        <SnapshotsSummary cluster={c} view={v} unread={error !== undefined} />
        {v.restore !== undefined && <RestoreState restore={v.restore} snapshots={v.snapshots} />}
        {filled(v.message) && <p className="warning">{v.message}</p>}
        <div className="actions">
          {v.enabled ? (
            <>
              <GateButton
                type="button"
                disabled={busy || v.requested || v.restoring}
                reason={snapshotWhy}
                onClick={() => {
                  void take();
                }}
              >
                {v.requested ? "Taking snapshot…" : "Take snapshot"}
              </GateButton>
              <Reason block={snapshotWhy === undefined ? undefined : { why: snapshotWhy }} />
            </>
          ) : (
            <button type="button" disabled={!can} onClick={() => onEdit("etcdSnapshots")}>
              Set up snapshots…
            </button>
          )}
        </div>
        <ErrorBox message={actionError} />
        <ReadError read={read} />
        {(v.enabled || v.snapshots.length > 0) && (
          <SnapshotsTable cluster={c} view={v} noRestore={noRestore} onRestore={setRestoring} />
        )}
      </div>

      <RemovedSnapshots namespace={c.namespace} />

      {restoring !== undefined && (
        <EtcdRestoreDialog
          cluster={c}
          snapshot={restoring}
          automatic={v.automatic}
          onClose={() => setRestoring(undefined)}
          onDone={() => {
            setRestoring(undefined);
            void reload();
          }}
        />
      )}
    </>
  );
}

function SnapshotsSummary({
  cluster: c,
  view: v,
  unread,
}: {
  cluster: Cluster;
  view: ClusterEtcdSnapshots;
  unread: boolean;
}): JSX.Element {
  if (!v.enabled) {
    return <p>etcd snapshots are off</p>;
  }
  const s = snapshotState(v, unread);
  const zone = etcdFieldsOf(etcdSnapshotsOf(c.variables["etcdSnapshots"])).timeZone;
  return (
    <dl className="summary">
      <dt>Kept on</dt>
      <dd>{filled(v.target) ? v.target : volumeName}</dd>
      <dt>Schedule</dt>
      <dd>{etcdSnapshotsText({ ...etcdSnapshotsOf(c.variables["etcdSnapshots"]), distributionUpload: false })}</dd>
      {v.distributionUpload === true && (
        <>
          <dt>{distributionName(c.distribution)} snapshots</dt>
          <dd>In {c.distribution}-etcd, same schedule in UTC, restored by hand</dd>
        </>
      )}
      <dt>Last taken</dt>
      <dd>
        {v.last === undefined || s.state === "error" ? <Status state={s.state} text={s.text} /> : null}
        {v.last !== undefined && (
          <span className={s.state === "error" ? "muted" : undefined}>
            {s.state === "error" ? " " : ""}
            {when(v.last.time, zone)} ({age(v.last.time)} ago)
          </span>
        )}
        {v.condition?.status === "False" && filled(v.condition.message) && (
          <Detail>
            <Said text={sentence(v.condition.message)} />
          </Detail>
        )}
      </dd>
    </dl>
  );
}

function RestoreState({
  restore: r,
  snapshots,
}: {
  restore: EtcdRestoreStatus;
  snapshots: EtcdSnapshot[];
}): JSX.Element {
  const s = restoreState(r);
  const at = r.finished ?? r.started;
  // By when it was taken, as the table lists it, while the target still holds it.
  const from = snapshots.find((x) => x.name === r.snapshot);
  const before = snapshots.find((x) => x.name === r.before);
  const source =
    r.snapshot === undefined
      ? `to ${r.machine ?? "a control plane"}'s own etcd`
      : `from ${from === undefined ? r.snapshot : `the snapshot of ${when(from.time)}`}`;
  return (
    <dl className="summary">
      <dt>Last restore</dt>
      <dd>
        <Status state={s.state} text={s.text} />
        <span className="muted" title={r.snapshot}>
          {" "}
          {source}
          {filled(r.by) && `, by ${r.by}`}, {when(at)}
        </span>
        {filled(r.message) && (
          <Detail>
            <Said text={sentence(r.message)} />
          </Detail>
        )}
        {filled(r.before) && (
          <div className="hint">
            Undo by restoring {before === undefined ? r.before : `the snapshot of ${when(before.time)}`}
          </div>
        )}
        {filled(r.noBefore) && (
          <div className="hint">
            No snapshot to undo it <Detail>{sentence(r.noBefore)}</Detail>
          </div>
        )}
      </dd>
    </dl>
  );
}

function SnapshotsTable({
  cluster: c,
  view: v,
  noRestore,
  onRestore,
}: {
  cluster: Cluster;
  view: ClusterEtcdSnapshots;
  noRestore: string | undefined;
  onRestore: (s: EtcdSnapshot) => void;
}): JSX.Element {
  return (
    <div className="scroll">
      <table className="grid stack">
        <thead>
          <tr>
            <th>Taken</th>
            <th>Kubernetes</th>
            <th>Revision</th>
            <th>Size</th>
            <th>
              <span className="visually-hidden">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {v.snapshots.length === 0 && (
            <tr>
              <td colSpan={5} className="muted">
                {filled(v.message) ? "Not readable" : "No snapshots yet"}
              </td>
            </tr>
          )}
          {v.snapshots.map((s) => {
            const problem = restoreProblem(c, s);
            return (
              <tr key={s.name}>
                <td title={s.name}>
                  {when(s.time)} <span className="muted">({age(s.time)} ago)</span>
                </td>
                <td data-label="Kubernetes">{s.kubernetesVersion ?? ""}</td>
                <td data-label="Revision">{s.revision ?? ""}</td>
                <td data-label="Size">{s.size === undefined ? "" : bytes(s.size)}</td>
                <td className="row-action">
                  {v.canRestore ? (
                    <a
                      className="button"
                      href={etcdSnapshotURL(c.namespace, c.name, s.name)}
                      download
                      aria-label={`Download ${s.name}`}
                    >
                      Download
                    </a>
                  ) : (
                    <button type="button" disabled title={noRestore} aria-label={`Download ${s.name}`}>
                      Download
                    </button>
                  )}{" "}
                  <GateButton
                    type="button"
                    disabled={!v.canRestore || v.restoring || problem !== undefined}
                    title={noRestore ?? problem ?? (v.restoring ? "Restore running" : undefined)}
                    ariaLabel={`Restore from ${s.name}`}
                    reason={reasonOf(c.blocked, "etcdRestore")}
                    onClick={() => onRestore(s)}
                  >
                    Restore…
                  </GateButton>
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
      {noRestore !== undefined && <p className="muted">{noRestore}</p>}
    </div>
  );
}

/** EtcdRestoreDialog restores a cluster's etcd from a snapshot, or says how to by hand. */
export function EtcdRestoreDialog({
  cluster: c,
  snapshot,
  automatic,
  onClose,
  onDone,
}: {
  cluster: Cluster;
  snapshot: EtcdSnapshot;
  automatic: boolean;
  onClose: () => void;
  onDone: () => void;
}): JSX.Element {
  const [typed, setTyped] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const restore = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await api.restoreEtcd(c.namespace, c.name, { snapshot: snapshot.name, confirm: typed });
      onDone();
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <Dialog
      title={`Restore etcd from ${when(snapshot.time)}`}
      onClose={onClose}
      onSubmit={() => {
        if (automatic) {
          void restore();
        }
      }}
      actions={
        automatic ? (
          <>
            <button type="button" onClick={onClose}>
              Cancel
            </button>
            <button type="submit" className="danger" disabled={busy || typed !== c.name}>
              Restore
            </button>
          </>
        ) : (
          <button type="button" onClick={onClose}>
            Close
          </button>
        )
      }
    >
      <p className="warning">
        Resets every object to the snapshot, losing later changes. Volume data stays.{" "}
        <Info about="restoring etcd">{etcdRestoreUse}</Info>
      </p>
      {automatic ? (
        <>
          <p>Snapshots etcd first, so another restore undoes it.</p>
          <p>
            {c.distribution === "talos"
              ? "Wipes etcd and reboots every control-plane node."
              : "Replaces all control-plane nodes but one."}{" "}
            The API is down until the first one is back.
          </p>
          <Field label="Confirm name" hint={`Type ${c.name}.`}>
            {(id) => <input id={id} value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" />}
          </Field>
        </>
      ) : (
        <RestoreSteps cluster={c} snapshot={snapshot} />
      )}
      <ErrorBox message={error} />
    </Dialog>
  );
}

// RestoreSteps lists the commands that restore the cluster by hand, for a management cluster whose
// controller does not reach the VMs' guest agent.
function RestoreSteps({ cluster: c, snapshot }: { cluster: Cluster; snapshot: EtcdSnapshot }): JSX.Element {
  const read = useOnce(async (): Promise<EtcdRestorePlan> => api.etcdRestorePlan(c.namespace, c.name, snapshot.name));
  const { data: plan, error } = read;
  return (
    <div className="restore-steps">
      <p>
        Run in order. kubectl steps use the management cluster&apos;s kubeconfig.{" "}
        <Info about="restoring by hand">Automatic restore needs the guest agent option in the appliance settings.</Info>
      </p>
      <p>
        <a className="button" href={etcdSnapshotURL(c.namespace, c.name, snapshot.name)} download>
          Download snapshot
        </a>{" "}
        <span className="muted">
          Decrypted{snapshot.size === undefined ? "" : `, ${bytes(snapshot.size)}`}. Holds every Secret, so guard it
          like an admin kubeconfig.
        </span>
      </p>
      <ReadError read={read} />
      {plan === undefined && !filled(error) && <Skeleton rows={2} />}
      {plan !== undefined && <PlanSteps plan={plan} />}
    </div>
  );
}

/** PlanSteps lists the commands of a plan done by hand, each with where it runs. */
export function PlanSteps({ plan }: { plan: EtcdRestorePlan }): JSX.Element {
  return (
    <ol className="steps">
      {plan.steps.map((step) => (
        <li key={step.title}>
          <p>
            {step.title}. <span className="muted">On {step.where}:</span>
          </p>
          <pre className="restore-command" aria-label={step.title}>
            {step.command}
          </pre>
        </li>
      ))}
    </ol>
  );
}
