import { useState, type FormEvent, type JSX } from "react";

import { adminPath } from "./admin-views";
import { GateButton, Reason, Submit } from "./blocked";
import { clusterPath } from "./cluster-paths";
import type { AssistantRequest, Decision } from "./requests-api";
import { Field } from "./ui";

// Where a person makes a change that needs a secret: the cluster's options, else the management cluster.
function changePage(q: AssistantRequest): string {
  const [namespace, name] = q.clusters?.[0]?.split("/") ?? [];
  return namespace && name ? clusterPath(namespace, name, "options") : adminPath("management");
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
  const wanted = q.needsSecret === true ? undefined : q.confirm;
  const unconfirmed = wanted !== undefined && confirm !== wanted;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!unconfirmed && q.needsSecret !== true) {
      onApprove({ confirm, note });
    }
  };
  return (
    <form onSubmit={submit}>
      {wanted !== undefined && (
        <Field label={`Type ${wanted}`}>
          {(id, aria) => (
            <input id={id} {...aria} value={confirm} autoComplete="off" onChange={(e) => setConfirm(e.target.value)} />
          )}
        </Field>
      )}
      <Field label="Note for the assistant">
        {(id, aria) => <textarea id={id} {...aria} rows={2} value={note} onChange={(e) => setNote(e.target.value)} />}
      </Field>
      <div className="actions">
        {q.needsSecret === true ? (
          <>
            <GateButton reason="Needs a secret" quiet className="primary">
              Approve
            </GateButton>
            <Reason block={{ why: "Needs a secret. Change it on its page", link: changePage(q) }} />
          </>
        ) : (
          <Submit busy={busy} problem={unconfirmed && `Type ${wanted} to approve`}>
            Approve
          </Submit>
        )}
        <button type="button" disabled={busy} onClick={() => onRefuse({ confirm: "", note })}>
          {q.state === "delayed" ? "Cancel" : "Refuse"}
        </button>
      </div>
    </form>
  );
}
