import { useState, type JSX, type ReactNode } from "react";

import { blockOf, GateButton, Reason } from "./blocked";
import { Clashes, usePlan } from "./ManagementPlan";
import { without } from "./plan";
import { writePlan } from "./plan-store";
import type { SetupStatus, TemplateRefresh } from "./types";
import { Field, revealed, weekdayName, weekdays } from "./ui";

const defaultTime = "01:00";

export function ScheduleEdit({
  status,
  refresh,
  children,
}: {
  status: SetupStatus;
  refresh?: TemplateRefresh | undefined;
  children: ReactNode;
}): JSX.Element {
  const planning = usePlan();
  const [asked, setAsked] = useState(false);
  if (planning === undefined) {
    return <span>{children}</span>;
  }
  const { draft, changes } = planning;
  const planned = changes.some((c) => c.key === "templateRefresh");
  const { set } = draft;
  const switchOn = (): void => {
    set("refresh", true);
    setAsked(true);
  };
  if (!asked && !planned) {
    const block = status.job?.state === "running" ? undefined : blockOf(status.blocked, "apply");
    return (
      <span className="state-row">
        {children}
        <GateButton type="button" reason={block?.why} onClick={refresh === undefined ? switchOn : () => setAsked(true)}>
          {refresh === undefined ? "Switch on" : "Edit"}
        </GateButton>
        <Reason block={block} />
      </span>
    );
  }
  const { refreshWeekday, refreshTime } = draft.effective;
  return (
    <div ref={revealed} className="inline-edit">
      <Clashes planning={planning} keys={["templateRefresh"]} />
      <Field label="Day">
        {(id) => (
          <select id={id} value={refreshWeekday} onChange={(e) => set("refreshWeekday", e.target.value)}>
            {weekdays.map((d) => (
              <option key={d} value={d}>
                {weekdayName(d)}
              </option>
            ))}
          </select>
        )}
      </Field>
      <Field label="Time">
        {(id) => (
          <input
            id={id}
            type="time"
            value={refreshTime}
            onChange={(e) => set("refreshTime", e.target.value || defaultTime)}
          />
        )}
      </Field>
      <div className="actions">
        <button
          type="button"
          onClick={() => {
            writePlan((p) => without(p, "templateRefresh"));
            setAsked(false);
          }}
        >
          Cancel
        </button>
      </div>
    </div>
  );
}
