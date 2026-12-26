import { useId, useState, type JSX, type ReactNode } from "react";

import {
  setReadOnly,
  type AssistantActions,
  type Category,
  type MarkedCluster,
  type State,
  type Switches,
} from "./assistants-api";
import { ErrorBox, Field, errorMessage } from "./ui";

const stateNames: Record<State, string> = { off: "Off", on: "On", approval: "Ask me", allowed: "Allowed" };
const onOff: ReadonlySet<Category> = new Set(["Read", "Logs", "Secrets"]);
const guarded: ReadonlySet<Category> = new Set(["Destroy", "Trust", "Platform"]);

// A grant lasts 90 days at most, and an end date counts to the end of its day.
const defaultDays = 30;
const maxDays = 89;

const switchable = (actions: AssistantActions): AssistantActions["categories"] =>
  actions.categories
    .map((c) => ({ name: c.name, actions: c.actions.filter((a) => a.switch) }))
    .filter((c) => c.actions.length > 0);

const switchesOf = (actions: AssistantActions, states: Record<Category, State>): Switches =>
  Object.fromEntries(switchable(actions).flatMap((c) => c.actions.map((a) => [a.name, states[c.name]])));

/** choiceOf is the named choice the switches match, or undefined. */
export function choiceOf(actions: AssistantActions, switches: Switches): string | undefined {
  return actions.choices.find((choice) =>
    Object.entries(switchesOf(actions, choice.states)).every(([name, state]) => (switches[name] ?? "off") === state),
  )?.name;
}

export function allowedSummary(actions: AssistantActions, switches: Switches): string {
  return switchable(actions)
    .flatMap((c) => {
      const states = c.actions.map((a) => switches[a.name]);
      if (c.name === "Secrets" && states.includes("on")) {
        return [`${c.name} on`];
      }
      return states.includes("allowed") ? [`${c.name} allowed`] : [];
    })
    .join(", ");
}

export function grantProblem({
  name,
  ends,
  switches,
  confirmed,
}: {
  name: string;
  ends: string | undefined;
  switches: Switches | undefined;
  confirmed: boolean;
}): string | boolean | undefined {
  if (name.trim() === "") {
    return "Enter a name";
  }
  if (ends === undefined) {
    return true;
  }
  if (switches === undefined) {
    return "Choose what it may do";
  }
  return confirmed ? undefined : confirmFull;
}

export function Access({
  actions,
  value,
  forbidAllowed,
  onChange,
}: {
  actions: AssistantActions;
  value: Switches | undefined;
  forbidAllowed: boolean;
  onChange: (switches: Switches) => void;
}): JSX.Element {
  const group = useId();
  const chosen = value === undefined ? undefined : choiceOf(actions, value);
  const forbidden = (states: Record<Category, State>): boolean =>
    forbidAllowed && Object.values(states).includes("allowed");
  return (
    <>
      <fieldset className="choices">
        <legend>What it may do</legend>
        {actions.choices.map((c) => (
          <label key={c.name} className="check">
            <input
              type="radio"
              name={group}
              checked={chosen === c.name}
              disabled={forbidden(c.states)}
              onChange={() => onChange(switchesOf(actions, c.states))}
            />
            {c.name}
            {c.name === "Ask me first" && <span className="muted">Recommended</span>}
          </label>
        ))}
        {value !== undefined && chosen === undefined && (
          <label className="check">
            <input type="radio" name={group} checked readOnly />
            Custom
          </label>
        )}
      </fieldset>
      {forbidAllowed && <p className="muted">An administrator forbids Allowed</p>}
      {value !== undefined && (
        <div className="access">
          {switchable(actions).map((c) => (
            <CategoryRow
              key={c.name}
              category={c}
              value={value}
              forbidAllowed={forbidAllowed}
              onChange={(changed) => onChange({ ...value, ...changed })}
            />
          ))}
        </div>
      )}
    </>
  );
}

function CategoryRow({
  category,
  value,
  forbidAllowed,
  onChange,
}: {
  category: AssistantActions["categories"][number];
  value: Switches;
  forbidAllowed: boolean;
  onChange: (changed: Switches) => void;
}): JSX.Element {
  const [open, setOpen] = useState(false);
  const { name, actions } = category;
  const states: State[] = onOff.has(name) ? ["off", "on"] : ["off", "approval", "allowed"];
  const held = new Set(actions.map((a) => value[a.name] ?? "off"));
  const [only] = held;
  const all = held.size === 1 ? only : undefined;
  const on = actions.some((a) => (value[a.name] ?? "off") !== "off");
  const select = (label: string, current: State | undefined, set: (state: State) => void): JSX.Element => (
    <select
      aria-label={label}
      value={current ?? ""}
      onChange={(e) => {
        const state = states.find((s) => s === e.target.value);
        if (state !== undefined) {
          set(state);
        }
      }}
    >
      {current === undefined && (
        <option value="" disabled>
          Mixed
        </option>
      )}
      {states.map((s) => (
        <option key={s} value={s} disabled={forbidAllowed && s === "allowed"}>
          {stateNames[s]}
        </option>
      ))}
    </select>
  );
  return (
    <>
      <div className="access-row">
        <span>{name}</span>
        <span className="access-controls">
          {select(name, all, (s) => onChange(Object.fromEntries(actions.map((a) => [a.name, s]))))}
          <button type="button" aria-expanded={open} aria-label={`${name} actions`} onClick={() => setOpen(!open)}>
            Actions
          </button>
        </span>
      </div>
      {open &&
        actions.map((a) => (
          <div key={a.name} className="access-row access-action">
            <span>{a.title}</span>
            {select(a.title, value[a.name] ?? "off", (s) => onChange({ [a.name]: s }))}
          </div>
        ))}
      {on && name === "Logs" && <p className="hint">Logs can hold passwords and planted instructions</p>}
      {on && name === "Secrets" && (
        <div className="warning">
          <p>With this file the assistant can do anything in the cluster, past every switch here.</p>
          <p>It keeps working after you stop or remove the assistant.</p>
        </div>
      )}
    </>
  );
}

export const confirmFull = "Tick the full control box";

/** useFullControl asks for a tick whenever a guarded action is newly allowed. */
export function useFullControl(
  actions: AssistantActions,
  value: Switches | undefined,
  before: Switches = {},
): { confirmed: boolean; field: ReactNode } {
  const [ticked, setTicked] = useState(false);
  const needed = switchable(actions)
    .filter((c) => guarded.has(c.name))
    .some((c) => c.actions.some((a) => value?.[a.name] === "allowed" && before[a.name] !== "allowed"));
  return {
    confirmed: !needed || ticked,
    field: needed && (
      <div className="warning">
        <p>We strongly recommend that you do not use this.</p>
        <p>The assistant will change and delete clusters without asking you.</p>
        <p>It can misunderstand you, make things up, or follow instructions hidden in logs and other text it reads.</p>
        <p>Deleted data may not come back.</p>
        <p>You remain responsible for everything it does.</p>
        <label className="check">
          <input type="checkbox" checked={ticked} onChange={(e) => setTicked(e.target.checked)} />
          Allow full control
        </label>
      </div>
    ),
  };
}

const dayIn = (days: number): string => {
  const d = new Date();
  d.setDate(d.getDate() + days);
  const two = (n: number): string => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${two(d.getMonth() + 1)}-${two(d.getDate())}`;
};

/** useEndDate is the field for a grant's end, filled with the saved day, else a month from now. */
export function useEndDate(saved?: string): { day: string; ends: string | undefined; field: ReactNode } {
  const [day, setDay] = useState(() => saved ?? dayIn(defaultDays));
  const min = dayIn(0);
  const max = dayIn(maxDays);
  const valid = day >= min && day <= max;
  return {
    day,
    ends: valid ? new Date(`${day}T23:59:59`).toISOString() : undefined,
    field: (
      <Field label="Ends" error={valid ? undefined : "Within 90 days"}>
        {(id) => <input id={id} type="date" min={min} max={max} value={day} onChange={(e) => setDay(e.target.value)} />}
      </Field>
    ),
  };
}

/** ReadOnlyMark keeps every assistant to reading one cluster. */
export function ReadOnlyMark({
  cluster,
  can,
  onChanged,
}: {
  cluster: MarkedCluster;
  can: boolean;
  onChanged: () => void;
}): JSX.Element {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const mark = async (readOnly: boolean): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await setReadOnly(cluster.namespace, cluster.name, readOnly);
      onChanged();
    } catch (err) {
      setError(errorMessage(err));
    }
    setBusy(false);
  };
  return (
    <>
      <label className="check" data-demo-on>
        <input
          type="checkbox"
          data-write
          checked={cluster.assistantsReadOnly === true}
          disabled={!can || busy}
          onChange={(e) => {
            void mark(e.target.checked);
          }}
        />
        Read only for assistants
      </label>
      <ErrorBox message={error} />
    </>
  );
}
