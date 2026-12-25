import { useState, type JSX } from "react";

import { Access, useEndDate, useFreshProof, useFullControl } from "./AssistantAccess";
import {
  answerConsent,
  assistantActions,
  consentRequest,
  listAssistants,
  type AssistantActions,
  type ConsentAnswer,
  type ConsentRequest,
  type Switches,
} from "./assistants-api";
import { useQuery } from "./router";
import { ErrorBox, Field, ReadSection, Status, dateTime, errorMessage, pollIdle, usePoll } from "./ui";

// An address comes as a URL or as a host and port.
const hostOf = (address: string): string => new URL(address.includes("://") ? address : `http://${address}`).hostname;

const loopback = (host: string): boolean => host === "localhost" || host === "[::1]" || /^127(?:\.\d+){3}$/u.test(host);

/** Consent asks the signed-in user whether the assistant that sent them here may act for them. */
export function Consent(): JSX.Element {
  const id = useQuery("request") ?? "";
  const read = usePoll(async () => {
    const [request, actions, list] = await Promise.all([consentRequest(id), assistantActions(), listAssistants()]);
    return { request, actions, forbidAllowed: list.forbidAllowed };
  }, pollIdle);
  return (
    <section className="page">
      <div className="page-head">
        <div className="page-title">
          <h2>Connect an assistant</h2>
        </div>
      </div>
      <section className="panel">
        <div className="box">
          <ReadSection read={read}>
            {(data) => (
              <ConsentForm id={id} request={data.request} actions={data.actions} forbidAllowed={data.forbidAllowed} />
            )}
          </ReadSection>
        </div>
      </section>
    </section>
  );
}

function ConsentForm({
  id,
  request,
  actions,
  forbidAllowed,
}: {
  id: string;
  request: ConsentRequest;
  actions: AssistantActions;
  forbidAllowed: boolean;
}): JSX.Element {
  const [name, setName] = useState(request.client);
  const [switches, setSwitches] = useState<Switches>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const end = useEndDate();
  const full = useFullControl(actions, switches);
  const proof = useFreshProof();
  const host = hostOf(request.redirect);
  const to = request.onward === "" ? host : hostOf(request.onward);
  const here = loopback(to);
  const ready = name.trim() !== "" && switches !== undefined && end.ends !== undefined && full.confirmed;
  const answer = async (given: ConsentAnswer): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      const { location } = await proof.proven(async () => answerConsent(id, given));
      window.location.assign(location);
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          if (ready) {
            void answer({ allow: true, name: name.trim(), switches, ends: end.ends ?? "" });
          }
        }}
      >
        <dl className="summary">
          <dt>Client</dt>
          <dd>{request.client}</dd>
          <dt>Answer goes to</dt>
          <dd>
            {request.onward === "" ? host : `${host} passes it on to ${to}`}{" "}
            <Status state={here ? "ok" : "warning"} text={here ? "This computer" : "Another computer"} />
          </dd>
          <dt>Request ends</dt>
          <dd>{dateTime(request.ends)}</dd>
        </dl>
        <p className="warning">Kubehenge cannot check who this is. Allow it only if you started it a moment ago.</p>
        <Field label="Name">
          {(field) => <input id={field} value={name} autoComplete="off" onChange={(e) => setName(e.target.value)} />}
        </Field>
        <Access actions={actions} value={switches} forbidAllowed={forbidAllowed} onChange={setSwitches} />
        {full.field}
        {end.field}
        <ErrorBox message={error} />
        <div className="actions">
          <button
            type="button"
            data-write
            disabled={busy}
            onClick={() => {
              void answer({ allow: false });
            }}
          >
            Refuse
          </button>
          <button type="submit" className="primary" disabled={busy || !ready}>
            Allow
          </button>
        </div>
      </form>
      {proof.prompt}
    </>
  );
}
