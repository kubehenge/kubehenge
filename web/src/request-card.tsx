import { Fragment, useEffect, useId, useRef, useState, type JSX, type RefObject } from "react";

import { useFleet } from "./fleet";
import { useSend } from "./proof";
import { backedUp, RequestDecision } from "./request-decision";
import { RequestInput, RequestPreview } from "./request-preview";
import { clusterWord, headline } from "./request-words";
import {
  approveRequest,
  askAgainRequest,
  followRequest,
  refuseRequest,
  toDecide,
  type AssistantRequest,
  type Decision,
  type RequestState,
} from "./requests-api";
import { age, Copy, duration, ErrorBox, filled, pollRunning, Said, Status } from "./ui";

const states: Record<RequestState, { state: Parameters<typeof Status>[0]["state"]; text: string }> = {
  waiting: { state: "warning", text: "Waiting" },
  delayed: { state: "progress", text: "Delayed" },
  acting: { state: "progress", text: "Running" },
  done: { state: "ok", text: "Done" },
  failed: { state: "error", text: "Failed" },
  refused: { state: "idle", text: "Refused" },
  withdrawn: { state: "idle", text: "Withdrawn" },
  cancelled: { state: "idle", text: "Cancelled" },
  outdated: { state: "warning", text: "Outdated" },
  unknown: { state: "warning", text: "Unknown" },
};

// Who decided reads by what they did. In every other state they had approved it.
const deciders: Partial<Record<RequestState, string>> = {
  refused: "Refused by",
  withdrawn: "Withdrawn by",
  cancelled: "Cancelled by",
};

const tick = 1000;
// A refusal blocks the same change for this long.
const blocked = 3_600_000;

function Countdown({ at }: { at: string }): JSX.Element {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), tick);
    return () => window.clearInterval(t);
  }, []);
  const left = Date.parse(at) - now;
  return <p>{left > 0 ? `Runs in ${duration(left)}` : "Due now"}</p>;
}

/** useFollow waits on a running request until it ends. */
function useFollow(id: string, acting: boolean, show: ((q: AssistantRequest) => void) | undefined): void {
  useEffect(() => {
    let timer: number | undefined;
    let gone = false;
    async function follow(): Promise<void> {
      let again = true;
      try {
        const now = await followRequest(id);
        if (!gone) {
          show?.(now);
          again = now.state === "acting";
        }
      } catch {
        // The list is read again meanwhile, and says what is wrong.
      }
      if (!gone && again) {
        timer = window.setTimeout(() => {
          void follow();
        }, pollRunning);
      }
    }
    if (acting) {
      void follow();
    }
    return () => {
      gone = true;
      window.clearTimeout(timer);
    };
  }, [id, acting, show]);
}

// The buttons go once a request is decided, so the focus they held moves to the request's heading.
function useHeadingFocus(open: boolean, linked: boolean): RefObject<HTMLHeadingElement | null> {
  const heading = useRef<HTMLHeadingElement>(null);
  const wasOpen = useRef(open);
  useEffect(() => {
    if (linked) {
      heading.current?.focus();
    }
  }, [linked]);
  useEffect(() => {
    if (wasOpen.current && !open && document.activeElement === document.body) {
      heading.current?.focus();
    }
    wasOpen.current = open;
  }, [open]);
  return heading;
}

function AskAgain({ q, busy, onAsk }: { q: AssistantRequest; busy: boolean; onAsk: () => void }): JSX.Element | null {
  // oxlint-disable-next-line react/hook-use-state -- read once as the card opens, and never set
  const [opened] = useState(Date.now);
  const stillBlocked = opened - Date.parse(q.finished ?? "") < blocked;
  if (q.state !== "refused" || q.askAgain === true || !stillBlocked) {
    return null;
  }
  return (
    <div className="actions">
      <button type="button" disabled={busy} onClick={onAsk}>
        Allow asking again
      </button>
    </div>
  );
}

const answerNames: Record<string, string> = {
  asked_again: "Asked again",
  autoscaling: "Autoscaling",
  backup: "Backup",
  findings: "Upgrade findings",
  instead: "Instead",
  last_backup: "Last backup",
  left_behind: "Left behind",
  template: "Template",
};

const answerValues: Record<string, string> = {
  accept: "Accept",
  back_up_first: "Back up first",
  build: "Build",
  delete: "Delete",
  etcd_snapshot: "Etcd snapshot",
  have_one: "Have one",
  none: "None",
  take_first: "Back up first",
  turn_off: "Turn off",
  yes: "Yes",
};

// The answers the card shows elsewhere while a person decides: the tick and the accepted finding.
function otherAnswers(q: AssistantRequest): [string, string][] {
  const open = toDecide(q) && !filled(q.cannotApprove);
  const warned = new Set(q.preview.warnings?.map((w) => w.code));
  return Object.entries(q.answers ?? {}).filter(
    ([name, value]) =>
      !(open && name === "backup" && backedUp.has(q.action ?? "")) &&
      !(warned.has("unaccepted-findings") && name === "findings" && value === "accept") &&
      !(warned.has("no-backup") && name === "backup" && value === "none"),
  );
}

// The reason and the answers are both the assistant's, never the person's.
function Words({ q }: { q: AssistantRequest }): JSX.Element {
  const answers = otherAnswers(q);
  return (
    <figure className="request-words">
      <figcaption className="request-who">
        <strong className="request-name">{q.assistant}</strong>, for {q.person}, {age(q.created)} ago
      </figcaption>
      {filled(q.reason) && <blockquote className="request-quote">{q.reason}</blockquote>}
      {answers.length > 0 && (
        <dl className="summary request-facts">
          {answers.map(([name, value]) => (
            <Fragment key={name}>
              <dt>{answerNames[name] ?? name}</dt>
              <dd className="request-value">{answerValues[value] ?? value}</dd>
            </Fragment>
          ))}
        </dl>
      )}
    </figure>
  );
}

// "Refused" then "Refused by" would say it twice, so the status says both at once.
function Standing({ q }: { q: AssistantRequest }): JSX.Element {
  const { state, text } = states[q.state];
  const by = filled(q.by) ? `${deciders[q.state] ?? "Approved by"} ${q.by}` : undefined;
  const once = by?.startsWith(text) === true;
  return (
    <output>
      <span className={q.state === "waiting" ? "visually-hidden" : undefined}>
        <Status state={state} text={once ? (by ?? text) : text} />
      </span>
      {!once && by !== undefined && <span className="muted"> {by}</span>}
      {q.state === "unknown" && <p className="warning">Check the cluster first</p>}
      {filled(q.outcome) && (
        <p>
          <Said text={q.outcome} />
        </p>
      )}
    </output>
  );
}

/** RequestCard is one request: what would happen, who asks and why, and where it stands. */
export function RequestCard({ q, linked }: { q: AssistantRequest; linked: boolean }): JSX.Element {
  const fleet = useFleet();
  const headingId = useId();
  const open = toDecide(q);
  const live = open || q.state === "acting";
  const clusters = fleet?.clusters ?? [];
  const heading = useHeadingFocus(open, linked);
  const { busy, error, send } = useSend();
  // Only the approval's own answer holds it, so a later read of the list cannot take it away.
  const [once, setOnce] = useState<string>();
  useFollow(q.id, q.state === "acting", fleet?.showRequest);

  const decide = (call: () => Promise<AssistantRequest>): void => {
    void send(async () => {
      try {
        const after = await call();
        if (filled(after.once)) {
          setOnce(after.once);
        }
        fleet?.showRequest(after);
      } finally {
        void fleet?.requestsRead.reload();
      }
    });
  };
  const approve = (decision: Decision): void => decide(() => approveRequest(q.id, { ...decision, digest: q.digest }));
  const refuse = (decision: Decision): void => decide(() => refuseRequest(q.id, decision));

  const facts = (
    <>
      <RequestPreview q={q} clusters={clusters} />
      {q.input && <RequestInput input={q.input} preview={q.preview} from={q.assistant} />}
    </>
  );

  return (
    <article className="panel box request" aria-labelledby={headingId}>
      <h3 className="request-title" id={headingId} ref={heading} tabIndex={-1}>
        {headline(
          q,
          (q.clusters ?? []).map((ref) => clusterWord(ref, clusters)),
        )}
      </h3>
      <Standing q={q} />
      {once !== undefined && (
        <>
          <p>New API token, shown once</p>
          <code className="command">{once}</code>
          <div className="actions">
            <Copy text={once} label="Copy token" />
          </div>
        </>
      )}
      {q.state === "delayed" && q.runs !== undefined && <Countdown at={q.runs} />}
      {filled(q.note) && <p>Note: {q.note}</p>}
      {filled(q.held) && live && <p className="warning">{q.held[0]?.toUpperCase() + q.held.slice(1)}</p>}
      <AskAgain q={q} busy={busy} onAsk={() => decide(() => askAgainRequest(q.id))} />
      <Words q={q} />
      {live ? (
        facts
      ) : (
        <details open={linked}>
          <summary>Details</summary>
          {facts}
        </details>
      )}
      {open && <RequestDecision q={q} busy={busy} onApprove={approve} onRefuse={refuse} />}
      <ErrorBox message={error} focus />
    </article>
  );
}
