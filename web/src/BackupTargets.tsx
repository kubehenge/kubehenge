import { useEffect, useRef, useState, type JSX, type KeyboardEvent } from "react";

import { GateButton } from "./blocked";
import type { BackupTarget, TargetKeyChanges, TargetKeyState } from "./types";
import { Field, filled, revealed, sentence } from "./ui";

export const maxTargets = 16;

// The chart's schema's patterns for a target.
const targetName = /^[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?$/u;
const targetBucket = /^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$/u;
const targetRegion = /^[a-z0-9-]{1,64}$/u;
const targetPrefix = /^[A-Za-z0-9!_*'()-][A-Za-z0-9!_.*'()-]*(?:\/[A-Za-z0-9!_*'()-][A-Za-z0-9!_.*'()-]*)*$/u;
const maxPrefix = 256;
const targetEndpoint = /^https?:\/\/[^/?#@]+(?:\/[^?#]*)?$/u;
const maxEndpoint = 2048;

type TargetField = "name" | "endpoint" | "bucket" | "region" | "prefix" | "caCertificate";
type TargetFieldProblems = Partial<Record<TargetField, string>>;

const fieldOrder: TargetField[] = ["name", "endpoint", "bucket", "region", "prefix", "caCertificate"];

const isHTTP = (endpoint: string | undefined): boolean => endpoint?.startsWith("http://") === true;

function endpointProblem(endpoint: string, allowHTTP: boolean): string | undefined {
  let url: URL | undefined;
  try {
    url = new URL(endpoint);
  } catch {
    url = undefined;
  }
  if (isHTTP(endpoint) && !allowHTTP) {
    return "enter an https:// URL, or tick Allow http.";
  }
  return endpoint.length > maxEndpoint ||
    !targetEndpoint.test(endpoint) ||
    !url ||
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
    const endpoint = filled(t.endpoint) ? endpointProblem(t.endpoint, t.allowHTTP === true) : undefined;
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
    if (t.noSSEC === true || isHTTP(out.endpoint)) {
      out.noSSEC = true;
    }
    if (t.allowHTTP === true) {
      out.allowHTTP = true;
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

/** The stored keys of the targets and the changes to them that are not saved yet. */
export interface TargetKeys {
  state: Record<string, TargetKeyState>;
  pending: TargetKeyChanges;
  /** change takes a key typed or removed on a target, with the list as it then is. */
  change: (name: string, values: TargetKeyChanges[string], targets: BackupTarget[]) => void;
}

// The key typed into the form: null removes the stored one, undefined leaves it.
type KeyDraft = TargetKeyChanges[string] | undefined;

const halfTyped = (k: KeyDraft): boolean =>
  k !== undefined && k !== null && (k.accessKeyID === "") !== (k.secretAccessKey === "");

const hasStoredKey = (keys: TargetKeys, name: string | undefined): boolean =>
  name !== undefined && keys.state[name]?.set === true;

function keyText(keys: TargetKeys, name: string): string {
  if (keys.pending[name] !== undefined) {
    return keys.pending[name] === null ? "Key removed on Apply" : "Key saved on Apply";
  }
  const k = keys.state[name];
  return [
    k?.set === true ? "Key set" : "No key",
    ...(k?.old === undefined ? [] : [`Old key: ${k.old.join(", ")}`]),
    ...(k?.failing === undefined ? [] : [`Snapshots failing: ${k.failing.join(", ")}`]),
  ].join(". ");
}

function KeyInputs({
  stored,
  used,
  value,
  onChange,
  onKeyDown,
}: {
  stored: boolean;
  used: boolean;
  value: KeyDraft;
  onChange: (v: KeyDraft) => void;
  onKeyDown: (e: KeyboardEvent<HTMLInputElement>) => void;
}): JSX.Element {
  if (stored && (value === undefined || value === null)) {
    return (
      <>
        <Field label="Access key">
          {() => (
            <span className="state-row">
              <span className="muted">{value === null ? "Removed" : "Set"}</span>
              <button type="button" onClick={() => onChange({ accessKeyID: "", secretAccessKey: "" })}>
                Replace
              </button>
              <button type="button" onClick={() => onChange(value === null ? undefined : null)}>
                {value === null ? "Keep" : "Remove"}
              </button>
            </span>
          )}
        </Field>
        {value === null && used && <p className="hint">Velero and management backups keep it, but snapshots stop.</p>}
      </>
    );
  }
  const typed = value ?? { accessKeyID: "", secretAccessKey: "" };
  return (
    <>
      <Field label="Access key ID">
        {(id) => (
          <input
            id={id}
            autoComplete="off"
            onKeyDown={onKeyDown}
            value={typed.accessKeyID}
            onChange={(e) => onChange({ ...typed, accessKeyID: e.target.value.trim() })}
          />
        )}
      </Field>
      <Field label="Secret access key" hint="Clusters with backups on can read it">
        {(id) => (
          <input
            id={id}
            type="password"
            autoComplete="new-password"
            onKeyDown={onKeyDown}
            value={typed.secretAccessKey}
            onChange={(e) => onChange({ ...typed, secretAccessKey: e.target.value })}
          />
        )}
      </Field>
    </>
  );
}

function TargetList({
  adding,
  targets,
  usedBy,
  keys,
  onEdit,
  onDelete,
}: {
  adding: boolean;
  targets: BackupTarget[];
  usedBy: Record<string, string[]> | undefined;
  keys: TargetKeys | undefined;
  onEdit: (target: BackupTarget) => void;
  onDelete: (name: string) => void;
}): JSX.Element | null {
  if (targets.length === 0) {
    return adding ? null : <p className="muted">No backup targets</p>;
  }
  return (
    <ul className="target-list">
      {targets.map((target) => {
        const users = usedBy?.[target.name]?.join(", ");
        return (
          <li key={target.name}>
            <span>
              {targetSummary(target)}
              {users !== undefined && <span className="muted"> Used by {users}</span>}
              {keys !== undefined && (
                <>
                  <br />
                  <span className="muted">{keyText(keys, target.name)}</span>
                </>
              )}
            </span>
            <button type="button" onClick={() => onEdit(target)}>
              Edit {target.name}
            </button>
            <GateButton
              quiet
              reason={users === undefined ? undefined : `Used by ${users}`}
              onClick={() => onDelete(target.name)}
            >
              Delete {target.name}
            </GateButton>
          </li>
        );
      })}
    </ul>
  );
}

/**
 * BackupTargets edits the list of S3 stores clusters back up to. It starts from initial. The list
 * holds complete targets only: a new one is typed into a draft that joins the list once nothing in
 * it would be refused, so an empty or half-typed target never reaches the settings. A field of the
 * draft shows its problem once it was edited, or every field once the user tried to go on.
 */
export function BackupTargets({
  initial,
  showAll = false,
  usedBy,
  keys,
  onForm,
  onChange,
}: {
  initial: BackupTarget[];
  showAll?: boolean;
  usedBy?: Record<string, string[]> | undefined;
  /** The targets' keys, where they can be set. */
  keys?: TargetKeys | undefined;
  /** onForm says whether the form is open, during which the list is not ready to be saved. */
  onForm?: (open: boolean) => void;
  onChange: (v: BackupTarget[]) => void;
}): JSX.Element {
  const [targets, setTargets] = useState<BackupTarget[]>(initial);
  const [draft, setDraft] = useState<BackupTarget>();
  const [editing, setEditing] = useState<string>();
  const [edited, setEdited] = useState<ReadonlySet<string>>(new Set());
  const [key, setKey] = useState<KeyDraft>();
  const change = (next: BackupTarget[]) => {
    setTargets(next);
    onChange(next);
  };
  const update = (patch: Partial<BackupTarget>) => {
    setEdited((s) => new Set([...s, ...Object.keys(patch)]));
    setDraft((d) => ({ ...(d ?? blank()), ...patch }));
  };
  const open = (target: BackupTarget, name?: string) => {
    setEdited(new Set());
    setKey(name === undefined ? undefined : keys?.pending[name]);
    setEditing(name);
    setDraft(target);
    onForm?.(true);
  };
  const close = () => {
    setDraft(undefined);
    onForm?.(false);
  };
  const others = targets.filter((t) => t.name !== editing);
  const found = draft === undefined ? {} : (fieldProblemsOf([...others, draft])[others.length] ?? {});
  const complete = draft !== undefined && Object.keys(found).length === 0 && !halfTyped(key);
  const missing = halfTyped(key) ? "Enter both parts of the key" : "Enter a name and a bucket";
  const add = () => {
    if (draft !== undefined && complete) {
      const next = editing === undefined ? [...targets, draft] : targets.map((t) => (t.name === editing ? draft : t));
      change(next);
      if (key === null || (key !== undefined && key.accessKeyID !== "")) {
        keys?.change(draft.name, key, next);
      }
      close();
    }
  };
  // Enter in a field adds the target, not the whole setup's next step.
  const enter = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === "Enter") {
      e.preventDefault();
      add();
    }
  };
  const inUse = editing !== undefined && usedBy?.[editing] !== undefined;
  const firstRef = useRef<HTMLInputElement>(null);
  const opened = draft !== undefined;
  useEffect(() => {
    if (opened) {
      firstRef.current?.focus();
    }
  }, [opened]);
  const error = (k: TargetField): string | undefined => {
    const problem = found[k];
    return problem !== undefined && (showAll || edited.has(k)) ? sentence(problem) : undefined;
  };
  return (
    <div className="providers">
      <TargetList
        adding={draft !== undefined}
        targets={targets}
        usedBy={usedBy}
        keys={keys}
        onEdit={(target) => open(target, target.name)}
        onDelete={(name) => {
          change(targets.filter((t) => t.name !== name));
          if (editing === name) {
            close();
          }
        }}
      />
      {draft !== undefined && (
        <fieldset ref={revealed} className="group">
          <legend>{editing === undefined ? "New backup target" : `Edit ${editing}`}</legend>
          <Field label="Name" hint={inUse ? "In use, so the name stays" : undefined} error={error("name")}>
            {(id) => (
              <input
                id={id}
                ref={inUse ? undefined : firstRef}
                readOnly={inUse}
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
                ref={inUse ? firstRef : undefined}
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
          {keys !== undefined && (
            <KeyInputs
              stored={hasStoredKey(keys, editing)}
              used={inUse}
              value={key}
              onChange={setKey}
              onKeyDown={enter}
            />
          )}
          <label className="check">
            <input
              type="checkbox"
              checked={draft.noChecksums !== true}
              onChange={(e) => update({ noChecksums: !e.target.checked })}
            />{" "}
            Send checksums
          </label>
          <p className="hint">Switch off if the store refuses checksums.</p>
          <label className="check">
            <input
              type="checkbox"
              checked={draft.noSSEC === true || isHTTP(draft.endpoint)}
              disabled={isHTTP(draft.endpoint)}
              onChange={(e) => update({ noSSEC: e.target.checked })}
            />{" "}
            No SSE-C
          </label>
          <p className="hint">
            {isHTTP(draft.endpoint)
              ? "Set for http, so bucket readers get objects and passwords."
              : "Bucket readers get objects and passwords, so strongly advised against."}
          </p>
          <label className="check">
            <input
              type="checkbox"
              checked={draft.allowHTTP === true}
              onChange={(e) => update({ allowHTTP: e.target.checked })}
            />{" "}
            Allow http
          </label>
          <p className="hint">The network sees keys and objects, so strongly advised against.</p>
          <div className="actions">
            <button type="button" onClick={close}>
              Cancel
            </button>
            <GateButton reason={complete ? undefined : missing} onClick={add}>
              {editing === undefined ? "Add target" : "Update target"}
            </GateButton>
            {!complete && <span className="action-reason">{missing}</span>}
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
