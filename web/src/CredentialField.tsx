import { useEffect, useId, useRef, useState, type JSX, type KeyboardEvent, type ReactNode } from "react";

import { api } from "./api";
import { Submit } from "./blocked";
import { credentialDeleted } from "./consequences";
import type { ClusterRef, StoredCredential } from "./types";
import { dateOnly, ErrorBox, Field, ReadError, Skeleton, errorMessage, filled, pollIdle, usePoll } from "./ui";

/** One value a credential holds. */
export interface CredentialKey {
  key: string;
  label: string;
  /** Shown as typed, as a user name is. The others are masked. */
  plain?: boolean;
  /** May be left empty. */
  optional?: boolean;
  /** An http or https address, which Save refuses otherwise. */
  address?: boolean;
  /** Shown under the field while it is typed in. */
  hint?: string;
  /** A tick box instead of a field, "true" when ticked, with what ticking it risks. */
  tick?: { warning: string };
}

/** Tick is a value that is ticked rather than typed, with what ticking it risks beside it. */
export function Tick({
  label,
  warning,
  value,
  onChange,
}: {
  label: string;
  warning: string;
  value: string | undefined;
  onChange: (v: string) => void;
}): JSX.Element {
  const id = useId();
  return (
    <>
      <label className="check">
        <input
          type="checkbox"
          checked={value === "true"}
          aria-describedby={id}
          onChange={(e) => onChange(e.target.checked ? "true" : "")}
        />{" "}
        {label}
      </label>
      <p className="hint" id={id}>
        {warning}
      </p>
    </>
  );
}

const opened = (open: boolean | undefined): Record<string, string> | undefined => (open === true ? {} : undefined);

const isAddress = (v: string): boolean => /^https?:\/\/[^\s/]+/u.test(v.trim());

/** setText tells when and by whom a credential was stored, or that none is. */
export function setText(c: StoredCredential): string {
  if (!c.set) {
    return "Not set";
  }
  const on = c.setAt === undefined ? "" : ` on ${dateOnly(c.setAt)}`;
  const by = filled(c.setBy) ? ` by ${c.setBy}` : "";
  return `Set${on}${by}`;
}

const refOf = (namespace?: string, name?: string): ClusterRef | undefined =>
  namespace === undefined || name === undefined ? undefined : { namespace, name };

// firstUnfinished is the first field that is empty, or holds no address where one is due.
const firstUnfinished = (
  keys: CredentialKey[],
  values: Record<string, string> | undefined,
): CredentialKey | undefined =>
  values &&
  keys.find(
    (k) =>
      !(
        (k.optional === true && !filled(values[k.key])) ||
        (filled(values[k.key]) && (k.address !== true || isAddress(values[k.key] ?? "")))
      ),
  );

/**
 * CredentialField is the field of one credential. A field whose purpose or cluster changes, as an
 * output's does while its name is typed, is another credential's, so it reads that one at once.
 */
export function CredentialField({
  label,
  purpose,
  cluster,
  keys,
  hint,
  status,
  onRead,
  startOpen,
  onCancel,
  setLabel = "Set",
}: CredentialFieldProps): JSX.Element {
  return (
    <StoredCredentialField
      key={`${purpose}/${cluster?.namespace ?? ""}/${cluster?.name ?? ""}`}
      label={label}
      purpose={purpose}
      cluster={cluster}
      keys={keys}
      hint={hint}
      status={status}
      onRead={onRead}
      startOpen={startOpen}
      onCancel={onCancel}
      setLabel={setLabel}
    />
  );
}

interface CredentialFieldProps {
  label: string;
  purpose: string;
  cluster?: ClusterRef | undefined;
  keys: CredentialKey[];
  hint?: ReactNode;
  /** What became of the credential's last use, shown while one is set. */
  status?: ReactNode;
  /** Told whether the stored credential was read, and whether one is set, for actions that need it. */
  onRead?: ((read: boolean, set: boolean) => void) | undefined;
  /** Opens with the values to type, as a target being added does. */
  startOpen?: boolean | undefined;
  /** Called when typing is cancelled, so a field that was only being added can go. */
  onCancel?: (() => void) | undefined;
  setLabel?: string | undefined;
}

/** ValueInput is a value being typed. A masked one has a button that shows what was typed. */
function ValueInput({
  id,
  plain,
  value,
  onChange,
  onKeyDown,
}: {
  id: string;
  plain: boolean;
  value: string;
  onChange: (v: string) => void;
  onKeyDown: (e: KeyboardEvent<HTMLInputElement>) => void;
}): JSX.Element {
  const [revealed, setRevealed] = useState(false);
  const input = (
    <input
      id={id}
      type={plain || revealed ? "text" : "password"}
      autoComplete={plain ? "off" : "new-password"}
      spellCheck={false}
      value={value}
      onChange={(e) => onChange(e.target.value)}
      onKeyDown={onKeyDown}
    />
  );
  if (plain) {
    return input;
  }
  return (
    <span className="reveal">
      {input}
      <button type="button" aria-pressed={revealed} onClick={() => setRevealed(!revealed)}>
        {revealed ? "Hide" : "Show"}
      </button>
    </span>
  );
}

/**
 * StoredCredentialField stores, replaces or removes one credential: a cluster's, or with no cluster, the
 * one for every cluster. What is typed goes to the server and never comes back. The field shows
 * only whether one is set, when and by whom, and offers changes only to those who may make them.
 * It is no form of its own, so it sits in a dialog's form without submitting it.
 */
function StoredCredentialField({
  label,
  purpose,
  cluster,
  keys,
  hint,
  status,
  onRead,
  startOpen,
  onCancel,
  setLabel,
}: CredentialFieldProps): JSX.Element {
  const namespace = cluster?.namespace;
  const name = cluster?.name;
  const read = usePoll(async () => api.storedCredential(purpose, refOf(namespace, name)), pollIdle);
  const { data: stored, error: readError, put } = read;
  // The values being typed. None while the field only shows what is stored.
  const [values, setValues] = useState<Record<string, string> | undefined>(opened(startOpen));
  // The stored version the form was opened against, which a poll meanwhile does not change.
  const [openedOn, setOpenedOn] = useState<string>();
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const group = useRef<HTMLFieldSetElement>(null);
  const typing = values !== undefined;

  // Opening the form puts the cursor in it, so that Escape reaches it.
  useEffect(() => {
    if (typing) {
      group.current?.querySelector("input")?.focus();
    }
  }, [typing]);

  useEffect(() => {
    if (readError !== undefined) {
      onRead?.(false, false);
    } else if (stored !== undefined) {
      onRead?.(true, stored.set);
    }
  }, [stored, readError, onRead]);

  const unfinished = firstUnfinished(keys, values);
  const complete = values !== undefined && unfinished === undefined;

  const run = async (step: () => Promise<StoredCredential>): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      const now = await step();
      put(() => now);
      // What was typed does not linger in the page once the server has it.
      setValues(undefined);
      setConfirming(false);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const save = (): void => {
    if (values !== undefined && complete) {
      void run(async () => api.storeCredential(purpose, { values, resourceVersion: openedOn }, refOf(namespace, name)));
    }
  };

  const cancel = (): void => {
    setValues(undefined);
    setError(undefined);
    onCancel?.();
  };

  const remove = (): void => {
    void run(async () => {
      await api.removeCredential(purpose, refOf(namespace, name));
      return { purpose, set: false, canChange: true };
    });
  };

  // Enter stores what was typed rather than submitting the form around the field, whose own Save is
  // a different action.
  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>): void => {
    if (e.key === "Enter") {
      e.preventDefault();
      save();
    } else if (e.key === "Escape") {
      // A dialog around the field would close on Escape too, so it is taken here.
      e.preventDefault();
      cancel();
    }
  };

  return (
    <fieldset className="group bare" ref={group}>
      <legend>{label}</legend>
      {hint !== undefined && <p className="hint">{hint}</p>}
      {stored === undefined && !filled(readError) && <Skeleton rows={1} />}
      {stored !== undefined && <p className="muted">{setText(stored)}</p>}
      {stored?.set === true && status}
      {values !== undefined && (
        <>
          {keys.map((k) =>
            k.tick === undefined ? (
              <Field
                key={k.key}
                label={k.label}
                hint={k.hint}
                error={
                  k.address === true && filled(values[k.key]) && !isAddress(values[k.key] ?? "")
                    ? "Enter an http or https address"
                    : undefined
                }
              >
                {(id) => (
                  <ValueInput
                    id={id}
                    plain={k.plain === true}
                    value={values[k.key] ?? ""}
                    onChange={(v) => setValues({ ...values, [k.key]: v })}
                    onKeyDown={onKeyDown}
                  />
                )}
              </Field>
            ) : (
              <Tick
                key={k.key}
                label={k.label}
                warning={k.tick.warning}
                value={values[k.key]}
                onChange={(v) => setValues({ ...values, [k.key]: v })}
              />
            ),
          )}
          <div className="actions">
            <button type="button" onClick={cancel}>
              Cancel
            </button>
            <Submit
              type="button"
              busy={busy}
              problem={unfinished !== undefined && `Fill in ${unfinished.label}.`}
              onClick={save}
            >
              Save
            </Submit>
          </div>
        </>
      )}
      {values === undefined && confirming && (
        <>
          <p>Delete this credential? {credentialDeleted}</p>
          <div className="actions">
            <button type="button" onClick={() => setConfirming(false)}>
              Keep
            </button>
            <button type="button" className="danger" disabled={busy} onClick={remove}>
              Delete
            </button>
          </div>
        </>
      )}
      {values === undefined && !confirming && stored?.canChange === true && (
        <div className="actions">
          {stored.set && (
            <button type="button" onClick={() => setConfirming(true)}>
              Delete
            </button>
          )}
          <button
            type="button"
            onClick={() => {
              setOpenedOn(stored.resourceVersion);
              setValues({});
            }}
          >
            {stored.set ? "Replace" : setLabel}
          </button>
        </div>
      )}
      <ReadError read={read} />
      <ErrorBox message={error} />
    </fieldset>
  );
}
