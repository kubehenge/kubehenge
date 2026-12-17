import { useEffect, useRef, useState, type JSX, type KeyboardEvent } from "react";

import type { BackupTarget } from "./types";
import { Field, filled, revealed, sentence } from "./ui";

export const maxTargets = 16;

// The chart's schema's patterns for a target.
const targetName = /^[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?$/u;
const targetBucket = /^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$/u;
const targetRegion = /^[a-z0-9-]{1,64}$/u;
const targetPrefix = /^[A-Za-z0-9!_*'()-][A-Za-z0-9!_.*'()-]*(?:\/[A-Za-z0-9!_*'()-][A-Za-z0-9!_.*'()-]*)*$/u;
const maxPrefix = 256;
const targetEndpoint = /^https:\/\/[^/?#@]+(?:\/[^?#]*)?$/u;
const maxEndpoint = 2048;

type TargetField = "name" | "endpoint" | "bucket" | "region" | "prefix" | "caCertificate";
type TargetFieldProblems = Partial<Record<TargetField, string>>;

const fieldOrder: TargetField[] = ["name", "endpoint", "bucket", "region", "prefix", "caCertificate"];

function endpointProblem(endpoint: string): string | undefined {
  let url: URL | undefined;
  try {
    url = new URL(endpoint);
  } catch {
    url = undefined;
  }
  return endpoint.length > maxEndpoint ||
    !targetEndpoint.test(endpoint) ||
    !url ||
    url.protocol !== "https:" ||
    url.search ||
    url.hash ||
    url.username ||
    url.password
    ? "enter an https:// URL without query, fragment or user, at most 2048 characters."
    : undefined;
}

/** fieldProblemsOf finds, field by field, what Kubehenge would refuse in each target. */
function fieldProblemsOf(targets: BackupTarget[]): TargetFieldProblems[] {
  const seen = new Set<string>();
  return targets.map((t) => {
    const p: TargetFieldProblems = {};
    if (!targetName.test(t.name)) {
      p.name = "use lowercase letters, digits and dashes.";
    } else if (seen.has(t.name)) {
      p.name = "this name is already used.";
    }
    seen.add(t.name);
    const endpoint = filled(t.endpoint) ? endpointProblem(t.endpoint) : undefined;
    if (endpoint !== undefined) {
      p.endpoint = endpoint;
    }
    if (!targetBucket.test(t.bucket)) {
      p.bucket = "use 3 to 63 lowercase letters, digits, dots and dashes.";
    }
    if (filled(t.region) && !targetRegion.test(t.region)) {
      p.region = "enter a region like eu-central-2.";
    }
    if (filled(t.prefix) && (t.prefix.length > maxPrefix || !targetPrefix.test(t.prefix))) {
      p.prefix = `use letters, digits and !_.*'()-, no folder starting with a dot, with / only between folders, at most ${maxPrefix}.`;
    }
    if (filled(t.caCertificate) && !t.caCertificate.includes("-----BEGIN CERTIFICATE-----")) {
      p.caCertificate = "paste a PEM certificate.";
    }
    return p;
  });
}

/** targetProblems lists what Kubehenge would refuse in a list of targets. */
export function targetProblems(targets: BackupTarget[]): string[] {
  const p: string[] = targets.length > maxTargets ? [`At most ${maxTargets} backup targets.`] : [];
  fieldProblemsOf(targets).forEach((found, i) => {
    for (const k of fieldOrder) {
      if (found[k] !== undefined) {
        p.push(`Backup target ${i + 1}: ${found[k]}`);
      }
    }
  });
  return p;
}

/** cleanTargets drops empty optional fields, so they take the module's defaults. */
export function cleanTargets(targets: BackupTarget[]): BackupTarget[] {
  return targets.map((t) => {
    const out: BackupTarget = { name: t.name.trim(), bucket: t.bucket.trim() };
    for (const k of ["endpoint", "region", "prefix"] as const) {
      const v = t[k]?.trim();
      if (filled(v)) {
        out[k] = v;
      }
    }
    if (filled(t.caCertificate)) {
      out.caCertificate = t.caCertificate;
    }
    if (t.noChecksums === true) {
      out.noChecksums = true;
    }
    return out;
  });
}

/** targetSummary names a target and where it keeps the backups. */
export function targetSummary(t: BackupTarget): string {
  let where = "AWS S3";
  if (filled(t.endpoint)) {
    where = URL.canParse(t.endpoint) ? new URL(t.endpoint).host : t.endpoint;
  }
  return `${t.name}: ${t.bucket}${filled(t.prefix) ? `/${t.prefix}` : ""} at ${where}`;
}

const blank = (): BackupTarget => ({ name: "", bucket: "" });

/**
 * BackupTargets edits the list of S3 stores clusters back up to. It starts from initial. The list
 * holds complete targets only: a new one is typed into a draft that joins the list once nothing in
 * it would be refused, so an empty or half-typed target never reaches the settings. A field of the
 * draft shows its problem once it was edited, or every field once the user tried to go on.
 */
export function BackupTargets({
  initial,
  showAll = false,
  onChange,
}: {
  initial: BackupTarget[];
  showAll?: boolean;
  onChange: (v: BackupTarget[]) => void;
}): JSX.Element {
  const [targets, setTargets] = useState<BackupTarget[]>(initial);
  const [draft, setDraft] = useState<BackupTarget>();
  const [edited, setEdited] = useState<ReadonlySet<string>>(new Set());
  const change = (next: BackupTarget[]) => {
    setTargets(next);
    onChange(next);
  };
  const update = (patch: Partial<BackupTarget>) => {
    setEdited((s) => new Set([...s, ...Object.keys(patch)]));
    setDraft((d) => ({ ...(d ?? blank()), ...patch }));
  };
  const open = (target: BackupTarget) => {
    setEdited(new Set());
    setDraft(target);
  };
  const found = draft === undefined ? {} : (fieldProblemsOf([...targets, draft])[targets.length] ?? {});
  const complete = draft !== undefined && Object.keys(found).length === 0;
  const add = () => {
    if (draft !== undefined && complete) {
      change([...targets, draft]);
      setDraft(undefined);
    }
  };
  // Enter in a field adds the target, not the whole setup's next step.
  const enter = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === "Enter") {
      e.preventDefault();
      add();
    }
  };
  const nameRef = useRef<HTMLInputElement>(null);
  const opened = draft !== undefined;
  useEffect(() => {
    if (opened) {
      nameRef.current?.focus();
    }
  }, [opened]);
  const error = (k: TargetField): string | undefined => {
    const problem = found[k];
    return problem !== undefined && (showAll || edited.has(k)) ? sentence(problem) : undefined;
  };
  return (
    <div className="providers">
      {targets.length === 0 && draft === undefined && <p className="muted">No backup targets</p>}
      {targets.length > 0 && (
        <ul className="target-list">
          {targets.map((target, i) => (
            <li key={target.name}>
              <span>{targetSummary(target)}</span>
              <button
                type="button"

                onClick={() => {
                  change(targets.filter((_, j) => j !== i));
                  open(target);
                }}
              >
                Edit {target.name}
              </button>
              <button type="button" onClick={() => change(targets.filter((_, j) => j !== i))}>
                Delete {target.name}
              </button>
            </li>
          ))}
        </ul>
      )}
      {draft !== undefined && (
        <fieldset ref={revealed} className="group">
          <legend>New backup target</legend>
          <Field label="Name" error={error("name")}>
            {(id) => (
              <input
                id={id}
                ref={nameRef}
                onKeyDown={enter}
                value={draft.name}
                onChange={(e) => update({ name: e.target.value.trim() })}
              />
            )}
          </Field>
          <Field label="Endpoint" hint="An https:// URL, or empty for AWS S3" error={error("endpoint")}>
            {(id) => (
              <input
                id={id}
                onKeyDown={enter}
                value={draft.endpoint ?? ""}
                onChange={(e) => update({ endpoint: e.target.value.trim() })}
              />
            )}
          </Field>
          <Field label="Bucket" error={error("bucket")}>
            {(id) => (
              <input
                id={id}
                onKeyDown={enter}
                value={draft.bucket}
                onChange={(e) => update({ bucket: e.target.value.trim() })}
              />
            )}
          </Field>
          <Field label="Region" hint="Empty for us-east-1" error={error("region")}>
            {(id) => (
              <input
                id={id}
                onKeyDown={enter}
                value={draft.region ?? ""}
                onChange={(e) => update({ region: e.target.value.trim() })}
              />
            )}
          </Field>
          <Field label="Prefix" error={error("prefix")}>
            {(id) => (
              <input
                id={id}
                onKeyDown={enter}
                value={draft.prefix ?? ""}
                onChange={(e) => update({ prefix: e.target.value.trim() })}
              />
            )}
          </Field>
          <Field label="CA certificate" hint="PEM, for a private CA only" error={error("caCertificate")}>
            {(id) => (
              <textarea
                id={id}
                rows={3}
                value={draft.caCertificate ?? ""}
                onChange={(e) => update({ caCertificate: e.target.value })}
              />
            )}
          </Field>
          <label className="check">
            <input
              type="checkbox"
              checked={draft.noChecksums !== true}
              onChange={(e) => update({ noChecksums: !e.target.checked })}
            />{" "}
            Send checksums
          </label>
          <p className="hint">Switch off if the store refuses checksums.</p>
          <div className="row-actions">
            <button type="button" disabled={!complete} onClick={add}>
              Add target
            </button>
            {!complete && <span className="action-reason">Enter a name and a bucket</span>}
            <button type="button" onClick={() => setDraft(undefined)}>
              Discard
            </button>
          </div>
        </fieldset>
      )}
      {draft === undefined && targets.length < maxTargets && (
        <button type="button" onClick={() => open(blank())}>
          Add backup target
        </button>
      )}
    </div>
  );
}
