import { useState, type JSX } from "react";

import { Submit } from "./blocked";
import { list } from "./network";
import { certificateBundleProblem, sentence } from "./pem";
import type { Cluster } from "./types";
import { Dialog, ErrorBox, Field, ReadDialog, stageLabel, useChange, useClasses } from "./ui";
import { record, records, text, texts } from "./values";

/** One registry mirror as the interface edits it: where the nodes pull a registry's images from. */
export interface MirrorRow {
  registry: string;
  // One address per line.
  endpoints: string;
  /** The authority of the endpoints' certificates, as PEM. Empty for the usual ones. */
  caBundle: string;
}

export const newMirror = (): MirrorRow => ({ registry: "", endpoints: "", caBundle: "" });

const blank = (m: MirrorRow): boolean =>
  m.registry.trim() === "" && m.endpoints.trim() === "" && m.caBundle.trim() === "";

/** pem makes a pasted bundle the form the schema takes: LF line ends and a closing newline. */
export const pem = (s: string): string => {
  const t = s.replaceAll("\r\n", "\n").trim();
  return t === "" ? "" : `${t}\n`;
};

export function mirrorsOf(v: unknown): MirrorRow[] {
  return records(v).map((r) => ({
    registry: text(r["registry"]) ?? "",
    endpoints: (texts(r["endpoints"]) ?? []).join("\n"),
    caBundle: text(r["caBundle"]) ?? "",
  }));
}

/** mirrorsVariable is the variable the rows set, or undefined for none. */
export function mirrorsVariable(rows: MirrorRow[]): Record<string, unknown>[] | undefined {
  const set = rows
    .filter((m) => !blank(m))
    .map((m) => {
      const v: Record<string, unknown> = { registry: m.registry.trim(), endpoints: list(m.endpoints) };
      if (m.caBundle.trim() !== "") {
        v["caBundle"] = pem(m.caBundle);
      }
      return v;
    });
  return set.length > 0 ? set : undefined;
}

export function mirrorsText(rows: MirrorRow[]): string {
  const named = rows.filter((m) => !blank(m)).map((m) => m.registry.trim());
  return named.length > 0 ? named.join(", ") : "None";
}

/** trustedOf reads the trustedCAs variable into the text its field edits. */
export const trustedOf = (v: unknown): string => (texts(v) ?? []).join("\n");

/** trustedVariable is the variable the text sets, or undefined for none. */
export const trustedVariable = (s: string): string[] | undefined => (pem(s) === "" ? undefined : [pem(s)]);

export function trustedText(s: string): string {
  const n = s.split("-----BEGIN CERTIFICATE-----").length - 1;
  if (n === 0) {
    return "None";
  }
  return n === 1 ? "1 certificate" : `${n} certificates`;
}

const registryName = /^(?:\*|[a-z0-9](?:[-a-z0-9.]*[a-z0-9])?(?::[0-9]{1,5})?)$/u;
const endpointAddress =
  /^https?:\/\/[A-Za-z0-9](?:[-A-Za-z0-9.]*[A-Za-z0-9])?(?::[0-9]{1,5})?(?:\/(?:[A-Za-z0-9._-]+\/)*v2)?$/u;
const maxMirrors = 16;
const maxEndpoints = 4;

// bundleProblem is what the server says of a pasted bundle's layout, or nothing.
const bundleProblem = (s: string): string | undefined => (pem(s) === "" ? undefined : certificateBundleProblem(pem(s)));

/** certificateProblem says what is wrong with a pasted bundle. The server also checks the dates. */
export function certificateProblem(s: string): string | undefined {
  const problem = bundleProblem(s);
  return problem === undefined ? undefined : sentence(problem);
}

/** What is wrong with one mirror row, on the field it belongs to. */
export interface MirrorRowProblems {
  registry?: string;
  endpoints?: string;
  caBundle?: string;
}

/** mirrorRowProblems says what is wrong with each row, a blank row having nothing wrong. The server checks the same. */
export function mirrorRowProblems(rows: MirrorRow[]): MirrorRowProblems[] {
  const seen = new Set<string>();
  return rows.map((m) => {
    if (blank(m)) {
      return {};
    }
    const found: MirrorRowProblems = {};
    const addresses = list(m.endpoints);
    const registry = m.registry.trim();
    if (!registryName.test(registry)) {
      found.registry = "Enter a lowercase registry host name, or *";
    } else if (seen.has(registry)) {
      found.registry = "Each registry once";
    }
    seen.add(registry);
    const endpoints =
      (addresses.length === 0 && "Add an endpoint") ||
      (addresses.length > maxEndpoints && `At most ${maxEndpoints} endpoints`) ||
      (!addresses.every((a) => endpointAddress.test(a)) && "Use http:// or https:// addresses, a path ends in /v2");
    if (endpoints !== false) {
      found.endpoints = endpoints;
    }
    const ca = bundleProblem(m.caBundle);
    if (ca !== undefined) {
      found.caBundle = ca;
    }
    return found;
  });
}

/** mirrorsProblem names the first thing wrong with the rows, or nothing. */
export function mirrorsProblem(rows: MirrorRow[]): string | undefined {
  if (rows.filter((m) => !blank(m)).length > maxMirrors) {
    return `At most ${maxMirrors} mirrors`;
  }
  const all = mirrorRowProblems(rows);
  const at = all.findIndex((p) => Object.keys(p).length > 0);
  const first: string | undefined =
    at === -1 ? undefined : (all[at]?.registry ?? all[at]?.endpoints ?? all[at]?.caBundle);
  return first === undefined ? undefined : `Mirror ${at + 1}: ${first.charAt(0).toLowerCase()}${first.slice(1)}`;
}

/** mirrorsOff says why the rows cannot be planned, or nothing. */
export function mirrorsOff(rows: MirrorRow[], changed: boolean): string | undefined {
  if (mirrorsProblem(rows) !== undefined) {
    return "Fix the mirror errors first";
  }
  if (rows.some((m) => blank(m))) {
    return "Fill in the empty mirror or remove it";
  }
  return changed ? undefined : "Nothing has changed yet.";
}

/** MirrorFields edits the registry mirrors of a cluster's nodes. */
export function MirrorFields({
  value,
  onChange,
  error,
}: {
  value: MirrorRow[];
  onChange: (rows: MirrorRow[]) => void;
  error?: string | undefined;
}): JSX.Element {
  const change = (i: number, patch: Partial<MirrorRow>): void => {
    onChange(value.map((m, j) => (j === i ? { ...m, ...patch } : m)));
  };
  const problems = mirrorRowProblems(value);
  return (
    <fieldset className="group">
      <legend>Registry mirrors</legend>
      <ul className="mirror-list">
        {value.length === 0 && <li className="muted">No mirror yet</li>}
        {value.map((m, i) => (
          // Rows are edited in place and have no identity of their own.
          // oxlint-disable-next-line react/no-array-index-key
          <li key={i}>
            <fieldset className="group">
              <legend>{`Mirror ${i + 1}`}</legend>
              <Field label="Registry" hint="Like docker.io, or * for all" error={problems[i]?.registry}>
                {(id) => (
                  <input
                    id={id}
                    spellCheck={false}
                    value={m.registry}
                    onChange={(ev) => change(i, { registry: ev.target.value })}
                  />
                )}
              </Field>
              <Field label="Endpoints" hint="One address per line, tried in order" error={problems[i]?.endpoints}>
                {(id) => (
                  <textarea
                    id={id}
                    rows={2}
                    spellCheck={false}
                    value={m.endpoints}
                    onChange={(ev) => change(i, { endpoints: ev.target.value })}
                  />
                )}
              </Field>
              <Field
                label="Mirror CA"
                hint="PEM, only if the usual authorities do not sign it"
                error={problems[i]?.caBundle}
              >
                {(id) => (
                  <textarea
                    id={id}
                    rows={3}
                    spellCheck={false}
                    value={m.caBundle}
                    onChange={(ev) => change(i, { caBundle: ev.target.value })}
                  />
                )}
              </Field>
              <button type="button" onClick={() => onChange(value.filter((_, j) => j !== i))}>
                {`Remove mirror ${i + 1}`}
              </button>
            </fieldset>
          </li>
        ))}
      </ul>
      <div className="add-row">
        <button type="button" onClick={() => onChange([...value, newMirror()])}>
          Add mirror
        </button>
      </div>
      <ErrorBox message={error} />
    </fieldset>
  );
}

/** TrustedCAField edits the authorities the nodes trust besides their OS's own. */
export function TrustedCAField({
  value,
  onChange,
  error,
  siteCA,
}: {
  value: string;
  onChange: (s: string) => void;
  error?: string | undefined;
  /** Whether the nodes trust the site CA while none is entered. */
  siteCA?: boolean | undefined;
}): JSX.Element {
  return (
    <Field
      label="Trusted CAs"
      hint={siteCA === true ? "PEM certificates, empty for the site CA" : "PEM certificates, for the nodes"}
      error={error}
    >
      {(id) => (
        <textarea id={id} rows={4} spellCheck={false} value={value} onChange={(ev) => onChange(ev.target.value)} />
      )}
    </Field>
  );
}

/** A cluster's own release mirror as the interface edits it. Empty takes the management cluster's. */
export interface ReleaseMirror {
  url: string;
  /** The authority of the mirror's certificate, as PEM. Empty for the usual ones. */
  caBundle: string;
}

export const newReleaseMirror = (): ReleaseMirror => ({ url: "", caBundle: "" });

export function releaseMirrorOf(v: unknown): ReleaseMirror {
  const r = record(v);
  return { url: text(r["url"]) ?? "", caBundle: text(r["caBundle"]) ?? "" };
}

/** releaseMirrorVariable is the variable the fields set, or undefined for the management cluster's. */
export function releaseMirrorVariable(m: ReleaseMirror): Record<string, string> | undefined {
  if (m.url.trim() === "" && m.caBundle.trim() === "") {
    return undefined;
  }
  const v: Record<string, string> = { url: m.url.trim() };
  if (m.caBundle.trim() !== "") {
    v["caBundle"] = pem(m.caBundle);
  }
  return v;
}

// defaultMirror names what an unset mirror falls back to: the management cluster's, or GitHub. Before
// the classes load it is not known yet.
function defaultMirror(fallback: string | undefined): string {
  if (fallback === undefined) {
    return "Default";
  }
  return `Default: ${fallback === "" ? "GitHub" : fallback}`;
}

/** releaseMirrorText is the mirror a cluster's nodes download from, given the management cluster's. */
export function releaseMirrorText(m: ReleaseMirror, fallback: string | undefined): string {
  return m.url.trim() === "" ? defaultMirror(fallback) : m.url.trim();
}

// releaseMirrorAddress is the class's pattern: http(s), a host, a path, no credentials or query.
const releaseMirrorAddress = /^https?:\/\/[A-Za-z0-9._~:[\]-]+(?<path>\/[A-Za-z0-9._~:/[\]-]*[A-Za-z0-9._~:[\]-])?$/u;

export interface ReleaseMirrorProblems {
  url?: string | undefined;
  caBundle?: string | undefined;
}

// releaseMirrorAddressProblem says what is wrong with an address, in the webhook's words.
function releaseMirrorAddressProblem(url: string): string | undefined {
  if (url === "" || releaseMirrorAddress.test(url)) {
    return undefined;
  }
  const [, authority = ""] = /^https?:\/\/(?<authority>[^/?#]*)/u.exec(url) ?? [];
  if (authority === "") {
    return "Not an http:// or https:// address with a host";
  }
  if (authority.includes("@")) {
    return "Holds credentials. Give the address alone";
  }
  if (url.endsWith("/")) {
    return "Ends in /. Give it without";
  }
  return "Has a query, a fragment or a character an address cannot hold";
}

// releaseMirrorCAProblem says what is wrong with an authority for the address, in the webhook's words.
function releaseMirrorCAProblem(bundle: string, url: string): string | undefined {
  if (bundle.trim() === "") {
    return undefined;
  }
  const problem = certificateProblem(bundle);
  if (problem !== undefined) {
    return problem;
  }
  if (url === "") {
    return "A certificate needs a release mirror";
  }
  return url.startsWith("https://") ? undefined : "A certificate is for an https:// mirror";
}

/** releaseMirrorProblems are what is wrong with the fields. The server checks the same, and the dates. */
export function releaseMirrorProblems(m: ReleaseMirror): ReleaseMirrorProblems {
  const url = m.url.trim();
  return { url: releaseMirrorAddressProblem(url), caBundle: releaseMirrorCAProblem(m.caBundle, url) };
}

/** releaseMirrorFound holds when either field has a problem. */
export const releaseMirrorFound = (p: ReleaseMirrorProblems): boolean =>
  p.url !== undefined || p.caBundle !== undefined;

/** useReleaseMirrorDefault is the management cluster's release mirror the class's nodes take by default. */
export function useReleaseMirrorDefault(className: string): string | undefined {
  const { data } = useClasses();
  return data === undefined ? undefined : (data.find((x) => x.name === className)?.releaseMirror ?? "");
}

/** ReleaseMirrorFields edit the mirror a cluster's nodes download their release from. */
export function ReleaseMirrorFields({
  value,
  onChange,
  fallback,
  errors,
}: {
  value: ReleaseMirror;
  onChange: (m: ReleaseMirror) => void;
  fallback: string | undefined;
  errors?: ReleaseMirrorProblems | undefined;
}): JSX.Element {
  return (
    <>
      <Field label="Release mirror" hint={defaultMirror(fallback)} error={errors?.url}>
        {(id) => (
          <input
            id={id}
            spellCheck={false}
            value={value.url}
            onChange={(ev) => onChange({ ...value, url: ev.target.value })}
          />
        )}
      </Field>
      <Field label="Release mirror certificate" hint="PEM, for an https:// mirror" error={errors?.caBundle}>
        {(id) => (
          <textarea
            id={id}
            rows={3}
            spellCheck={false}
            value={value.caBundle}
            onChange={(ev) => onChange({ ...value, caBundle: ev.target.value })}
          />
        )}
      </Field>
    </>
  );
}

export function ReleaseMirrorDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const read = useClasses();
  return (
    <ReadDialog title="Edit release mirror" read={read} onClose={onClose}>
      {(classes) => (
        <ReleaseMirrorForm
          cluster={c}
          fallback={classes.find((x) => x.name === c.class)?.releaseMirror ?? ""}
          onClose={onClose}
        />
      )}
    </ReadDialog>
  );
}

function ReleaseMirrorForm({
  cluster: c,
  fallback,
  onClose,
}: {
  cluster: Cluster;
  fallback: string;
  onClose: () => void;
}): JSX.Element {
  const current = releaseMirrorOf(c.variables["releaseMirror"]);
  const [value, setValue] = useState(current);
  const [attempted, setAttempted] = useState(false);
  const { busy, error, send } = useChange(c, onClose);
  const found = releaseMirrorProblems(value);
  // A field's problem shows once it is edited, as in the wizard. The address decides whether a
  // certificate fits, so editing it shows the certificate's too.
  const urlEdited = value.url !== current.url;
  const next = releaseMirrorVariable(value);
  const changed = JSON.stringify(next) !== JSON.stringify(releaseMirrorVariable(current));
  return (
    <Dialog
      title="Edit release mirror"
      onClose={onClose}
      onSubmit={() => {
        if (releaseMirrorFound(found)) {
          setAttempted(true);
          return;
        }
        void send({ variables: { releaseMirror: next ?? null } });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} unchanged={!changed}>
            {stageLabel}
          </Submit>
        </>
      }
    >
      <ReleaseMirrorFields
        value={value}
        onChange={setValue}
        fallback={fallback}
        errors={{
          url: attempted || urlEdited ? found.url : undefined,
          caBundle: attempted || urlEdited || value.caBundle !== current.caBundle ? found.caBundle : undefined,
        }}
      />
      <ErrorBox message={error} />
    </Dialog>
  );
}

export function MirrorsDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const current = mirrorsOf(c.variables["registryMirrors"]);
  const [value, setValue] = useState(current);
  const { busy, error, send } = useChange(c, onClose);
  const next = mirrorsVariable(value);
  const changed = JSON.stringify(next) !== JSON.stringify(mirrorsVariable(current));
  const off = mirrorsOff(value, changed);
  return (
    <Dialog
      title="Edit registry mirrors"
      onClose={onClose}
      onSubmit={() => {
        void send({ variables: { registryMirrors: next ?? null } });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} problem={off ?? false}>
            {stageLabel}
          </Submit>
        </>
      }
    >
      <MirrorFields value={value} onChange={setValue} />
      <ErrorBox message={error} />
    </Dialog>
  );
}

export function TrustedCAsDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const current = trustedOf(c.variables["trustedCAs"]);
  const [value, setValue] = useState(current);
  const [attempted, setAttempted] = useState(false);
  const { busy, error, send } = useChange(c, onClose);
  const found = certificateProblem(value);
  const next = trustedVariable(value);
  const changed = JSON.stringify(next) !== JSON.stringify(trustedVariable(current));
  return (
    <Dialog
      title="Edit trusted CAs"
      onClose={onClose}
      onSubmit={() => {
        if (found !== undefined) {
          setAttempted(true);
          return;
        }
        void send({ variables: { trustedCAs: next ?? null } });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} unchanged={!changed}>
            {stageLabel}
          </Submit>
        </>
      }
    >
      <TrustedCAField value={value} onChange={setValue} error={attempted ? found : undefined} />
      <ErrorBox message={error} />
    </Dialog>
  );
}
