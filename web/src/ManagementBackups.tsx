import { useState, type JSX, type ReactNode } from "react";

import { api, sendAgain } from "./api";
import { blockOf, GateButton, Reason, reasonOf, Submit } from "./blocked";
import { useDraft } from "./draft";
import { SameHostWarning } from "./ManagementHealth";
import { BackupWarning, ExportBox, RecoverDialog, RecreateDialog, SnapshotKey } from "./ManagementRecovery";
import { Link } from "./router";
import type { Blocked, EtcdSnapshot, ManagementBackups as Backups, ManagementBackupSettings } from "./types";
import {
  dateTime,
  Choice,
  Dialog,
  ErrorBox,
  Field,
  ReadError,
  Status,
  Theirs,
  age,
  bytes,
  errorMessage,
  minPassphrase,
  passphraseMissing,
  passphraseShort,
  pollIdle,
  pollRunning,
  sentence,
  shownNumber,
  typedNumber,
  usePoll,
  useStatePassphrase,
  Toast,
  settingsWrites,
} from "./ui";

const when = (iso: string | undefined): string => (iso === undefined ? "" : dateTime(iso));

const defaults = { everyHours: 6, keep: 28 };
const limits = { everyHours: 168, keep: 500 };

interface EntryErrors {
  every?: string;
  keep?: string;
  keyID?: string;
  secret?: string;
  passphrase?: string;
}

const firstError = (e: EntryErrors): string | undefined => e.every ?? e.keep ?? e.keyID ?? e.secret ?? e.passphrase;

function entryErrors(
  e: {
    everyHours: number;
    keep: number;
    accessKeyID: string;
    secretAccessKey: string;
    passphrase: string;
  },
  keysSet: boolean,
): EntryErrors {
  const out: EntryErrors = {};
  if (e.everyHours < 1 || e.everyHours > limits.everyHours) {
    out.every = `Use 1 to ${limits.everyHours}`;
  }
  if (e.keep < 1 || e.keep > limits.keep) {
    out.keep = `Use 1 to ${limits.keep}`;
  }
  if (!keysSet && e.accessKeyID === "") {
    out.keyID = "Enter the key ID";
  }
  if (!keysSet && e.secretAccessKey === "") {
    out.secret = "Enter the secret key";
  }
  if (e.passphrase !== "" && passphraseShort(e.passphrase)) {
    out.passphrase = `Use at least ${minPassphrase} characters`;
  }
  return out;
}

const recipientText = (s: ManagementBackupSettings | undefined): string => (s?.specRecipients ?? []).join("\n");

const recipientLines = (text: string): string[] =>
  text
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "");

const exportable = (b: Backups, appliance: boolean): boolean =>
  appliance && (b.settings !== undefined || b.volume !== undefined);

export function ManagementBackups({
  blocked,
  targetsEditor,
  busy: busyClusters,
  appliance = false,
}: {
  blocked?: Blocked | undefined;
  targetsEditor?: ReactNode;
  busy?: string[] | undefined;
  appliance?: boolean;
}): JSX.Element {
  const read = usePoll(api.managementBackups, (v) => (v?.taking === true ? pollRunning : pollIdle));
  const { data: b, error, reload } = read;
  const noRead = error === undefined ? undefined : "Backups not read.";
  const snapshotBlock = blockOf(blocked, "managementSnapshot");
  const [editing, setEditing] = useState(false);
  const [busy, setBusy] = useState(false);
  const [actionError, setActionError] = useState<string>();
  const act = async (call: () => Promise<unknown>): Promise<void> => {
    setBusy(true);
    setActionError(undefined);
    try {
      await call();
    } catch (err) {
      setActionError(errorMessage(err));
    } finally {
      await reload();
      setBusy(false);
    }
  };
  if (!b) {
    return (
      <>
        <div className="box">
          <h3>Management cluster etcd</h3>
          {error === undefined ? <p className="loading">Loading…</p> : <ReadError read={read} />}
        </div>
        {targetsEditor}
      </>
    );
  }
  return (
    <>
      {b.volume !== undefined && <VolumeBox volume={b.volume} sameHost={b.summary?.sameHost === true} />}
      <div className="box">
        <h3>Management cluster etcd</h3>
        <BackupWarning
          backups={b}
          setUp={
            offersSetUp(b) ? (
              <button type="button" className="primary" onClick={() => setEditing(true)}>
                Set up backups
              </button>
            ) : undefined
          }
          onChanged={() => {
            void reload();
          }}
        />
        {b.settings === undefined ? (
          <NotSetUp backups={b} onSetUp={() => setEditing(true)} />
        ) : (
          <>
            <StateLine backups={b} settings={b.settings} unread={noRead !== undefined} />
            {b.specsUnstored !== undefined && <SpecsUnstored specs={b.specsUnstored} />}
            {b.lastKey === true && <p className="muted">Using the last key</p>}
            <div className="actions">
              <GateButton
                type="button"
                className="primary"
                disabled={busy || b.taking === true || noRead !== undefined}
                title={noRead}
                reason={snapshotBlock?.why}
                onClick={() => {
                  void act(api.takeManagementSnapshot);
                }}
              >
                Take snapshot
              </GateButton>
              <Reason block={snapshotBlock} />
              <button type="button" disabled={busy} onClick={() => setEditing(true)}>
                Change
              </button>
              <button
                type="button"
                disabled={busy}
                onClick={() => {
                  void act(api.stopManagementBackups);
                }}
              >
                Switch off
              </button>
            </div>
          </>
        )}
        {b.snapshotKey === true && <SnapshotKey />}
        {b.settings !== undefined && noRead !== undefined && <p className="muted">{noRead}</p>}
        <Toast what="Backup action failed" message={actionError} onDismiss={() => setActionError(undefined)} />
        <ReadError read={read} />
      </div>
      {b.settings !== undefined && <Snapshots blocked={blocked} busy={busyClusters} />}
      {targetsEditor}
      {exportable(b, appliance) && (
        <ExportBox
          backups={b}
          onChanged={() => {
            void reload();
          }}
        />
      )}
      {editing && (
        <SetUpDialog
          backups={b}
          onClose={() => setEditing(false)}
          onDone={async () => {
            setEditing(false);
            await reload();
          }}
        />
      )}
    </>
  );
}

export function VolumeBox({
  volume: v,
  sameHost,
}: {
  volume: NonNullable<Backups["volume"]>;
  sameHost: boolean;
}): JSX.Element {
  const [recovering, setRecovering] = useState(false);
  return (
    <div className="box">
      <h3>Backup volume</h3>
      <dl className="summary">
        <dt>Claim</dt>
        <dd className="mono">{v.claim}</dd>
        <dt>Schedule</dt>
        <dd>Every 6 h, newest 28 kept</dd>
        <dt>Last snapshot</dt>
        <dd>
          {v.last === undefined ? (
            <span className="muted">None yet</span>
          ) : (
            <>
              <span className="mono">{v.last.name}</span> <span className="muted">{age(v.last.time)} ago</span>
            </>
          )}
        </dd>
        {v.export !== undefined && (
          <>
            <dt>Export</dt>
            <dd>
              <span className="mono">{v.export.name}</span> <span className="muted">{bytes(v.export.bytes)}</span>
            </dd>
          </>
        )}
        {v.copy !== undefined && (
          <>
            <dt>Appliance copy</dt>
            <dd>
              {v.copy.snapshot === undefined ? (
                <span className="muted">None</span>
              ) : (
                <span className="mono">{v.copy.snapshot}</span>
              )}{" "}
              <span className="muted">
                {bytes(v.copy.bytes)} of {bytes(v.copy.cap)}
              </span>
            </dd>
          </>
        )}
        {v.next !== undefined && (
          <>
            <dt>Next</dt>
            <dd>{when(v.next)}</dd>
          </>
        )}
      </dl>
      {v.error !== undefined && (
        <p className="warning" role="alert">
          <Status state="error" text="Failed" /> {when(v.failed)}: {sentence(v.error)}
        </p>
      )}
      {v.copy?.error !== undefined && <p className="warning">{sentence(v.copy.error)}</p>}
      {sameHost && <SameHostWarning />}
      <div className="actions">
        <button type="button" className="danger" onClick={() => setRecovering(true)}>
          Recover…
        </button>
      </div>
      {recovering && <RecoverDialog onClose={() => setRecovering(false)} />}
    </div>
  );
}

const offersSetUp = (b: Backups): boolean => b.settings === undefined && b.targets.length > 0;

function NotSetUp({ backups: b, onSetUp }: { backups: Backups; onSetUp: () => void }): JSX.Element {
  const state = <Status state={b.volume === undefined ? "warning" : "idle"} text="Off" />;
  if (b.targets.length === 0) {
    return (
      <>
        {state}
        <p className="muted">Add a backup target below.</p>
      </>
    );
  }
  const warned = b.warning !== undefined && b.warning.dismissal === undefined;
  return (
    <div className="state-row">
      {state}
      {!warned && (
        <button type="button" className="primary" onClick={onSetUp}>
          Set up
        </button>
      )}
    </div>
  );
}

function SpecsUnstored({ specs }: { specs: NonNullable<Backups["specsUnstored"]> }): JSX.Element {
  const n = specs.clusters.length;
  return (
    <p className="warning" role="alert">
      {n === 1
        ? sentence(`The spec of 1 cluster is not in the backup target: ${specs.reason}`)
        : sentence(`The specs of ${n} clusters are not in the backup target: ${specs.reason}`)}
    </p>
  );
}

function StateLine({
  backups: b,
  settings: s,
  unread,
}: {
  backups: Backups;
  settings: ManagementBackupSettings;
  unread: boolean;
}): JSX.Element {
  const failed = b.error !== undefined && b.error !== "";
  let state = <Status state="ok" text="On" />;
  if (unread) {
    state = <Status state="idle" text="Unknown" />;
  } else if (b.taking === true) {
    state = <Status state="progress" text="Taking" />;
  } else if (failed) {
    state = <Status state="error" text="Failed" />;
  }
  return (
    <>
      <p className="state-line">
        {state}
        <span>
          Every {s.everyHours} h, newest {s.keep} kept to {s.target}
        </span>
        <span>
          Last snapshot {unread && <span className="muted">unknown</span>}
          {!unread && b.last === undefined && <span className="muted">none yet</span>}
          {!unread && b.last !== undefined && (
            <>
              {when(b.last.time)} <span className="muted">({age(b.last.time)} ago)</span>
            </>
          )}
        </span>
        {b.next !== undefined && b.taking !== true && <span>Next {when(b.next)}</span>}
      </p>
      {failed && <div className="hint message">{sentence(b.error ?? "")}</div>}
    </>
  );
}

export function Snapshots({
  blocked,
  busy,
}: {
  blocked: Blocked | undefined;
  busy: string[] | undefined;
}): JSX.Element {
  const restoreWhy = reasonOf(blocked, "managementRestore");
  const read = usePoll(api.managementSnapshots, pollIdle);
  const { data: v, error } = read;
  const [restoring, setRestoring] = useState<EtcdSnapshot>();
  const [recreating, setRecreating] = useState<EtcdSnapshot>();
  const list = v?.snapshots ?? [];
  let empty = "None yet.";
  if (v === undefined) {
    empty = error === undefined ? "Loading…" : "Unknown";
  }
  return (
    <div className="box scroll">
      <h3>Snapshots in the target</h3>
      <ReadError read={read} />
      <ErrorBox message={v?.error} />
      <table className="grid stack">
        <thead>
          <tr>
            <th>Taken</th>
            <th>Kubernetes</th>
            <th>Size</th>
            <th>
              <span className="visually-hidden">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {list.length === 0 && (
            <tr>
              <td colSpan={4} className="muted">
                {empty}
              </td>
            </tr>
          )}
          {list.map((s) => (
            <tr key={s.name}>
              <td title={s.name}>
                {when(s.time)} <span className="muted">({age(s.time)} ago)</span>
              </td>
              <td data-label="Kubernetes">{s.kubernetesVersion ?? ""}</td>
              <td data-label="Size">{s.size === undefined ? "" : bytes(s.size)}</td>
              <td className="row-action">
                <button
                  type="button"
                  disabled={restoreWhy !== undefined}
                  title={restoreWhy}
                  aria-label={`Restore from ${s.name}`}
                  onClick={() => setRestoring(s)}
                >
                  Restore…
                </button>
                <button
                  type="button"
                  disabled={restoreWhy !== undefined}
                  title={restoreWhy}
                  aria-label={`Recreate from ${s.name}`}
                  onClick={() => setRecreating(s)}
                >
                  Recreate…
                </button>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {restoring !== undefined && (
        <ManagementRestoreDialog snapshot={restoring} busy={busy} onClose={() => setRestoring(undefined)} />
      )}
      {recreating !== undefined && <RecreateDialog snapshot={recreating} onClose={() => setRecreating(undefined)} />}
    </div>
  );
}

function KeyFields({
  taken,
  stored,
  offersTarget,
  own,
  onOwn,
  accessKeyID,
  secretAccessKey,
  errors,
  onID,
  onSecret,
  onTouch,
}: {
  taken: "target" | "stored" | undefined;
  stored: boolean;
  offersTarget: boolean;
  own: boolean;
  onOwn: (own: boolean) => void;
  accessKeyID: string;
  secretAccessKey: string;
  errors: { keyID: string | undefined; secret: string | undefined };
  onID: (v: string) => void;
  onSecret: (v: string) => void;
  onTouch: (k: string) => () => void;
}): JSX.Element {
  const useTarget = (
    <button type="button" onClick={() => onOwn(false)}>
      Use target's key
    </button>
  );
  if (!own && taken !== undefined) {
    return (
      <Field label="Access key">
        {() => (
          <span className="state-row">
            <span className="muted">{taken === "target" ? "Target's key" : "Stored"}</span>
            <button type="button" onClick={() => onOwn(true)}>
              {taken === "target" ? "Use own key" : "Replace"}
            </button>
            {taken === "stored" && offersTarget && useTarget}
          </span>
        )}
      </Field>
    );
  }
  return (
    <>
      <Field label="Access key ID" error={errors.keyID}>
        {(id) => (
          <input
            id={id}
            autoComplete="off"
            placeholder={stored ? "Stored" : undefined}
            value={accessKeyID}
            onChange={(e) => onID(e.target.value)}
            onBlur={onTouch("keyID")}
          />
        )}
      </Field>
      <Field label="Secret access key" hint="Used for management cluster etcd only" error={errors.secret}>
        {(id) => (
          <input
            id={id}
            type="password"
            autoComplete="off"
            placeholder={stored ? "Stored" : undefined}
            value={secretAccessKey}
            onChange={(e) => onSecret(e.target.value)}
            onBlur={onTouch("secret")}
          />
        )}
      </Field>
      {offersTarget && <div className="actions">{useTarget}</div>}
    </>
  );
}

interface KeyChoice {
  taken: "target" | "stored" | undefined;
  stored: boolean;
  offersTarget: boolean;
  own: boolean;
  keep: boolean;
  accessKeyID: string;
  secretAccessKey: string;
  setAccessKeyID: (v: string) => void;
  setSecretAccessKey: (v: string) => void;
  choose: (own: boolean) => void;
  sent: { accessKeyID: string; secretAccessKey: string; useTargetKey: boolean };
}

function useKeyChoice(b: Backups, target: string): KeyChoice {
  const [accessKeyID, setAccessKeyID] = useState("");
  const [secretAccessKey, setSecretAccessKey] = useState("");
  const [own, setOwn] = useState<boolean>();
  const offersTarget = (b.targetKeys ?? []).includes(target);
  const ownStored = b.keysStored && b.followsTarget !== true;
  const followed = b.followsTarget === true && target === b.settings?.target;
  const takesTarget = own === false || (!ownStored && (offersTarget || followed));
  let taken: KeyChoice["taken"] = ownStored ? "stored" : undefined;
  if (takesTarget) {
    taken = "target";
  }
  const typed = own !== false && (accessKeyID !== "" || secretAccessKey !== "");
  return {
    taken,
    stored: ownStored,
    offersTarget,
    own: own === true,
    keep: taken !== undefined && own !== true && !typed,
    accessKeyID,
    secretAccessKey,
    setAccessKeyID,
    setSecretAccessKey,
    choose: (v) => {
      setOwn(v);
      setAccessKeyID("");
      setSecretAccessKey("");
    },
    sent:
      own === false
        ? { accessKeyID: "", secretAccessKey: "", useTargetKey: true }
        : { accessKeyID, secretAccessKey, useTargetKey: false },
  };
}

const formOf = (b: Backups): { target: string; everyHours: number; keep: number; recipients: string } => ({
  target: b.settings?.target ?? (b.targets.length === 1 ? (b.targets[0] ?? "") : ""),
  everyHours: b.settings?.everyHours ?? defaults.everyHours,
  keep: b.settings?.keep ?? defaults.keep,
  recipients: recipientText(b.settings),
});

const keyCount = (n: number): string => {
  if (n === 0) {
    return "None";
  }
  return n === 1 ? "1 key" : `${n} keys`;
};

function SetUpDialog({
  backups: b,
  onClose,
  onDone,
}: {
  backups: Backups;
  onClose: () => void;
  onDone: () => Promise<void>;
}): JSX.Element {
  const s = b.settings;
  const draft = useDraft(formOf(b));
  const { target, everyHours, keep, recipients } = draft.values;
  const { theirs } = draft;
  const key = useKeyChoice(b, target);
  const { accessKeyID, secretAccessKey } = key;
  const [passphrase, setPassphrase] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const ask = useStatePassphrase();
  const errors = entryErrors({ everyHours, keep, accessKeyID, secretAccessKey, passphrase }, key.keep);
  const [touched, setTouched] = useState<ReadonlySet<string>>(new Set());
  const touch = (k: string) => (): void => setTouched((t) => new Set([...t, k]));
  const shown = (k: keyof EntryErrors): string | undefined => (touched.has(k) ? errors[k] : undefined);
  const ready = target !== "" && Object.keys(errors).length === 0 && !passphraseMissing(ask, passphrase);
  const problem: string | undefined = target === "" ? "Choose a target." : firstError(errors);
  const submit = async (): Promise<void> => {
    if (!ready) {
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      const saved = await sendAgain(async () => {
        const newest = await api.managementBackups();
        const merged = draft.check(formOf(newest));
        if (merged === undefined) {
          return false;
        }
        await api.configureManagementBackups(
          {
            target: merged.target,
            everyHours: merged.everyHours,
            keep: merged.keep,
            ...key.sent,
            passphrase,
            specRecipients: recipientLines(merged.recipients),
          },
          newest.settingsStamp,
        );
        return true;
      });
      if (saved) {
        await onDone();
      } else {
        setBusy(false);
      }
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <Dialog
      title={s === undefined ? "Set up etcd backups" : "Change etcd backups"}
      onClose={onClose}
      onSubmit={() => {
        void submit();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} problem={ready ? undefined : (problem ?? true)}>
            Save
          </Submit>
        </>
      }
    >
      <Field label="Target">
        {(id) => <Choice id={id} value={target} options={b.targets} onChoose={(v) => draft.set({ target: v })} />}
      </Field>
      <Theirs value={theirs.target} what={settingsWrites.backups} onUse={() => draft.takeTheirs("target")} />
      <Field label="Hours between backups" error={shown("every")}>
        {(id) => (
          <input
            id={id}
            type="number"
            min={1}
            max={limits.everyHours}
            value={shownNumber(everyHours)}
            onChange={(e) => draft.set({ everyHours: typedNumber(e.target.value) })}
            onBlur={touch("every")}
          />
        )}
      </Field>
      <Theirs
        value={theirs.everyHours === undefined ? undefined : String(theirs.everyHours)}
        what={settingsWrites.backups}
        onUse={() => draft.takeTheirs("everyHours")}
      />
      <Field label="Backups to keep" error={shown("keep")}>
        {(id) => (
          <input
            id={id}
            type="number"
            min={1}
            max={limits.keep}
            value={shownNumber(keep)}
            onChange={(e) => draft.set({ keep: typedNumber(e.target.value) })}
            onBlur={touch("keep")}
          />
        )}
      </Field>
      <Theirs
        value={theirs.keep === undefined ? undefined : String(theirs.keep)}
        what={settingsWrites.backups}
        onUse={() => draft.takeTheirs("keep")}
      />
      <KeyFields
        taken={key.taken}
        stored={key.stored}
        offersTarget={key.offersTarget}
        own={key.own}
        onOwn={(v) => key.choose(v)}
        accessKeyID={accessKeyID}
        secretAccessKey={secretAccessKey}
        errors={{ keyID: shown("keyID"), secret: shown("secret") }}
        onID={(v) => key.setAccessKeyID(v)}
        onSecret={(v) => key.setSecretAccessKey(v)}
        onTouch={touch}
      />
      {ask && (
        <Field
          label="State passphrase"
          error={
            passphrase !== "" && passphraseShort(passphrase) ? `Use at least ${minPassphrase} characters` : undefined
          }
        >
          {(id) => (
            <input
              id={id}
              type="password"
              autoComplete="current-password"
              value={passphrase}
              onChange={(e) => setPassphrase(e.target.value)}
            />
          )}
        </Field>
      )}
      <Field label="Extra age keys" info="Age public keys, one per line. Each key can also decrypt the backups.">
        {(id) => (
          <textarea
            id={id}
            rows={2}
            spellCheck={false}
            autoComplete="off"
            value={recipients}
            onChange={(e) => draft.set({ recipients: e.target.value })}
          />
        )}
      </Field>
      <Theirs
        value={theirs.recipients === undefined ? undefined : keyCount(recipientLines(theirs.recipients).length)}
        what={settingsWrites.backups}
        onUse={() => draft.takeTheirs("recipients")}
      />
      <ErrorBox message={error} />
    </Dialog>
  );
}

export function ManagementRestoreDialog({
  snapshot: s,
  busy: busyNames,
  onClose,
  onStarted,
}: {
  snapshot: EtcdSnapshot;
  busy?: string[] | undefined;
  onClose: () => void;
  onStarted?: () => void;
}): JSX.Element {
  const [passphrase, setPassphrase] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [started, setStarted] = useState(false);
  const [anyway, setAnyway] = useState(false);
  const busyClusters = busyNames ?? [];
  const ask = useStatePassphrase();
  const short = (ask && passphraseShort(passphrase)) || (busyClusters.length > 0 && !anyway);
  const submit = async (): Promise<void> => {
    if (short) {
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      await api.restoreManagement(s.name, passphrase, anyway);
      if (onStarted === undefined) {
        setStarted(true);
      } else {
        onStarted();
      }
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  if (started) {
    return (
      <Dialog
        title="Restoring etcd"
        onClose={onClose}
        actions={
          <button type="button" className="primary" onClick={onClose}>
            Done
          </button>
        }
      >
        <p>
          Started. <Link to="/runs/management-cluster">Follow the run</Link>.
        </p>
      </Dialog>
    );
  }
  return (
    <Dialog
      title="Restore etcd snapshot"
      onClose={onClose}
      onSubmit={() => {
        void submit();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="danger" disabled={busy || short}>
            Restore
          </button>
        </>
      }
    >
      <p className="warning">
        Wipes etcd on every control-plane node and restores it to {when(s.time)}. Clusters and every change since go
        back to then.
      </p>
      {busyClusters.length > 0 && (
        <>
          <p className="warning">Busy clusters: {busyClusters.join(", ")}. They lose their changes.</p>
          <label>
            <input type="checkbox" checked={anyway} onChange={(e) => setAnyway(e.target.checked)} /> Restore anyway
          </label>
        </>
      )}
      {ask && (
        <Field label="State passphrase">
          {(id) => (
            <input
              id={id}
              type="password"
              autoComplete="current-password"
              value={passphrase}
              onChange={(e) => setPassphrase(e.target.value)}
            />
          )}
        </Field>
      )}
      <ErrorBox message={error} />
    </Dialog>
  );
}
