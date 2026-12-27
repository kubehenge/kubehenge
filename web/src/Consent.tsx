import { useEffect, useState, type JSX } from "react";

import { ApiError } from "./api";
import { Access, askMeFirst, choiceOf, grantProblem, losesAllowed, useEndDate } from "./AssistantAccess";
import {
  answerConsent,
  assistantActions,
  consentRequest,
  type AssistantActions,
  type ConsentAnswer,
  type ConsentRequest,
  type Loss,
  type Switches,
} from "./assistants-api";
import { Submit } from "./blocked";
import { useQuery } from "./router";
import { ErrorBox, Field, ReadSection, Status, dateOnly, errorMessage, pollIdle, usePoll } from "./ui";

const gone = "Already answered or expired. Start again from your assistant.";
const notFound = 404;
const isGone = (err: unknown): boolean => err instanceof ApiError && err.status === notFound;
// The longest interval a timer takes: an answered link is never read again.
const never = 2_147_483_647;

// An address comes as a URL or as a host and port.
const hostOf = (address: string): string => new URL(address.includes("://") ? address : `http://${address}`).hostname;

const loopback = (host: string): boolean => host === "localhost" || host === "[::1]" || /^127(?:\.\d+){3}$/u.test(host);

interface Draft {
  name?: string;
  switches?: Switches | undefined;
  loss?: Loss;
  day?: string;
  fresh?: boolean;
}

const draftKey = (id: string): string => `kubehenge.consent.${id}`;

const isDraft = (v: unknown): v is Draft => typeof v === "object" && v !== null;

function draftOf(id: string): Draft {
  const draft: unknown = JSON.parse(sessionStorage.getItem(draftKey(id)) ?? "null");
  return isDraft(draft) ? draft : {};
}

/** Consent asks the signed-in user whether the assistant that sent them here may act for them. */
export function Consent(): JSX.Element {
  const id = useQuery("request") ?? "";
  const read = usePoll(
    async () => {
      try {
        const [request, actions] = await Promise.all([consentRequest(id), assistantActions()]);
        return { request, actions };
      } catch (err) {
        if (isGone(err)) {
          return null;
        }
        throw err;
      }
    },
    (data) => (data === null ? never : pollIdle),
  );
  return (
    <section className="page" data-demo-on>
      <div className="page-head">
        <div className="page-title">
          <h2>Connect an assistant</h2>
        </div>
      </div>
      <section className="panel">
        <div className="box">
          <ReadSection read={read}>
            {(data) =>
              data === null ? <p>{gone}</p> : <ConsentForm id={id} request={data.request} actions={data.actions} />
            }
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
}: {
  id: string;
  request: ConsentRequest;
  actions: AssistantActions;
}): JSX.Element {
  // oxlint-disable-next-line react/hook-use-state -- read once as the form opens, and never set
  const [draft] = useState(() => draftOf(id));
  const [name, setName] = useState(draft.name ?? request.client);
  const [switches, setSwitches] = useState(() => draft.switches ?? askMeFirst(actions, request.viewOnly));
  const [loss, setLoss] = useState<Loss>(draft.loss ?? "wait");
  const [fresh, setFresh] = useState(draft.fresh === true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const end = useEndDate("", draft.day);
  const [unfolded, setUnfolded] = useState(false);
  const host = hostOf(request.redirect);
  const to = request.onward === "" ? host : hostOf(request.onward);
  const here = loopback(to);
  const again = fresh ? undefined : request.again;
  const problem =
    again === undefined
      ? grantProblem({
          name,
          dated: end.dated,
          switches,
        })
      : undefined;
  const given = (): ConsentAnswer =>
    again === undefined
      ? {
          allow: true,
          name: name.trim(),
          switches,
          loss: losesAllowed(actions, switches) ? loss : undefined,
          ends: end.ends,
          new: fresh ? true : undefined,
        }
      : { allow: true };
  useEffect(() => {
    sessionStorage.setItem(
      draftKey(id),
      JSON.stringify({ name, switches, loss, day: end.on ? end.day : undefined, fresh }),
    );
  }, [id, name, switches, loss, end.on, end.day, fresh]);
  const answer = async (chosen: ConsentAnswer): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      const { location } = await answerConsent(id, chosen);
      sessionStorage.removeItem(draftKey(id));
      window.location.assign(location);
    } catch (err) {
      setError(isGone(err) ? gone : errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <form
      onSubmit={(e) => {
        e.preventDefault();
        if (problem === undefined) {
          void answer(given());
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
      </dl>
      <p className="warning">Kubehenge cannot check who this is. Connect it only if you started it just now.</p>
      {request.again !== undefined && (
        <label className="check">
          <input type="checkbox" checked={fresh} onChange={(e) => setFresh(e.target.checked)} />
          New assistant
        </label>
      )}
      {again === undefined ? (
        <>
          <Access
            actions={actions}
            value={switches}
            forbidAllowed={request.forbidAllowed}
            viewOnly={request.viewOnly}
            loss={loss}
            folded
            onChange={setSwitches}
            onLoss={setLoss}
          />
          <details
            className="detail fold"
            open={unfolded || !end.dated || name.trim() === ""}
            onToggle={(e) => setUnfolded(e.currentTarget.open)}
          >
            <summary>
              <span>Name and end date</span>{" "}
              {end.dated && (
                <span className="muted">{end.ends === undefined ? "No end date" : `Ends ${dateOnly(end.ends)}`}</span>
              )}
            </summary>
            <Field label="Name">
              {(field) => (
                <input id={field} value={name} autoComplete="off" onChange={(e) => setName(e.target.value)} />
              )}
            </Field>
            {end.field}
          </details>
          <p>{`It acts as ${request.user}. What it reads, logs included, goes to its provider.`}</p>
          <p className="muted">Requests appear under Approvals. Stop it under Assistants.</p>
          <p className="muted">
            With your <code>kubehenge login</code> in its shell, it could approve itself.
          </p>
        </>
      ) : (
        <p>{`Signs back in to ${again}, with its switches`}</p>
      )}
      <ErrorBox message={error} />
      <div className="actions actions-sticky">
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
        <Submit busy={busy} problem={problem}>
          {again === undefined &&
          switches !== undefined &&
          choiceOf(actions, switches) === "Full control" &&
          loss !== "ask"
            ? "Connect with full control"
            : "Connect"}
        </Submit>
      </div>
    </form>
  );
}
