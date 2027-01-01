import { useEffect, useReducer, useState, type JSX, type ReactNode } from "react";

import { api } from "./api";
import type { SetupDraft } from "./setup-draft";
import type { FieldsProps } from "./setup-fields-common";
import { VMIDRangeField } from "./setup-fields-proxmox";
import { type SetupForm, type SetupField, companyFields } from "./setup-form";
import { SetupAdvanced } from "./SetupParts";
import type { MissingRoot, SitePlace, SiteCARoll } from "./types";
import { Field } from "./ui";

export function siteCARollText(roll: SiteCARoll): string {
  const total = roll.now + roll.windows + roll.waiting;
  if (total === 0) {
    return "";
  }
  const parts = [
    ...(roll.now > 0 ? [`${roll.now} now`] : []),
    ...(roll.windows > 0 ? [`${roll.windows} at window`] : []),
    ...(roll.waiting > 0 ? [`${roll.waiting} queued`] : []),
  ];
  return `Replaces nodes (${parts.join(", ")}).`;
}

function SiteCARollNote({ siteCA }: { siteCA: string }): JSX.Element | null {
  const [text, setText] = useState("");
  const complete = siteCA.includes("-----END CERTIFICATE-----");
  const blank = siteCA.trim() === "";
  const [wasFilled, setWasFilled] = useState(!blank);
  if (!blank && !wasFilled) {
    setWasFilled(true);
  }
  const candidate = complete ? `${siteCA.trim()}\n` : "";
  const asks = complete || (blank && wasFilled);
  useEffect(() => {
    let current = true;
    async function load(): Promise<void> {
      try {
        const roll = asks ? await api.siteCARoll(candidate) : undefined;
        if (current) {
          setText(roll === undefined ? "" : siteCARollText(roll));
        }
      } catch {
        if (current) {
          setText("");
        }
      }
    }
    void load();
    return () => {
      current = false;
    };
  }, [asks, candidate]);
  return text === "" ? null : <div>{text}</div>;
}

function ProxyRollNote({ form }: { form: SetupForm }): JSX.Element | null {
  const [saved] = useReducer(<T,>(first: T) => first, { url: form.proxyURL.trim(), user: form.proxyUser.trim() });
  const changed =
    form.proxyURL.trim() !== saved.url ||
    form.proxyUser.trim() !== saved.user ||
    form.proxyPassword !== "" ||
    form.proxyPasswordAction === "remove";
  const [clusters, setClusters] = useState(0);
  useEffect(() => {
    let current = true;
    async function load(): Promise<void> {
      try {
        const roll = await api.siteCARoll("");
        if (current) {
          setClusters(roll.proxied ?? 0);
        }
      } catch {}
    }
    if (changed) {
      void load();
    }
    return () => {
      current = false;
    };
  }, [changed]);
  if (!changed || clusters === 0) {
    return null;
  }
  return <p className="warning">{`Replaces nodes of ${clusters} ${clusters === 1 ? "cluster" : "clusters"}.`}</p>;
}

function ProxyPassword({ form, set }: FieldsProps): JSX.Element {
  const action = form.proxyPasswordAction;
  if (form.proxyPasswordSaved && action !== "replace") {
    const removing = action === "remove";
    return (
      <Field label="Proxy password">
        {(id) => (
          <div className="secret-state">
            <span className="muted">{removing ? "Removed when you apply" : "Set"}</span>
            <button
              id={id}
              type="button"
              aria-label={removing ? "Keep proxy password" : "Replace proxy password"}
              onClick={() => set("proxyPasswordAction", removing ? "keep" : "replace")}
            >
              {removing ? "Keep" : "Replace"}
            </button>
            {!removing && (
              <button
                type="button"
                aria-label="Remove proxy password"
                onClick={() => set("proxyPasswordAction", "remove")}
              >
                Remove
              </button>
            )}
          </div>
        )}
      </Field>
    );
  }
  return (
    <Field
      label="Proxy password"
      info="Clusters using this proxy get it. With outside sign-in or an audit webhook on kubeadm or Talos, system pod viewers can read it."
    >
      {(id) => (
        <div className="secret-state">
          <input
            id={id}
            type="password"
            autoComplete="new-password"
            spellCheck={false}
            value={form.proxyPassword}
            onChange={(e) => set("proxyPassword", e.target.value)}
          />
          {form.proxyPasswordSaved && (
            <button
              type="button"
              aria-label="Cancel replacing proxy password"
              onClick={() => {
                set("proxyPassword", "");
                set("proxyPasswordAction", "keep");
              }}
            >
              Cancel
            </button>
          )}
        </div>
      )}
    </Field>
  );
}

export function withRoots(siteCA: string, roots: string[]): string {
  const have = siteCA.trim();
  const added = roots.map((r) => r.trim()).filter((r) => !have.includes(r));
  return `${[have, ...added].filter((r) => r !== "").join("\n")}\n`;
}

function Optional({ used, flat = false, children }: { used: boolean; flat?: boolean; children: ReactNode }): ReactNode {
  const [opened, setOpened] = useState(false);
  if (flat) {
    return children;
  }
  return (
    <details className="advanced" open={opened || used} onToggle={(e) => setOpened(e.currentTarget.open)}>
      <summary>Optional</summary>
      {children}
    </details>
  );
}

const anyUsed = (values: string[], shown: FieldsProps["shown"], keys: SetupField[]): boolean =>
  values.some((v) => v.trim() !== "") || keys.some((k) => shown(k) !== undefined);

const siteLegend = { all: "Site", site: "Time and IDs", company: "CA" } as const;

export function SiteFields({
  form,
  set,
  shown,
  siteRoots,
  places,
  part = "all",
}: FieldsProps & {
  siteRoots?: MissingRoot[];
  places?: SitePlace[] | undefined;
  part?: "all" | "site" | "company";
}): JSX.Element {
  const flat = part === "company";
  return (
    <>
      <fieldset className="group">
        <legend>{siteLegend[part]}</legend>
        {part !== "company" && (
          <>
            <Field
              label="Time zone"
              info="New clusters take their snapshot, backup and upgrade times in this zone. A cluster's own zone wins."
              error={shown("timeZone")}
            >
              {(id) => <input id={id} value={form.timeZone} onChange={(e) => set("timeZone", e.target.value)} />}
            </Field>
            <VMIDRangeField values={form} save={set} error={shown("vmIDRange")} />
          </>
        )}
        {part !== "site" && (
          <Optional flat={flat} used={anyUsed([form.siteCA], shown, ["siteCA"]) || (siteRoots?.length ?? 0) > 0}>
            <Field
              label="Site CA"
              hint={
                <>
                  PEM, root only.
                  <SiteCARollNote siteCA={form.siteCA} />
                  {siteRoots?.map((root) => (
                    <button
                      key={root.pem}
                      type="button"
                      onClick={() => set("siteCA", withRoots(form.siteCA, [root.pem]))}
                    >
                      Add {root.name}
                    </button>
                  ))}
                </>
              }
              info="Trusted wherever no other CA is set, management cluster included. Proxmox VE does not use it."
              error={shown("siteCA")}
            >
              {(id) => (
                <textarea id={id} rows={3} value={form.siteCA} onChange={(e) => set("siteCA", e.target.value)} />
              )}
            </Field>
            {places && places.length > 0 && (
              <ul className="muted" aria-label="Site CA in force">
                {places.map((p) => (
                  <li key={p.place}>
                    {p.place}: {p.state}
                  </li>
                ))}
              </ul>
            )}
          </Optional>
        )}
      </fieldset>
      {part !== "site" && (
        <>
          <fieldset className="group">
            <legend>Mirrors</legend>
            <Optional
              flat={flat}
              used={anyUsed(
                [form.mirrors, form.chartMirrors, form.chartMirrorCA, form.releaseMirror, form.releaseMirrorCA],
                shown,
                ["mirrors", "chartMirrors", "chartMirrorCA", "releaseMirror", "releaseMirrorCA"],
              )}
            >
              <Field
                label="Registry mirrors"
                hint="One per line, like ghcr.io=https://mirror.example:5000"
                error={shown("mirrors")}
              >
                {(id) => (
                  <textarea id={id} rows={2} value={form.mirrors} onChange={(e) => set("mirrors", e.target.value)} />
                )}
              </Field>
              <Field
                label="Chart mirrors"
                hint="One per line, like ghcr.io=oci://mirror.example/ghcr"
                info="Registry mirrors do not cover charts. Use oci:// for OCI charts and https:// for chart repositories."
                error={shown("chartMirrors")}
              >
                {(id) => (
                  <textarea
                    id={id}
                    rows={2}
                    value={form.chartMirrors}
                    onChange={(e) => set("chartMirrors", e.target.value)}
                  />
                )}
              </Field>
              <Field label="Chart mirror certificate" hint="PEM" error={shown("chartMirrorCA")}>
                {(id) => (
                  <textarea
                    id={id}
                    rows={3}
                    value={form.chartMirrorCA}
                    onChange={(e) => set("chartMirrorCA", e.target.value)}
                  />
                )}
              </Field>
              <Field
                label="Release mirror"
                hint="Like https://mirror.example/github"
                info="RKE2 and k3s nodes download releases from it instead of GitHub. It must copy GitHub's paths."
                error={shown("releaseMirror")}
              >
                {(id) => (
                  <input id={id} value={form.releaseMirror} onChange={(e) => set("releaseMirror", e.target.value)} />
                )}
              </Field>
              <Field label="Release mirror certificate" error={shown("releaseMirrorCA")}>
                {(id) => (
                  <textarea
                    id={id}
                    rows={3}
                    value={form.releaseMirrorCA}
                    onChange={(e) => set("releaseMirrorCA", e.target.value)}
                  />
                )}
              </Field>
            </Optional>
          </fieldset>
          <fieldset className="group">
            <legend>Proxy</legend>
            <Optional
              flat={flat}
              used={
                anyUsed(
                  [form.proxyURL, form.proxyUser, form.proxyPassword, form.proxyExceptions, form.proxyCA],
                  shown,
                  ["proxyURL", "proxyUser", "proxyPassword", "proxyExceptions", "proxyCA"],
                ) || form.proxyPasswordSaved
              }
            >
              <Field label="Proxy address" hint="Like http://proxy.example:3128" error={shown("proxyURL")}>
                {(id) => <input id={id} value={form.proxyURL} onChange={(e) => set("proxyURL", e.target.value)} />}
              </Field>
              <Field label="Proxy user" error={shown("proxyUser")}>
                {(id) => (
                  <input
                    id={id}
                    autoComplete="off"
                    value={form.proxyUser}
                    onChange={(e) => set("proxyUser", e.target.value)}
                  />
                )}
              </Field>
              <ProxyPassword form={form} set={set} shown={shown} />
              <ProxyRollNote form={form} />
              <Field
                label="Proxy exceptions"
                hint="Kubehenge adds Proxmox VE, the node network and API servers."
                error={shown("proxyExceptions")}
              >
                {(id) => (
                  <input
                    id={id}
                    value={form.proxyExceptions}
                    onChange={(e) => set("proxyExceptions", e.target.value)}
                  />
                )}
              </Field>
              <Field label="Proxy certificate" error={shown("proxyCA")}>
                {(id) => (
                  <textarea id={id} rows={3} value={form.proxyCA} onChange={(e) => set("proxyCA", e.target.value)} />
                )}
              </Field>
            </Optional>
          </fieldset>
        </>
      )}
    </>
  );
}

function companyInUse(form: SetupForm, shown: FieldsProps["shown"], roots: MissingRoot[]): boolean {
  const values = [
    form.mirrors,
    form.chartMirrors,
    form.chartMirrorCA,
    form.releaseMirror,
    form.releaseMirrorCA,
    form.siteCA,
    form.proxyURL,
    form.proxyUser,
    form.proxyExceptions,
    form.proxyCA,
  ];
  return (
    companyFields.some((k) => shown(k) !== undefined) ||
    values.some((v) => v.trim() !== "") ||
    form.proxyPasswordSaved ||
    roots.length > 0
  );
}

export function CompanyFields({ draft }: { draft: SetupDraft }): JSX.Element {
  const { effective, set, shown } = draft;
  const siteRoots = draft.findings?.missingRoots ?? [];
  return (
    <SetupAdvanced title="Company network" open={companyInUse(effective, shown, siteRoots)} note="Proxy, CA, mirrors">
      <SiteFields
        form={effective}
        set={set}
        shown={shown}
        siteRoots={siteRoots}
        places={draft.status.siteCAPlaces}
        part="company"
      />
    </SetupAdvanced>
  );
}
