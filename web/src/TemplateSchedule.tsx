import { useState, type JSX, type ReactNode } from "react";

import { api } from "./api";
import { GateButton, Reason, Submit, blockOf } from "./blocked";
import type { SetupStatus, TemplateRefresh } from "./types";
import {
  ErrorBox,
  Field,
  errorMessage,
  revealed,
  passphraseMissing,
  useStatePassphrase,
  useUnchangedSince,
  weekdayName,
  weekdays,
} from "./ui";

const defaultDay = "Sun";
const defaultTime = "01:00";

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
  const saved = status.settings?.templateRefresh;
  const [day, setDay] = useState(saved?.weekday ?? refresh?.weekday ?? defaultDay);
  const [time, setTime] = useState(saved?.time ?? refresh?.time ?? defaultTime);
  const [passphrase, setPassphrase] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const ask = useStatePassphrase();
  const unchangedSince = useUnchangedSince(saved, "The schedule changed meanwhile. Save again to keep yours.");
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
      const { settings: newest = settings, settingsStamp } = await api.setupStatus();
      const templateRefresh = { ...newest.templateRefresh, enabled: true, weekday: day, time };
      unchangedSince(newest.templateRefresh, templateRefresh);
      await api.setup({ ...newest, templateRefresh }, passphrase, { stamp: settingsStamp });
      onStarted();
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
