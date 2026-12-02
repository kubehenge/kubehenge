import { useMemo, useState, type JSX } from "react";

import { api } from "./api";
import { CredentialField } from "./CredentialField";
import type { NotificationSent } from "./types";
import { ErrorBox, ReadError, Status, age, errorMessage, filled, pollIdle, usePoll } from "./ui";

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

// The credentials that hold the notification targets.
const targets = ["notify-webhook", "notify-ntfy", "notify-email"];

/**
 * Notifications sets where the appliance sends cluster problems and failed runs, shows each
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
  const startTest = (): void => {
    void test();
  };

  return (
    <div className="box fields">
      <h3>Notify on</h3>
      <ul>
        <li>A cluster problem that stands for 5 minutes</li>
        <li>An unanswering management cluster</li>
        <li>A failed run</li>
      </ul>
      <CredentialField
        label="Webhook"
        purpose="notify-webhook"
        onRead={handleWebhookRead}
        keys={[{ key: "url", label: "URL", plain: true, address: true, hint: "Each notice is a JSON POST to it." }]}
        status={<SentLine sent={sent["notify-webhook"]} />}
      />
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
        status={<SentLine sent={sent["notify-ntfy"]} />}
      />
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
        ]}
        status={<SentLine sent={sent["notify-email"]} />}
      />
      <div className="actions">
        <button type="button" disabled={testing || noTest !== undefined} title={noTest} onClick={startTest}>
          Send test
        </button>
        {noTest !== undefined && <span className="action-reason">{noTest}</span>}
      </div>
      <ErrorBox message={error} />
      <ReadError read={read} />
    </div>
  );
}
