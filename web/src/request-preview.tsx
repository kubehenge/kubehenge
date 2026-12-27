import { Fragment, type JSX } from "react";

import { credentialWord, fieldWord, grouped, refsWord, valueWord } from "./request-words";
import type { AssistantRequest, Input, Preview, Thing } from "./requests-api";
import type { ClusterRef } from "./types";
import { BreakableText, filled, Status } from "./ui";

const findings = "unaccepted-findings";
// Values longer than this, or of several lines, or hidden, stay in sight.
const short = 40;

function Things({
  title,
  things,
  clusters,
  tone = "",
}: {
  tone?: string;
  title: string;
  things: Thing[];
  clusters: ClusterRef[];
}): JSX.Element | null {
  if (things.length === 0) {
    return null;
  }
  return (
    <>
      <h4 className={`request-head ${tone}`}>{title}</h4>
      <ul className="request-list" aria-label={title}>
        {grouped(things, clusters).map((g) => (
          <li key={g.key}>
            {g.title}
            {g.names.length > 0 && <span className="request-names">{g.names.join(", ")}</span>}
          </li>
        ))}
      </ul>
    </>
  );
}

function said(change: { name: string; old?: string; new?: string }): string {
  const old = valueWord(change.name, change.old ?? "");
  const next = valueWord(change.name, change.new ?? "");
  if (filled(old) && filled(next)) {
    return `${old} to ${next}`;
  }
  return filled(next) ? `Set to ${next}` : `${old} removed`;
}

// A value the changes already show is left out, matched one to one so that nothing runs unseen.
function unshown(input: Input[], preview: Preview): Input[] {
  const changes = preview.changes ?? [];
  return input.filter((i) => {
    if (i.hidden === true) {
      return true;
    }
    const same = changes.filter((c) => c.new === i.value);
    if (same.some((c) => fieldWord(c.name) === fieldWord(i.field))) {
      return false;
    }
    return (
      /^(?:true|false|\d*)$/u.test(i.value) ||
      input.filter((o) => o.value === i.value).length !== 1 ||
      same.length !== 1
    );
  });
}

/** RequestInput is every value the assistant wrote that the changes do not show, each whole. */
export function RequestInput({
  input,
  preview,
  from,
}: {
  input: Input[];
  preview: Preview;
  from: string;
}): JSX.Element | null {
  const rest = unshown(input, preview);
  if (rest.length === 0) {
    return null;
  }
  return (
    <details
      className="request-input"
      open={rest.some((i) => i.hidden === true || i.value.includes("\n") || i.value.length > short)}
    >
      <summary className="request-add">Also sent by {from}</summary>
      <dl className="summary request-facts">
        {rest.map((i) => (
          <Fragment key={`${i.field} ${i.value}`}>
            <dt>{fieldWord(i.field)}</dt>
            <dd className="request-value">
              {i.hidden === true ? (
                "Hidden"
              ) : (
                // oxlint-disable-next-line jsx-a11y/no-noninteractive-tabindex, jsx-a11y/prefer-tag-over-role -- a value that scrolls takes the focus so the keyboard can read it in every browser
                <pre className="request-pre" role="group" tabIndex={0} aria-label={fieldWord(i.field)}>
                  {valueWord(i.field, i.value)}
                </pre>
              )}
            </dd>
          </Fragment>
        ))}
      </dl>
    </details>
  );
}

/** RequestPreview is what a request would do: what is lost first, then what changes and warnings. */
export function RequestPreview({ q, clusters }: { q: AssistantRequest; clusters: ClusterRef[] }): JSX.Element {
  const { preview } = q;
  const lost = preview.lost ?? [];
  const gone = new Set(lost.map((t) => `${t.kind} ${t.name}`));
  // The heading names these already.
  const named = new Set([...(q.clusters ?? []).map((c) => `Cluster ${c}`), "Setting management cluster"]);
  const affected = (preview.touched ?? []).filter(
    (t) => !gone.has(`${t.kind} ${t.name}`) && !named.has(`${t.kind} ${t.name}`),
  );
  const warnings = preview.warnings ?? [];
  const stops = warnings.filter((w) => w.stops === true);
  const notes = warnings.filter((w) => w.stops !== true);
  const changeWord = q.action === "change_credential" ? credentialWord : fieldWord;
  const to = q.action === "upgrade_cluster" ? preview.changes?.find((c) => c.name === "version")?.new : undefined;
  const lines = notes.map((w) => (
    <p key={`${w.code} ${w.text}`}>
      <Status state="warning" text={w.code === "no-backup" ? "Backups are off" : refsWord(w.text)} />
    </p>
  ));
  return (
    <>
      {lost.length > 0 && (
        <div className="callout callout-error">
          <Things tone="request-loss" title="You lose" things={lost} clusters={clusters} />
          {lines}
        </div>
      )}
      {stops.map((w) => (
        <div key={`${w.code} ${w.text}`} className="callout callout-error">
          <p className="callout-title">
            <Status state="error" text={w.code === findings ? "Upgrade finding" : "Problem"} />
          </p>
          {w.code === findings && <p>Apps may stop working during the upgrade</p>}
          <p>{refsWord(w.text)}</p>
          {w.code === findings && q.answers?.["findings"] === "accept" && <p>Approving accepts this finding</p>}
        </div>
      ))}
      {preview.changes && (
        <dl className="summary request-facts">
          {preview.changes.map((c) => {
            const headed = filled(to) && c.new === to && filled(c.old);
            return (
              <Fragment key={c.name}>
                <dt>{headed ? "Now on" : changeWord(c.name)}</dt>
                <dd>
                  <BreakableText text={headed ? (c.old ?? "") : said(c)} />
                </dd>
              </Fragment>
            );
          })}
        </dl>
      )}
      {lost.length === 0 && lines}
      <Things title="Affects" things={affected} clusters={clusters} />
      <Things title="Kept" things={preview.kept ?? []} clusters={clusters} />
    </>
  );
}
