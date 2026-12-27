import { Fragment, useEffect, useId, useRef, useState, type JSX, type RefObject } from "react";

import { consequenceOf } from "./consequences";
import { useFleet } from "./fleet";
import { useSend } from "./proof";
import { backedUp, offersBackUp, RequestDecision, Waits } from "./request-decision";
import { ClusterLinks, previews, RequestInput, RequestPreview } from "./request-preview";
import { asker, delayedWords, headline, standingOf, started } from "./request-words";
import {
  approved,
  approveRequest,
  followRequest,
  live as isLive,
  refuseRequest,
  toDecide,
  type AssistantRequest,
  type Decision,
  type RequestState,
} from "./requests-api";
import { Copy, ErrorBox, filled, pollRunning, Said, Status } from "./ui";

// Who decided reads by what they did. In every other state they had approved it.
const deciders: Partial<Record<RequestState, string>> = {
  refused: "Refused by",
  withdrawn: "Withdrawn by",
  cancelled: "Cancelled by",
};

const tick = 1000;
const minute = 60;

/** Countdown is how long a delayed change can still be cancelled. */
export function Countdown({ at, words }: { at: string; words: string }): JSX.Element {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), tick);
    return () => window.clearInterval(t);
  }, []);
  const left = Date.parse(at) - now;
  const seconds = Math.floor(left / tick);
  const clock = `${Math.floor(seconds / minute)}:${String(seconds % minute).padStart(2, "0")}`;
  return <span>{left > 0 ? `${words} ${clock}` : "Due now"}</span>;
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
      !(open && name === "backup" && backedUp.has(q.action ?? "") && (offersBackUp(q) || value !== "have_one")) &&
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
        <strong className="request-name">{q.assistant}</strong>
        {asker(q)}
      </figcaption>
      {filled(q.reason) ? (
        <blockquote className="request-quote">{q.reason}</blockquote>
      ) : (
        <p className="muted">No reason given</p>
      )}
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

// What a request waits for is a warning only while nobody has decided.
function Held({ q }: { q: AssistantRequest }): JSX.Element | null {
  if (!filled(q.held)) {
    return null;
  }
  return <p className={approved(q) ? undefined : "warning"}>{q.held[0]?.toUpperCase() + q.held.slice(1)}</p>;
}

// "Refused" then "Refused by" would say it twice, so the status says both at once.
function Standing({ q }: { q: AssistantRequest }): JSX.Element {
  const { state, text } = standingOf(q);
  const by = filled(q.by) ? `${deciders[q.state] ?? "Approved by"} ${q.by}` : undefined;
  const once = by?.startsWith(text) === true;
  return (
    <output>
      <span className={q.state === "waiting" && !approved(q) ? "visually-hidden" : undefined}>
        <Status state={state} text={once ? (by ?? text) : text} />
      </span>
      {!once && by !== undefined && <span className="muted"> {by}</span>}
      {q.state === "unknown" && <p className="warning">Check the cluster first</p>}
      {(q.state === "unknown" || started(q)) && <ClusterLinks refs={q.clusters ?? []} />}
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
  const live = isLive(q);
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

  const consequence = live ? consequenceOf(q, clusters) : undefined;
  const facts = (
    <>
      <RequestPreview q={q} clusters={clusters} />
      {q.input && <RequestInput input={q.input} preview={q.preview} from={q.assistant} />}
      {consequence !== undefined && <p className={q.preview.effect === "none" ? "muted" : "warning"}>{consequence}</p>}
    </>
  );

  return (
    <article className="panel box request" aria-labelledby={headingId}>
      <h3 className="request-title" id={headingId} ref={heading} tabIndex={-1}>
        {headline(q, clusters)}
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
      {q.state === "delayed" && q.runsAt !== undefined && (
        <p>
          <Countdown at={q.runsAt} words={delayedWords(q)[2]} />
        </p>
      )}
      {filled(q.note) && <p>Note: {q.note}</p>}
      {live && <Held q={q} />}
      {approved(q) && <Waits q={q} busy={busy} onApprove={approve} onRefuse={refuse} />}
      <Words q={q} />
      {live && facts}
      {!live && previews(q) && (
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
