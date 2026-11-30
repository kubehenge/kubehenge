import { useId, useState, type JSX } from "react";

import { adminPath } from "./admin-views";
import { api } from "./api";
import { FleetBackupWarning } from "./ManagementRecovery";
import { Link } from "./router";
import type { BackupSummary, ManagementHealth, RebootReadiness } from "./types";
import { dateTime, Info, ReadError, Said, Skeleton, Status, filled, pollCache, pollIdle, usePoll } from "./ui";

const managementCache = pollCache<ManagementHealth>();
const managementKept = { cache: managementCache, key: "" };
const rebootCache = pollCache<RebootReadiness>();
const rebootKept = { cache: rebootCache, key: "" };

// proxmoxShort says whether the management cluster's view of Proxmox VE is missing anything.
function proxmoxShort(p: ManagementHealth["proxmox"]): boolean {
  return (
    p !== undefined && (!p.ok || filled(p.blind) || (p.tokens ?? []).length > 0 || (p.unreachable ?? []).length > 0)
  );
}

export function healthVerdict(h: ManagementHealth): { state: "ok" | "warning" | "error"; text: string } {
  if (!h.answers) {
    return { state: "error", text: "Not answering" };
  }
  const nodes = h.nodes ?? [];
  if (nodes.length > 0 && nodes.every((n) => !n.ready)) {
    return { state: "error", text: "Down" };
  }
  const short =
    nodes.some((n) => !n.ready) ||
    (h.controllers ?? []).some((c) => c.ready < c.wanted) ||
    proxmoxShort(h.proxmox) ||
    (h.etcd !== undefined && h.etcd.healthy < h.etcd.members) ||
    filled(h.backups?.error);
  return short ? { state: "warning", text: "Degraded" } : { state: "ok", text: "Healthy" };
}

// Problem is one thing wrong with the management cluster: how bad, what, and the one thing to do. A
// command goes on a line of its own, to copy.
interface Problem {
  key: string;
  severity: "error" | "warning";
  title: string;
  detail?: string | undefined;
  remedy: string;
  command?: string;
}

const certificateFailed = "certificate verify failed";

// proxmoxProblems are what is wrong with the controller's access to Proxmox VE.
function proxmoxProblems(h: ManagementHealth): Problem[] {
  const found: Problem[] = [];
  const p = h.proxmox;
  if (p !== undefined && !p.ok) {
    found.push({
      key: "proxmox",
      severity: "error",
      title: "Proxmox VE unreachable",
      detail: p.error,
      remedy: "Check that Proxmox VE answers and that the API token is valid.",
    });
  }
  for (const n of p?.unreachable ?? []) {
    const cert = n.reason.includes(certificateFailed);
    found.push({
      key: `unreachable/${n.node}`,
      severity: "error",
      title: `${n.node} not answering`,
      detail: n.reason,
      remedy: cert ? `Renew its certificates, on ${n.node}:` : `Check that ${n.node} answers the other nodes.`,
      ...(cert ? { command: "pvecm updatecerts --force && systemctl restart pveproxy" } : {}),
    });
  }
  for (const t of p?.tokens ?? []) {
    found.push({
      key: `token/${t.name}`,
      severity: "error",
      title: t.problem,
      detail: t.message,
      remedy: "Create the token again.",
    });
  }
  if (filled(p?.blind)) {
    found.push({
      key: "blind",
      severity: "warning",
      title: "Maintenance not visible",
      remedy: `Give the token the ${p?.blind ?? ""} privilege.`,
    });
  }
  return found;
}

// clusterProblems are what is wrong with the management cluster's own nodes, etcd and controllers.
function clusterProblems(h: ManagementHealth): Problem[] {
  const found: Problem[] = [];
  for (const n of (h.nodes ?? []).filter((x) => !x.ready)) {
    found.push({
      key: `node/${n.name}`,
      severity: "error",
      title: `${n.name} not ready`,
      detail: n.message,
      remedy: "Check that its VM runs in Proxmox VE.",
    });
  }
  if (h.etcd !== undefined && h.etcd.healthy < h.etcd.members) {
    found.push({
      key: "etcd",
      severity: "warning",
      title: "etcd lost a member",
      detail: `${h.etcd.healthy} of ${h.etcd.members} members are healthy.`,
      remedy: "Bring the control-plane nodes back first.",
    });
  }
  for (const c of (h.controllers ?? []).filter((x) => x.ready < x.wanted)) {
    found.push({
      key: `deploy/${c.namespace}/${c.name}`,
      severity: "warning",
      title: `${c.namespace}/${c.name} ${c.ready} of ${c.wanted}`,
      remedy: "Wait a few minutes. If it stays short, look at its pods:",
      command: `kubectl --kubeconfig management.kubeconfig -n ${c.namespace} get pods`,
    });
  }
  return found;
}

// problemsOf lists what is wrong, the worst first.
function problemsOf(h: ManagementHealth): Problem[] {
  const found = [...clusterProblems(h), ...proxmoxProblems(h)];
  if (filled(h.backups?.error)) {
    found.push({
      key: "backups",
      severity: "error",
      title: "The last backup failed",
      detail: h.backups?.error,
      remedy: "Check the backup target under Backups.",
    });
  }
  const unowned = h.unowned?.vms ?? [];
  if (unowned.length > 0) {
    found.push({
      key: "unowned",
      severity: "warning",
      title: `Unowned VMs: ${unowned.map((v) => v.vmid).join(", ")}`,
      detail: "In Kubehenge's pools, owned by no cluster.",
      remedy: "Nothing deletes them. Remove them in Proxmox VE if they are not needed.",
    });
  }
  return found.toSorted((a, b) => Number(b.severity === "error") - Number(a.severity === "error"));
}

/**
 * ManagementMark is the management cluster's state in the top bar, a step from its page, so a
 * fault shows on every page and not only on the second tab of Administration.
 */
export function ManagementMark(): JSX.Element | null {
  const { data: h } = usePoll(api.managementHealth, pollIdle, managementKept);
  if (!h) {
    return null;
  }
  const verdict = healthVerdict(h);
  return (
    <Link to={adminPath("management")} className="mgmt-mark">
      <span className="mgmt-label">Management</span> <Status state={verdict.state} text={verdict.text} />
    </Link>
  );
}

const shownFaults = 3;

/** FleetFaults lists what is wrong with the management cluster above the fleet, where it blocks every cluster. */
export function FleetFaults(): JSX.Element | null {
  const { data: h } = usePoll(api.managementHealth, pollIdle, managementKept);
  if (!h) {
    return null;
  }
  const found: Problem[] = h.answers
    ? problemsOf(h)
    : [
        {
          key: "answers",
          severity: "error",
          title: "Management cluster not answering",
          detail: h.error,
          remedy: "Check that its VMs run in Proxmox VE.",
        },
      ];
  if (found.length === 0) {
    return null;
  }
  return (
    <div className="fleet-faults">
      <Faults problems={found} limit={shownFaults} />
    </div>
  );
}

// plain drops the backticks that mark a command in the server's text, for a line that cannot show code.
function plain(text: string | undefined): string {
  return (text ?? "").replaceAll("`", "");
}

function Fault({ p }: { p: Problem }): JSX.Element {
  const [open, setOpen] = useState(false);
  const id = useId();
  return (
    <li className={`problem problem-${p.severity}`}>
      <div className="fault-line">
        <Status state={p.severity} text={p.title} />
        {filled(p.detail) && !open && <span className="fault-cause muted">{plain(p.detail)}</span>}
        <button
          type="button"
          className="fault-button"
          aria-expanded={open}
          aria-controls={id}
          onClick={() => setOpen(!open)}
        >
          Fix
        </button>
      </div>
      {open && (
        <div id={id} className="fault-steps">
          {filled(p.detail) && (
            <div className="problem-detail muted">
              <Said text={p.detail ?? ""} />
            </div>
          )}
          <div className="problem-remedy">{p.remedy}</div>
          {p.command !== undefined && <code className="command">{p.command}</code>}
        </div>
      )}
    </li>
  );
}

/**
 * Faults lists what is wrong with the management cluster, a line each: the state, what, a short
 * cause and a Fix button that opens the steps in place. Past the limit the rest wait behind a button.
 */
function Faults({ problems, limit }: { problems: Problem[]; limit?: number }): JSX.Element | null {
  const [all, setAll] = useState(false);
  if (problems.length === 0) {
    return null;
  }
  const shown = all || limit === undefined ? problems : problems.slice(0, limit);
  const more = problems.length - shown.length;
  return (
    <ul className="problems" aria-label="Problems">
      {shown.map((p) => (
        <Fault key={p.key} p={p} />
      ))}
      {more > 0 && (
        <li className="fault-more">
          <button type="button" className="fault-button" onClick={() => setAll(true)}>
            {more} more
          </button>
        </li>
      )}
    </ul>
  );
}

// RebootReady answers, for each Proxmox VE node, whether it may be rebooted now. The controller's
// own record can be late, which the answer then says once for every node.
function RebootReady({ ready }: { ready: RebootReadiness }): JSX.Element {
  // A degraded cluster holds back only the nodes that carry its members, so it is a note while some
  // node may still go. When none may, the blocker is the reason for them all.
  const noneMayGo = ready.nodes.every((n) => !n.ready);
  return (
    <>
      {!ready.ready && filled(ready.blocker) && <p className={noneMayGo ? "warning" : "muted"}>{ready.blocker}</p>}
      <ul className="health-short" aria-label="Ready for reboot">
        {ready.nodes.map((n) => (
          <li key={`reboot/${n.node ?? ""}`}>
            <Status state={n.ready ? "ok" : "warning"} text={n.ready ? "Ready" : "Wait"} />{" "}
            <span className="mono">{n.node}</span>
            {!n.ready && filled(n.blocker) && n.blocker !== ready.blocker && (
              <span className="muted"> {n.blocker}</span>
            )}
          </li>
        ))}
      </ul>
    </>
  );
}

/** SameHostWarning says that one Proxmox VE node's loss can take every backup, and what survives it. */
export function SameHostWarning(): JSX.Element {
  return <p className="warning">Losing one Proxmox VE node can lose every backup. Add a bucket target.</p>;
}

// BackupLine says where the management backups are and when the last ran, or why the last failed.
export function BackupLine({ backups }: { backups: BackupSummary }): JSX.Element {
  const last = backups.last === undefined ? "none yet" : dateTime(backups.last);
  return (
    <>
      {filled(backups.error) ? (
        <Status state="error" text="Failed" />
      ) : (
        <Status state={backups.last === undefined ? "warning" : "ok"} text={`Last ${last}`} />
      )}{" "}
      <span className="muted">{backups.where.join(", ")}</span>
      {backups.sameHost === true && <SameHostWarning />}
    </>
  );
}

// ManagementHealthCard is the management cluster's own health, read on its own so that it answers
// while the cluster does not, when the Administration page is what repairs it.
export function ManagementHealthCard(): JSX.Element {
  const read = usePoll(api.managementHealth, pollIdle, managementKept);
  const { data: h, error, stale, reload } = read;
  const { data: reboot } = usePoll(api.rebootReady, pollIdle, rebootKept);
  if (!h) {
    return (
      <div className="box">
        <h3>Health</h3>
        {error === undefined ? <Skeleton rows={3} /> : <ReadError read={read} />}
      </div>
    );
  }
  const verdict = healthVerdict(h);
  return (
    <div className={stale ? "box management-health management-health-stale" : "box management-health"}>
      <h3>
        Health <Status state={verdict.state} text={verdict.text} />
        {stale && (
          <span className="hint-warning" title={error}>
            Stale
          </span>
        )}
      </h3>
      {h.answers ? (
        <AnsweringHealth health={h} reboot={reboot} />
      ) : (
        <div className="problem problem-error">
          {h.error !== undefined && (
            <div className="problem-detail muted">
              <Said text={h.error} />
            </div>
          )}
          <div className="problem-remedy">Check that the management cluster's VMs run in Proxmox VE.</div>
          <div className="actions">
            <button
              type="button"
              onClick={() => {
                void reload();
              }}
            >
              Retry
            </button>
          </div>
        </div>
      )}
    </div>
  );
}

// ProxmoxReach is the API line: reachable only while every node answers too.
function ProxmoxReach({ proxmox }: { proxmox: NonNullable<ManagementHealth["proxmox"]> }): JSX.Element {
  if (!proxmox.ok) {
    return <Status state="error" text="Not reachable" />;
  }
  return (proxmox.unreachable ?? []).length > 0 ? (
    <Status state="warning" text="Nodes not reachable" />
  ) : (
    <Status state="ok" text="Reachable" />
  );
}

// RebootStatus is the line over the nodes' own: Ready only when every node may go.
function RebootStatus({ ready }: { ready: RebootReadiness }): JSX.Element {
  const may = ready.nodes.filter((n) => n.ready).length;
  if (ready.ready && may === ready.nodes.length) {
    return <Status state="ok" text="Ready" />;
  }
  return <Status state="warning" text={may > 0 ? "Some wait" : "Wait"} />;
}

const count = (bad: number, text: string): JSX.Element => <Status state={bad === 0 ? "ok" : "warning"} text={text} />;

function AnsweringHealth({
  health: h,
  reboot,
}: {
  health: ManagementHealth;
  reboot: RebootReadiness | undefined;
}): JSX.Element {
  const nodes = h.nodes ?? [];
  const controllers = h.controllers ?? [];
  const nodesDown = nodes.filter((n) => !n.ready).length;
  const controllersShort = controllers.filter((c) => c.ready < c.wanted).length;
  const problems = problemsOf(h);
  const etcd = h.etcd === undefined ? "" : ` · etcd ${h.etcd.healthy} of ${h.etcd.members}`;
  return (
    <>
      <Faults problems={problems} />
      {problems.length > 0 ? (
        <p className="health-counts muted">
          {`Nodes ${nodes.length - nodesDown} of ${nodes.length} · Controllers ${controllers.length - controllersShort} of ${controllers.length}${etcd}`}
        </p>
      ) : null}
      <dl className="summary">
        {problems.length === 0 && (
          <>
            <dt>Nodes</dt>
            <dd>{count(nodesDown, `${nodes.length - nodesDown} of ${nodes.length} ready`)}</dd>
            <dt>Controllers</dt>
            <dd>
              {count(controllersShort, `${controllers.length - controllersShort} of ${controllers.length} ready`)}
            </dd>
            {h.etcd !== undefined && (
              <>
                <dt>etcd</dt>
                <dd>{count(h.etcd.members - h.etcd.healthy, `${h.etcd.healthy} of ${h.etcd.members} members`)}</dd>
              </>
            )}
          </>
        )}
        {h.proxmox !== undefined && problems.length === 0 && (
          <>
            <dt>Proxmox VE API</dt>
            <dd>
              <ProxmoxReach proxmox={h.proxmox} />
            </dd>
          </>
        )}
        {h.backups !== undefined && !filled(h.backups.error) && (
          <>
            <dt>Backups</dt>
            <dd>
              <BackupLine backups={h.backups} />
            </dd>
          </>
        )}
        {reboot !== undefined && (
          <>
            <dt>
              Ready for reboot{" "}
              <Info about="ready for reboot">
                Patch Proxmox VE nodes one at a time. Reboot a node once it is Ready, then wait for the next.
              </Info>
            </dt>
            <dd>
              <RebootStatus ready={reboot} />
              <RebootReady ready={reboot} />
            </dd>
          </>
        )}
      </dl>
    </>
  );
}

/** FleetNotices are the management cluster's warnings above the fleet list: what is not answering, then what is not backed up. */
export function FleetNotices(): JSX.Element {
  return (
    <>
      <FleetFaults />
      <FleetBackupWarning />
    </>
  );
}
