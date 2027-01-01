import { useEffect, useRef, useState, type JSX } from "react";

import { api, sendAgain } from "./api";
import { Submit } from "./blocked";
import { interfaceRestarts } from "./consequences";
import { sameValue, useDraft } from "./draft";
import { AutomaticManagement, LeaveGuard, useManagementSwitch } from "./ManagementUpgrade";
import { RunStages, type Stage } from "./RunStages";
import type { UpgradePolicy, Upgrades } from "./types";
import {
  BreakableText,
  Dialog,
  Elapsed,
  ErrorBox,
  Field,
  Status,
  browserZone,
  dateTime,
  errorMessage,
  filled,
  pollRunning,
  readableDurations,
  timeOnly,
  timeZones,
  usePoll,
  Skeleton,
  ReadError,
  Theirs,
  Toast,
  settingsWrites,
} from "./ui";
import { oneOf } from "./values";

const policies: readonly UpgradePolicy[] = ["off", "keep-machines", "patch"];

export const pollReleases = 60_000;

const hoursPerDay = 24;

const hourLabel = (h: number): string => `${String(h).padStart(2, "0")}:00`;

type Settings = Upgrades["settings"];

type Change = (newest: Upgrades) => Settings | undefined;

interface Automatic {
  settings: Settings;
  management?: Upgrades["management"] | undefined;
}

const timed = (u: Automatic): boolean => u.settings.policy !== "off" || u.management?.on === true;

const shownSettings = (u: Automatic): Settings => (timed(u) ? u.settings : { ...u.settings, timeZone: browserZone() });

async function writeSettings(change: Change): Promise<boolean> {
  return sendAgain(async () => {
    const newest = await api.upgrades();
    const settings = change(newest);
    if (settings === undefined) {
      return false;
    }
    await api.upgradeSettings(settings, newest.settingsStamp);
    return true;
  });
}

function series(version: string): string {
  const [major, minor] = version.replace(/^v/u, "").split(".");
  if (major === undefined || minor === undefined || !/^\d+$/u.test(major) || !/^\d+$/u.test(minor)) {
    return "";
  }
  return ` (${major}.${minor}.x)`;
}

export function policyLabel(policy: UpgradePolicy, version: string): string {
  const named = { off: "Off", "keep-machines": "Patches without rebuilds", patch: "All patches" }[policy];
  return policy === "off" ? named : `${named}${series(version)}`;
}

function upgradeStages(steps: string[], step: string | undefined, away: boolean): Stage[] {
  const at = Math.max(0, steps.indexOf(step ?? ""));
  return steps.map((name, i) => {
    if (i < at) {
      return { name, state: "done" };
    }
    if (i === at) {
      return away ? { name, state: "running", note: "Waiting for the interface" } : { name, state: "running" };
    }
    return { name, state: "waiting" };
  });
}

function useReloadOnNewVersion(version: string | undefined): void {
  const seen = useRef<string>(undefined);
  useEffect(() => {
    if (version === undefined) {
      return;
    }
    seen.current ??= version;
    if (seen.current !== version) {
      window.location.reload();
    }
  }, [version]);
}

export function ApplianceUpgrades(): JSX.Element {
  const [asked, setAsked] = useState<Asked>();
  const read = usePoll(api.upgrades, (d) =>
    d?.status?.state === "updating" || d?.checking === true || (asked !== undefined && d?.version !== asked.version)
      ? pollRunning
      : pollReleases,
  );
  const { data, error } = read;
  useReloadOnNewVersion(data?.version);
  if (data?.appliance === false) {
    return (
      <div className="box">
        <h3>Kubehenge</h3>
        <Status state="idle" text="Not on an appliance" />
      </div>
    );
  }
  if (!data) {
    return (
      <div className="box">
        <h3>Kubehenge</h3>
        <ReadError read={read} />
        {!filled(error) && <Skeleton rows={2} />}
      </div>
    );
  }
  return <Release data={data} away={error !== undefined} asked={asked} onAsked={setAsked} reload={read.reload} />;
}

interface Asked {
  version: string;
  at: string;
}

function Release({
  data,
  away,
  asked,
  onAsked,
  reload,
}: {
  data: Upgrades;
  away: boolean;
  asked: Asked | undefined;
  onAsked: (a: Asked) => void;
  reload: () => Promise<void>;
}): JSX.Element {
  const [busy, setBusy] = useState(false);
  const [actionError, setActionError] = useState<string>();
  const [saved, setSaved] = useState(false);
  const [confirming, setConfirming] = useState<string>();
  const updating = data.status?.state === "updating";
  const waiting =
    asked !== undefined && !updating && data.status?.to !== asked.version && data.version !== asked.version;
  const upgrading = updating || waiting;

  const run = async (f: () => Promise<unknown>): Promise<boolean> => {
    setBusy(true);
    setActionError(undefined);
    setSaved(false);
    try {
      await f();
      await reload();
      return true;
    } catch (err) {
      setActionError(errorMessage(err));
      return false;
    } finally {
      setBusy(false);
    }
  };
  const save = async (change: Change): Promise<boolean> => {
    let written = false;
    const ok = await run(async () => {
      written = await writeSettings(change);
    });
    setSaved(ok && written);
    return ok && written;
  };
  const upgrade = async (to: string): Promise<void> => {
    if (await run(() => api.upgrade(to))) {
      onAsked({ version: to, at: new Date().toISOString() });
    }
  };

  return (
    <>
      <ReleaseBox
        data={data}
        away={away}
        asked={asked}
        upgrading={upgrading}
        busy={busy}
        actionError={actionError}
        onCheck={() => {
          void run(() => Promise.resolve());
        }}
        onUpgrade={setConfirming}
      />
      <div className="box">
        <h3>
          Automatic upgrades <output className="saved">{saved ? "Saved" : ""}</output>
        </h3>
        <ErrorBox message={data.settingsError} />
        <AutomaticUpgrades
          version={data.version}
          settings={data.settings}
          management={data.management}
          busy={busy}
          onSave={save}
          onManagementChanged={reload}
        />
      </div>
      {confirming !== undefined && (
        <UpgradeConfirm
          version={confirming}
          onClose={() => setConfirming(undefined)}
          onConfirm={() => {
            setConfirming(undefined);
            void upgrade(confirming);
          }}
        />
      )}
    </>
  );
}

function ReleaseBox({
  data,
  away,
  asked,
  upgrading,
  busy,
  actionError,
  onCheck,
  onUpgrade,
}: {
  data: Upgrades;
  away: boolean;
  asked: Asked | undefined;
  upgrading: boolean;
  busy: boolean;
  actionError: string | undefined;
  onCheck: () => void;
  onUpgrade: (version: string) => void;
}): JSX.Element {
  const newest = data.available.at(-1);
  const updating = data.status?.state === "updating";
  const retry = data.status?.state === "failed" && data.status.to === newest;
  return (
    <div className="box release">
      <h3>Kubehenge</h3>
      <div className="release-head">
        <div className="release-version">
          <span className="release-label">Installed</span>
          <span className="release-number">{data.version}</span>
        </div>
        <div className="release-state">
          <ReleaseState upgrades={data} upgrading={upgrading} busy={busy} onCheck={onCheck} />
        </div>
        {newest !== undefined && !upgrading && (
          <button
            type="button"
            className={retry ? undefined : "primary"}
            disabled={busy}
            onClick={() => onUpgrade(newest)}
          >
            {retry ? "Try again" : `Upgrade to ${newest}`}
          </button>
        )}
      </div>
      {upgrading ? (
        <UpgradeRun
          upgrades={data}
          to={asked?.version ?? data.status?.to ?? newest}
          since={updating && data.status ? data.status.time : (asked?.at ?? data.status?.time ?? "")}
          away={away}
        />
      ) : (
        <LastUpgrade upgrades={data} />
      )}
      <ReleaseWarnings held={upgrading ? undefined : data.rebuilds} index={data.warning} />
      <Toast what="Upgrade action failed" message={actionError} />
    </div>
  );
}

function ReleaseWarnings({ held, index }: { held: string | undefined; index: string | undefined }): JSX.Element {
  return (
    <>
      {held !== undefined && (
        <p className="hint-warning">Upgrading to {held} may rebuild cluster machines, so it waits.</p>
      )}
      {index !== undefined && <p className="hint-warning">{index}</p>}
    </>
  );
}

function UpgradeConfirm({
  version,
  onClose,
  onConfirm,
}: {
  version: string;
  onClose: () => void;
  onConfirm: () => void;
}): JSX.Element {
  return (
    <Dialog
      title={`Upgrade Kubehenge to ${version}`}
      onClose={onClose}
      onSubmit={onConfirm}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary">
            Upgrade
          </button>
        </>
      }
    >
      <p>{interfaceRestarts}</p>
    </Dialog>
  );
}

function ReleaseState({
  upgrades: u,
  upgrading,
  busy,
  onCheck,
}: {
  upgrades: Upgrades;
  upgrading: boolean;
  busy: boolean;
  onCheck: () => void;
}): JSX.Element | null {
  if (upgrading) {
    return null;
  }
  const checked = filled(u.checked) ? <span className="muted release-time">Checked {timeOnly(u.checked)}</span> : null;
  if (u.checking === true) {
    return <Status state="progress" text="Checking" />;
  }
  if (filled(u.error)) {
    return (
      <>
        <Status state="error" text="Check failed" />
        {checked}
        <button type="button" disabled={busy} onClick={onCheck}>
          Check again
        </button>
        <div className="release-reason">
          <BreakableText text={u.error} />
        </div>
      </>
    );
  }
  const newest = u.available.at(-1);
  if (newest === undefined) {
    return (
      <>
        <Status state="ok" text="Up to date" />
        {checked}
      </>
    );
  }
  return (
    <>
      <strong className="release-new">{newest} available</strong>
      {checked}
      {u.available.length > 1 && (
        <details className="detail release-list">
          <summary>All {u.available.length} newer</summary>
          <ul>
            {u.available.toReversed().map((v) => (
              <li key={v}>{v}</li>
            ))}
          </ul>
        </details>
      )}
    </>
  );
}

function UpgradeRun({
  upgrades: u,
  to,
  since,
  away,
}: {
  upgrades: Upgrades;
  to: string | undefined;
  since: string;
  away: boolean;
}): JSX.Element {
  return (
    <div className="upgrade-run">
      <div className="run-head">
        <Status state="progress" text={to === undefined ? "Upgrading" : `Upgrading to ${to}`} />
        {filled(since) && <Elapsed since={since} />}
      </div>
      <RunStages label="Upgrade steps" stages={upgradeStages(u.steps ?? [], u.status?.step, away)} />
    </div>
  );
}

function LastUpgrade({ upgrades: u }: { upgrades: Upgrades }): JSX.Element | null {
  const s = u.status;
  if (s?.state === "succeeded") {
    return (
      <p className="last-upgrade">
        <Status state="ok" text={`Upgraded from ${s.from ?? "an earlier release"}`} />{" "}
        <span className="muted release-time">{dateTime(s.time)}</span>
      </p>
    );
  }
  if (s?.state !== "failed") {
    return null;
  }
  const reason = filled(s.error) ? readableDurations(s.error.replace(/; rolled back to [^;]*$/u, "")) : undefined;
  return (
    <div className="error failure" role="alert">
      <div className="failure-head">
        <Status state="error" text={filled(s.to) ? `Upgrade to ${s.to} failed` : "Upgrade failed"} />
        <span className="release-time">{dateTime(s.time)}</span>
      </div>
      <p>
        {s.rolledBack === true ? `Rolled back to ${s.from ?? "the earlier release"}.` : null}
        {filled(s.step) ? ` Failed at: ${s.step}` : null}
      </p>
      {reason !== undefined && (
        <div className="detail-text">
          <BreakableText text={reason} />
        </div>
      )}
    </div>
  );
}

function PolicyField({
  info = "Installs once a day at the chosen hour. The interface restarts briefly.",
  version,
  policy,
  disabled,
  onChange,
}: {
  info?: string;
  version: string;
  policy: UpgradePolicy;
  disabled: boolean;
  onChange: (policy: UpgradePolicy) => void;
}): JSX.Element {
  return (
    <Field label="Kubehenge" info={info}>
      {(id) => (
        <select
          id={id}
          value={policy}
          disabled={disabled}
          onChange={(e) => {
            const chosen = e.target.value;
            if (oneOf(policies, chosen)) {
              onChange(chosen);
            }
          }}
        >
          {policies.map((p) => (
            <option key={p} value={p}>
              {policyLabel(p, version)}
            </option>
          ))}
        </select>
      )}
    </Field>
  );
}

export function SetupUpgrades(): JSX.Element {
  const read = usePoll(api.upgrades, pollReleases);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const { data } = read;
  if (data?.appliance !== true) {
    return <ReadError read={read} />;
  }
  const save = async (policy: UpgradePolicy): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await writeSettings((newest) => ({ ...newest.settings, policy, timeZone: browserZone() }));
      await read.reload();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <>
      <PolicyField
        info="Installs once a day at 03:00 unless changed in Administration. The interface restarts briefly."
        version={data.version}
        policy={data.settings.policy}
        disabled={busy}
        onChange={(policy) => {
          void save(policy);
        }}
      />
      <ErrorBox message={error} />
    </>
  );
}

function AutomaticUpgrades({
  version,
  settings,
  management,
  busy,
  onSave,
  onManagementChanged,
}: {
  version: string;
  settings: Settings;
  management: Upgrades["management"];
  busy: boolean;
  onSave: (change: Change) => Promise<boolean>;
  onManagementChanged: () => Promise<void>;
}): JSX.Element {
  const saved = shownSettings({ settings, management });
  const draft = useDraft(saved);
  const { values, theirs } = draft;
  const switched = useManagementSwitch(management);
  const scheduled = values.policy !== "off" || switched.on;
  const typed = !sameValue(values, saved);
  const save = async (): Promise<void> => {
    const first = switched.switching && switched.on && !timed({ settings, management });
    if (typed || first) {
      if (!(await onSave((newest) => draft.check(shownSettings(newest))))) {
        return;
      }
      draft.reset();
    }
    if (switched.switching) {
      await switched.apply(onManagementChanged);
    }
  };
  return (
    <div className="settings-rows">
      <PolicyField
        version={version}
        policy={values.policy}
        disabled={busy}
        onChange={(policy) => draft.set({ policy })}
      />
      <Theirs
        value={theirs.policy && policyLabel(theirs.policy, version)}
        what={settingsWrites.upgrades}
        onUse={() => draft.takeTheirs("policy")}
      />
      {scheduled && (
        <>
          <Field label="Hour">
            {(id) => (
              <select
                id={id}
                value={values.hour}
                disabled={busy}
                onChange={(e) => draft.set({ hour: Number(e.target.value) })}
              >
                {Array.from({ length: hoursPerDay }, (_, h) => (
                  <option key={h} value={h}>
                    {hourLabel(h)}
                  </option>
                ))}
              </select>
            )}
          </Field>
          <Theirs
            value={theirs.hour === undefined ? undefined : hourLabel(theirs.hour)}
            what={settingsWrites.upgrades}
            onUse={() => draft.takeTheirs("hour")}
          />
          <Field label="Upgrade time zone">
            {(id) => (
              <select
                id={id}
                value={values.timeZone}
                disabled={busy}
                onChange={(e) => draft.set({ timeZone: e.target.value })}
              >
                {timeZones(values.timeZone).map((z) => (
                  <option key={z} value={z}>
                    {z}
                  </option>
                ))}
              </select>
            )}
          </Field>
          <Theirs value={theirs.timeZone} what={settingsWrites.upgrades} onUse={() => draft.takeTheirs("timeZone")} />
        </>
      )}
      {management && (
        <AutomaticManagement
          management={management}
          hour={settings.hour}
          timeZone={saved.timeZone}
          draft={switched}
          onChanged={onManagementChanged}
        />
      )}
      <div className="actions">
        <Submit
          type="button"
          busy={busy || switched.busy}
          unchanged={!typed && !switched.switching}
          problem={switched.problem}
          onClick={() => {
            void save();
          }}
        >
          Save
        </Submit>
      </div>
      <LeaveGuard held={typed || switched.switching} />
    </div>
  );
}
