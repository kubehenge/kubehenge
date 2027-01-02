import type { JSX } from "react";

import { mibPerGiB } from "./create-form";
import { FamiliesField } from "./Families";
import { familiesOf, familyFieldLabel, type Family } from "./network";
import type { SetupDraft } from "./setup-draft";
import type { FieldsProps } from "./setup-fields-common";
import { nodeCounts, type SetupForm, familyFields, nodeRows } from "./setup-form";
import type { SetupStatus } from "./types";
import { Field, type FieldAria, Clashed } from "./ui";
import { WizardGroup } from "./WizardGroup";

export function vmSize({ cores, memoryMiB, diskGiB }: NonNullable<SetupStatus["managementVM"]>): string {
  return `${cores} vCPU, ${memoryMiB / mibPerGiB} GiB memory, ${diskGiB} GiB disk`;
}

const eachVM = (vm: SetupStatus["managementVM"]): string | undefined =>
  vm === undefined ? undefined : `Each VM: ${vmSize(vm)}`;

const hintUnlessWrong = (hint: string, error: string | undefined): string | undefined =>
  error === undefined ? hint : undefined;

function nodeAddressHint(family: Family, network: string | undefined): string {
  return network === undefined ? `Like ${familyFields[family].example}` : `In ${network}`;
}

function NodeRows({
  id,
  aria,
  label,
  rows,
  onChange,
}: {
  id: string;
  aria: FieldAria;
  label: string;
  rows: string[];
  onChange: (rows: string[]) => void;
}): JSX.Element {
  return (
    <div className="address-rows">
      {rows.map((row, i) => {
        const first = i === 0;
        return (
          <div className="address-row" key={`${label}${i + 1}`}>
            <span className="muted" aria-hidden="true">
              Node {i + 1}
            </span>
            <input
              id={first ? id : undefined}
              aria-invalid={first ? aria["aria-invalid"] : undefined}
              aria-describedby={first ? aria["aria-describedby"] : undefined}
              aria-label={first ? undefined : `Node ${i + 1} ${label}`}
              value={row}
              onChange={(e) => onChange(rows.map((r, j) => (j === i ? e.target.value.trim() : r)))}
            />
          </div>
        );
      })}
    </div>
  );
}

function FamilyAddressFields({
  family,
  shownFamilies,
  form,
  effective,
  set,
  shown,
  fixed,
  network,
  count,
}: FieldsProps & {
  count: number;
  family: Family;
  shownFamilies: number;
  effective: SetupForm;
  fixed: boolean;
  network: string | undefined;
}): JSX.Element {
  const keys = familyFields[family];
  return (
    <>
      <Field
        label={familyFieldLabel("Node addresses", family, shownFamilies)}
        hint={nodeAddressHint(family, network)}
        error={shown(keys.addresses)}
      >
        {(id, aria) => (
          <NodeRows
            id={id}
            aria={aria}
            label={family}
            rows={nodeRows(form[keys.addresses], count)}
            onChange={(rows) => set(keys.addresses, rows.join("\n"))}
          />
        )}
      </Field>
      <Clashed of={keys.saved} />
      <Field label={familyFieldLabel("Gateway", family, shownFamilies)} error={shown(keys.gateway)}>
        {(id) => (
          <input
            id={id}
            readOnly={fixed}
            value={effective[keys.gateway]}
            onChange={(e) => set(keys.gateway, e.target.value.trim())}
          />
        )}
      </Field>
      <Clashed of={keys.saved === "nodeAddresses" ? "gateway" : "gatewayIPv6"} />
    </>
  );
}

export function AddressFields({ draft }: { draft: SetupDraft }): JSX.Element {
  const { form, effective, set, shown, fixed, offers } = draft;
  return (
    <WizardGroup title="Addresses">
      <Field label="Bridge" error={shown("bridge")}>
        {(id) => (
          <select id={id} value={effective.bridge} onChange={(e) => set("bridge", e.target.value)}>
            <option value="" disabled>
              Choose…
            </option>
            {effective.bridge !== "" && !offers.bridges.includes(effective.bridge) && (
              <option value={effective.bridge}>{effective.bridge}</option>
            )}
            {offers.bridges.map((b) => (
              <option key={b} value={b}>
                {draft.clusterBridges.find((c) => c.name === b)?.label ?? b}
              </option>
            ))}
          </select>
        )}
      </Field>
      <Clashed of="bridge" />
      <FamiliesField
        value={form.families}
        hint={undefined}
        fixed={fixed !== undefined}
        onChoose={(choice) => {
          set("families", choice);
        }}
      />
      <Clashed of="ipFamilies" />
      <Field label="Node count" hint={eachVM(draft.status.managementVM)}>
        {(id) => (
          <select id={id} value={draft.nodeCount} onChange={(e) => draft.setNodeCount(Number(e.target.value))}>
            {[...nodeCounts].map((n) => (
              <option key={n} value={n} disabled={n < (fixed?.nodeAddresses.length ?? 0)}>
                {n}
              </option>
            ))}
          </select>
        )}
      </Field>
      {familiesOf(form.families).map((family, _, shownFamilies) => (
        <FamilyAddressFields
          key={family}
          count={draft.nodeCount}
          family={family}
          shownFamilies={shownFamilies.length}
          form={form}
          effective={effective}
          set={set}
          shown={shown}
          fixed={fixed !== undefined}
          network={draft.nodeNetworks[family]}
        />
      ))}
      <Field
        label="API address"
        hint={fixed ? undefined : hintUnlessWrong("A free address in the nodes' network", shown("apiAddress"))}
        error={shown("apiAddress")}
      >
        {(id) => (
          <input
            id={id}
            readOnly={fixed !== undefined}
            value={form.apiAddress}
            onChange={(e) => set("apiAddress", e.target.value.trim())}
          />
        )}
      </Field>
      <Clashed of="apiAddress" />
    </WizardGroup>
  );
}
