import { useId, useState, type JSX } from "react";

import { Submit } from "./blocked";
import { list } from "./network";
import type { Cluster, ClusterClass } from "./types";
import { Dialog, ErrorBox, Field, Info, filled, stageLabel, useChange, useClasses } from "./ui";
import { flag, record, text, texts } from "./values";

/** Where the add-ons that reach beyond a cluster send their traffic. */
export type EgressMode = "management" | "own" | "none";

/** A cluster's egressProxy variable as the interface edits it. */
export interface EgressChoice {
  mode: EgressMode;
  url: string;
  /** The proxy for https:// addresses, empty where url serves them. */
  httpsUrl: string;
  // Separated by commas, spaces or lines.
  noProxy: string;
}

export const newEgress = (): EgressChoice => ({ mode: "management", url: "", httpsUrl: "", noProxy: "" });

export function egressOf(v: unknown): EgressChoice {
  const r = record(v);
  if (flag(r["disabled"]) === true) {
    return { ...newEgress(), mode: "none" };
  }
  const url = text(r["url"]);
  if (filled(url)) {
    return { mode: "own", url, httpsUrl: text(r["httpsUrl"]) ?? "", noProxy: (texts(r["noProxy"]) ?? []).join(", ") };
  }
  return newEgress();
}

/** egressVariable is the variable a choice sets, or undefined for the management side's proxy. */
export function egressVariable(e: EgressChoice): Record<string, unknown> | undefined {
  if (e.mode === "none") {
    return { disabled: true };
  }
  if (e.mode === "management") {
    return undefined;
  }
  const v: Record<string, unknown> = { url: e.url.trim() };
  if (e.httpsUrl.trim() !== "") {
    v["httpsUrl"] = e.httpsUrl.trim();
  }
  const exceptions = list(e.noProxy);
  if (exceptions.length > 0) {
    v["noProxy"] = exceptions;
  }
  return v;
}

/** hasManagementProxy says whether the management side has a proxy that a cluster takes unless it names its own. */
export const hasManagementProxy = (c: ClusterClass | undefined): boolean =>
  c?.annotations?.["kubehenge.dev/management-proxy"] === "true";

/** hasManagementProxyCA says whether the management side's proxy has a CA, which the add-ons do not trust. */
export const hasManagementProxyCA = (c: ClusterClass | undefined): boolean =>
  c?.annotations?.["kubehenge.dev/management-proxy-ca"] === "true";

/** egressText says in a line where the nodes' and the add-ons' traffic goes. */
export function egressText(e: EgressChoice, managementProxy = true): string {
  if (e.mode === "management") {
    return managementProxy ? "Management proxy" : "No proxy";
  }
  if (e.mode === "none") {
    return "No proxy";
  }
  const n = list(e.noProxy).length;
  return n > 0 ? `${e.url.trim()}, ${n} ${n === 1 ? "exception" : "exceptions"}` : e.url.trim();
}

/** The fields of an egress choice a problem belongs to. */
export const egressFields = ["url", "httpsUrl", "noProxy"] as const;
export type EgressField = (typeof egressFields)[number];

// The schema's limit on the exceptions, and the addresses and exceptions it takes.
const maxExceptions = 64;
const proxyAddress = /^https?:\/\/(?:[A-Za-z0-9](?:[-A-Za-z0-9.]*[A-Za-z0-9])?|\[[0-9A-Fa-f:]+\])(?::[0-9]{1,5})?\/?$/u;
const exception = /^[A-Za-z0-9._*:/[\]-]+$/u;

function addressProblem(address: string): string {
  const wrong = "Enter an http:// or https:// address without credentials or path";
  return address.includes("@")
    ? `${wrong}. A proxy with a password is set under Administration, Management cluster.`
    : wrong;
}

/** egressProblems says, by field, what is wrong with a choice. The server checks the same. */
export function egressProblems(e: EgressChoice): Partial<Record<EgressField, string>> {
  const p: Partial<Record<EgressField, string>> = {};
  if (e.mode !== "own") {
    return p;
  }
  if (!proxyAddress.test(e.url.trim())) {
    p.url = addressProblem(e.url);
  }
  if (e.httpsUrl.trim() !== "" && !proxyAddress.test(e.httpsUrl.trim())) {
    p.httpsUrl = addressProblem(e.httpsUrl);
  }
  if (list(e.noProxy).length > maxExceptions) {
    p.noProxy = `At most ${maxExceptions} exceptions`;
  } else if (!list(e.noProxy).every((x) => exception.test(x))) {
    p.noProxy = "Use letters, digits, hyphens and . _ * : / [ ] only";
  }
  return p;
}

const modes: { value: EgressMode; label: string }[] = [
  { value: "management", label: "Management proxy" },
  { value: "own", label: "Own proxy" },
  { value: "none", label: "No proxy" },
];

const egressInfo =
  "The nodes and the add-ons that reach beyond the cluster go through this proxy. Cluster ranges always go direct.";

const noProblems: Partial<Record<EgressField, string>> = {};

/** EgressFields chooses the proxy that the nodes and the add-ons reaching beyond the cluster go through. */
export function EgressFields({
  value: e,
  onChange,
  problems = noProblems,
  managementProxy = true,
  managementProxyCA = false,
}: {
  value: EgressChoice;
  onChange: (e: EgressChoice) => void;
  problems?: Partial<Record<EgressField, string | undefined>>;
  /** Whether the management side has a proxy to offer. Without one, leaving the choice unset means no proxy. */
  managementProxy?: boolean;
  /** Whether that proxy has a CA, which the add-ons do not get. */
  managementProxyCA?: boolean;
}): JSX.Element {
  const name = useId();
  const offered = managementProxy ? modes : modes.filter((m) => m.value !== "management");
  return (
    <>
      <fieldset className="choices">
        <legend>
          Egress proxy <Info about="the egress proxy">{egressInfo}</Info>
        </legend>
        {offered.map((m) => (
          <label key={m.value} className="check">
            <input
              type="radio"
              name={name}
              value={m.value}
              checked={e.mode === m.value || (!managementProxy && m.value === "none" && e.mode === "management")}
              onChange={() => onChange({ ...e, mode: !managementProxy && m.value === "none" ? "management" : m.value })}
            />{" "}
            {m.label}
          </label>
        ))}
      </fieldset>
      {e.mode === "management" && managementProxy && managementProxyCA && (
        <p className="hint">Add-ons do not trust the proxy's CA</p>
      )}
      {e.mode === "own" && (
        <fieldset className="group">
          <legend>Own proxy</legend>
          <Field label="Proxy address" hint="Like http://proxy.example:3128" error={problems.url}>
            {(id) => (
              <input
                id={id}
                spellCheck={false}
                value={e.url}
                onChange={(ev) => onChange({ ...e, url: ev.target.value })}
              />
            )}
          </Field>
          <Field label="HTTPS proxy address" hint="Only if it differs" error={problems.httpsUrl}>
            {(id) => (
              <input
                id={id}
                spellCheck={false}
                value={e.httpsUrl}
                onChange={(ev) => onChange({ ...e, httpsUrl: ev.target.value })}
              />
            )}
          </Field>
          <Field label="Exceptions" hint="Hosts, domains or networks, one per line" error={problems.noProxy}>
            {(id) => (
              <textarea
                id={id}
                rows={2}
                spellCheck={false}
                value={e.noProxy}
                onChange={(ev) => onChange({ ...e, noProxy: ev.target.value })}
              />
            )}
          </Field>
        </fieldset>
      )}
    </>
  );
}

export function EgressDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const current = egressOf(c.variables["egressProxy"]);
  const classes = useClasses().data;
  // Until the classes are read, the choice offered is the one the cluster holds.
  const managementProxy = classes === undefined ? true : hasManagementProxy(classes.find((k) => k.name === c.class));
  const managementProxyCA = hasManagementProxyCA(classes?.find((k) => k.name === c.class));
  const [value, setValue] = useState(current);
  // A problem shows once its field was edited or Save was pressed, as the wizard's fields do.
  const [touched, setTouched] = useState<ReadonlySet<EgressField>>(new Set());
  const [attempted, setAttempted] = useState(false);
  const { busy, error, send } = useChange(c, onClose);
  const found = egressProblems(value);
  const problems = Object.fromEntries(
    egressFields.filter((f) => attempted || touched.has(f)).map((f) => [f, found[f]]),
  );
  const next = egressVariable(value);
  const changed = JSON.stringify(next) !== JSON.stringify(egressVariable(current));
  const edit = (to: EgressChoice): void => {
    setTouched((t) => {
      const more = new Set(t);
      if (to.url !== value.url) {
        more.add("url");
      }
      if (to.httpsUrl !== value.httpsUrl) {
        more.add("httpsUrl");
      }
      if (to.noProxy !== value.noProxy) {
        more.add("noProxy");
      }
      return more;
    });
    setValue(to);
  };
  return (
    <Dialog
      title="Edit egress proxy"
      onClose={onClose}
      onSubmit={() => {
        if (Object.keys(found).length > 0) {
          setAttempted(true);
          return;
        }
        void send({ variables: { egressProxy: next ?? null } });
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
      <EgressFields
        value={value}
        onChange={edit}
        problems={problems}
        managementProxy={managementProxy}
        managementProxyCA={managementProxyCA}
      />
      <ErrorBox message={error} />
    </Dialog>
  );
}
