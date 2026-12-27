import { useState, type JSX, type SyntheticEvent } from "react";

import { GateButton, Reason, Submit } from "./blocked";
import type { AssistantRequest, Decision } from "./requests-api";
import { Field, filled, sentence } from "./ui";

// The changes a backup can be taken before.
const backedUp = new Set(["delete_cluster", "restore_backup", "restore_etcd"]);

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
  const tickable = asked !== undefined && backedUp.has(q.action ?? "");
  const [backUp, setBackUp] = useState(asked === "take_first");
  const allowed = !filled(q.cannotApprove);
  const wanted = allowed && filled(q.confirm) ? q.confirm : undefined;
  const names = allowed ? (q.secrets ?? []) : [];
  const empty = names.find((n) => !filled(secrets[n]));
  let missing: string | undefined;
  if (wanted !== undefined && confirm !== wanted) {
    missing = `Type ${wanted} to approve`;
  } else if (empty !== undefined) {
    missing = `Enter ${empty} to approve`;
  }
  const submit = (e: SyntheticEvent) => {
    e.preventDefault();
    if (allowed && missing === undefined) {
      const choice = backUp ? "take_first" : "none";
      onApprove({
        confirm,
        note,
        ...(names.length > 0 && { secrets }),
        ...(tickable && backUp !== (asked === "take_first") && { answers: { backup: choice } }),
      });
    }
  };
  return (
    <form onSubmit={submit}>
      {allowed && tickable && (
        <label className="check">
          <input type="checkbox" checked={backUp} onChange={(e) => setBackUp(e.target.checked)} />
          Back up first
        </label>
      )}
      {names.map((name) => (
        <Field key={name} label={name}>
          {(id) => (
            <input
              id={id}
              type="password"
              value={secrets[name] ?? ""}
              autoComplete="off"
              onChange={(e) => setSecrets((all) => ({ ...all, [name]: e.target.value }))}
            />
          )}
        </Field>
      ))}
      {wanted !== undefined && (
        <Field label={`Type ${wanted}`}>
          {(id) => <input id={id} value={confirm} autoComplete="off" onChange={(e) => setConfirm(e.target.value)} />}
        </Field>
      )}
      <Field label="Note for the assistant">
        {(id) => <textarea id={id} rows={2} value={note} onChange={(e) => setNote(e.target.value)} />}
      </Field>
      <div className="actions">
        {allowed ? (
          <Submit busy={busy} problem={missing ?? false}>
            Approve
          </Submit>
        ) : (
          <>
            <GateButton reason={sentence(q.cannotApprove ?? "")} quiet className="primary">
              Approve
            </GateButton>
            <Reason block={{ why: sentence(q.cannotApprove ?? "") }} />
          </>
        )}
        <button type="button" disabled={busy} onClick={() => onRefuse({ confirm: "", note })}>
          {q.state === "delayed" ? "Cancel" : "Refuse"}
        </button>
      </div>
    </form>
  );
}
