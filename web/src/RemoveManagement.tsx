import { useState, type JSX } from "react";

import { api } from "./api";
import { GateButton, Submit } from "./blocked";
import { managementRemoved } from "./consequences";
import { useFleet } from "./fleet";
import { Dialog, ErrorBox, Field, errorMessage, passphraseShort, useStatePassphrase, passphraseWhy } from "./ui";

function offReason(running: boolean, clusters: number | undefined, note: string): string | undefined {
  if (clusters !== 0) {
    return note;
  }
  return running ? "Wait for the running change to end" : undefined;
}

export function DangerZone({
  running,
  why,
  onStarted,
}: {
  running: boolean;
  why?: string | undefined;
  onStarted: () => void;
}): JSX.Element {
  const [open, setOpen] = useState(false);
  const fleet = useFleet();
  const clusters = fleet?.clusters?.length;
  let note = "Keeps the appliance";
  if (why !== undefined) {
    note = why;
  } else if (clusters === undefined) {
    note = fleet?.error === undefined ? "Loading…" : "Clusters not read.";
  } else if (clusters > 0) {
    note = `Delete ${clusters} ${clusters === 1 ? "cluster" : "clusters"} first`;
  }
  return (
    <section className="panel danger-zone" aria-labelledby="danger-zone">
      <div className="box">
        <h3 id="danger-zone">Danger zone</h3>
        <div className="danger-row">
          <div>
            <strong>Remove Kubehenge</strong>
            <p className="muted">{note}</p>
          </div>
          <GateButton
            type="button"
            className="danger"
            disabled={running || clusters !== 0}
            reason={why ?? offReason(running, clusters, note)}
            onClick={() => setOpen(true)}
          >
            Remove…
          </GateButton>
        </div>
      </div>
      {open && (
        <RemoveDialog
          onClose={() => setOpen(false)}
          onStarted={() => {
            setOpen(false);
            onStarted();
          }}
        />
      )}
    </section>
  );
}

export function RemoveDialog({ onClose, onStarted }: { onClose: () => void; onStarted: () => void }): JSX.Element {
  const [typed, setTyped] = useState("");
  const [passphrase, setPassphrase] = useState("");
  const [removeBackups, setRemoveBackups] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const ask = useStatePassphrase();
  const ready = !busy && typed === "remove" && !(ask && passphraseShort(passphrase));

  const remove = async () => {
    if (!ready) {
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      await api.removeManagement(passphrase, removeBackups);
      onStarted();
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };

  return (
    <Dialog
      title="Remove Kubehenge"
      onClose={onClose}
      onSubmit={() => {
        void remove();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit
            busy={busy}
            problem={typed === "remove" ? ask && passphraseWhy(passphrase) : "Type remove first"}
            className="danger"
          >
            Remove
          </Submit>
        </>
      }
    >
      <p>{managementRemoved}</p>
      <p>Keeps the backup volume, VM kubehenge-backups, with its etcd snapshots and exports.</p>
      <label className="check">
        <input type="checkbox" checked={removeBackups} onChange={(e) => setRemoveBackups(e.target.checked)} /> Delete
        the backup volume
      </label>
      {ask && (
        <Field label="State passphrase">
          {(id) => (
            <input
              id={id}
              type="password"
              autoComplete="current-password"
              value={passphrase}
              onChange={(e) => setPassphrase(e.target.value)}
            />
          )}
        </Field>
      )}
      <Field label="Type remove to confirm">
        {(id) => <input id={id} autoComplete="off" value={typed} onChange={(e) => setTyped(e.target.value)} />}
      </Field>
      <ErrorBox message={error} />
    </Dialog>
  );
}
