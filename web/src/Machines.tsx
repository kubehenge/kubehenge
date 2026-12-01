import { useState, type JSX } from "react";

import { api } from "./api";
import { BootLogDialog } from "./BootLog";
import { useClusterHealth } from "./cluster-health";
import { clusterPath } from "./cluster-paths";
import { offlineOf, unreachable, unreachableProblem, useProxmoxNodes, useProxmoxNodesRead } from "./offline-nodes";
import { poolLabel } from "./pool-machine";
import { Link, useQuery } from "./router";
import type { Cluster, HealthNode, Machine, PveNode } from "./types";
import {
  dateTime,
  timeOnly,
  Detail,
  Dialog,
  ErrorBox,
  Faults,
  Folded,
  ReadError,
  RowMenu,
  Said,
  Skeleton,
  Status,
  age,
  errorMessage,
  filled,
  type Health,
  Toast,
} from "./ui";

// A link to one machine, as from what the cluster's health found, brings its row into view.
function intoView(row: HTMLTableRowElement | null): void {
  row?.scrollIntoView({ block: "center" });
}

// heldText says why a machine is not replaced yet, and the latest time it is.
/** foldedOf is what a narrow table keeps of a machine's lesser columns, under its name. */
const foldedOf = (m: Machine): string[] => [
  m.role === "control-plane" ? "Control plane" : "Worker",
  m.talos ?? "",
  (m.addresses ?? []).join(", "),
  age(m.created),
];

function heldText(m: Machine): string {
  const held = m.held ?? "";
  if (m.heldUntil === undefined) {
    return held;
  }
  const until = timeOnly(m.heldUntil);
  return `${held}. Replaced after ${until} at the latest.`;
}

// machineStatus says how far a machine is, as the cluster list says it of clusters. A machine on a
// Proxmox VE node that is offline is down whatever Cluster API last read of it, and so is one whose
// Kubernetes node has been not ready for longer than a start or a reboot takes.
export function machineStatus(m: Machine, offline = false, node?: HealthNode): { state: Health; text: string } {
  if (offline) {
    return { state: "error", text: "Node offline" };
  }
  if (m.phase === "Deleting") {
    return { state: "deleting", text: "Deleting" };
  }
  if (m.replacing === true) {
    return { state: "progress", text: filled(m.waiting) ? "Replacement waits" : "Replacing" };
  }
  if (filled(m.held)) {
    return { state: "progress", text: "Replacement held" };
  }
  if (node?.down === true) {
    return { state: "error", text: node.silent === true ? "Not reporting" : "Not ready" };
  }
  if (m.ready) {
    return { state: "ok", text: "Ready" };
  }
  if (m.phase === "Failed") {
    return { state: "error", text: "Failed" };
  }
  return { state: "progress", text: "Not ready" };
}

/**
 * crowding says which Proxmox VE node runs more than one of the cluster's control-plane VMs, and
 * what losing it costs, or undefined when none does.
 */
export function crowding(machines: Machine[]): string | undefined {
  const controlPlane = machines.filter((m) => m.role === "control-plane");
  const perNode = new Map<string, number>();
  for (const m of controlPlane) {
    if (filled(m.proxmoxNode)) {
      perNode.set(m.proxmoxNode, (perNode.get(m.proxmoxNode) ?? 0) + 1);
    }
  }
  const [node, count] = [...perNode.entries()].toSorted((a, b) => b[1] - a[1])[0] ?? ["", 0];
  if (count < 2) {
    return undefined;
  }
  // etcd needs a majority of the control-plane nodes.
  const cost = count * 2 > controlPlane.length ? "stops the control plane" : `takes ${count} down`;
  return `${node} runs ${count} of ${controlPlane.length} control-plane machines, so losing it ${cost}. Migrate one to another node.`;
}

/**
 * Machines is the Machines view: every machine of the cluster with where it runs and how it is, and
 * a machine's replacement for those who may change the cluster.
 */
export function Machines({
  cluster: c,
  can,
  why,
  failed = false,
  onChanged,
}: {
  cluster: Cluster;
  can: boolean;
  why: string | undefined;
  /** The cluster's own read failed, so machines it has not listed are not known. */
  failed?: boolean;
  onChanged: () => void;
}): JSX.Element {
  const nodes = useProxmoxNodes();
  const health = useClusterHealth(c);
  const [replacing, setReplacing] = useState<Machine>();
  const [deleting, setDeleting] = useState<Machine>();
  const [rebooting, setRebooting] = useState<Machine>();
  const [forgetting, setForgetting] = useState<Machine>();
  const [rowError, setRowError] = useState<{ what: string; message: string }>();
  const nodeOf = new Map((health.data?.nodes.items ?? []).map((n) => [n.machine ?? n.name, n]));
  const offline = offlineOf(nodes);
  const machines = c.machines ?? [];
  const unlisted = failed ? "Unknown" : <Skeleton />;
  const autoscaled = new Set(c.workerPools.filter((p) => p.autoscaling !== undefined).map((p) => p.name));
  const crowded = crowding(machines);
  const talos = c.distribution === "talos";
  const act = async (
    m: Machine,
    verb: string,
    call: (ns: string, name: string, machine: string) => Promise<void>,
  ): Promise<void> => {
    setRowError(undefined);
    try {
      await call(c.namespace, c.name, m.name);
      onChanged();
      await health.reload();
    } catch (err) {
      setRowError({ what: `${verb} ${m.node ?? m.name} failed`, message: errorMessage(err) });
    }
  };
  const [bootLog, setBootLog] = useState<Machine>();
  const focused = useQuery("machine");
  // Beside the Talos release, the version is named for what it is.
  const versionLabel = talos ? "Kubernetes" : "Version";
  const columns = [
    "Name",
    "Role",
    "Pool",
    "Proxmox VE node",
    "Status",
    versionLabel,
    ...(talos ? ["Talos"] : []),
    "Addresses",
    "Age",
  ];
  // The columns a user can do without when the table is narrow: they drop out below 1000px.
  const lesser = new Set(["Role", "Addresses", "Age", "Talos"]);
  return (
    <section className="box scroll" aria-label="Machines">
      <div className="section-head">
        <h3>Machines</h3>
      </div>
      {bootLog !== undefined && <BootLogDialog cluster={c} machine={bootLog} onClose={() => setBootLog(undefined)} />}
      {crowded !== undefined && <p className="warning">{crowded}</p>}
      <Toast what={rowError?.what} message={rowError?.message} onDismiss={() => setRowError(undefined)} />
      <table className="grid stack-wide">
        <thead>
          <tr>
            {columns.map((h) => (
              <th key={h} className={lesser.has(h) ? "lesser" : undefined}>
                {h}
              </th>
            ))}
            <th>
              <span className="visually-hidden">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {machines.length === 0 && (
            <tr>
              <td colSpan={columns.length + 1} className="muted">
                {c.machines === undefined ? unlisted : "No machines yet"}
              </td>
            </tr>
          )}
          {machines.map((m) => {
            const node = nodeOf.get(m.name);
            return (
              <tr
                key={m.name}
                ref={m.name === focused ? intoView : undefined}
                className={m.name === focused ? "focused" : undefined}
                aria-current={m.name === focused ? "true" : undefined}
              >
                <td className="nowrap">
                  <span className="nowrap">{m.node ?? m.name}</span>
                  <Folded items={foldedOf(m)} />
                  {m.replacing !== true && filled(m.waiting) && <div className="hint message">{m.waiting}</div>}
                </td>
                <td data-label="Role" className="nowrap lesser">
                  {m.role === "control-plane" ? "Control plane" : "Worker"}
                </td>
                <td data-label="Pool" className="id">
                  {poolOf(m, c)}
                </td>
                <td data-label="Proxmox VE node">
                  {m.proxmoxNode ?? (m.notReporting === true ? "Not reporting" : "")}
                </td>
                <MachineStatusCell machine={m} offline={offline.has(m.proxmoxNode ?? "")} node={node} />
                <td data-label={versionLabel}>{m.version ?? ""}</td>
                {talos && (
                  <td data-label="Talos" className="lesser">
                    {m.talos ?? ""}
                  </td>
                )}
                <td data-label="Addresses" className="lesser">
                  {(m.addresses ?? []).join(", ")}
                </td>
                <td data-label="Age" className="lesser" title={dateTime(m.created)}>
                  {age(m.created)}
                </td>
                <td className="row-action">
                  <MachineActions
                    machine={m}
                    can={can}
                    why={why}
                    autoscaled={autoscaled.has(m.pool ?? "")}
                    cordoned={node?.unschedulable === true}
                    onAct={(verb, call) => {
                      void act(m, verb, call);
                    }}
                    onReplace={() => {
                      setRowError(undefined);
                      setReplacing(m);
                    }}
                    onDelete={() => {
                      setRowError(undefined);
                      setDeleting(m);
                    }}
                    onReboot={() => {
                      setRowError(undefined);
                      setRebooting(m);
                    }}
                    // Forgetting a machine leaves its VM unmanaged, so it goes to those the admin kubeconfig goes to.
                    onForget={c.allowed.kubeconfig && filled(m.stalled) ? () => setForgetting(m) : undefined}
                    // Boot logs carry secrets often enough, so they go to those the admin kubeconfig goes to.
                    onBootLog={c.allowed.kubeconfig ? () => setBootLog(m) : undefined}
                  />
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
      {replacing !== undefined && (
        <MachineDialog
          cluster={c}
          machine={replacing}
          verb="Replace"
          act={api.replaceMachine}
          onClose={() => setReplacing(undefined)}
          onDone={() => {
            setReplacing(undefined);
            onChanged();
          }}
        >
          {replacing.role === "control-plane"
            ? "Deletes the VM and its disks, then adds a new control-plane node. Waits while etcd would lose its majority."
            : "Drains the node, deletes the VM and its disks, then adds a new worker."}
        </MachineDialog>
      )}
      {deleting !== undefined && (
        <MachineDialog
          cluster={c}
          machine={deleting}
          verb="Delete"
          act={api.deleteMachine}
          onClose={() => setDeleting(undefined)}
          onDone={() => {
            setDeleting(undefined);
            onChanged();
          }}
        >
          {`Drains the node and deletes the VM and its disks. Pool ${poolLabel(deleting.pool ?? "", c.workerPools)} shrinks by one.`}
        </MachineDialog>
      )}
      {rebooting !== undefined && (
        <MachineDialog
          cluster={c}
          machine={rebooting}
          verb="Reboot"
          act={api.rebootMachine}
          onClose={() => setRebooting(undefined)}
          onDone={() => {
            setRebooting(undefined);
            onChanged();
          }}
        >
          Shuts the VM down and starts it again. Its pods stop until the node is back.
        </MachineDialog>
      )}
      {forgetting !== undefined && (
        <MachineDialog
          cluster={c}
          machine={forgetting}
          verb="Forget"
          act={api.forgetMachine}
          onClose={() => setForgetting(undefined)}
          onDone={() => {
            setForgetting(undefined);
            onChanged();
          }}
        >
          Forgets the machine, not its VM. Delete the VM in Proxmox VE yourself if it remains.
        </MachineDialog>
      )}
    </section>
  );
}

// poolOf names a machine's pool as the Pools table does.
const poolOf = (m: Machine, c: Cluster): string =>
  m.role === "control-plane" ? "Control plane" : poolLabel(m.pool ?? "", c.workerPools);

// MachineStatusCell is a machine's state, with whether its node is cordoned and what holds it up.
function MachineStatusCell({
  machine: m,
  offline,
  node,
}: {
  machine: Machine;
  offline: boolean;
  node: HealthNode | undefined;
}): JSX.Element {
  const s = machineStatus(m, offline, node);
  return (
    <td data-label="Status" className="nowrap">
      <Status state={s.state} text={s.text} />
      {node?.unschedulable === true && <div className="hint">Cordoned</div>}
      {node?.down === true && filled(node.message) && (
        <Detail>
          <Said text={node.message} />
        </Detail>
      )}
      {m.replacing === true && filled(m.waiting) && <Detail>{m.waiting}</Detail>}
      {filled(m.held) && <Detail>{heldText(m)}</Detail>}
      {filled(m.stalled) && <Detail>{m.stalled}</Detail>}
      {filled(m.forgetRefused) && <Detail>{`Not forgotten: ${m.forgetRefused}`}</Detail>}
    </td>
  );
}

function MachineActions({
  machine: m,
  can,
  why,
  autoscaled,
  cordoned,
  onAct,
  onReplace,
  onDelete,
  onReboot,
  onForget,
  onBootLog,
}: {
  machine: Machine;
  can: boolean;
  why: string | undefined;
  autoscaled: boolean;
  cordoned: boolean;
  onAct: (verb: string, call: (ns: string, name: string, machine: string) => Promise<void>) => void;
  onReplace: () => void;
  onDelete: () => void;
  onReboot: () => void;
  onForget: (() => void) | undefined;
  onBootLog: (() => void) | undefined;
}): JSX.Element {
  const name = m.node ?? m.name;
  const going = m.phase === "Deleting";
  return (
    <RowMenu label={`Actions for ${name}`} note="Acts at once">
      {m.console !== undefined && (
        <a className="button" href={m.console} target="_blank" rel="noreferrer" aria-label={`Console of ${name}`}>
          Console
        </a>
      )}
      {m.node !== undefined && (
        <button
          type="button"
          disabled={!can || going}
          title={why}
          aria-label={`${cordoned ? "Allow new pods on" : "Stop new pods on"} ${name}`}
          onClick={() => onAct(cordoned ? "Uncordon" : "Cordon", cordoned ? api.uncordonMachine : api.cordonMachine)}
        >
          {cordoned ? "Allow new pods" : "Stop new pods"}
        </button>
      )}
      {onBootLog !== undefined && (
        <button type="button" data-write aria-label={`Boot log of ${name}`} onClick={onBootLog}>
          Boot log
        </button>
      )}
      {onForget !== undefined && (
        <button type="button" className="danger" aria-label={`Forget ${name}`} onClick={onForget}>
          Forget…
        </button>
      )}
      {m.reboot === true && (
        <button type="button" disabled={going} aria-label={`Reboot ${name}`} onClick={onReboot}>
          Reboot…
        </button>
      )}
      {m.replacing === true && !going ? (
        <button
          type="button"
          disabled={!can}
          title={why}
          aria-label={`Keep ${name}`}
          onClick={() => onAct("Keep", api.keepMachine)}
        >
          Keep
        </button>
      ) : (
        <button
          type="button"
          className="danger"
          disabled={!can || going}
          title={why}
          aria-label={`Replace ${name}`}
          onClick={onReplace}
        >
          Replace…
        </button>
      )}
      {m.role === "worker" && (
        <button
          type="button"
          className="danger"
          disabled={!can || going || autoscaled}
          title={autoscaled ? "Autoscaled pool" : why}
          aria-label={`Delete ${name}`}
          onClick={onDelete}
        >
          Delete…
        </button>
      )}
    </RowMenu>
  );
}

// MachineDialog asks before a machine is replaced or deleted, which takes its VM and disks.
function MachineDialog({
  cluster: c,
  machine: m,
  verb,
  act,
  onClose,
  onDone,
  children,
}: {
  cluster: Cluster;
  machine: Machine;
  verb: string;
  act: (ns: string, name: string, machine: string) => Promise<void>;
  onClose: () => void;
  onDone: () => void;
  children: string;
}): JSX.Element {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const run = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await act(c.namespace, c.name, m.name);
      onDone();
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <Dialog
      title={`${verb} ${m.node ?? m.name}`}
      onClose={onClose}
      onSubmit={() => {
        void run();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="danger" disabled={busy}>
            {verb}
          </button>
        </>
      }
    >
      <p>{children}</p>
      <ErrorBox message={error} />
    </Dialog>
  );
}

const unplaced = "";

const rolesFirst = (a: Machine, b: Machine): number =>
  Number(a.role === "worker") - Number(b.role === "worker") || a.name.localeCompare(b.name);

interface Host {
  name: string;
  online: boolean | undefined;
  /** Why the appliance's calls to a node that is up fail, for one it cannot reach. */
  fault?: string | undefined;
  machines: Machine[];
}

// A node the appliance cannot reach is up, and so are the machines on it.
const down = (h: Host): boolean => h.online === false && !filled(h.fault);

// hosts are the Proxmox VE nodes with the cluster's machines on them, then the others the user
// sees, empty, as places a new machine may go. Machines whose node the user may not see last.
function hosts(machines: Machine[], nodes: PveNode[] | undefined): Host[] {
  const byName = new Map<string, Host>();
  for (const n of nodes ?? []) {
    byName.set(n.node, { name: n.node, online: n.online, fault: unreachable(n) ? n.fault : undefined, machines: [] });
  }
  for (const m of machines) {
    const name = m.proxmoxNode ?? unplaced;
    const host = byName.get(name) ?? { name, online: undefined, machines: [] };
    host.machines.push(m);
    byName.set(name, host);
  }
  for (const h of byName.values()) {
    h.machines.sort(rolesFirst);
  }
  return [...byName.values()].toSorted(
    (a, b) =>
      Number(a.name === unplaced) - Number(b.name === unplaced) ||
      Number(a.machines.length === 0) - Number(b.machines.length === 0) ||
      a.name.localeCompare(b.name),
  );
}

const countedRoles = (machines: Machine[]): string => {
  const cp = machines.filter((m) => m.role === "control-plane").length;
  const workers = machines.length - cp;
  const parts = [
    ...(cp > 0 ? [`${cp} control plane${cp === 1 ? "" : "s"}`] : []),
    ...(workers > 0 ? [`${workers} worker${workers === 1 ? "" : "s"}`] : []),
  ];
  return parts.join(", ");
};

// hostState is a node tile's line: whether it is offline or out of the appliance's reach, and which
// of the cluster's machines it runs.
function hostState(h: Host): string {
  const roles = countedRoles(h.machines);
  if (h.online === false) {
    const state = down(h) ? "Offline" : "Not reachable";
    return roles === "" ? state : `${state}, ${roles}`;
  }
  return roles === "" ? "Empty" : roles;
}

/**
 * Placement shows where a cluster's machines run: one tile per Proxmox VE node, each machine with
 * its role and state, so losing a node shows what it takes with it.
 */
export function Placement({ cluster: c, failed = false }: { cluster: Cluster; failed?: boolean }): JSX.Element {
  // Only those who see the nodes get them. The others see the nodes of their machines alone.
  const nodesRead = useProxmoxNodesRead();
  const nodes = nodesRead.data;
  const health = useClusterHealth(c);
  const nodeOf = new Map((health.data?.nodes.items ?? []).map((n) => [n.machine ?? n.name, n]));
  const machines = c.machines ?? [];
  const crowded = crowding(machines);
  // Until the cluster's machines and the nodes are read, no node is known to be empty. Without the
  // nodes, only those running the machines show.
  const nodesPending = nodes === undefined && nodesRead.error === undefined;
  const list = c.machines === undefined || nodesPending ? [] : hosts(machines, nodes);
  let unread: JSX.Element | null = null;
  if (c.machines === undefined) {
    unread = failed ? <p className="muted">Unknown</p> : <Skeleton rows={3} shape="tiles" />;
  } else if (nodesPending) {
    unread = <Skeleton rows={3} shape="tiles" />;
  }
  return (
    <section className="box placement" aria-label="Placement">
      <h3>Placement</h3>
      {crowded !== undefined && <p className="warning">{crowded}</p>}
      {unread}
      {nodes === undefined && <ReadError read={nodesRead} />}
      {c.machines?.length === 0 && <p className="muted">No machines yet</p>}
      <Faults
        label="Nodes not answering"
        problems={list.filter((h) => filled(h.fault)).map((h) => unreachableProblem(h.name, h.fault ?? ""))}
      />
      <ul className="hosts" aria-label="Proxmox VE nodes">
        {list.map((h) => (
          <li
            key={h.name}
            className={`host${h.machines.length === 0 ? " host-empty" : ""}${down(h) ? " host-offline" : ""}${filled(h.fault) ? " host-unreachable" : ""}`}
          >
            <div className="host-head">
              <span className="host-name">{h.name === unplaced ? "Hidden node" : h.name}</span>
              <span className="host-count">{hostState(h)}</span>
            </div>
            {h.machines.length > 0 && (
              <ul className="host-machines">
                {h.machines.map((m) => {
                  const s = machineStatus(m, down(h), nodeOf.get(m.name));
                  const full = m.node ?? m.name;
                  return (
                    <li key={m.name}>
                      <Link
                        to={`${clusterPath(c.namespace, c.name, "machines")}?machine=${encodeURIComponent(m.name)}`}
                        className="host-machine"
                        label={`${m.node ?? m.name}, ${m.role === "control-plane" ? "control plane" : "worker"}, ${s.text}`}
                      >
                        <span className={`dot dot-${s.state}`} aria-hidden="true" />
                        <span className="host-machine-name" title={full}>
                          {full.startsWith(`${c.name}-`) ? full.slice(c.name.length + 1) : full}
                        </span>
                        <span className="host-machine-role">{m.role === "control-plane" ? "CP" : "W"}</span>
                      </Link>
                    </li>
                  );
                })}
              </ul>
            )}
          </li>
        ))}
      </ul>
    </section>
  );
}
