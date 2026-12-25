import { Fragment, type JSX } from "react";

import type { Preview, Thing } from "./requests-api";
import { BreakableText, Status } from "./ui";

const nameOf = (t: Thing): string => `${t.kind} ${t.name}`;

function Things({
  title,
  things,
  className,
}: {
  title: string;
  things: Thing[];
  className?: string;
}): JSX.Element | null {
  if (things.length === 0) {
    return null;
  }
  return (
    <div className={className}>
      <h4>{title}</h4>
      <ul aria-label={title}>
        {things.map((t) => (
          <li key={nameOf(t)}>{nameOf(t)}</li>
        ))}
      </ul>
    </div>
  );
}

function said({ old, new: next }: { old?: string; new?: string }): string {
  if (old && next) {
    return `${old} to ${next}`;
  }
  return next ? `Set to ${next}` : `${old ?? ""} removed`;
}

/** RequestPreview is what a request would do: what is lost first, then what changes and warnings. */
export function RequestPreview({ preview }: { preview: Preview }): JSX.Element {
  const lost = preview.lost ?? [];
  const gone = new Set(lost.map((t) => nameOf(t)));
  const affected = (preview.touched ?? []).filter((t) => !gone.has(nameOf(t)));
  return (
    <>
      <Things title="Lost" things={lost} className="warning" />
      {preview.changes && (
        <dl className="summary">
          {preview.changes.map((c) => (
            <Fragment key={c.name}>
              <dt>{c.name}</dt>
              <dd>
                <BreakableText text={said(c)} />
              </dd>
            </Fragment>
          ))}
        </dl>
      )}
      {preview.warnings?.map((w) => (
        <p key={`${w.code} ${w.text}`}>
          <Status state={w.stops === true ? "error" : "warning"} text={w.text} />
        </p>
      ))}
      <Things title="Affects" things={affected} />
      <Things title="Kept" things={preview.kept ?? []} />
    </>
  );
}
