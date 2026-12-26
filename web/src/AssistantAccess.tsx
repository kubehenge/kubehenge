import { useId, useState, type JSX, type ReactNode } from "react";

import { api, ApiError } from "./api";
import {
  setReadOnly,
  type AssistantActions,
  type Category,
  type Grant,
  type Loss,
  type MarkedCluster,
  type State,
  type Switches,
} from "./assistants-api";
import { SignInDialog } from "./SignIn";
import { ErrorBox, Field, errorMessage } from "./ui";

const stateNames: Record<State, string> = {
  off: "Off",
  on: "On",
  approval: "Ask me",
  allowed: "Allowed",
};
const onOff: ReadonlySet<Category> = new Set(["Read", "Logs", "Secrets"]);
const guarded: ReadonlySet<Category> = new Set(["Destroy", "Trust", "Platform"]);
const confirmation = "full control";

// The server ends these after 8 hours, and the actions route does not mark the one outside guarded.
const allowedFor = 28_800_000;
const endingOutsideGuarded = "remove_nodes";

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
      const states = new Set(c.actions.map((a) => switches[a.name]));
      if (c.name === "Secrets" && states.has("on")) {
        return [`${c.name} on`];
      }
      return states.has("allowed") ? [`${c.name} allowed`] : [];
    })
    .join(", ");
}

interface Allowance {
  switches: Switches;
  until: string | undefined;
  renewable: Switches;
}

export function allowanceOf(actions: AssistantActions, grant: Grant): Allowance {
  const ending = switchable(actions)
    .flatMap((c) => c.actions.filter((a) => guarded.has(c.name) || a.name === endingOutsideGuarded))
    .map((a) => a.name)
    .filter((name) => grant.switches[name] === "allowed");
  const endOf = (name: string): number => Date.parse(grant.allowedAt[name] ?? "1970-01-01") + allowedFor;
  const running = ending.filter((name) => endOf(name) > Date.now());
  const ended = ending.filter((name) => endOf(name) <= Date.now());
  return {
    switches: {
      ...grant.switches,
      ...Object.fromEntries(ended.map((name) => [name, "approval" as const])),
    },
    until: running.length === 0 ? undefined : new Date(Math.min(...running.map((n) => endOf(n)))).toISOString(),
    renewable: Object.fromEntries(ending.map((name) => [name, "allowed" as const])),
  };
}

export function grantProblem({
  name,
  dated,
  switches,
  confirmed,
}: {
  name: string;
  dated: boolean;
  switches: Switches | undefined;
  confirmed: boolean;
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
  return confirmed ? undefined : 'Type "full control" to confirm';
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

const losses: readonly [Loss, string][] = [
  ["now", "At once"],
  ["wait", "Wait 15 minutes, with Cancel"],
  ["ask", "Ask me"],
];

export const allows = (switches: Switches | undefined): boolean => Object.values(switches ?? {}).includes("allowed");

/** LossChoice asks when an allowed change that deletes something runs. */
export function LossChoice({ value, onChange }: { value: Loss; onChange: (loss: Loss) => void }): JSX.Element {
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

/** useFullControl asks for the words whenever a guarded action is newly allowed. */
export function useFullControl(
  actions: AssistantActions,
  value: Switches | undefined,
  before: Switches = {},
): { confirmed: boolean; field: ReactNode } {
  const [typed, setTyped] = useState("");
  const needed = switchable(actions)
    .filter((c) => guarded.has(c.name))
    .some((c) => c.actions.some((a) => value?.[a.name] === "allowed" && before[a.name] !== "allowed"));
  return {
    confirmed: !needed || typed.trim().toLowerCase() === confirmation,
    field: needed && (
      <div className="warning">
        <p>We strongly recommend that you do not use this.</p>
        <p>The assistant will change and delete clusters without asking you.</p>
        <p>It can misunderstand you, make things up, or follow instructions hidden in logs and other text it reads.</p>
        <p>Deleted data may not come back.</p>
        <p>You remain responsible for everything it does.</p>
        <Field label="Type full control">
          {(id) => <input id={id} value={typed} autoComplete="off" onChange={(e) => setTyped(e.target.value)} />}
        </Field>
      </div>
    ),
  };
}

const two = (n: number): string => String(n).padStart(2, "0");

/** dayOf is the local calendar day of a time, as a date field holds it. */
export const dayOf = (d: Date): string => `${d.getFullYear()}-${two(d.getMonth() + 1)}-${two(d.getDate())}`;

const today = (): string => dayOf(new Date());

/** useEndDate is the field for a grant's end: none, or a day, which counts to its end. */
export function useEndDate(saved = ""): {
  day: string;
  dated: boolean;
  ends: string | undefined;
  field: ReactNode;
} {
  const group = useId();
  const [on, setOn] = useState(saved !== "");
  const [day, setDay] = useState(saved);
  const min = today();
  const valid = !on || day >= min;
  return {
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
          <Field label="End date" error={valid || day === "" ? undefined : "Today or later"}>
            {(id) => <input id={id} type="date" min={min} value={day} onChange={(e) => setDay(e.target.value)} />}
          </Field>
        )}
      </>
    ),
  };
}

interface Waiting {
  user: string;
  resolve: () => void;
  reject: (err: Error) => void;
}

/**
 * useFreshProof repeats a call the server refused for want of a recent sign-in, once the same user
 * has signed in again. Its prompt goes outside any form.
 */
export function useFreshProof(): {
  proven: <T>(call: () => Promise<T>) => Promise<T>;
  prompt: ReactNode;
} {
  const [waiting, setWaiting] = useState<Waiting>();
  const proven = async <T,>(call: () => Promise<T>): Promise<T> => {
    try {
      return await call();
    } catch (err) {
      if (!(err instanceof ApiError && err.code === "sign-in-again")) {
        throw err;
      }
    }
    const { user } = await api.session();
    // oxlint-disable-next-line promise/avoid-new -- the sign-in dialog answers later
    await new Promise<void>((resolve, reject) => {
      setWaiting({ user, resolve, reject });
    });
    return call();
  };
  return {
    proven,
    prompt: waiting !== undefined && (
      <SignInDialog
        notice="An API token is a weaker check"
        onCancel={() => {
          setWaiting(undefined);
          waiting.reject(new Error("Sign in again to continue"));
        }}
        onSignedIn={(session) => {
          // Another user's sign-in must not repeat this one's change.
          if (session.user !== waiting.user) {
            window.location.reload();
            return;
          }
          setWaiting(undefined);
          waiting.resolve();
        }}
      />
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
  const proof = useFreshProof();
  const mark = async (readOnly: boolean): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await proof.proven(async () => setReadOnly(cluster.namespace, cluster.name, readOnly));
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
      {proof.prompt}
    </>
  );
}
