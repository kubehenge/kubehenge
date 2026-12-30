import { useState, type JSX, type ReactNode } from "react";

import { api } from "./api";
import { blockOf, GateButton, Reason } from "./blocked";
import { poolLabel } from "./pool-machine";
import { SilenceItems } from "./silence";
import type { Block, Cluster, Machine } from "./types";
import { Dialog, ErrorBox, MenuGroup, RowMenu, errorMessage } from "./ui";

/** MachineSilence is the Silence group of a machine row's menu. */
export function MachineSilence({
  cluster: c,
  machine: m,
  can,
  why,
  onDone,
  onError,
}: {
  cluster: Cluster;
  machine: Machine;
  can: boolean;
  why: string | undefined;
  onDone: () => void;
  onError: (message: string | undefined) => void;
}): JSX.Element {
  return (
    <MenuGroup heading="Silence">
      <SilenceItems
        namespace={c.namespace}
        name={c.name}
        machine={m.name}
        silenced={m.silenced}
        changing={c.changing === true}
        can={can}
        why={why}
        onDone={onDone}
        onError={onError}
      />
    </MenuGroup>
  );
}

const asks: Record<string, (ns: string, name: string, machine: string) => Promise<void>> = {
  Replace: api.replaceMachine,
  Delete: api.deleteMachine,
  Reboot: api.rebootMachine,
  Forget: api.forgetMachine,
};

// askText says what the action does to the machine, before it is confirmed.
function askText(verb: string, c: Cluster, m: Machine): string {
  if (verb === "Replace") {
    return m.role === "control-plane"
      ? "Deletes the VM and its disks, then adds a new control-plane node. Waits while etcd would lose its majority."
      : "Drains the node, deletes the VM and its disks, then adds a new worker.";
  }
  if (verb === "Delete") {
    return `Drains the node and deletes the VM and its disks. Pool ${poolLabel(m.pool ?? "", c.workerPools)} shrinks by one.`;
  }
  if (verb === "Reboot") {
    const only = m.role === "control-plane" && c.controlPlane.desired === 1;
    return only ? `${rebootText(c)} The API stops until it is back.` : rebootText(c);
  }
  return "Forgets the machine, not its VM. Delete the VM in Proxmox VE yourself if it remains.";
}

/** rebootText says what a reboot does, and warns while the cluster is changing under it. */
export function rebootText(c: Cluster): string {
  const moving = blockOf(c.blocked, "scale") !== undefined && !c.deleting;
  return moving
    ? "Shuts the VM down and starts it again. Its pods stop, and the change under way may stall."
    : "Shuts the VM down and starts it again. Its pods stop until the node is back.";
}

// rowBlocks is what keeps a machine's Replace and Delete off, said once each in the menu itself so
// that no hover is needed: the server's reason, else the pool's autoscaling, else the user's rights.
function rowBlocks(
  m: Machine,
  off: { rights: string | undefined; autoscaled: boolean; going: boolean },
): { replace: Block | undefined; remove: Block | undefined; notes: Block[] } {
  const { rights, autoscaled, going } = off;
  const own = rights === undefined ? undefined : { why: rights };
  const replace = blockOf(m.blocked, "replace") ?? own;
  const remove = blockOf(m.blocked, "deleteMachine") ?? (autoscaled ? { why: "Pool autoscaled" } : own);
  const shown = [m.replacing === true && !going ? undefined : replace, m.role === "worker" ? remove : undefined, own];
  const notes = shown.filter((b) => b !== undefined).filter((b, i, all) => all.findIndex((o) => o.why === b.why) === i);
  return { replace, remove, notes };
}

export function MachineActions({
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
  silence,
}: {
  silence: ReactNode;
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
  const { replace, remove, notes } = rowBlocks(m, { rights: can ? undefined : why, autoscaled, going });
  return (
    <RowMenu label={`Actions for ${name}`}>
      {m.console !== undefined && (
        <a className="button" href={m.console} target="_blank" rel="noreferrer" aria-label={`Console of ${name}`}>
          Console
        </a>
      )}
      {onBootLog !== undefined && (
        <button type="button" data-write aria-label={`Boot log of ${name}`} onClick={onBootLog}>
          Boot log
        </button>
      )}
      <MenuGroup heading="Acts at once">
        {m.node !== undefined && (
          <GateButton
            disabled={going}
            reason={can ? undefined : why}
            ariaLabel={`${cordoned ? "Allow new pods on" : "Stop new pods on"} ${name}`}
            onClick={() =>
              onAct(cordoned ? "Allow new pods" : "Stop new pods", cordoned ? api.uncordonMachine : api.cordonMachine)
            }
          >
            {cordoned ? "Allow new pods" : "Stop new pods"}
          </GateButton>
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
          <GateButton
            reason={can ? undefined : why}
            ariaLabel={`Keep ${name}`}
            onClick={() => onAct("Keep", api.keepMachine)}
          >
            Keep
          </GateButton>
        ) : (
          <GateButton
            className="danger"
            disabled={going}
            reason={replace?.why}
            ariaLabel={`Replace ${name}`}
            onClick={onReplace}
          >
            Replace…
          </GateButton>
        )}
        {m.role === "worker" && (
          <GateButton
            className="danger"
            disabled={going}
            reason={remove?.why}
            ariaLabel={`Delete ${name}`}
            onClick={onDelete}
          >
            Delete…
          </GateButton>
        )}
        {notes.map((b) => (
          <Reason key={b.why} block={b} />
        ))}
      </MenuGroup>
      {silence}
    </RowMenu>
  );
}

/** MachineAsk asks before a machine is replaced, deleted, rebooted or forgotten, and then does it. */
export function MachineAsk({
  cluster: c,
  machine: m,
  verb,
  onClose,
  onDone,
}: {
  cluster: Cluster;
  machine: Machine;
  verb: string;
  onClose: () => void;
  onDone: () => void;
}): JSX.Element {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const run = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await asks[verb]?.(c.namespace, c.name, m.name);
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
      <p>{askText(verb, c, m)}</p>
      <ErrorBox message={error} />
    </Dialog>
  );
}
