import { useEffect, useMemo, useState, type JSX } from "react";

import { api } from "./api";
import { GateButton, Reason } from "./blocked";
import { CredentialField } from "./CredentialField";
import type { NotificationSent } from "./types";
import { Field, ErrorBox, ReadError, Status, age, errorMessage, filled, pollIdle, usePoll } from "./ui";

/** SentLine is a target's last sending: how it went, when, and what it was. */
function SentLine({ sent }: { sent: NotificationSent | undefined }): JSX.Element | null {
  if (sent?.at === undefined) {
    return null;
  }
  const failed = filled(sent.error);
  return (
    <div className="sent">
      <Status state={failed ? "error" : "ok"} text={`${failed ? "Failed" : "Sent"} ${age(sent.at)} ago`} />{" "}
      <span className="muted">{sent.title}</span>
      {failed && <div className="field-error">{sent.error}</div>}
    </div>
  );
}

const kindNames: Readonly<Record<string, string>> = {
  "notify-webhook": "Webhook",
  "notify-ntfy": "ntfy",
  "notify-email": "Email",
};

/** AddTarget is the one list of target types not yet in use, with the button that adds one. */
function AddTarget({
  options,
  locked,
  value,
  onPick,
  onAdd,
}: {
  options: string[];
  locked: boolean;
  value: string;
  onPick: (purpose: string) => void;
  onAdd: (purpose: string) => void;
}): JSX.Element {
  const chosen = options.includes(value) ? value : (options[0] ?? "");
  let reason: string | undefined;
  if (locked) {
    reason = "Only an administrator can add targets.";
  } else if (options.length === 0) {
    reason = "Every type is in use.";
  }
  return (
    <div className="state-row">
      <Field label="Target type">
        {(id) => (
          <select id={id} value={chosen} disabled={reason !== undefined} onChange={(e) => onPick(e.target.value)}>
            {options.map((o) => (
              <option key={o} value={o}>
                {kindNames[o]}
              </option>
            ))}
          </select>
        )}
      </Field>
      <GateButton reason={reason} onClick={() => onAdd(chosen)}>
        Add target
      </GateButton>
      {reason !== undefined && <span className="action-reason">{reason}</span>}
    </div>
  );
}

// The credentials that hold the notification targets.
const targets = ["notify-webhook", "notify-ntfy", "notify-email"];

/**
 * Notifications sets where the appliance sends cluster problems, failed runs and waiting requests, shows each
 * target's last sending and sends a test.
 */
export function Notifications(): JSX.Element {
  const read = usePoll(api.notifications, pollIdle);
  const { data, put } = read;
  const [testing, setTesting] = useState(false);
  const [error, setError] = useState<string>();
  const sent = Object.fromEntries((data ?? []).map((s) => [s.kind, s]));
  // What each target's stored settings came to: not read, not set or set. A test needs one set.
  const [states, setStates] = useState<Readonly<Record<string, "unread" | "unset" | "set">>>({});
  const [handleWebhookRead, handleNtfyRead, handleEmailRead] = useMemo(
    () =>
      targets.map((purpose) => (ok: boolean, set: boolean) => {
        let state: "unread" | "unset" | "set" = "unread";
        if (ok) {
          state = set ? "set" : "unset";
        }
        setStates((was) => ({ ...was, [purpose]: state }));
      }),
    [],
  );
  // Whether each type may be changed, read once so that only the targets in use are listed.
  const [canChange, setCanChange] = useState<Readonly<Record<string, boolean>>>({});
  useEffect(() => {
    const probe = async (purpose: string): Promise<void> => {
      try {
        const c = await api.storedCredential(purpose);
        setCanChange((was) => ({ ...was, [purpose]: c.canChange }));
        setStates((was) => ({ ...was, [purpose]: c.set ? "set" : "unset" }));
      } catch {
        setStates((was) => ({ ...was, [purpose]: "unread" }));
      }
    };
    for (const purpose of targets) {
      void probe(purpose);
    }
  }, []);
  // Types being added, which have no stored settings yet.
  const [adding, setAdding] = useState<readonly string[]>([]);
  const [pick, setPick] = useState("");
  const listed = (purpose: string): boolean => states[purpose] === "set" || adding.includes(purpose);
  const addable = targets.filter((t) => !listed(t) && states[t] !== undefined);
  const known = targets.filter((t) => states[t] !== undefined);
  let noTest: string | undefined;
  if (known.length === targets.length && !known.some((t) => states[t] === "set")) {
    noTest = known.every((t) => states[t] === "unread") ? "Targets not read." : "No target set.";
  }

  const test = async (): Promise<void> => {
    setTesting(true);
    setError(undefined);
    try {
      const tested = await api.testNotifications();
      put((shown) => [...(shown ?? []).filter((s) => !tested.some((t) => t.kind === s.kind)), ...tested]);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setTesting(false);
    }
  };
  const cancelAdd = (purpose: string): void => {
    setAdding((was) => was.filter((p) => p !== purpose));
  };
  const startTest = (): void => {
    void test();
  };

  return (
    <div className="box fields">
      <h3>Notifications</h3>
      {noTest === "No target set." && (
        <p>
          <Status state="warning" text="Off" />
        </p>
      )}
      <p className="muted">
        Targets get cluster problems lasting 5 minutes, failed runs, a silent management cluster and waiting requests.
      </p>
      {listed("notify-webhook") && (
        <CredentialField
          label="Webhook"
          purpose="notify-webhook"
          onRead={handleWebhookRead}
          keys={[
            {
              key: "url",
              label: "URL",
              plain: true,
              address: true,
              hint: "Each notice is a JSON POST to it.",
            },
          ]}
          startOpen={adding.includes("notify-webhook")}
          onCancel={() => cancelAdd("notify-webhook")}
          status={<SentLine sent={sent["notify-webhook"]} />}
        />
      )}
      {listed("notify-ntfy") && (
        <CredentialField
          label="ntfy"
          purpose="notify-ntfy"
          onRead={handleNtfyRead}
          keys={[
            {
              key: "url",
              label: "Topic URL",
              plain: true,
              address: true,
              hint: "Push service topic, such as https://ntfy.sh/your-topic",
            },
            { key: "token", label: "Access token", optional: true },
          ]}
          startOpen={adding.includes("notify-ntfy")}
          onCancel={() => cancelAdd("notify-ntfy")}
          status={<SentLine sent={sent["notify-ntfy"]} />}
        />
      )}
      {listed("notify-email") && (
        <CredentialField
          label="Email"
          purpose="notify-email"
          onRead={handleEmailRead}
          keys={[
            {
              key: "server",
              label: "SMTP server (host:port)",
              plain: true,
              hint: "Port 465 uses TLS, any other STARTTLS.",
            },
            { key: "from", label: "From", plain: true },
            { key: "to", label: "To", plain: true },
            { key: "username", label: "Username", plain: true, optional: true },
            { key: "password", label: "Password", optional: true },
            {
              key: "unencrypted",
              label: "Allow unencrypted",
              optional: true,
              tick: { warning: "Strongly discouraged. The mail password and messages can be read on the network." },
            },
          ]}
          startOpen={adding.includes("notify-email")}
          onCancel={() => cancelAdd("notify-email")}
          status={<SentLine sent={sent["notify-email"]} />}
        />
      )}
      {!adding.some((t) => states[t] !== "set") && (
        <AddTarget
          options={addable}
          locked={targets.every((t) => canChange[t] === false)}
          value={pick}
          onPick={setPick}
          onAdd={(purpose) => {
            setAdding((was) => [...was, purpose]);
            setPick("");
          }}
        />
      )}
      <div className="actions">
        <GateButton type="button" disabled={testing} reason={noTest} onClick={startTest}>
          Send test
        </GateButton>
        <Reason block={noTest === undefined ? undefined : { why: noTest }} />
      </div>
      <ErrorBox message={error} />
      <ReadError read={read} />
    </div>
  );
}
