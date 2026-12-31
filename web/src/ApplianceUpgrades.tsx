import { useEffect, useRef, useState, type JSX } from "react";

import { api } from "./api";
import { interfaceRestarts } from "./consequences";
import { AutomaticManagement } from "./ManagementUpgrade";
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
  Toast,
} from "./ui";
import { oneOf } from "./values";

const policies: readonly UpgradePolicy[] = ["off", "keep-machines", "patch"];

// Releases come out seldom, so they are looked for once a minute while no upgrade is under way.
const pollReleases = 60_000;

const hoursPerDay = 24;

// series names the releases the automatic policies follow from an installed version: 0.1.x.
function series(version: string): string {
  const [major, minor] = version.replace(/^v/u, "").split(".");
  if (major === undefined || minor === undefined || !/^\d+$/u.test(major) || !/^\d+$/u.test(minor)) {
    return "";
  }
  return ` (${major}.${minor}.x)`;
}

// upgradeStages names the updater's steps with where the upgrade stands: those before its step are
// done, and those after wait. The step is the last one the updater wrote, which stays while the
// interface is away for its restart.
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

// useReloadOnNewVersion loads the page again once the interface answers as another version than the
// one this page first saw, so the top bar and everything else on it are the new release's.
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

// ApplianceUpgrades is the appliance's own release: the installed version, whether a newer one is
// out with the action to install it beside them, and the settings that install it by itself. Only
// releases signed by Kubehenge's release key are offered, and never an older one.
export function ApplianceUpgrades(): JSX.Element {
  // The release asked for, and when, until the updater reports on it.
  const [asked, setAsked] = useState<Asked>();
  // An upgrade under way is followed closely.
  const read = usePoll(api.upgrades, (d) =>
    d?.status?.state === "updating" || d?.checking === true || (asked !== undefined && d?.version !== asked.version)
      ? pollRunning
      : pollReleases,
  );
  const { data, error } = read;
  useReloadOnNewVersion(data?.version);
  if (data?.appliance === false) {
    // Outside the appliance nothing upgrades Kubehenge, for good.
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
  const save = async (settings: Upgrades["settings"]): Promise<void> => {
    setSaved(await run(() => api.upgradeSettings(settings)));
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
          onSave={(settings) => {
            void save(settings);
          }}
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

// ReleaseWarnings says why a release waits for a click, and what is wrong with the index.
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

// ReleaseState says what the release check found: a fault when it failed, with when it last looked
// and a way to look again.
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

// UpgradeRun follows an upgrade step by step, as long as it takes.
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

// LastUpgrade is how the last upgrade ended: in the result when it worked, and as a failure with
// the step it failed in and the release that serves again when it did not.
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
          <option value="off">Off</option>
          <option value="keep-machines">Patches without rebuilds{series(version)}</option>
          <option value="patch">All patches{series(version)}</option>
        </select>
      )}
    </Field>
  );
}

// SetupUpgrades offers the automatic upgrades during set-up, saved as soon as chosen.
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
      await api.upgradeSettings({ ...data.settings, policy, timeZone: browserZone() });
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
  settings: Upgrades["settings"];
  management: Upgrades["management"];
  busy: boolean;
  onSave: (settings: Upgrades["settings"]) => void;
  onManagementChanged: () => Promise<void>;
}): JSX.Element {
  // The hour is the management cluster's too once it follows Kubehenge's upgrades on its own.
  const timed = settings.policy !== "off" || management?.on === true;
  // Switched on from nothing timed, the hour starts out in the browser's time zone.
  const timeZone = (): string => (timed ? settings.timeZone : browserZone());
  return (
    <div className="settings-rows">
      <PolicyField
        version={version}
        policy={settings.policy}
        disabled={busy}
        onChange={(policy) => onSave({ ...settings, policy, timeZone: timeZone() })}
      />
      {timed && (
        <>
          <Field label="Hour">
            {(id) => (
              <select
                id={id}
                value={settings.hour}
                disabled={busy}
                onChange={(e) => onSave({ ...settings, hour: Number(e.target.value) })}
              >
                {Array.from({ length: hoursPerDay }, (_, h) => (
                  <option key={h} value={h}>
                    {String(h).padStart(2, "0")}:00
                  </option>
                ))}
              </select>
            )}
          </Field>
          <Field label="Time zone">
            {(id) => (
              <select
                id={id}
                value={settings.timeZone}
                disabled={busy}
                onChange={(e) => onSave({ ...settings, timeZone: e.target.value })}
              >
                {timeZones(settings.timeZone).map((z) => (
                  <option key={z} value={z}>
                    {z}
                  </option>
                ))}
              </select>
            )}
          </Field>
        </>
      )}
      {management && (
        <AutomaticManagement
          management={management}
          hour={settings.hour}
          timeZone={timeZone()}
          onChanged={async () => {
            if (!timed && !management.on) {
              onSave({ ...settings, timeZone: timeZone() });
            }
            await onManagementChanged();
          }}
        />
      )}
    </div>
  );
}
