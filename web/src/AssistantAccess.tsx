import { useId, useLayoutEffect, useRef, useState, type JSX, type ReactNode } from "react";

import { api, ApiError } from "./api";
import {
  setReadOnly,
  type AssistantActions,
  type Category,
  type MarkedCluster,
  type State,
  type Switches,
} from "./assistants-api";
import { SignIn } from "./SignIn";
import type { Session } from "./types";
import { ErrorBox, Field, errorMessage } from "./ui";

const stateNames: Record<State, string> = { off: "Off", on: "On", approval: "Ask me", allowed: "Allowed" };
const onOff: ReadonlySet<Category> = new Set(["Read", "Logs", "Secrets"]);
const guarded: ReadonlySet<Category> = new Set(["Destroy", "Trust", "Platform"]);
const confirmation = "full control";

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
    Object.entries(switchesOf(actions, choice.states)).every(([name, state]) => switches[name] === state),
  )?.name;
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
            <CategorySwitches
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

function CategorySwitches({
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
  const { name, actions } = category;
  const states: State[] = onOff.has(name) ? ["off", "on"] : ["off", "approval", "allowed"];
  const held = new Set(actions.map((a) => value[a.name] ?? "off"));
  const [only] = held;
  const all = held.size === 1 ? only : undefined;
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
      <details className="access-category">
        <summary>
          {name} <span className="muted">{all === undefined ? "Mixed" : stateNames[all]}</span>
        </summary>
        <div className="access-row access-all">
          <span>All</span>
          {select(`All of ${name}`, all, (s) => onChange(Object.fromEntries(actions.map((a) => [a.name, s]))))}
        </div>
        {actions.map((a) => (
          <div key={a.name} className="access-row">
            <span>{a.title}</span>
            {select(a.title, value[a.name] ?? "off", (s) => onChange({ [a.name]: s }))}
          </div>
        ))}
      </details>
      {name === "Logs" && <p className="hint">Logs can hold passwords and planted instructions</p>}
      {name === "Secrets" && (
        <div className="warning">
          <p>With this file the assistant can do anything in the cluster, past every switch here.</p>
          <p>It keeps working after you stop or remove the assistant.</p>
        </div>
      )}
    </>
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
        <p>Kubehenge strongly recommends that you do not use this.</p>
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

const dayIn = (days: number): string => {
  const d = new Date();
  d.setDate(d.getDate() + days);
  const two = (n: number): string => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${two(d.getMonth() + 1)}-${two(d.getDate())}`;
};

/** useEndDate is the field for a grant's end, filled with a month from now. */
export function useEndDate(): { ends: string | undefined; field: ReactNode } {
  const [day, setDay] = useState(() => dayIn(defaultDays));
  const min = dayIn(0);
  const max = dayIn(maxDays);
  const valid = day >= min && day <= max;
  return {
    ends: valid ? new Date(`${day}T23:59:59`).toISOString() : undefined,
    field: (
      <Field label="Ends" error={valid ? undefined : "Within 90 days"}>
        {(id) => <input id={id} type="date" min={min} max={max} value={day} onChange={(e) => setDay(e.target.value)} />}
      </Field>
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
export function useFreshProof(): { proven: <T>(call: () => Promise<T>) => Promise<T>; prompt: ReactNode } {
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
      <ProofDialog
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

function ProofDialog(props: { onSignedIn: (s: Session) => void; onCancel: () => void }): JSX.Element {
  const { onSignedIn, onCancel } = props;
  const ref = useRef<HTMLDialogElement>(null);
  const titleId = useId();
  useLayoutEffect(() => {
    const d = ref.current;
    if (d && !d.open) {
      d.showModal();
      d.querySelector("input")?.focus();
    }
  }, []);
  return (
    <dialog
      ref={ref}
      className="dialog"
      aria-labelledby={titleId}
      onCancel={(e) => {
        e.preventDefault();
        onCancel();
      }}
    >
      <div className="dialog-title">
        <h2 id={titleId}>Sign in again</h2>
        <button type="button" className="dialog-close" aria-label="Close" onClick={onCancel}>
          ×
        </button>
      </div>
      <SignIn over notice="An API token is a weaker check" onSignedIn={onSignedIn} />
    </dialog>
  );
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
      <label className="check">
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
