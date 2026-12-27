import { useId, useState, type JSX, type ReactNode } from "react";

import {
  setReadOnly,
  type AssistantActions,
  type Category,
  type Loss,
  type MarkedCluster,
  type State,
  type Switches,
} from "./assistants-api";
import { ErrorBox, Field, errorMessage } from "./ui";

const stateNames: Record<State, string> = {
  off: "Off",
  on: "On",
  approval: "Ask me",
  allowed: "Allowed",
};
const onOff: ReadonlySet<Category> = new Set(["Read", "Logs", "Secrets"]);
const guarded: ReadonlySet<Category> = new Set(["Data loss", "Security", "Appliance"]);

const switchable = (actions: AssistantActions): AssistantActions["categories"] =>
  actions.categories
    .map((c) => ({ name: c.name, actions: c.actions.filter((a) => a.switch) }))
    .filter((c) => c.actions.length > 0);

const switchesOf = (actions: AssistantActions, states: Record<Category, State>): Switches =>
  Object.fromEntries(switchable(actions).flatMap((c) => c.actions.map((a) => [a.name, states[c.name]])));

const recommended = "Ask me first";

/** inForce is what an allowed action does while an administrator has every assistant ask. */
export const inForce = "Ask me first (set by administrator)";

// Someone who can only view can hand on nothing but reading.
const beyondViewing = (category: string, state: State): boolean =>
  state !== "off" && category !== "Read" && category !== "Logs";

/** askMeFirst is what a new assistant starts with. */
export function askMeFirst(actions: AssistantActions, viewOnly = false): Switches | undefined {
  const choice = actions.choices.find((c) => c.name === (viewOnly ? "Look only" : recommended));
  return choice === undefined ? undefined : switchesOf(actions, choice.states);
}

const meanings: Partial<Record<string, string>> = {
  "Look only": "Reads clusters and logs. Changes nothing.",
  [recommended]: "Asks before every change",
  "Routine on its own": "Pauses, silences and backs up without asking.",
  "Full control": "Changes and deletes without asking",
};

/** choiceOf is the named choice the switches match, or undefined. */
export function choiceOf(actions: AssistantActions, switches: Switches): string | undefined {
  return actions.choices.find((choice) =>
    Object.entries(switchesOf(actions, choice.states)).every(([name, state]) => (switches[name] ?? "off") === state),
  )?.name;
}

export function allowedSummary(actions: AssistantActions, switches: Switches): string {
  return switchable(actions)
    .flatMap((c) => {
      const states = new Set(c.actions.map((a) => switches[a.name]));
      return states.has("allowed") ? [`${c.name} allowed`] : [];
    })
    .join(", ");
}

/** holdsKubeconfig is whether it may fetch a kubeconfig, which outlives every switch. */
export const holdsKubeconfig = (actions: AssistantActions, switches: Switches): boolean =>
  actions.categories.some((c) => c.name === "Secrets" && c.actions.some((a) => switches[a.name] === "on"));

export function grantProblem({
  name,
  dated,
  switches,
}: {
  name: string;
  dated: boolean;
  switches: Switches | undefined;
}): string | boolean | undefined {
  if (name.trim() === "") {
    return "Enter a name";
  }
  if (!dated) {
    return true;
  }
  if (switches === undefined) {
    return "Choose what it may do";
  }
  return undefined;
}

export function Access({
  actions,
  value,
  forbidAllowed,
  viewOnly = false,
  loss,
  folded = false,
  onChange,
  onLoss,
  before,
}: {
  actions: AssistantActions;
  value: Switches | undefined;
  forbidAllowed: boolean;
  viewOnly?: boolean | undefined;
  loss: Loss;
  /** folded keeps the categories one step away. */
  folded?: boolean;
  onChange: (switches: Switches) => void;
  onLoss: (loss: Loss) => void;
  /** before is what is saved, so that only a newly allowed action warns. */
  before?: Switches;
}): JSX.Element {
  const group = useId();
  const [open, setOpen] = useState(false);
  const chosen = value === undefined ? undefined : choiceOf(actions, value);
  const forbidden = (states: Record<Category, State>): boolean =>
    (forbidAllowed && Object.values(states).includes("allowed")) ||
    (viewOnly && Object.entries(states).some(([category, state]) => beyondViewing(category, state)));
  const list = value !== undefined && (
    <div className="access">
      {switchable(actions).map((c) => (
        <CategoryRow
          key={c.name}
          category={c}
          value={value}
          forbidAllowed={forbidAllowed}
          viewOnly={viewOnly}
          onChange={(changed) => onChange({ ...value, ...changed })}
        />
      ))}
    </div>
  );
  const notes =
    folded &&
    !open &&
    value !== undefined &&
    switchable(actions).map((c) => <CategoryNote key={c.name} category={c} value={value} />);
  return (
    <>
      <fieldset className="choices">
        <legend>What it may do</legend>
        {actions.choices.map((c, i) => (
          <div key={c.name} className="access-choice">
            <label className="check">
              <input
                type="radio"
                name={group}
                aria-describedby={`${group}-${i}`}
                checked={chosen === c.name}
                disabled={forbidden(c.states)}
                onChange={() => onChange(switchesOf(actions, c.states))}
              />
              {c.name}
              {c.name === recommended && <span className="muted">Recommended</span>}
            </label>
            <span id={`${group}-${i}`} className="muted">
              {c.name === "Full control" && loss === "ask" ? "Changes without asking" : meanings[c.name]}
            </span>
          </div>
        ))}
        {value !== undefined && chosen === undefined && (
          <label className="check">
            <input type="radio" name={group} checked readOnly />
            Custom
          </label>
        )}
      </fieldset>
      {viewOnly && <p className="muted">Your account can only view</p>}
      {forbidAllowed && !viewOnly && (
        <p className="muted">
          {Object.values(value ?? {}).includes("allowed") ? inForce : "An administrator has every assistant ask first"}
        </p>
      )}
      {!forbidAllowed && losesAllowed(actions, value) && <LossChoice value={loss} onChange={onLoss} />}
      {!forbidAllowed && fullControlWarning(actions, { value, loss, before })}
      {notes}
      {folded ? (
        <details className="detail fold" onToggle={(e) => setOpen(e.currentTarget.open)}>
          <summary>Rights by category</summary>
          {list}
        </details>
      ) : (
        list
      )}
    </>
  );
}

function CategoryNote({
  category: { name, actions },
  value,
}: {
  category: AssistantActions["categories"][number];
  value: Switches;
}): JSX.Element | null {
  if (actions.every((a) => (value[a.name] ?? "off") === "off")) {
    return null;
  }
  if (name === "Logs") {
    return <p className="hint">Logs can hold passwords and planted instructions</p>;
  }
  return name === "Secrets" ? (
    <div className="warning warning-lines">
      <p>With this file the assistant can do anything in the cluster, past every switch here.</p>
      <p>It keeps working after you stop or remove the assistant.</p>
    </div>
  ) : null;
}

function CategoryRow({
  category,
  value,
  forbidAllowed,
  viewOnly,
  onChange,
}: {
  category: AssistantActions["categories"][number];
  value: Switches;
  forbidAllowed: boolean;
  viewOnly: boolean;
  onChange: (changed: Switches) => void;
}): JSX.Element {
  const [open, setOpen] = useState(false);
  const { name, actions } = category;
  const states: State[] = onOff.has(name) ? ["off", "on"] : ["off", "approval", "allowed"];
  const shown = (s: State): State => (forbidAllowed && s === "allowed" ? "approval" : s);
  const held = new Set(actions.map((a) => shown(value[a.name] ?? "off")));
  const [only] = held;
  const all = held.size === 1 ? only : undefined;
  const titles = actions.map((a) => a.title).join(", ");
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
        <option key={s} value={s} disabled={(forbidAllowed && s === "allowed") || (viewOnly && beyondViewing(name, s))}>
          {stateNames[s]}
        </option>
      ))}
    </select>
  );
  return (
    <>
      <div className="access-row access-category">
        <button
          type="button"
          className="access-name"
          aria-expanded={open}
          aria-label={`${name} actions`}
          onClick={() => setOpen(!open)}
        >
          {name}
        </button>
        <span className="access-titles muted">{open ? "" : titles}</span>
        {select(name, all, (s) => onChange(Object.fromEntries(actions.map((a) => [a.name, s]))))}
      </div>
      {open &&
        actions.map((a) => (
          <div key={a.name} className="access-row access-action">
            <span>{a.title}</span>
            {select(a.title, shown(value[a.name] ?? "off"), (s) => onChange({ [a.name]: s }))}
          </div>
        ))}
      <CategoryNote category={category} value={value} />
    </>
  );
}

const losses: readonly [Loss, string][] = [
  ["now", "At once"],
  ["wait", "Wait 15 minutes, with Cancel"],
  ["ask", "Ask me"],
];

/** losesAllowed is whether anything that can lose data is allowed. */
export const losesAllowed = (actions: AssistantActions, switches: Switches | undefined): boolean =>
  actions.categories.some((c) => c.actions.some((a) => a.canLose === true && switches?.[a.name] === "allowed"));

/** LossChoice asks when an allowed change that deletes something runs. */
function LossChoice({ value, onChange }: { value: Loss; onChange: (loss: Loss) => void }): JSX.Element {
  const group = useId();
  return (
    <fieldset className="choices">
      <legend>When it deletes something</legend>
      {losses.map(([loss, label]) => (
        <label key={loss} className="check">
          <input type="radio" name={group} checked={value === loss} onChange={() => onChange(loss)} />
          {label}
          {loss === "wait" && <span className="muted">Recommended</span>}
        </label>
      ))}
    </fieldset>
  );
}

const unasked = (actions: AssistantActions, switches: Switches, loss: Loss): string | undefined => {
  const changes = actions.categories.some((c) =>
    c.actions.some((a) => a.loses !== true && switches[a.name] === "allowed"),
  );
  const deletes = loss !== "ask" && losesAllowed(actions, switches);
  if (changes && deletes) {
    return "change and delete";
  }
  if (changes) {
    return "change";
  }
  return deletes ? "delete" : undefined;
};

/** fullControlWarning is shown when a newly allowed guarded action leaves something to run unasked. */
function fullControlWarning(
  actions: AssistantActions,
  { value, loss, before = {} }: { value: Switches | undefined; loss: Loss; before?: Switches | undefined },
): ReactNode {
  const newly = switchable(actions)
    .filter((c) => guarded.has(c.name))
    .some((c) => c.actions.some((a) => value?.[a.name] === "allowed" && before[a.name] !== "allowed"));
  const does = newly && value !== undefined ? unasked(actions, value, loss) : undefined;
  return (
    does !== undefined && (
      <div className="warning warning-lines">
        <p>We strongly recommend that you do not use this.</p>
        <p>{`The assistant will ${does} clusters without asking you.`}</p>
      </div>
    )
  );
}

const two = (n: number): string => String(n).padStart(2, "0");

/** dayOf is the local calendar day of a time, as a date field holds it. */
export const dayOf = (d: Date): string => `${d.getFullYear()}-${two(d.getMonth() + 1)}-${two(d.getDate())}`;

const today = (): string => dayOf(new Date());

/** useEndDate is the field for a grant's end: none, or a day, which counts to its end. */
export function useEndDate(
  saved = "",
  typed = saved === "" ? undefined : saved,
): {
  on: boolean;
  day: string;
  dated: boolean;
  ends: string | undefined;
  field: ReactNode;
} {
  const group = useId();
  const [on, setOn] = useState(typed !== undefined);
  const [day, setDay] = useState(typed ?? "");
  const min = today();
  // A saved day that has passed blocks nothing until it is changed.
  const kept = saved !== "" && day === saved;
  const valid = !on || kept || day >= min;
  const missing = day === "" ? "Choose a day" : "Today or later";
  return {
    on,
    day: on ? day : "",
    dated: valid,
    ends: on && valid ? new Date(`${day}T23:59:59`).toISOString() : undefined,
    field: (
      <>
        <fieldset className="choices">
          <legend>Ends</legend>
          <label className="check">
            <input type="radio" name={group} checked={!on} onChange={() => setOn(false)} />
            No end date
          </label>
          <label className="check">
            <input type="radio" name={group} checked={on} onChange={() => setOn(true)} />
            On a date
          </label>
        </fieldset>
        {on && (
          <Field label="End date" error={valid ? undefined : missing}>
            {(id) => (
              <input
                id={id}
                type="date"
                min={kept ? undefined : min}
                value={day}
                onChange={(e) => setDay(e.target.value)}
              />
            )}
          </Field>
        )}
      </>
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
      {!cluster.allowed.change && <p className="hint">Needs the right to change this cluster</p>}
      <ErrorBox message={error} />
    </>
  );
}
