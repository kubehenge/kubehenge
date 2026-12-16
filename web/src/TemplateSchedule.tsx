import { useState, type JSX } from "react";

import { GateButton, Reason, blockOf } from "./blocked";
import { ApplyDialog } from "./Setup";
import type { SetupStatus, TemplateRefresh } from "./types";
import { Field, weekdayName, weekdays } from "./ui";

// When the build runs unless the settings say otherwise, as the module has it.
const defaultDay = "Sun";
const defaultTime = "01:00";

function ScheduleDialog({
  status,
  refresh,
  onClose,
  onStarted,
}: {
  status: SetupStatus;
  refresh?: TemplateRefresh | undefined;
  onClose: () => void;
  onStarted: () => void;
}): JSX.Element | null {
  const saved = status.settings?.templateRefresh;
  const [day, setDay] = useState(saved?.weekday ?? refresh?.weekday ?? defaultDay);
  const [time, setTime] = useState(saved?.time ?? refresh?.time ?? defaultTime);
  if (status.settings === undefined) {
    return null;
  }
  // The schedule is a setting of the management cluster, so it is saved and applied as the rest are.
  const settings = { ...status.settings, templateRefresh: { ...saved, enabled: true, weekday: day, time } };
  const unchanged = refresh !== undefined && day === refresh.weekday && time === refresh.time;
  return (
    <ApplyDialog
      title="Edit build schedule"
      action="Apply"
      settings={settings}
      busy={status.busyClusters}
      unchanged={unchanged}
      onClose={onClose}
      onStarted={onStarted}
    >
      <Field label="Day">
        {(id) => (
          <select id={id} value={day} onChange={(e) => setDay(e.target.value)}>
            {weekdays.map((d) => (
              <option key={d} value={d}>
                {weekdayName(d)}
              </option>
            ))}
          </select>
        )}
      </Field>
      <Field label="Time">
        {(id) => <input id={id} type="time" value={time} onChange={(e) => setTime(e.target.value || defaultTime)} />}
      </Field>
    </ApplyDialog>
  );
}

/** ScheduleEdit changes when the automatic builds run, or switches them on. It applies the management cluster. */
export function ScheduleEdit({
  status,
  refresh,
  onStarted,
}: {
  status: SetupStatus;
  refresh?: TemplateRefresh | undefined;
  onStarted: () => void;
}): JSX.Element | null {
  const [open, setOpen] = useState(false);
  if (status.settings === undefined) {
    return null;
  }
  const block = blockOf(status.blocked, "apply");
  return (
    <>
      <GateButton type="button" reason={block?.why} onClick={() => setOpen(true)}>
        {refresh === undefined ? "Switch on…" : "Edit schedule…"}
      </GateButton>
      <Reason block={block} />
      {open && (
        <ScheduleDialog
          status={status}
          refresh={refresh}
          onClose={() => setOpen(false)}
          onStarted={() => {
            setOpen(false);
            onStarted();
          }}
        />
      )}
    </>
  );
}
