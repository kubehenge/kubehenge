import { useId, type JSX } from "react";

import type { SetupDraft } from "./setup-draft";
import { type FieldsProps, advancedProblem } from "./setup-fields-common";
import { SysAuditChoice, BootLogsChoice, WorkloadBoxes } from "./setup-fields-proxmox";
import { unique, refreshDefaults } from "./setup-form";
import { SetupAdvanced } from "./SetupParts";
import { Field, Info, timeZones, weekdayName, weekdays, Clashed } from "./ui";

export function RefreshChoice({ form, set, shown, nodes }: FieldsProps & { nodes: string[] }): JSX.Element {
  const buildNodes = unique([...form.nodes, ...nodes, ...(form.refreshNode ? [form.refreshNode] : [])]);
  const zonesId = useId();
  return (
    <fieldset className="group">
      <legend>Template refresh</legend>
      <label className="check">
        <input type="checkbox" checked={form.refresh} onChange={(e) => set("refresh", e.target.checked)} /> Rebuild VM
        templates weekly
      </label>
      <Info about="template refresh">
        Clusters switch to a build a day after it appears, in their upgrade window. The two newest stay.
      </Info>
      {form.refresh && (
        <>
          <Field label="Day">
            {(id) => (
              <select id={id} value={form.refreshWeekday} onChange={(e) => set("refreshWeekday", e.target.value)}>
                {weekdays.map((d) => (
                  <option key={d} value={d}>
                    {weekdayName(d)}
                  </option>
                ))}
              </select>
            )}
          </Field>
          <Field label="Time">
            {(id) => (
              <input
                id={id}
                type="time"
                value={form.refreshTime}
                onChange={(e) => set("refreshTime", e.target.value || refreshDefaults.time)}
              />
            )}
          </Field>
          <Field
            label="Time zone"
            hint={
              shown("refreshTimeZone") === undefined
                ? `Empty follows the site time zone, ${form.timeZone || "UTC"}`
                : undefined
            }
            error={shown("refreshTimeZone")}
          >
            {(id) => (
              <input
                id={id}
                list={zonesId}
                placeholder={form.timeZone || "UTC"}
                autoComplete="off"
                spellCheck={false}
                value={form.refreshTimeZone}
                onChange={(e) => set("refreshTimeZone", e.target.value)}
              />
            )}
          </Field>
          <datalist id={zonesId}>
            {timeZones(form.refreshTimeZone).map((z) => (
              <option key={z} value={z}>
                {z}
              </option>
            ))}
          </datalist>
          <Field label="Template disks">
            {(id) => (
              <select id={id} value={form.refreshStorage} onChange={(e) => set("refreshStorage", e.target.value)}>
                <option value="">{form.workloadDatastores[0] ?? "First cluster storage"}</option>
                {form.workloadDatastores.slice(1).map((d) => (
                  <option key={d} value={d}>
                    {d}
                  </option>
                ))}
              </select>
            )}
          </Field>
          <Field label="Build node">
            {(id) => (
              <select id={id} value={form.refreshNode} onChange={(e) => set("refreshNode", e.target.value)}>
                <option value="">{form.nodes[0] ?? "First management node"}</option>
                {buildNodes
                  .filter((n) => n !== form.nodes[0])
                  .map((n) => (
                    <option key={n} value={n}>
                      {n}
                    </option>
                  ))}
              </select>
            )}
          </Field>
          <label className="check">
            <input
              type="checkbox"
              checked={form.creatorBuilds}
              onChange={(e) => set("creatorBuilds", e.target.checked)}
            />{" "}
            Let creators request builds
          </label>
          <Info about="build requests">
            Cluster creators can build a missing template while creating. Off, only administrators build templates.
          </Info>
          <label className="check">
            <input
              type="checkbox"
              checked={form.kubeadmPatches}
              onChange={(e) => set("kubeadmPatches", e.target.checked)}
            />{" "}
            Build kubeadm patches
          </label>
          <Info about="kubeadm patches">
            Builds the newest patch of each Kubernetes version in use and the next one. Off, clusters get only versions
            you build.
          </Info>
        </>
      )}
    </fieldset>
  );
}

export function AuditLogChoice({ form, set }: Omit<FieldsProps, "shown">): JSX.Element {
  return (
    <fieldset className="group">
      <legend>kubectl changes</legend>
      <label className="check">
        <input type="checkbox" checked={form.apiAuditLog} onChange={(e) => set("apiAuditLog", e.target.checked)} /> List
        with their user
      </label>
      <Info about="kubectl changes">
        Lists kubectl, GitOps and CLI changes on Activity with their user. Costs 1 GiB of log per API server, and needs
        pod log access.
      </Info>
      <Clashed of="apiAuditLog" />
    </fieldset>
  );
}

export function ClusterFields({ draft }: { draft: SetupDraft }): JSX.Element {
  const { form, effective, set, shown } = draft;
  return (
    <>
      <WorkloadBoxes
        values={effective}
        save={set}
        storages={draft.clusterStorages}
        bridges={draft.clusterBridges}
        problem={shown("workload")}
      />
      <SetupAdvanced title="Cluster options" open={advancedProblem(shown, "Clusters")} note="Updates, labels, logs">
        <RefreshChoice form={effective} set={set} shown={shown} nodes={draft.nodes.map((n) => n.node)} />
        <SysAuditChoice values={form} save={set} />
        <BootLogsChoice values={form} save={set} />
        <AuditLogChoice form={form} set={set} />
      </SetupAdvanced>
    </>
  );
}
