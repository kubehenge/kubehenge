import { useId, type JSX } from "react";

import type { Offered } from "./setup-draft";
import { FieldError } from "./setup-fields-common";
import type { SetupForm } from "./setup-form";
import { SwitchRow } from "./SetupParts";
import { Field, Info, Clashed } from "./ui";
import { WizardGroup } from "./WizardGroup";

export function WorkloadChoices({
  values,
  save,
  storages,
  bridges,
  problem,
}: ProxmoxBoxProps & {
  storages: Offered[];
  bridges: Offered[];
  problem: string | undefined;
}): JSX.Element {
  const ids = useId();
  const toggle = (k: "workloadDatastores" | "workloadBridges", v: string, on: boolean): void =>
    save(k, on ? [...values[k], v] : values[k].filter((x) => x !== v));
  return (
    <div className="choice-columns">
      <fieldset className="choices">
        <legend>Storages</legend>
        {storages.map(({ name, note }, i) => (
          <label key={name} className="check">
            <input
              type="checkbox"
              aria-describedby={note ? `${ids}-storage-${i}` : undefined}
              checked={values.workloadDatastores.includes(name)}
              onChange={(e) => toggle("workloadDatastores", name, e.target.checked)}
            />{" "}
            {name}
            {note && (
              <span className="muted" id={`${ids}-storage-${i}`} aria-hidden="true">
                ({note})
              </span>
            )}
          </label>
        ))}
        <Clashed of="workloadDatastores" />
      </fieldset>
      <fieldset className="choices">
        <legend>Bridges</legend>
        {bridges.map(({ name, label, note }, i) => (
          <label key={name} className="check">
            <input
              type="checkbox"
              aria-describedby={note ? `${ids}-bridge-${i}` : undefined}
              checked={values.workloadBridges.includes(name)}
              onChange={(e) => toggle("workloadBridges", name, e.target.checked)}
            />{" "}
            {label ?? name}
            {note && (
              <span className="muted" id={`${ids}-bridge-${i}`} aria-hidden="true">
                ({note})
              </span>
            )}
          </label>
        ))}
        <Clashed of="workloadBridges" />
      </fieldset>
      <FieldError message={problem} />
    </div>
  );
}

export function HAChoice({ values, save }: ProxmoxBoxProps): JSX.Element {
  return (
    <>
      <SwitchRow
        checked={values.proxmoxHA}
        onChange={(on) => save("proxmoxHA", on)}
        label="Spread control-plane VMs"
        about="Proxmox VE HA"
        info="Needs shared storage and Sys.Console on /. VMs restart on another node if theirs fails."
      />
      <Clashed of="proxmoxHA" />
    </>
  );
}

export function HARulesChoice({ values, save }: ProxmoxBoxProps): JSX.Element {
  return (
    <>
      <SwitchRow
        checked={values.offerHARules}
        onChange={(on) => save("offerHARules", on)}
        label="Offer HA node-affinity rules"
        hint="Cluster creators see each rule's name and nodes."
      />
      <Clashed of="offerHARules" />
    </>
  );
}

export function SysAuditChoice({ values, save }: ProxmoxBoxProps): JSX.Element {
  const hint = useId();
  return (
    <fieldset className="group">
      <legend>HA rule labels</legend>
      <label className="check">
        <input
          type="checkbox"
          checked={values.clusterSysAudit}
          aria-describedby={hint}
          onChange={(e) => save("clusterSysAudit", e.target.checked)}
        />{" "}
        Label nodes' HA rules
      </label>
      <Info about="HA rule labels">
        Clusters can read firewall rules, backup jobs and HA settings, not guests or storage. Each cluster can switch it
        off.
      </Info>
      <p className="hint" id={hint}>
        Read-only, through Sys.Audit on / for each cluster.
      </p>
      <Clashed of="clusterSysAudit" />
    </fieldset>
  );
}

export function BootLogsChoice({ values, save }: ProxmoxBoxProps): JSX.Element {
  const hint = useId();
  return (
    <fieldset className="group">
      <legend>Nodes&apos; boot logs</legend>
      <label className="check">
        <input
          type="checkbox"
          checked={values.nodeBootLogs}
          aria-describedby={hint}
          onChange={(e) => save("nodeBootLogs", e.target.checked)}
        />{" "}
        Explain failed joins
      </label>
      <Info about="Nodes' boot logs">
        Shows why a kubeadm, RKE2 or k3s node does not join. Talos nodes show their logs either way.
      </Info>
      <p className="hint" id={hint}>
        Through VM.GuestAgent.FileRead and VM.GuestAgent.Audit on the pool.
      </p>
      <Clashed of="nodeBootLogs" />
    </fieldset>
  );
}

export type ProxmoxValues = Pick<
  SetupForm,
  | "workloadDatastores"
  | "workloadBridges"
  | "vmIDRange"
  | "proxmoxHA"
  | "offerHARules"
  | "clusterSysAudit"
  | "nodeBootLogs"
>;

export interface ProxmoxBoxProps {
  values: ProxmoxValues;
  save: <K extends keyof ProxmoxValues>(k: K, v: SetupForm[K]) => void;
}

export function VMIDRangeField({ values, save, error }: ProxmoxBoxProps & { error: string | undefined }): JSX.Element {
  return (
    <>
      <Field
        label="VM ID range"
        hint="Like 100000-100999"
        info="VM IDs for new clusters and VM templates. Keep the range clear of the management VMs, 10000 to 99998 by default."
        error={error}
      >
        {(id) => <input id={id} value={values.vmIDRange} onChange={(e) => save("vmIDRange", e.target.value)} />}
      </Field>
      <Clashed of="workloadVMIDRange" />
    </>
  );
}

export function WorkloadBoxes({
  values,
  save,
  storages,
  bridges,
  problem,
}: ProxmoxBoxProps & { storages: Offered[]; bridges: Offered[]; problem: string | undefined }): JSX.Element {
  return (
    <WizardGroup title="Available to clusters">
      <WorkloadChoices values={values} save={save} storages={storages} bridges={bridges} problem={problem} />
      <HAChoice values={values} save={save} />
      <HARulesChoice values={values} save={save} />
    </WizardGroup>
  );
}
