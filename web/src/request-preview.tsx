import { Fragment, type JSX } from "react";

import type { Input, Preview, Thing } from "./requests-api";
import { BreakableText, filled, Status } from "./ui";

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
  if (filled(old) && filled(next)) {
    return `${old} to ${next}`;
  }
  return filled(next) ? `Set to ${next}` : `${old ?? ""} removed`;
}

/** RequestInput is every value the assistant wrote, each whole. */
export function RequestInput({ input }: { input: Input[] }): JSX.Element {
  return (
    <figure>
      <figcaption>The assistant&apos;s input</figcaption>
      <dl>
        {input.map((i) => (
          <Fragment key={`${i.field} ${i.value}`}>
            <dt>{i.field}</dt>
            <dd>
              {i.hidden === true ? (
                "Hidden"
              ) : (
                // oxlint-disable-next-line jsx-a11y/no-noninteractive-tabindex, jsx-a11y/prefer-tag-over-role -- a value that scrolls takes the focus so the keyboard can read it in every browser
                <pre role="group" tabIndex={0} aria-label={i.field}>
                  {i.value}
                </pre>
              )}
            </dd>
          </Fragment>
        ))}
      </dl>
    </figure>
  );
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
