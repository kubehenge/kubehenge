import { useEffect, useId, useRef, useState, type JSX, type RefObject } from "react";

import { useFleet } from "./fleet";
import { useSend } from "./proof";
import { RequestDecision } from "./request-decision";
import { RequestInput, RequestPreview } from "./request-preview";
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
import { age, duration, ErrorBox, filled, pollRunning, Said, Status } from "./ui";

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

/** RequestCard is one request: who asks, what for, what would happen, and where it stands. */
export function RequestCard({ q, linked }: { q: AssistantRequest; linked: boolean }): JSX.Element {
  const fleet = useFleet();
  const headingId = useId();
  const open = toDecide(q);
  // oxlint-disable-next-line react/hook-use-state -- read once as the card opens, and never set
  const [unfolded] = useState(() => open || q.state === "acting" || linked);
  const heading = useHeadingFocus(open, linked);
  const { busy, error, send } = useSend();
  useFollow(q.id, q.state === "acting", fleet?.showRequest);

  const decide = (call: () => Promise<AssistantRequest>): void => {
    void send(async () => {
      try {
        fleet?.showRequest(await call());
      } finally {
        void fleet?.requestsRead.reload();
      }
    });
  };
  const approve = (decision: Decision): void => decide(() => approveRequest(q.id, { ...decision, digest: q.digest }));
  const refuse = (decision: Decision): void => decide(() => refuseRequest(q.id, decision));

  return (
    <article className="panel box request" aria-labelledby={headingId}>
      <h3 id={headingId} ref={heading} tabIndex={-1}>
        {q.title}
        {q.clusters !== undefined && q.clusters.length > 0 ? ` on ${q.clusters.join(", ")}` : ""}
      </h3>
      <p className="muted">
        {q.assistant}, for {q.person}, {age(q.created)} ago
      </p>
      <output>
        <Status state={states[q.state].state} text={states[q.state].text} />
        {q.state === "unknown" && <p className="warning">Check the cluster first</p>}
        {filled(q.outcome) && (
          <p>
            <Said text={q.outcome} />
          </p>
        )}
      </output>
      {q.state === "delayed" && q.runs !== undefined && <Countdown at={q.runs} />}
      {filled(q.by) && (
        <p>
          {deciders[q.state] ?? "Approved by"} {q.by}
        </p>
      )}
      {filled(q.note) && <p>Note: {q.note}</p>}
      {filled(q.held) && (open || q.state === "acting") && (
        <p className="warning">{q.held[0]?.toUpperCase() + q.held.slice(1)}</p>
      )}
      <AskAgain q={q} busy={busy} onAsk={() => decide(() => askAgainRequest(q.id))} />
      <details open={unfolded}>
        <summary>Details</summary>
        {filled(q.reason) && (
          <figure>
            <figcaption>The assistant&apos;s words</figcaption>
            <blockquote>{q.reason}</blockquote>
          </figure>
        )}
        <RequestPreview preview={q.preview} />
        {q.input && <RequestInput input={q.input} />}
      </details>
      {open && <RequestDecision q={q} busy={busy} onApprove={approve} onRefuse={refuse} />}
      <ErrorBox message={error} focus />
    </article>
  );
}
