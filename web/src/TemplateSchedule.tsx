import { useState, type JSX, type ReactNode } from "react";

import { api, sendAgain } from "./api";
import { GateButton, Reason, Submit, blockOf } from "./blocked";
import { useDraft } from "./draft";
import type { SetupStatus, TemplateRefresh } from "./types";
import {
  ErrorBox,
  Field,
  errorMessage,
  revealed,
  passphraseMissing,
  Theirs,
  useStatePassphrase,
  weekdayName,
  weekdays,
  settingsWrites,
} from "./ui";

const defaultDay = "Sun";
const defaultTime = "01:00";

type Times = { weekday?: string | undefined; time?: string | undefined } | undefined;

const scheduleOf = (saved: Times, shown: Times): { weekday: string; time: string } => ({
  weekday: saved?.weekday ?? shown?.weekday ?? defaultDay,
  time: saved?.time ?? shown?.time ?? defaultTime,
});

function ScheduleForm({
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
  const draft = useDraft(scheduleOf(status.settings?.templateRefresh, refresh));
  const { weekday: day, time } = draft.values;
  const [passphrase, setPassphrase] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const ask = useStatePassphrase();
  const { settings } = status;
  if (settings === undefined) {
    return null;
  }
  const unchanged = refresh !== undefined && day === refresh.weekday && time === refresh.time;
  const problem = passphraseMissing(ask, passphrase) ? "Enter the state passphrase." : undefined;
  const save = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      const started = await sendAgain(async () => {
        const { settings: newest = settings, settingsStamp } = await api.setupStatus();
        const merged = draft.check(scheduleOf(newest.templateRefresh, refresh));
        if (merged === undefined) {
          return false;
        }
        const templateRefresh = { ...newest.templateRefresh, enabled: true, ...merged };
        await api.setup({ ...newest, templateRefresh }, passphrase, { stamp: settingsStamp });
        return true;
      });
      if (started) {
        onStarted();
      } else {
        setBusy(false);
      }
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <form
      ref={revealed}
      className="inline-edit"
      onSubmit={(e) => {
        e.preventDefault();
        void save();
      }}
    >
      <Field label="Day">
        {(id) => (
          <select id={id} value={day} onChange={(e) => draft.set({ weekday: e.target.value })}>
            {weekdays.map((d) => (
              <option key={d} value={d}>
                {weekdayName(d)}
              </option>
            ))}
          </select>
        )}
      </Field>
      <Theirs
        value={draft.theirs.weekday === undefined ? undefined : weekdayName(draft.theirs.weekday)}
        what={settingsWrites.apply}
        onUse={() => draft.takeTheirs("weekday")}
      />
      <Field label="Time">
        {(id) => (
          <input
            id={id}
            type="time"
            value={time}
            onChange={(e) => draft.set({ time: e.target.value || defaultTime })}
          />
        )}
      </Field>
      <Theirs value={draft.theirs.time} what={settingsWrites.apply} onUse={() => draft.takeTheirs("time")} />
      {ask && (
        <Field label="State passphrase">
          {(id) => (
            <input
              id={id}
              type="password"
              autoComplete="current-password"
              value={passphrase}
              onChange={(e) => setPassphrase(e.target.value)}
            />
          )}
        </Field>
      )}
      <ErrorBox message={error} />
      <div className="actions">
        <button type="button" onClick={onClose}>
          Cancel
        </button>
        {!unchanged && (
          <Submit busy={busy} problem={problem}>
            Save
          </Submit>
        )}
      </div>
    </form>
  );
}

export function ScheduleEdit({
  status,
  refresh,
  onStarted,
  children,
}: {
  status: SetupStatus;
  refresh?: TemplateRefresh | undefined;
  onStarted: () => void;
  children: ReactNode;
}): JSX.Element {
  const [open, setOpen] = useState(false);
  if (open) {
    return (
      <ScheduleForm
        status={status}
        refresh={refresh}
        onClose={() => setOpen(false)}
        onStarted={() => {
          setOpen(false);
          onStarted();
        }}
      />
    );
  }
  if (status.settings === undefined) {
    return <span>{children}</span>;
  }
  const block = blockOf(status.blocked, "apply");
  return (
    <span className="state-row">
      {children}
      <GateButton type="button" reason={block?.why} onClick={() => setOpen(true)}>
        {refresh === undefined ? "Switch on" : "Edit"}
      </GateButton>
      <Reason block={block} />
    </span>
  );
}
