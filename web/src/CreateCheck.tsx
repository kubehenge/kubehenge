import { Fragment, useEffect, useState, type JSX } from "react";

import { adminPath, sharedKeyAnchor } from "./admin-views";
import { ApiError, api } from "./api";
import { keyWaitText, type Room, type Step } from "./create-form";
import type { CreateCheck, CreateRequest } from "./types";
import { Status, bytes, errorMessage } from "./ui";

/** CheckRead is what the API server made of a new cluster, checked without creating it. */
export interface CheckRead {
  check?: CreateCheck;
  error?: string;
}

/**
 * useCreateCheck has the API server check a new cluster while active, and again each time the
 * request changes. An answer to an earlier request that arrives late is dropped. A cluster is
 * created only once the API server accepts exactly these settings. refusalOf gives the refusal of
 * the request it is given, so that a step can show it until the form changes.
 */
export function useCreateCheck(
  current: CreateRequest | undefined,
  active = false,
): {
  read: CheckRead | undefined;
  accepted: boolean;
  refusalOf: (req: CreateRequest) => string | undefined;
} {
  const [answer, setAnswer] = useState<{ read: CheckRead; asked: string }>();
  const key = JSON.stringify(current);
  useEffect(() => {
    let live = true;
    async function check(req: CreateRequest): Promise<void> {
      let read: CheckRead;
      try {
        read = { check: await api.checkCreate(req) };
      } catch (err) {
        read = { error: errorMessage(err) };
      }
      if (live) {
        setAnswer({ read, asked: JSON.stringify(req) });
      }
    }
    // oxlint-disable-next-line react/exhaustive-effect-dependencies -- keyed by the request's text
    if (active && current !== undefined) {
      void check(current);
    }
    return () => {
      live = false;
    };
    // The request's text stands for the request, which is new on every render.
    // oxlint-disable-next-line react-hooks/exhaustive-deps -- keyed by the request's text
  }, [active, key]);
  const read = answer !== undefined && answer.asked === key ? answer.read : undefined;
  const refusalOf = (req: CreateRequest): string | undefined =>
    answer?.asked === JSON.stringify(req) ? answer.read.error : undefined;
  return { read, accepted: read?.check !== undefined, refusalOf };
}

const unprocessable = 422;
const forbidden = 403;
const refusedStatus = new Set([unprocessable, forbidden]);
const namespacePrefix = "namespace: ";
// How long a name rests before it is asked about.
const namespaceRest = 300;

/** namespaceRefusal is the server's words for a new namespace it refuses, or undefined for any other error. */
export function namespaceRefusal(err: unknown): string | undefined {
  return err instanceof ApiError && refusedStatus.has(err.status) && err.message.startsWith(namespacePrefix)
    ? err.message.slice(namespacePrefix.length)
    : undefined;
}

/**
 * useNamespaceCheck has the server check the name of a new namespace once it rests, and gives why it
 * refuses the name, or "" while it does not or has not answered. Undefined asks nothing.
 */
export function useNamespaceCheck(name: string | undefined): string {
  const [answer, setAnswer] = useState<{ name: string; refusal: string }>();
  useEffect(() => {
    let live = true;
    const timer = setTimeout(() => {
      if (name === undefined) {
        return;
      }
      void (async () => {
        let refusal = "";
        try {
          await api.checkNamespace(name);
        } catch (err) {
          refusal = namespaceRefusal(err) ?? "";
        }
        if (live) {
          setAnswer({ name, refusal });
        }
      })();
    }, namespaceRest);
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [name]);
  return answer !== undefined && answer.name === name ? answer.refusal : "";
}

type CheckState = "ok" | "warning" | "error" | "progress";

interface Check {
  what: string;
  state: CheckState;
  text: string;
  /** Where to set what the check waits for. */
  fix?: JSX.Element;
}

/** sharedKeyLink opens the page where the key stored for every cluster is set, apart from the wizard. */
export const sharedKeyLink = (text: string): JSX.Element => (
  <a href={`${adminPath("backups")}#${sharedKeyAnchor}`} target="_blank" rel="noreferrer">
    {text}
  </a>
);

// serverCheck is what the API server made of these very settings. waits says what will not run yet.
function serverCheck(read: CheckRead | undefined, waits: string | undefined): Check {
  if (read === undefined) {
    return { what: "Settings", state: "progress", text: "Checking" };
  }
  if (read.check === undefined) {
    return { what: "Settings", state: "error", text: read.error ?? "Refused" };
  }
  return waits === undefined
    ? { what: "Settings", state: "ok", text: "Valid" }
    : { what: "Settings", state: "warning", text: `Creates now, ${waits} wait for key` };
}

function waitingFor(backups: boolean, snapshots: boolean): string | undefined {
  if (backups) {
    return "backups";
  }
  return snapshots ? "snapshots" : undefined;
}

/** NotCopied names what a cluster started from another does not get from it. */
export interface NotCopied {
  from: string;
  names: string[];
}

const notCopiedCheck = (n: NotCopied | undefined): Check[] =>
  n === undefined ? [] : [{ what: `Not copied from ${n.from}`, state: "warning", text: n.names.join(", ") }];

// roomCheck weighs what the VMs take against what is free: advice, since memory and disk free and
// fill as other VMs come and go.
function roomCheck(what: string, need: number, free: number | undefined): Check[] {
  if (free === undefined) {
    return [];
  }
  return need > free
    ? [{ what, state: "warning", text: `Needs ${bytes(need)}, ${bytes(free)} free` }]
    : [{ what, state: "ok", text: `${bytes(need)} needed, ${bytes(free)} free` }];
}

/** CreateChecks is what to know before creating: what the API server makes of it, and whether it fits. */
export function CreateChecks({
  read,
  room,
  backupsWait,
  snapshotsWait,
  onKey,
  notCopied,
}: {
  notCopied?: NotCopied | undefined;
  read: CheckRead | undefined;
  room: Room;
  backupsWait?: boolean | undefined;
  /** The etcd snapshots' words, where they wait for the key stored for every cluster. */
  snapshotsWait?: string | undefined;
  /** Goes to where the cluster's own key is entered. */
  onKey?: (() => void) | undefined;
}): JSX.Element {
  const checks: Check[] = [
    serverCheck(read, waitingFor(backupsWait === true, snapshotsWait !== undefined)),
    ...notCopiedCheck(notCopied),
    ...(backupsWait === true
      ? [
          {
            what: "Backups",
            state: "warning" as const,
            text: keyWaitText,
            fix: (
              <button type="button" onClick={onKey}>
                Enter a key
              </button>
            ),
          },
        ]
      : []),
    ...(snapshotsWait === undefined
      ? []
      : [
          {
            what: "etcd snapshots",
            state: "warning" as const,
            text: snapshotsWait,
            fix: (
              <button type="button" onClick={onKey}>
                Enter a key
              </button>
            ),
          },
        ]),
    ...roomCheck("Memory", room.memory, room.freeMemory),
    ...(room.nodeWarning === undefined
      ? []
      : [{ what: "Largest machine", state: "warning" as const, text: room.nodeWarning }]),
    ...roomCheck("Disk", room.disk, room.freeDisk),
    ...(room.growthWarning === undefined
      ? []
      : [{ what: "Most workers", state: "warning" as const, text: room.growthWarning }]),
  ];
  return (
    <dl className="preflight" aria-label="Before creating">
      {checks.map((ch) => (
        <div key={ch.what}>
          <dt>{ch.what}</dt>
          <dd>
            <Status state={ch.state} text={ch.text} />
            {ch.fix !== undefined && <> {ch.fix}</>}
          </dd>
        </div>
      ))}
    </dl>
  );
}

interface SummaryRows {
  step: Step;
  changed: [string, string][];
  rest: [string, string][];
}

function SummaryGroup({
  step,
  label,
  rows,
  onStep,
}: {
  step: Step;
  label: string;
  rows: [string, string][];
  onStep?: ((step: Step) => void) | undefined;
}): JSX.Element {
  return (
    <section className="confirm-group">
      <h4>
        {onStep === undefined ? (
          step
        ) : (
          <button type="button" className="link" aria-label={`Edit ${step}`} onClick={() => onStep(step)}>
            {step}
          </button>
        )}
      </h4>
      <SummaryList label={label} rows={rows} />
    </section>
  );
}

// Summary is what differs from the defaults, by step, and the rest folded away.
function Summary({ groups, onStep }: { groups: SummaryRows[]; onStep: (step: Step) => void }): JSX.Element {
  const changed = groups.filter((g) => g.changed.length > 0);
  const rest = groups.filter((g) => g.rest.length > 0);
  return (
    <>
      {changed.map((g) => (
        <SummaryGroup key={g.step} step={g.step} label={`${g.step} summary`} rows={g.changed} onStep={onStep} />
      ))}
      {rest.length > 0 && (
        <details className="advanced">
          <summary>Defaults</summary>
          {rest.map((g) => (
            <SummaryGroup
              key={g.step}
              step={g.step}
              label={`${g.step} defaults`}
              rows={g.rest}
              onStep={g.changed.length > 0 ? undefined : onStep}
            />
          ))}
        </details>
      )}
    </>
  );
}

/** ConfirmStep is the wizard's last step: the checks, what the cluster will be, and the cluster as YAML. */
export function ConfirmStep({
  read,
  room,
  summary,
  backupsWait,
  snapshotsWait,
  onKey,
  onStep,
  notCopied,
}: {
  notCopied?: NotCopied | undefined;
  read: CheckRead | undefined;
  room: Room;
  /** By step: what differs from the defaults and the addresses, and the rest. */
  summary: SummaryRows[] | undefined;
  backupsWait?: boolean | undefined;
  snapshotsWait?: string | undefined;
  onKey?: (() => void) | undefined;
  /** Goes back to a step. */
  onStep: (step: Step) => void;
}): JSX.Element {
  const manifest = read?.check?.manifest;
  return (
    <>
      <CreateChecks
        read={read}
        room={room}
        backupsWait={backupsWait}
        snapshotsWait={snapshotsWait}
        onKey={onKey}
        notCopied={notCopied}
      />
      {(read?.check?.warnings ?? []).map((w) => (
        <p key={w} className="warning">
          {w}
        </p>
      ))}
      <Summary groups={summary ?? []} onStep={onStep} />
      <details className="advanced">
        <summary>YAML</summary>
        <div className="actions">
          <CopyYAML manifest={manifest} />
        </div>
        <pre className="confirm" aria-label="YAML">
          {manifest}
        </pre>
      </details>
    </>
  );
}

function SummaryList({ label, rows }: { label: string; rows: [string, string][] }): JSX.Element {
  return (
    <dl className="summary" aria-label={label}>
      {rows.map(([k, v]) => (
        <Fragment key={k}>
          <dt>{k}</dt>
          <dd>{v}</dd>
        </Fragment>
      ))}
    </dl>
  );
}

/** CopyYAML copies the cluster, as the API server would store it, for kubectl apply or a Git repository. */
export function CopyYAML({ manifest }: { manifest: string | undefined }): JSX.Element {
  const [copied, setCopied] = useState(false);
  async function copy(text: string): Promise<void> {
    await navigator.clipboard.writeText(text);
    setCopied(true);
  }
  return (
    <button
      type="button"
      disabled={manifest === undefined}
      onClick={() => {
        if (manifest !== undefined) {
          void copy(manifest);
        }
      }}
    >
      {copied ? "Copied" : "Copy as YAML"}
    </button>
  );
}
