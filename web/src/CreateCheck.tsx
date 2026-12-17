import { Fragment, useEffect, useState, type JSX } from "react";

import { adminPath, sharedKeyAnchor } from "./admin-views";
import { ApiError, api } from "./api";
import { keyWaitText, type Room, type Step } from "./create-form";
import type { CreateCheck, CreateRequest } from "./types";
import { Status, bytes, errorMessage } from "./ui";

export interface CheckRead {
  check?: CreateCheck;
  error?: string;
}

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
const namespaceRest = 300;

export function namespaceRefusal(err: unknown): string | undefined {
  return err instanceof ApiError && refusedStatus.has(err.status) && err.message.startsWith(namespacePrefix)
    ? err.message.slice(namespacePrefix.length)
    : undefined;
}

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
  fix?: JSX.Element;
}

export const sharedKeyLink = (text: string): JSX.Element => (
  <a href={`${adminPath("backups")}#${sharedKeyAnchor}`} target="_blank" rel="noreferrer">
    {text}
  </a>
);

function serverCheck(read: CheckRead | undefined, waits: boolean): Check {
  if (read === undefined) {
    return { what: "Settings", state: "progress", text: "Checking" };
  }
  if (read.check === undefined) {
    return { what: "Settings", state: "error", text: read.error ?? "Refused" };
  }
  return waits
    ? { what: "Settings", state: "warning", text: "Incomplete: key missing" }
    : { what: "Settings", state: "ok", text: "Valid" };
}

function roomCheck(what: string, need: number, free: number | undefined): Check[] {
  if (free === undefined) {
    return [];
  }
  return need > free
    ? [{ what, state: "warning", text: `Needs ${bytes(need)}, ${bytes(free)} free` }]
    : [{ what, state: "ok", text: `${bytes(need)} needed, ${bytes(free)} free` }];
}

export function CreateChecks({
  read,
  room,
  backupsWait,
  snapshotsWait,
  onKey,
}: {
  read: CheckRead | undefined;
  room: Room;
  backupsWait?: boolean | undefined;
  snapshotsWait?: string | undefined;
  onKey?: (() => void) | undefined;
}): JSX.Element {
  const checks: Check[] = [
    serverCheck(read, backupsWait === true || snapshotsWait !== undefined),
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

export function ConfirmStep({
  read,
  room,
  summary,
  backupsWait,
  snapshotsWait,
  onKey,
  onStep,
}: {
  read: CheckRead | undefined;
  room: Room;
  summary: { step: Step; changed: [string, string][]; rest: [string, string][] }[] | undefined;
  backupsWait?: boolean | undefined;
  snapshotsWait?: string | undefined;
  onKey?: (() => void) | undefined;
  onStep: (step: Step) => void;
}): JSX.Element {
  const manifest = read?.check?.manifest;
  return (
    <>
      {(summary ?? []).map((g) => (
        <section key={g.step} className="confirm-group">
          <h4>
            <button type="button" className="link" aria-label={`Edit ${g.step}`} onClick={() => onStep(g.step)}>
              {g.step}
            </button>
          </h4>
          <SummaryList label={`${g.step} summary`} rows={[...g.changed, ...g.rest]} />
        </section>
      ))}
      <CreateChecks read={read} room={room} backupsWait={backupsWait} snapshotsWait={snapshotsWait} onKey={onKey} />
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
