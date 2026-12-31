import type { JSX } from "react";

import { adminPath } from "./admin-views";
import { api } from "./api";
import { caFix, withoutGrant, withoutInstall } from "./fault-steps";
import { useFleet } from "./fleet";
import { FleetBackupWarning } from "./ManagementRecovery";
import { silentNodes, silentState, unreachableProblem } from "./offline-nodes";
import { Link } from "./router";
import type { BackupSummary, Cluster, ManagementHealth, RebootAnswer, RebootReadiness } from "./types";
import {
  dateTime,
  Faults,
  Info,
  ReadError,
  Said,
  Skeleton,
  Status,
  filled,
  pollCache,
  pollIdle,
  usePoll,
  bytes,
  cpuText,
  memoryText,
  unknownCount,
  type Problem,
} from "./ui";

const managementCache = pollCache<ManagementHealth>();
const managementKept = { cache: managementCache, key: "" };
const rebootCache = pollCache<RebootReadiness>();
const rebootKept = { cache: rebootCache, key: "" };

const slowStorageDocs = "https://kubehenge.dev/docs/clusters#storage-slow-for-etcd";

const verdictStates = {
  Healthy: "ok",
  Degraded: "warning",
  Down: "error",
  "Not answering": "error",
} as const;

/** healthVerdict shows the server's verdict, the one the CLI prints too. */
export function healthVerdict(h: ManagementHealth): {
  state: "ok" | "warning" | "error";
  text: string;
} {
  // A fault as bad as an outage colours the word as one.
  const worst = h.verdict !== "Healthy" && problemsOf(h, undefined).some((p) => p.severity === "error");
  return { state: worst ? "error" : verdictStates[h.verdict], text: h.verdict };
}

const applyAgain = "Or apply the management cluster again.";

// tokenFix is the cure for each way a token fails. Only a refused token is made again. A privilege is
// granted in Proxmox VE, and the CA comes from any of its nodes.
const tokenFix: Record<string, Pick<Problem, "remedy" | "command" | "acts">> = {
  Refused: {
    remedy: "Create the token again in Proxmox VE, then give it to Kubehenge.",
    acts: true,
  },
  Privileges: {
    remedy: "In Proxmox VE, grant the token's user the privilege under Datacenter, Permissions.",
    acts: true,
  },
  Unreachable: {
    remedy: "Check that the Proxmox VE API answers from the management cluster's nodes.",
    acts: true,
  },
};

const tokenSubject: Record<string, string> = {
  Refused: "token",
  Privileges: "privileges",
  Certificate: "certificate",
  Unreachable: "access",
};

// privilegeRemedy leaves out what the server's message already says, and the offer to apply again
// while that cannot start.
function privilegeRemedy(message: string, applyOff: boolean): string | undefined {
  const named = /Grant (?:role |(?:it|them) to (?!the token's user))/u.test(message)
    ? undefined
    : tokenFix["Privileges"]?.remedy;
  const words = [named, applyOff ? undefined : applyAgain].filter((w) => w !== undefined);
  return words.length === 0 ? undefined : words.join(" ");
}

type ProxmoxToken = NonNullable<NonNullable<ManagementHealth["proxmox"]>["tokens"]>[number];

// tokenProblem is what is wrong with one token, with the cure for that way of failing.
function tokenProblem(t: ProxmoxToken, applyOff: boolean): Problem {
  return {
    key: `token/${t.name}`,
    severity: "error",
    title: t.title,
    subject: tokenSubject[t.problem] ?? "token",
    detail: t.message === undefined ? undefined : withoutGrant(withoutInstall(t.message)),
    ...tokenFix[t.problem],
    ...(t.problem === "Certificate" ? caFix() : {}),
    ...(t.problem === "Privileges" ? { remedy: privilegeRemedy(t.message ?? "", applyOff) } : {}),
  };
}

// proxmoxProblems are what is wrong with the controller's access to Proxmox VE.
function proxmoxProblems(h: ManagementHealth, clusters: readonly Cluster[] | undefined, applyOff: boolean): Problem[] {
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
  if (p?.noQuorum === true) {
    found.push({
      key: "quorum",
      severity: "warning",
      title: "No Proxmox VE quorum",
      detail: "Changes wait until it is back.",
    });
  }
  for (const n of p?.unreachable ?? []) {
    found.push(unreachableProblem(n.node, n.reason, clusters));
  }
  const cut = (p?.unreachable ?? []).length > 0;
  found.push(...(p?.tokens ?? []).map((t) => tokenProblem(t, applyOff || cut)));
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
      subject: n.name,
      detail: n.message,
      remedy: "Check that its VM runs in Proxmox VE.",
    });
  }
  if (h.etcd !== undefined && h.etcd.healthy < h.etcd.members) {
    found.push({
      key: "etcd",
      severity: "warning",
      title: "etcd lost a member",
      subject: "etcd",
      detail: `${h.etcd.healthy} of ${h.etcd.members} members are healthy.`,
      remedy: "Bring the control-plane nodes back first.",
    });
  }
  if (h.slowStorage !== undefined) {
    found.push({
      key: "slow-storage",
      severity: "warning",
      title: "Storage slow for etcd",
      detail: `${new Intl.NumberFormat("en", { style: "percent" }).format(h.slowStorage.share)} of etcd requests took over 1 s.`,
      remedy: "Move the management nodes' disks to faster storage.",
      actions: (
        <a href={slowStorageDocs} target="_blank" rel="noreferrer">
          Docs
        </a>
      ),
    });
  }
  for (const c of (h.controllers ?? []).filter((x) => x.ready < x.wanted)) {
    found.push({
      key: `deploy/${c.namespace}/${c.name}`,
      severity: "warning",
      title: `${c.namespace}/${c.name} ${c.ready} of ${c.wanted}`,
      subject: c.name,
      remedy: "Wait a few minutes. If it stays short, look at its pods:",
      command: `kubectl --kubeconfig management.kubeconfig -n ${c.namespace} get pods`,
    });
  }
  return found;
}

// problemsOf lists what is wrong, the worst first.
function problemsOf(h: ManagementHealth, clusters: readonly Cluster[] | undefined, applyOff = false): Problem[] {
  const found = [...clusterProblems(h), ...proxmoxProblems(h, clusters, applyOff)];
  if (filled(h.backups?.error)) {
    found.push({
      key: "backups",
      severity: "error",
      title: "The last backup failed",
      detail: h.backups?.error,
      remedy: "Check the backup target under Backups.",
    });
  }
  if (h.specsUnstored !== undefined) {
    found.push({
      key: "specs",
      severity: "error",
      title: `Specs not stored: ${h.specsUnstored.clusters.join(", ")}`,
      detail: h.specsUnstored.reason,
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
interface Verdict {
  state: "ok" | "warning" | "error" | "progress";
  text: string;
}

function useManagementVerdict(run: { phase?: string | undefined } | undefined): Verdict | undefined {
  const { data: h, error } = usePoll(api.managementHealth, pollIdle, managementKept);
  if (!h) {
    return undefined;
  }
  // A read that fails says the cluster does not answer, whatever the last answer was.
  if (run !== undefined) {
    const [progress] = /\d+ of \d+$/u.exec(run.phase ?? "") ?? [];
    return {
      state: "progress",
      text: progress === undefined ? "Applying" : `Applying ${progress}`,
    };
  }
  return error === undefined ? healthVerdict(h) : { state: "error", text: "Not answering" };
}

/** ManagementTabState is the management cluster's state beside its tab's name in Administration. */
export function ManagementTabState(): JSX.Element | null {
  const verdict = useManagementVerdict(undefined);
  return verdict === undefined ? null : <Status state={verdict.state} text={verdict.text} />;
}

export function ManagementMark({
  run,
}: {
  run?: { phase?: string | undefined; to: string } | undefined;
}): JSX.Element | null {
  const verdict = useManagementVerdict(run);
  if (verdict === undefined) {
    return null;
  }
  const to = run?.to ?? adminPath("management");
  return (
    <Link to={to} className="mgmt-mark">
      <span className="mgmt-label">Management</span> <Status state={verdict.state} text={verdict.text} />
    </Link>
  );
}

export function ManagementLink(): JSX.Element {
  return <Link to={adminPath("management")}>Management cluster</Link>;
}

/** FleetFaults lists what is wrong with the management cluster above the fleet, where it blocks every cluster. */
export function FleetFaults(): JSX.Element | null {
  const { data: h } = usePoll(api.managementHealth, pollIdle, managementKept);
  if (!h) {
    return null;
  }
  if (h.answers) {
    const found = problemsOf(h, undefined);
    if (found.length === 0) {
      return null;
    }
    return (
      <p className="fleet-faults">
        <Status
          state={found.some((p) => p.severity === "error") ? "error" : "warning"}
          text={found.length > 1 ? `${found[0]?.title} and ${found.length - 1} more` : (found[0]?.title ?? "")}
        />{" "}
        <ManagementLink />
      </p>
    );
  }
  return (
    <div className="fleet-faults">
      <Faults
        problems={[
          {
            key: "answers",
            severity: "error",
            title: "Management cluster not answering",
            detail: h.error,
            remedy: "Start its VMs in Proxmox VE. If they cannot come back, restore or recreate it under Backups.",
          },
        ]}
      />
    </div>
  );
}

// rebootWord is a node's state: Unknown for one that does not answer, as nothing is known of it.
const rebootWord = (n: RebootAnswer): string => {
  if (n.unknown === true) {
    return "Unknown";
  }
  return n.ready ? "Ready" : "Wait";
};

// A node's reason is its own blocker, unless it already shows once under the list.
const rebootReason = (n: RebootAnswer, shared: string | undefined, fault: string | undefined): string => {
  if (n.unknown === true) {
    return silentState(fault);
  }
  return filled(n.blocker) && n.blocker !== shared ? n.blocker : "";
};

// RebootReady answers, for each Proxmox VE node, whether it may be rebooted now. The controller's
// own record can be late, which the answer then says once for every node.
function RebootReady({
  ready,
  proxmox,
}: {
  ready: RebootReadiness;
  proxmox: ManagementHealth["proxmox"];
}): JSX.Element {
  const silent = new Map((proxmox?.unreachable ?? []).map((u) => [u.node, u.reason]));
  const shared = !ready.ready && !ready.nodes.some((n) => n.unknown === true) ? ready.blocker : undefined;
  return (
    <>
      <ul className="health-short reboot-list" aria-label="Ready for reboot">
        {ready.nodes.map((n) => (
          <li key={`reboot/${n.node ?? ""}`}>
            <Status state={n.ready ? "ok" : "warning"} text={rebootWord(n)} />
            <span className="mono">{n.node}</span>
            {rebootReason(n, shared, silent.get(n.node ?? "")) !== "" && (
              <span className="muted">{rebootReason(n, shared, silent.get(n.node ?? ""))}</span>
            )}
          </li>
        ))}
      </ul>
      {filled(shared) && <p className="muted">{shared}</p>}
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
export function ManagementHealthCard({ applyOff = false }: { applyOff?: boolean }): JSX.Element {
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
        <AnsweringHealth health={h} reboot={reboot} applyOff={applyOff} />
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
    <Status
      state="error"
      text={silentNodes((proxmox.unreachable ?? []).map((u) => ({ node: u.node, fault: u.reason })))}
    />
  ) : (
    <Status state="ok" text="Reachable" />
  );
}

const count = (bad: number, text: string): JSX.Element => <Status state={bad === 0 ? "ok" : "warning"} text={text} />;

// Proxmox VE tells a VM disk's size, never how full it is.
function UsageRows({ usage }: { usage: ManagementHealth["usage"] }): JSX.Element {
  return (
    <>
      <dt>CPU</dt>
      <dd>{cpuText(usage)}</dd>
      <dt>Memory</dt>
      <dd>{memoryText(usage)}</dd>
      <dt>Disk</dt>
      <dd>{usage === undefined ? unknownCount : bytes(usage.disk)}</dd>
    </>
  );
}

function AnsweringHealth({
  health: h,
  reboot,
  applyOff,
}: {
  health: ManagementHealth;
  reboot: RebootReadiness | undefined;
  applyOff: boolean;
}): JSX.Element {
  const nodes = h.nodes ?? [];
  const controllers = h.controllers ?? [];
  const nodesDown = nodes.filter((n) => !n.ready).length;
  const controllersShort = controllers.filter((c) => c.ready < c.wanted).length;
  const problems = problemsOf(h, useFleet()?.clusters, applyOff);
  const versions = [...new Set(nodes.map((n) => [n.kubelet, n.os].filter((v) => filled(v)).join(" on ")))]
    .filter((v) => filled(v))
    .join(", ");
  const etcd = h.etcd === undefined ? "" : ` · etcd ${h.etcd.healthy} of ${h.etcd.members}`;
  return (
    <>
      <Faults problems={problems} />
      {nodesDown > 0 || controllersShort > 0 || (h.etcd !== undefined && h.etcd.healthy < h.etcd.members) ? (
        <p className="health-counts muted">
          {`Nodes ${nodes.length - nodesDown} of ${nodes.length} · Controllers ${controllers.length - controllersShort} of ${controllers.length}${etcd}`}
        </p>
      ) : null}
      <dl className="summary">
        {versions !== "" && (
          <>
            <dt>Versions</dt>
            <dd>{versions}</dd>
          </>
        )}
        <UsageRows usage={h.usage} />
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
        {filled(h.proxmoxNote) && (
          <>
            <dt>Proxmox VE certificate</dt>
            <dd>{h.proxmoxNote}</dd>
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
        {h.backups === undefined && h.backupWarning !== undefined && (
          <>
            <dt>Backups</dt>
            <dd>
              <Status state="warning" text="Off" />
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
              <RebootReady ready={reboot} proxmox={h.proxmox} />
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
