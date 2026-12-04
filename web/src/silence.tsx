import { useState, type JSX } from "react";

import { api, type SilenceAsk } from "./api";
import { GateButton, Reason } from "./blocked";
import type { Silence } from "./types";
import { ErrorBox, RowMenu, errorMessage, silenceText } from "./ui";

const hour = 3_600_000;
const longHours = 4;
const tomorrowAt = 8;

type Choice = "1 hour" | "4 hours" | "Until tomorrow 08:00" | "Until the change ends";

// askFor is the request a choice makes, its end time counted from now.
function askFor(choice: Choice, now: Date): SilenceAsk {
  if (choice === "Until the change ends") {
    return { change: true };
  }
  if (choice === "Until tomorrow 08:00") {
    const tomorrow = new Date(now);
    tomorrow.setDate(tomorrow.getDate() + 1);
    tomorrow.setHours(tomorrowAt, 0, 0, 0);
    return { until: tomorrow.toISOString() };
  }
  const hours = choice === "1 hour" ? 1 : longHours;
  return { until: new Date(now.getTime() + hours * hour).toISOString() };
}

/** useAttempt runs a call, then onDone, and keeps the error that stopped it. */
function useAttempt(onDone: () => void): { error: string | undefined; run: (call: () => Promise<void>) => void } {
  const [error, setError] = useState<string>();
  const run = (call: () => Promise<void>): void => {
    setError(undefined);
    void (async () => {
      try {
        await call();
        onDone();
      } catch (err) {
        setError(errorMessage(err));
      }
    })();
  };
  return { error, run };
}

interface ItemProps {
  namespace: string;
  name: string;
  machine?: string | undefined;
  silenced: Silence | undefined;
  changing: boolean;
  can: boolean;
  why: string | undefined;
  onDone: () => void;
  onError: (message: string | undefined) => void;
}

/** SilenceItems are the menu items that silence a cluster, or one machine when named, and end a silence. */
export function SilenceItems({
  namespace,
  name,
  machine,
  silenced,
  changing,
  can,
  why,
  onDone,
  onError,
}: ItemProps): JSX.Element {
  const run = (call: () => Promise<void>): void => {
    onError(undefined);
    void (async () => {
      try {
        await call();
        onDone();
      } catch (err) {
        onError(errorMessage(err));
      }
    })();
  };
  const subject = machine ?? name;
  const choices: Choice[] = [
    "1 hour",
    "4 hours",
    "Until tomorrow 08:00",
    ...(changing ? (["Until the change ends"] as const) : []),
  ];
  return (
    <>
      {choices.map((c) => (
        <GateButton
          key={c}
          reason={can ? undefined : why}
          ariaLabel={`Silence ${subject} ${c.toLowerCase()}`}
          onClick={() => {
            run(async () =>
              api.silence(namespace, name, {
                ...askFor(c, new Date()),
                ...(machine === undefined ? {} : { machine }),
              }),
            );
          }}
        >
          {c}
        </GateButton>
      ))}
      {!can && why !== undefined && <Reason block={{ why }} />}
      {silenced !== undefined && (
        <GateButton
          reason={can ? undefined : why}
          ariaLabel={`Unsilence ${subject}`}
          onClick={() => {
            run(async () => api.unsilence(namespace, name, machine));
          }}
        >
          Unsilence
        </GateButton>
      )}
    </>
  );
}

/** SilenceMenu is the cluster page's Silence menu. A user who may not change the cluster sees every item off, with why. */
export function SilenceMenu({
  namespace,
  name,
  machine,
  silenced,
  changing,
  can,
  why,
  onDone,
}: Omit<ItemProps, "onError">): JSX.Element {
  const [error, setError] = useState<string>();
  return (
    <>
      <RowMenu label={`Silence ${machine ?? name}`} text="Silence">
        <SilenceItems
          namespace={namespace}
          name={name}
          machine={machine}
          silenced={silenced}
          changing={changing}
          can={can}
          why={why}
          onDone={onDone}
          onError={setError}
        />
      </RowMenu>
      <ErrorBox message={error} />
    </>
  );
}

/** SilenceLine is the line under a cluster's title while it is silenced, with the button that ends it. */
export function SilenceLine({
  namespace,
  name,
  silenced,
  can,
  why,
  onDone,
}: {
  namespace: string;
  name: string;
  silenced: Silence;
  can: boolean;
  why: string | undefined;
  onDone: () => void;
}): JSX.Element {
  const { error, run } = useAttempt(onDone);
  return (
    <div className="silence-line muted">
      <span>{silenceText(silenced)}</span>
      <GateButton
        reason={can ? undefined : why}
        ariaLabel={`Unsilence ${name}`}
        onClick={() => {
          run(async () => api.unsilence(namespace, name));
        }}
      >
        Unsilence
      </GateButton>
      <ErrorBox message={error} />
    </div>
  );
}
