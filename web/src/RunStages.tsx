import type { JSX } from "react";

import { Status } from "./ui";

export interface Stage {
  name: string;
  state: "done" | "running" | "waiting" | "failed";
  /** A count or a note beside the name, such as "2 of 14". */
  note?: string;
}

const marks = { done: "ok", running: "progress", waiting: "idle", failed: "error" } as const;
const words = { done: "Done", running: "Under way", waiting: "Waiting", failed: "Failed" } as const;

/** RunStages lists the named parts of a run, each with where it stands, in the order it takes them. */
export function RunStages({ stages, label }: { stages: Stage[]; label: string }): JSX.Element {
  return (
    <ol className="stages" aria-label={label} aria-live="polite">
      {stages.map((s) => (
        <li key={s.name} className={`stage stage-${s.state}`}>
          <Status state={marks[s.state]} text={s.name} />
          <span className="visually-hidden">: {words[s.state]}</span>
          {s.note !== undefined && <span className="stage-note">{s.note}</span>}
        </li>
      ))}
    </ol>
  );
}
