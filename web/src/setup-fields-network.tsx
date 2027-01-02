import type { JSX } from "react";

import type { SetupDraft } from "./setup-draft";
import { type FieldsProps, advancedProblem } from "./setup-fields-common";
import { SiteFields } from "./setup-fields-company";
import { SetupAdvanced } from "./SetupParts";
import type { SetupFindings } from "./types";
import { Field, Clashed } from "./ui";
import { WizardGroup } from "./WizardGroup";

export function AdvancedFields({
  form,
  set,
  shown,
  fixed,
  open,
  warnings,
  onOpen,
  bare = false,
}: FieldsProps & {
  fixed: boolean;
  bare?: boolean;
  open: boolean;
  warnings: string[];
  onOpen: (open: boolean) => void;
}): JSX.Element {
  const rangeHint = fixed ? undefined : "Empty picks a free range";
  const about = (label: string): JSX.Element[] =>
    warnings
      .filter((w) => w.startsWith(`The ${label} range`))
      .map((w) => (
        <output key={w} className="field-warning">
          {w}
        </output>
      ));
  const body = (
    <>
      <Field label="Pod ranges" hint={rangeHint} error={shown("podSubnets")}>
        {(id) => (
          <input id={id} readOnly={fixed} value={form.podSubnets} onChange={(e) => set("podSubnets", e.target.value)} />
        )}
      </Field>
      <Clashed of="podSubnets" />
      {about("pod")}
      <Field label="Service ranges" hint={rangeHint} error={shown("serviceSubnets")}>
        {(id) => (
          <input
            id={id}
            readOnly={fixed}
            value={form.serviceSubnets}
            onChange={(e) => set("serviceSubnets", e.target.value)}
          />
        )}
      </Field>
      <Clashed of="serviceSubnets" />
      {about("service")}
    </>
  );
  if (bare) {
    return body;
  }
  return (
    <details className="advanced" open={open} onToggle={(e) => onOpen(e.currentTarget.open)}>
      <summary>Advanced</summary>
      {body}
    </details>
  );
}

const rangeWarning = /^The (?:pod|service) range /u;

const rangeWarningsOf = (findings: SetupFindings | undefined): string[] =>
  findings?.warnings.filter((w) => rangeWarning.test(w)) ?? [];

export function DnsFields({ draft }: { draft: SetupDraft }): JSX.Element {
  const { effective, set, shown } = draft;
  return (
    <WizardGroup title="DNS">
      <Field label="DNS servers" error={shown("dnsServers")}>
        {(id) => <input id={id} value={effective.dnsServers} onChange={(e) => set("dnsServers", e.target.value)} />}
      </Field>
      <Clashed of="dnsServers" />
      {draft.dnsOutside.map((w) => (
        <output key={w} className="field-warning">
          {w}
        </output>
      ))}
    </WizardGroup>
  );
}

export function LinkFields({ draft }: { draft: SetupDraft }): JSX.Element {
  const { form, set, shown } = draft;
  return (
    <>
      <Field label="VLAN tag" error={shown("vlan")}>
        {(id) => (
          <input id={id} inputMode="numeric" value={form.vlan} onChange={(e) => set("vlan", e.target.value.trim())} />
        )}
      </Field>
      <Clashed of="vlan" />
      <Field label="MTU" error={shown("mtu")}>
        {(id) => (
          <input id={id} inputMode="numeric" value={form.mtu} onChange={(e) => set("mtu", e.target.value.trim())} />
        )}
      </Field>
      <Clashed of="mtu" />
    </>
  );
}

export function NameFields({ draft }: { draft: SetupDraft }): JSX.Element {
  const { effective, set, shown } = draft;
  return (
    <>
      <Field label="Search domains" error={shown("searchDomains")}>
        {(id) => (
          <input id={id} value={effective.searchDomains} onChange={(e) => set("searchDomains", e.target.value)} />
        )}
      </Field>
      <Clashed of="searchDomains" />
      <Field label="Time servers" hint="Empty for Talos defaults" error={shown("timeServers")}>
        {(id) => <input id={id} value={effective.timeServers} onChange={(e) => set("timeServers", e.target.value)} />}
      </Field>
      <Clashed of="timeServers" />
    </>
  );
}

export function NetworkDetailFields({
  draft,
  advancedOpen,
  onAdvanced,
}: {
  draft: SetupDraft;
  advancedOpen: boolean;
  onAdvanced: (open: boolean) => void;
}): JSX.Element {
  const { form, set, shown, fixed } = draft;
  const rangeWarnings = rangeWarningsOf(draft.findings);
  return (
    <SetupAdvanced
      open={advancedOpen || rangeWarnings.length > 0 || advancedProblem(shown, "Network")}
      onOpen={onAdvanced}
      title="Network details"
      note="VLAN, MTU, time, VM IDs, ranges"
    >
      <LinkFields draft={draft} />
      <NameFields draft={draft} />
      <SiteFields form={form} set={set} shown={shown} part="site" />
      <AdvancedFields
        bare
        form={form}
        set={set}
        shown={shown}
        fixed={fixed !== undefined}
        open
        warnings={rangeWarnings}
        onOpen={onAdvanced}
      />
    </SetupAdvanced>
  );
}
