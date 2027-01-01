import { useState, type JSX } from "react";

import { Submit } from "./blocked";
import { upgradedInPlace } from "./consequences";
import type { Cluster, ClusterClass } from "./types";
import {
  Dialog,
  ErrorBox,
  Field,
  Info,
  ReadError,
  type SiteZone,
  browserZone,
  stageLabel,
  ZoneField,
  zoneProblem,
  useChange,
  useClasses,
  ReadDialog,
  siteZone,
  weekdays,
  type Poll,
} from "./ui";
import { oneOf, quantities, quantity, record, text, texts } from "./values";

export const upgradeModes = ["off", "patch", "minor"] as const;
export type UpgradeMode = (typeof upgradeModes)[number];

export interface UpgradePolicy {
  mode?: UpgradeMode | undefined;
  /**
   * The nodes move to new builds of their VM template inside the window, or on Talos to the newest
   * patch release of their Talos minor version. Unset means on.
   */
  nodeImages?: boolean | undefined;
  window?:
    | {
        weekdays?: string[] | undefined;
        monthDays?: number[] | undefined;
        start?: string | undefined;
        durationMinutes?: number | undefined;
        timeZone?: string | undefined;
      }
    | undefined;
}

/** upgradePolicy reads a cluster's upgrades variable. */
export function upgradePolicy(v: unknown): UpgradePolicy {
  const p = record(v);
  const { mode, nodeImages } = p;
  const w = record(p["window"]);
  return {
    mode: oneOf(upgradeModes, mode) ? mode : undefined,
    nodeImages: typeof nodeImages === "boolean" ? nodeImages : undefined,
    window: {
      weekdays: texts(w["weekdays"]),
      monthDays: quantities(w["monthDays"]),
      start: text(w["start"]),
      durationMinutes: quantity(w["durationMinutes"]),
      timeZone: text(w["timeZone"]),
    },
  };
}

/** The window a policy names none of: every day from 02:00 for four hours. */
export const defaultStart = "02:00";
export const defaultMinutes = 240;

const minutesPerHour = 60;
const hoursPerDay = 24;
const lastMonthDay = 31;
// Windows are whole half hours, from one half hour to a day.
const stepMinutes = 30;
const shortestHours = 0.5;

/** refreshesNodes tells whether a policy moves the nodes to new template builds, or Talos patch releases: on unless it says off. */
export const refreshesNodes = (p: UpgradePolicy): boolean => p.nodeImages !== false;

// Talos nodes take their updates as Talos patch releases, upgraded in place, where the others are
// replaced with clones of new template builds.
const nodeUpdates = (distribution: string): string =>
  distribution === "talos" ? "Talos patch releases" : "node images";

/** ModeSelect chooses an automatic upgrade policy's mode, for the dialog and the create wizard. */
export function ModeSelect({
  id,
  value,
  onChange,
}: {
  id: string;
  value: UpgradeMode;
  onChange: (m: UpgradeMode) => void;
}): JSX.Element {
  return (
    <select
      id={id}
      value={value}
      onChange={(e) => {
        const chosen = e.target.value;
        if (oneOf(upgradeModes, chosen)) {
          onChange(chosen);
        }
      }}
    >
      <option value="off">Off</option>
      <option value="patch">Patch releases</option>
      <option value="minor">Patch and minor releases</option>
    </select>
  );
}

/** inZone is a policy whose window names the zone it runs in: its own, else zone, the site's. */
export const inZone = (p: UpgradePolicy, zone: string | undefined): UpgradePolicy => {
  const own = p.window?.timeZone ?? "";
  return zone === undefined ? p : { ...p, window: { ...p.window, timeZone: own === "" ? zone : own } };
};

// describe says in words when a policy upgrades a cluster, and moves its nodes to new template
// builds, or Talos patch releases, when nodeImages says the cluster's nodes may be.
export function describe(p: UpgradePolicy, nodeImages = false, distribution = ""): string {
  const upgrades = p.mode !== undefined && p.mode !== "off";
  if (!upgrades && !nodeImages) {
    return "Off";
  }
  const w = p.window ?? {};
  const monthDays = w.monthDays ?? [];
  const days = [
    ...(w.weekdays && w.weekdays.length > 0 ? [w.weekdays.join(", ")] : []),
    ...(monthDays.length > 0 ? [`day ${monthDays.join(", ")}`] : []),
  ];
  const hours = (w.durationMinutes ?? defaultMinutes) / minutesPerHour;
  // Beside Talos's own releases, Kubernetes' are named as such.
  const kubernetes = `${distribution === "talos" ? "Kubernetes " : ""}${p.mode === "patch" ? "patch releases" : "patch and minor releases"}`;
  const phrase = [...(upgrades ? [kubernetes] : []), ...(nodeImages ? [nodeUpdates(distribution)] : [])].join(" and ");
  const what = phrase.charAt(0).toUpperCase() + phrase.slice(1);
  const when = days.length > 0 ? days.join(" and ") : "daily";
  const zone = w.timeZone ?? "UTC";
  return `${what}, ${when} ${w.start ?? defaultStart} for ${hours} h${zone === "" ? "" : ` ${zone}`}`;
}

const splitDays = (monthDays: string): string[] => monthDays.split(/[\s,]+/u).filter(Boolean);

// windowProblems checks a window as the class's schema will: days 1 to 31, 30 minutes to a day.
export function windowProblems(monthDays: string, hours: string): { monthDays?: string; hours?: string } {
  const p: { monthDays?: string; hours?: string } = {};
  if (splitDays(monthDays).some((d) => !/^\d+$/u.test(d) || Number(d) < 1 || Number(d) > lastMonthDay)) {
    p.monthDays = "Enter days from 1 to 31";
  }
  const h = Number(hours);
  if (hours.trim() === "" || !(h >= shortestHours && h <= hoursPerDay) || (h * minutesPerHour) % stepMinutes !== 0) {
    p.hours = "Enter 0.5 to 24 hours, in half hours";
  }
  return p;
}

// PolicyFields are the dialog's fields, as typed.
interface PolicyFields {
  mode: UpgradeMode;
  nodeImages: boolean;
  days: string[];
  monthDays: string;
  start: string;
  hours: string;
  timeZone: string;
}

export function fieldsOf(current: UpgradePolicy, zone = browserZone(), inEffect = "UTC"): PolicyFields {
  const w = current.window ?? {};
  const nodeImages = refreshesNodes(current);
  const active = (current.mode !== undefined && current.mode !== "off") || nodeImages;
  return {
    mode: current.mode ?? "off",
    nodeImages,
    days: w.weekdays ?? [],
    monthDays: (w.monthDays ?? []).join(", "),
    start: w.start ?? defaultStart,
    hours: String((w.durationMinutes ?? defaultMinutes) / minutesPerHour),
    // What is in effect: inEffect when a policy names none. A new policy starts in zone.
    timeZone: w.timeZone ?? (active ? inEffect : zone),
  };
}

// windowed tells whether the fields need a window: something happens in it.
const windowed = (f: Pick<PolicyFields, "mode" | "nodeImages">): boolean => f.mode !== "off" || f.nodeImages;

// policyOf is the policy the fields save. nodeImages is written only when off, as on is the default.
function policyOf(f: PolicyFields): UpgradePolicy {
  const off = f.nodeImages ? {} : { nodeImages: false };
  if (!windowed(f)) {
    return { mode: "off", ...off };
  }
  const window: NonNullable<UpgradePolicy["window"]> = {
    start: f.start,
    durationMinutes: Math.round(Number(f.hours) * minutesPerHour),
    timeZone: f.timeZone,
  };
  if (f.days.length > 0) {
    window.weekdays = weekdays.filter((d) => f.days.includes(d));
  }
  const md = splitDays(f.monthDays).map(Number);
  if (md.length > 0) {
    window.monthDays = md;
  }
  return { mode: f.mode, ...off, window };
}

export function UpgradesDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const read = useClasses();
  return (
    <ReadDialog title="Edit automatic upgrades" read={read} onClose={onClose}>
      {(classes) => <UpgradesForm cluster={c} zone={siteZone(classes)} classesRead={read} onClose={onClose} />}
    </ReadDialog>
  );
}

function UpgradesForm({
  cluster: c,
  zone,
  classesRead,
  onClose,
}: {
  cluster: Cluster;
  zone: SiteZone;
  classesRead: Poll<ClusterClass[]>;
  onClose: () => void;
}): JSX.Element {
  const initial = fieldsOf(upgradePolicy(c.variables["upgrades"]), zone.start, zone.inEffect);
  const talos = c.distribution === "talos";
  const [mode, setMode] = useState<UpgradeMode>(initial.mode);
  const [nodeImages, setNodeImages] = useState(initial.nodeImages);
  const [days, setDays] = useState<string[]>(initial.days);
  const [monthDays, setMonthDays] = useState(initial.monthDays);
  const [start, setStart] = useState(initial.start);
  const [hours, setHours] = useState(initial.hours);
  const [timeZone, setTimeZone] = useState(initial.timeZone);
  const { busy, error, send } = useChange(c, onClose);
  const withWindow = windowed({ mode, nodeImages });
  const problems: { monthDays?: string; hours?: string; timeZone?: string } = withWindow
    ? { ...windowProblems(monthDays, hours) }
    : {};
  const badZone = zoneProblem(timeZone);
  if (withWindow && badZone !== undefined) {
    problems.timeZone = badZone;
  }
  const policy = (): UpgradePolicy => policyOf({ mode, nodeImages, days, monthDays, start, hours, timeZone });
  const changed = JSON.stringify(policy()) !== JSON.stringify(policyOf(initial));

  const save = async (): Promise<void> => send({ variables: { upgrades: policy() } });

  return (
    <Dialog
      title="Edit automatic upgrades"
      onClose={onClose}
      onSubmit={() => {
        void save();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} unchanged={!changed} problem={Object.keys(problems).length > 0}>
            {stageLabel}
          </Submit>
        </>
      }
    >
      <Field label="Upgrade automatically" info="One minor version at a time, only while the cluster is healthy.">
        {(id) => <ModeSelect id={id} value={mode} onChange={setMode} />}
      </Field>
      <label className="check">
        <input type="checkbox" checked={nodeImages} onChange={(e) => setNodeImages(e.target.checked)} />{" "}
        {talos ? "Apply Talos patch releases" : "Update node images"}
      </label>
      <Info about={talos ? "Talos patch releases" : "node images"}>
        {talos ? upgradedInPlace : "Replaces the nodes with each new template build."}
      </Info>
      {withWindow && (
        <>
          <fieldset className="group">
            <legend>Days</legend>
            {weekdays.map((d) => (
              <label key={d} className="check inline">
                <input
                  type="checkbox"
                  checked={days.includes(d)}
                  onChange={(e) => setDays(e.target.checked ? [...days, d] : days.filter((x) => x !== d))}
                />{" "}
                {d}
              </label>
            ))}
            <Field label="Days of the month" hint="Such as 1, 15" error={problems.monthDays}>
              {(id) => <input id={id} value={monthDays} onChange={(e) => setMonthDays(e.target.value)} />}
            </Field>
          </fieldset>
          <Field label="From">
            {(id) => <input id={id} type="time" value={start} onChange={(e) => setStart(e.target.value)} />}
          </Field>
          <Field label="Duration (hours)" error={problems.hours}>
            {(id) => (
              <input
                id={id}
                type="number"
                min={shortestHours}
                max={hoursPerDay}
                step={shortestHours}
                value={hours}
                onChange={(e) => setHours(e.target.value)}
              />
            )}
          </Field>
          <ZoneField value={timeZone} onChange={setTimeZone} />
        </>
      )}
      <ReadError read={classesRead} />
      <ErrorBox message={error} />
    </Dialog>
  );
}
