import { useState, type JSX } from "react";

import { api } from "./api";
import { blockOf, GateButton, Reason, reasonOf } from "./blocked";
import type { Cluster, EtcdMember, EtcdSizes } from "./types";
import { Dialog, ErrorBox, Field, Status, age, bytes, errorMessage, filled, stageLabel, useChange } from "./ui";
import { quantity, record } from "./values";

/** The bounds and default of the etcd variable's quotaGiB, as the chart's schema has them. */
export const minEtcdQuotaGiB = 2;
export const maxEtcdQuotaGiB = 8;
export const defaultEtcdQuotaGiB = 8;

/** The share of the limit at which the controller warns. */
const warnPercent = 60;

/** etcdQuotaOf is the quota a cluster's etcd variable sets, in GiB. */
export function etcdQuotaOf(v: unknown): number {
  return quantity(record(v)["quotaGiB"]) ?? defaultEtcdQuotaGiB;
}

export const etcdText = (gib: number): string => `${gib} GiB database limit`;

/** etcdQuotaProblem is what is wrong with a quota typed into a field, or nothing. */
export function etcdQuotaProblem(value: string): string | undefined {
  const n = Number(value);
  if (value.trim() === "" || !Number.isInteger(n) || n < minEtcdQuotaGiB || n > maxEtcdQuotaGiB) {
    return `A whole number from ${minEtcdQuotaGiB} to ${maxEtcdQuotaGiB}`;
  }
  return undefined;
}

/** The quota can be lowered only below what the members' databases leave room for, which the webhook decides. */
export function EtcdDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const current = etcdQuotaOf(c.variables["etcd"]);
  const [value, setValue] = useState(String(current));
  const [touched, setTouched] = useState(false);
  const { busy, error, send } = useChange(c, onClose);
  const problem = etcdQuotaProblem(value);
  const shown = touched ? problem : undefined;
  return (
    <Dialog
      title="Edit database limit"
      onClose={onClose}
      onSubmit={() => {
        setTouched(true);
        if (problem !== undefined) {
          return;
        }
        void send({ variables: { etcd: { quotaGiB: Number(value) } } });
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={busy || Number(value) === current}>
            {stageLabel}
          </button>
        </>
      }
    >
      <Field
        label="Database limit (GiB)"
        hint="Lowering needs every database under 60% of the new limit."
        error={shown}
      >
        {(id) => (
          <input
            id={id}
            type="number"
            min={minEtcdQuotaGiB}
            max={maxEtcdQuotaGiB}
            step={1}
            value={value}
            onChange={(e) => {
              setValue(e.target.value);
              setTouched(true);
            }}
          />
        )}
      </Field>
      <ErrorBox message={error} />
    </Dialog>
  );
}

function memberState(m: EtcdMember): { state: "ok" | "error" | "warning"; text: string } {
  if (m.alarms?.includes("NOSPACE") === true) {
    return { state: "error", text: "Full" };
  }
  if ((m.errors?.length ?? 0) > 0) {
    return { state: "error", text: m.errors?.[0] ?? "Unwell" };
  }
  if (m.learner === true) {
    return { state: "warning", text: "Learner" };
  }
  const used = m.quotaPercent ?? 0;
  return used >= warnPercent ? { state: "warning", text: `${used}% of the limit` } : { state: "ok", text: "Healthy" };
}

/** EtcdSizeView lists each etcd member's database against the limit, and defragments them on request. */
export function EtcdSizeView({
  cluster: c,
  can,
  onEdit,
  onChanged,
}: {
  cluster: Cluster;
  can: boolean;
  onEdit: (a: "etcd") => void;
  onChanged: () => void;
}): JSX.Element | null {
  const [busy, setBusy] = useState(false);
  const [asking, setAsking] = useState(false);
  const [actionError, setActionError] = useState<string>();
  const sizes: EtcdSizes | undefined = c.etcd;
  const defragment = async (): Promise<void> => {
    setBusy(true);
    setActionError(undefined);
    try {
      await api.defragmentEtcd(c.namespace, c.name);
      setAsking(false);
      onChanged();
    } catch (err) {
      setActionError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  if (sizes === undefined && !("etcd" in c.variables)) {
    return null;
  }
  return (
    <div className="box scroll">
      <h3>etcd size</h3>
      {sizes === undefined ? (
        <p className="muted">Not read yet</p>
      ) : (
        <>
          {filled(sizes.warning) && <p className="warning">{sizes.warning}</p>}
          {filled(sizes.error) && <p className="warning">{sizes.error}</p>}
          <table className="grid etcd-members">
            <thead>
              <tr>
                <th>Member</th>
                <th>Database</th>
                <th>In use</th>
                <th>State</th>
              </tr>
            </thead>
            <tbody>
              {sizes.members.map((m) => {
                const s = memberState(m);
                return (
                  <tr key={m.name}>
                    <td className="etcd-cell etcd-member">
                      {m.name}
                      {m.leader === true && <span className="muted"> (leader)</span>}
                    </td>
                    <td className="etcd-cell" data-label="Database">
                      {bytes(m.dbSize)}
                    </td>
                    <td className="etcd-cell" data-label="In use">
                      {bytes(m.dbSizeInUse)}
                    </td>
                    <td className="etcd-cell" data-label="State">
                      <Status state={s.state} text={s.text} />
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
          <p className="muted">
            Limit {bytes(sizes.quotaBytes)}, read {age(sizes.read)} ago
          </p>
          {sizes.defrag !== undefined && actionError === undefined && (
            <p className={filled(sizes.defrag.error) ? "warning" : "muted"}>
              {filled(sizes.defrag.error)
                ? sizes.defrag.error
                : `Defragmented ${sizes.defrag.members.join(", ")} ${age(sizes.defrag.at)} ago`}
            </p>
          )}
        </>
      )}
      <ErrorBox message={actionError} />
      <div className="actions">
        <GateButton
          type="button"
          disabled={busy || !can || sizes === undefined || sizes.requested === true}
          title={can ? undefined : "You cannot change it"}
          reason={reasonOf(c.blocked, "etcdDefrag")}
          onClick={() => setAsking(true)}
        >
          {sizes?.requested === true ? "Defragmenting…" : "Defragment now…"}
        </GateButton>
        <GateButton disabled={!can} reason={reasonOf(c.blocked, "options")} onClick={() => onEdit("etcd")}>
          Edit limit…
        </GateButton>
        <Reason block={blockOf(c.blocked, "options")} />
      </div>
      {asking && (
        <Dialog
          title="Defragment etcd now"
          onClose={() => setAsking(false)}
          onSubmit={() => {
            void defragment();
          }}
          actions={
            <>
              <button type="button" onClick={() => setAsking(false)}>
                Cancel
              </button>
              <button type="submit" className="primary" disabled={busy}>
                Defragment now
              </button>
            </>
          }
        >
          <p>Defragments each etcd member in turn. A member answers nothing while it is defragmented.</p>
          <ErrorBox message={actionError} />
        </Dialog>
      )}
    </div>
  );
}
