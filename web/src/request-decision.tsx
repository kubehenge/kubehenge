import { useState, type Dispatch, type JSX, type SetStateAction, type SyntheticEvent } from "react";

import { GateButton, Reason, Submit } from "./blocked";
import { Tick } from "./CredentialField";
import { buttonWord, delayedWords, destroys, mayStayEmpty, refsWord, secretWords, upgradeRisk } from "./request-words";
import type { AssistantRequest, Decision } from "./requests-api";
import { Field, filled, sentence } from "./ui";

// The changes a backup can be taken before.
export const backedUp = new Set(["delete_cluster", "restore_backup", "restore_etcd"]);

function missingOf(name: string | undefined, secret: string | undefined): string | undefined {
  if (name !== undefined) {
    return `Type ${name} first`;
  }
  return secret === undefined ? undefined : `Enter the ${secretWords(secret).label} first`;
}

// A cluster with no backup target cannot take one.
export function offersBackUp(q: AssistantRequest): boolean {
  const none = q.preview.warnings?.some((w) => w.code === "no-backup") === true;
  return q.answers?.["backup"] !== undefined && backedUp.has(q.action ?? "") && !none;
}

function Note({ value, onChange }: { value: string; onChange: (note: string) => void }): JSX.Element {
  return (
    <details className="request-note">
      <summary className="request-add">Add a note</summary>
      <Field label="Note for the assistant">
        {(id) => <textarea id={id} rows={2} value={value} onChange={(e) => onChange(e.target.value)} />}
      </Field>
    </details>
  );
}

function Secrets({
  action,
  names,
  values,
  onChange,
}: {
  action: string | undefined;
  names: string[];
  values: Record<string, string>;
  onChange: Dispatch<SetStateAction<Record<string, string>>>;
}): JSX.Element[] {
  return names.map((name) => {
    const { label, hint, plain, tick } = secretWords(name);
    if (tick !== undefined) {
      return (
        <Tick
          key={name}
          label={label}
          warning={tick.warning}
          value={values[name]}
          onChange={(v) => onChange((all) => ({ ...all, [name]: v }))}
        />
      );
    }
    return (
      <Field key={name} label={label} hint={mayStayEmpty(action, name, values) ? "Optional" : hint}>
        {(id, aria) => (
          <input
            id={id}
            type={plain === true ? "text" : "password"}
            value={values[name] ?? ""}
            autoComplete="off"
            aria-describedby={aria["aria-describedby"]}
            onChange={(e) => onChange((all) => ({ ...all, [name]: e.target.value }))}
          />
        )}
      </Field>
    );
  });
}

/** RequestDecision approves or refuses a request, with a note for the assistant. */
export function RequestDecision({
  q,
  busy,
  onApprove,
  onRefuse,
}: {
  q: AssistantRequest;
  busy: boolean;
  onApprove: (decision: Decision) => void;
  onRefuse: (decision: Decision) => void;
}): JSX.Element {
  const [confirm, setConfirm] = useState("");
  const [note, setNote] = useState("");
  const [secrets, setSecrets] = useState<Record<string, string>>({});
  const asked = q.answers?.["backup"];
  const tickable = offersBackUp(q);
  const [backUp, setBackUp] = useState(asked === "take_first");
  const allowed = !filled(q.cannotApprove);
  const wanted = allowed && filled(q.confirm) ? q.confirm : undefined;
  const names = allowed ? (q.secrets ?? []) : [];
  const empty = names.find((n) => !filled(secrets[n]) && !mayStayEmpty(q.action, n, secrets));
  const missing = missingOf(wanted !== undefined && confirm !== wanted ? wanted : undefined, empty);
  const delayed = q.state === "delayed";
  const risky = upgradeRisk(q);
  const own = risky ? "Upgrade anyway" : buttonWord(q);
  const [now, cancel] = delayedWords(q);
  const word = delayed ? now : own;
  const kind = destroys(q) || risky ? "request-go primary danger" : "request-go primary";
  const submit = (e: SyntheticEvent) => {
    e.preventDefault();
    if (allowed && missing === undefined) {
      const choice = backUp ? "take_first" : "none";
      // The server holds a change that waits for a backup nobody can take.
      const dropped = !tickable && asked === "take_first" && backedUp.has(q.action ?? "");
      onApprove({
        ...(dropped && { answers: { backup: "none" } }),
        confirm,
        note,
        ...(names.length > 0 && { secrets }),
        ...(tickable && backUp !== (asked === "take_first") && { answers: { backup: choice } }),
      });
    }
  };
  return (
    <form className="request-decision" onSubmit={submit}>
      {allowed && tickable && (
        <label className="check request-tick">
          <input type="checkbox" checked={backUp} onChange={(e) => setBackUp(e.target.checked)} />
          Back up first
        </label>
      )}
      <Secrets action={q.action} names={names} values={secrets} onChange={setSecrets} />
      {wanted !== undefined && (
        <Field label={`Type ${wanted}`}>
          {(id) => (
            <input
              id={id}
              value={confirm}
              autoComplete="off"
              autoCapitalize="none"
              spellCheck={false}
              onChange={(e) => setConfirm(e.target.value)}
            />
          )}
        </Field>
      )}
      <Note value={note} onChange={setNote} />
      <div className="actions request-actions">
        {allowed ? (
          <Submit busy={busy} problem={missing ?? false} className={kind}>
            {word}
          </Submit>
        ) : (
          <>
            <GateButton reason={sentence(refsWord(q.cannotApprove ?? ""))} quiet className={kind}>
              {word}
            </GateButton>
            <Reason block={{ why: sentence(refsWord(q.cannotApprove ?? "")) }} />
          </>
        )}
        <button className="request-no" type="button" disabled={busy} onClick={() => onRefuse({ confirm: "", note })}>
          {delayed ? cancel : "Refuse"}
        </button>
      </div>
    </form>
  );
}

// An approved change that waits can still be called off, or run without the backup it waits for.
export function Waits({
  q,
  busy,
  onApprove,
  onRefuse,
}: {
  q: AssistantRequest;
  busy: boolean;
  onApprove: (decision: Decision) => void;
  onRefuse: (decision: Decision) => void;
}): JSX.Element {
  const why = filled(q.cannotApprove) ? sentence(refsWord(q.cannotApprove)) : undefined;
  // Secrets are entered on approval and not kept here, so a change with them cannot be sent again.
  const skippable =
    q.held === "waiting for the backup" && q.answers?.["backup"] === "take_first" && (q.secrets?.length ?? 0) === 0;
  const now = q.action === "delete_cluster" ? "Delete now without a backup" : "Restore now without a backup";
  const skip = (): void => onApprove({ confirm: q.confirm ?? "", note: q.note ?? "", answers: { backup: "none" } });
  const button = (word: string, kind: string, act: () => void): JSX.Element =>
    why === undefined ? (
      <button type="button" className={kind} disabled={busy} onClick={act}>
        {word}
      </button>
    ) : (
      <GateButton reason={why} quiet className={kind}>
        {word}
      </GateButton>
    );
  return (
    <div className="actions">
      {skippable && button(now, "danger", skip)}
      {button("Cancel", "", () => onRefuse({ confirm: "", note: "" }))}
      {why !== undefined && <Reason block={{ why }} />}
    </div>
  );
}
