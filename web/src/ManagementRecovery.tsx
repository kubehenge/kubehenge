import { useRef, useState, type JSX, type ReactNode } from "react";

import { adminPath } from "./admin-views";
import { api } from "./api";
import { changesSinceLost } from "./consequences";
import { Link } from "./router";
import type { EtcdSnapshot, ManagementBackups, StaleState } from "./types";
import {
  Copy,
  dateTime,
  dateOnly,
  Dialog,
  ErrorBox,
  Field,
  errorMessage,
  PassphraseDialog,
  passphraseShort,
  saveFile,
  usePoll,
  pollIdle,
  useStatePassphrase,
} from "./ui";

const day = (iso: string): string => dateOnly(iso);

const password = (value: string, set: (v: string) => void) =>
  function PasswordInput(id: string): JSX.Element {
    return (
      <input id={id} type="password" autoComplete="new-password" value={value} onChange={(e) => set(e.target.value)} />
    );
  };

// Letters and digits not taken for one another, 32 of them so that each random byte picks evenly.
const readable = "abcdefghijkmnpqrstuvwxyz23456789";
const generatedLength = 20;

const generatedPassphrase = (): string =>
  Array.from(crypto.getRandomValues(new Uint8Array(generatedLength)), (b) => readable[b % readable.length])
    .join("")
    .replaceAll(/.{4}(?=.)/gu, "$&-");

const downloadSnapshotKey = async (passphrase: string): Promise<void> => {
  saveFile(await api.snapshotKey(passphrase), "kubehenge-snapshot-key.txt");
};

/** SnapshotKey offers the key that opens the etcd snapshots should the appliance be lost. */
export function SnapshotKey(): JSX.Element {
  const ask = useStatePassphrase();
  const [open, setOpen] = useState(false);
  const [error, setError] = useState<string>();
  const press = async (): Promise<void> => {
    if (ask) {
      setOpen(true);
      return;
    }
    setError(undefined);
    try {
      await downloadSnapshotKey("");
    } catch (err) {
      setError(errorMessage(err));
    }
  };
  return (
    <>
      <h4 className="subsection">Snapshot key</h4>
      <p className="muted">Opens etcd snapshots without this appliance. Keep it in your password manager.</p>
      <p className="hint">Download it again after changing the target</p>
      <div className="actions">
        <button
          type="button"
          onClick={() => {
            void press();
          }}
        >
          Download snapshot key
        </button>
      </div>
      <ErrorBox message={error} />
      {open && (
        <PassphraseDialog
          title="Snapshot key"
          action="Download"
          run={downloadSnapshotKey}
          onClose={() => setOpen(false)}
        />
      )}
    </>
  );
}

const nodeList = (text: string): string[] | undefined => {
  const nodes = text
    .split(",")
    .map((n) => n.trim())
    .filter((n) => n !== "");
  return nodes.length > 0 ? nodes : undefined;
};

// replacementNodes asks for the nodes to make the VMs on, where one has left the Proxmox VE cluster.
const replacementNodes = (value: string, set: (v: string) => void): JSX.Element => (
  <Field label="Replacement nodes" hint="Such as pve1, pve2, pve3.">
    {(id) => <input id={id} value={value} onChange={(e) => set(e.target.value)} />}
  </Field>
);

/** BackupWarning is the standing warning that the management cluster's etcd is not backed up. */
export function BackupWarning({
  backups: b,
  setUp,
  onChanged,
}: {
  backups: ManagementBackups;
  /** The way to set backups up, the box's main button. */
  setUp?: ReactNode;
  onChanged: () => void;
}): JSX.Element | null {
  const [error, setError] = useState<string>();
  if (b.warning === undefined) {
    return null;
  }
  const { dismissal } = b.warning;
  if (dismissal !== undefined) {
    return (
      <p className="muted">
        Backup warning dismissed by {dismissal.by} on {day(dismissal.at)}, back on {day(dismissal.until)}.
      </p>
    );
  }
  return (
    <div className="warning backup-warning">
      <p>Not backed up. If the management cluster is lost, so is access to every cluster.</p>
      <div className="actions">
        {setUp}
        <button
          type="button"
          onClick={() => {
            void (async () => {
              try {
                await api.dismissBackupWarning();
                onChanged();
              } catch (err) {
                setError(errorMessage(err));
              }
            })();
          }}
        >
          Snooze 30 days
        </button>
      </div>
      <ErrorBox message={error} />
    </div>
  );
}

/** FleetBackupWarning shows the warning above the cluster list, to those who may set backups up. */
export function FleetBackupWarning(): JSX.Element | null {
  const { data: b, reload } = usePoll(api.managementBackups, pollIdle);
  if (b?.exportDue === true && (b.specKey === true || b.volume !== undefined)) {
    return (
      <div className="pad">
        <p className="warning">Export due. Stored Secrets open only with this appliance&apos;s key.</p>
        <Link to={adminPath("backups")}>Export the appliance</Link>
      </div>
    );
  }
  if (b?.warning === undefined || b.warning.dismissal !== undefined) {
    return null;
  }
  return (
    <div className="pad">
      <BackupWarning
        backups={b}
        setUp={
          <Link className="button primary" to={adminPath("backups")}>
            Set up backups
          </Link>
        }
        onChanged={() => {
          void reload();
        }}
      />
    </div>
  );
}

/** ExportBox saves the appliance's state, so that a new appliance can restore the management cluster. */
export function ExportBox({
  backups: b,
  onChanged,
}: {
  backups: ManagementBackups;
  onChanged: () => void;
}): JSX.Element {
  const [open, setOpen] = useState(false);
  const [replacing, setReplacing] = useState(false);
  const [error, setError] = useState<string>();
  const [skipped, setSkipped] = useState(0);
  const replace = async (): Promise<void> => {
    setReplacing(true);
    setError(undefined);
    setSkipped(0);
    try {
      const rotated = await api.rotateSpecKey();
      setSkipped(rotated.unreadableSpecs?.length ?? 0);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setReplacing(false);
      onChanged();
    }
  };
  return (
    <div className="box">
      <h3>Appliance export</h3>
      {b.exportDue === true && (
        <p className="warning">
          No export since the settings or the recovery key changed. A new appliance cannot take over without one.
        </p>
      )}
      <p className="muted">The export opens every stored Secret. Keep it like a password vault.</p>
      <p className="muted">{b.exportedAt === undefined ? "Never exported." : `Last exported ${day(b.exportedAt)}.`}</p>
      <div className="actions">
        <button type="button" onClick={() => setOpen(true)}>
          Export…
        </button>
        {b.specKey === true && (
          <button
            type="button"
            disabled={replacing}
            onClick={() => {
              void replace();
            }}
          >
            {replacing ? "Replacing…" : "Replace key"}
          </button>
        )}
      </div>
      {b.specKeyPending === true && <p className="warning">Re-seal unfinished. Replace the key again.</p>}
      {skipped > 0 && (
        <p className="warning">
          Did not re-seal {skipped} stored {skipped === 1 ? "spec" : "specs"}.{" "}
          {skipped === 1 ? "It cannot" : "They cannot"} be opened.
        </p>
      )}
      <ErrorBox message={error} />
      {open && <ExportDialog onClose={() => setOpen(false)} />}
    </div>
  );
}

function ExportDialog({ onClose }: { onClose: () => void }): JSX.Element {
  const [state, setState] = useState("");
  const [exportPassphrase, setExportPassphrase] = useState(generatedPassphrase);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [saved, setSaved] = useState(false);
  const ask = useStatePassphrase();
  const invalid = (ask && passphraseShort(state)) || passphraseShort(exportPassphrase);
  const submit = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      saveFile(await api.exportManagement(state, exportPassphrase), "kubehenge-export.age");
      setSaved(true);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  if (saved) {
    return (
      <Dialog
        title="Export state"
        onClose={onClose}
        onSubmit={onClose}
        actions={
          <button type="submit" className="primary">
            Close
          </button>
        }
      >
        <p>Exported. It opens only with this passphrase.</p>
        <p>
          <code>{exportPassphrase}</code> <Copy text={exportPassphrase} label="Copy" />
        </p>
        <p>Keep the file and the passphrase apart.</p>
      </Dialog>
    );
  }
  return (
    <Dialog
      title="Export state"
      onClose={onClose}
      onSubmit={() => {
        void submit();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={busy || invalid}>
            Export
          </button>
        </>
      }
    >
      {ask && <Field label="State passphrase">{password(state, setState)}</Field>}
      <Field label="Export passphrase" hint="The export opens only with it, so keep it.">
        {(id, aria) => (
          <div className="beside">
            <input
              id={id}
              aria-describedby={aria["aria-describedby"]}
              autoComplete="off"
              spellCheck={false}
              value={exportPassphrase}
              onChange={(e) => setExportPassphrase(e.target.value)}
            />
            <Copy key={exportPassphrase} text={exportPassphrase} label="Copy" />
          </div>
        )}
      </Field>
      <ErrorBox message={error} />
    </Dialog>
  );
}

/** ImportBox is the appliance's setup offering to restore from an export, as a button for the panel's head. */
export function ImportBox({ onImported }: { onImported: () => void }): JSX.Element {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        Restore export…
      </button>
      {open && (
        <ImportDialog
          onClose={() => setOpen(false)}
          onImported={() => {
            setOpen(false);
            onImported();
          }}
        />
      )}
    </>
  );
}

const toBase64 = (bytes: Uint8Array): string => {
  let text = "";
  for (const byte of bytes) {
    text += String.fromCodePoint(byte);
  }
  return btoa(text);
};

function ImportDialog({ onClose, onImported }: { onClose: () => void; onImported: () => void }): JSX.Element {
  const [file, setFile] = useState<File>();
  const picker = useRef<HTMLInputElement>(null);
  const [exportPassphrase, setExportPassphrase] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [warning, setWarning] = useState<string>();
  const warned = warning !== undefined;
  const submit = async (): Promise<void> => {
    if (file === undefined) {
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      const bundle = toBase64(new Uint8Array(await file.arrayBuffer()));
      const imported = await api.importManagement(bundle, exportPassphrase);
      if (imported.specWarning === undefined) {
        onImported();
      } else {
        setWarning(imported.specWarning);
      }
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Dialog
      title="Restore from export"
      onClose={warning === undefined ? onClose : onImported}
      onSubmit={() => {
        if (warning === undefined) {
          void submit();
        } else {
          onImported();
        }
      }}
      actions={
        warned ? (
          <button type="submit" className="primary">
            Done
          </button>
        ) : (
          <>
            <button type="button" onClick={onClose}>
              Cancel
            </button>
            <button
              type="submit"
              className="primary"
              disabled={busy || file === undefined || passphraseShort(exportPassphrase)}
            >
              Restore
            </button>
          </>
        )
      }
    >
      {warned ? (
        <output>{warning}</output>
      ) : (
        <>
          <Field label="File">
            {(id) => (
              <div>
                <input
                  id={id}
                  ref={picker}
                  className="visually-hidden"
                  // The button opens the picker, so the input is no stop of its own.
                  tabIndex={-1}
                  type="file"
                  accept=".age"
                  onChange={(e) => setFile(e.target.files?.[0])}
                />
                <button type="button" onClick={() => picker.current?.click()}>
                  {file === undefined ? "Choose file" : "Change file"}
                </button>{" "}
                {file !== undefined && <span className="file-name">{file.name}</span>}
              </div>
            )}
          </Field>
          <Field label="Passphrase">{password(exportPassphrase, setExportPassphrase)}</Field>
          <ErrorBox message={error} />
        </>
      )}
    </Dialog>
  );
}

/** RecoverDialog makes the management cluster again from the newest of its own backups. */
export function RecoverDialog({ onClose }: { onClose: () => void }): JSX.Element {
  const ask = useStatePassphrase();
  const [passphrase, setPassphrase] = useState("");
  const [nodes, setNodes] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [started, setStarted] = useState(false);
  const submit = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await api.recoverManagement(passphrase, nodeList(nodes));
      setStarted(true);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  if (started) {
    return (
      <Dialog
        title="Recovering"
        onClose={onClose}
        actions={
          <button type="button" className="primary" onClick={onClose}>
            Done
          </button>
        }
      >
        <p>
          Started. <Link to="/runs/management-cluster">Follow the run</Link>.
        </p>
      </Dialog>
    );
  }
  return (
    <Dialog
      title="Recover management cluster"
      onClose={onClose}
      onSubmit={() => {
        void submit();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="danger" disabled={busy || (ask && passphraseShort(passphrase))}>
            Recover
          </button>
        </>
      }
    >
      <p className="warning">
        Applies the management cluster and restores etcd from the newest snapshot. {changesSinceLost}
      </p>
      {ask && <Field label="State passphrase">{password(passphrase, setPassphrase)}</Field>}
      {replacementNodes(nodes, setNodes)}
      <ErrorBox message={error} />
    </Dialog>
  );
}

/** RecreateDialog makes the management cluster's VMs again and restores a snapshot into them. */
export function RecreateDialog({ snapshot: s, onClose }: { snapshot: EtcdSnapshot; onClose: () => void }): JSX.Element {
  const ask = useStatePassphrase();
  const [passphrase, setPassphrase] = useState("");
  const [nodes, setNodes] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const [started, setStarted] = useState(false);
  const submit = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await api.recreateManagement(s.name, passphrase, nodeList(nodes));
      setStarted(true);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  if (started) {
    return (
      <Dialog
        title="Recreating"
        onClose={onClose}
        actions={
          <button type="button" className="primary" onClick={onClose}>
            Done
          </button>
        }
      >
        <p>
          Started. <Link to="/runs/management-cluster">Follow the run</Link>.
        </p>
      </Dialog>
    );
  }
  return (
    <Dialog
      title="Recreate management cluster"
      onClose={onClose}
      onSubmit={() => {
        void submit();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="danger" disabled={busy || (ask && passphraseShort(passphrase))}>
            Recreate
          </button>
        </>
      }
    >
      <p className="warning">
        Makes the VMs again and restores etcd to {dateTime(s.time)}. Clusters changed since go back to then.
      </p>
      {ask && <Field label="State passphrase">{password(passphrase, setPassphrase)}</Field>}
      {replacementNodes(nodes, setNodes)}
      <ErrorBox message={error} />
    </Dialog>
  );
}

// TakeOver lets an administrator apply this appliance's state after a newer one changed the
// management cluster, as after a snapshot rollback, an older backup or a second appliance.
export function TakeOver({ stale, onDone }: { stale: StaleState; onDone: () => void }): JSX.Element {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" className="danger" onClick={() => setOpen(true)}>
        Take over…
      </button>
      {open && (
        <TakeOverDialog
          stale={stale}
          onClose={() => setOpen(false)}
          onDone={() => {
            setOpen(false);
            onDone();
          }}
        />
      )}
    </>
  );
}

function TakeOverDialog({
  stale,
  onClose,
  onDone,
}: {
  stale: StaleState;
  onClose: () => void;
  onDone: () => void;
}): JSX.Element {
  const [typed, setTyped] = useState("");
  const [passphrase, setPassphrase] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const ask = useStatePassphrase();
  const ready = !busy && typed === "overwrite" && !(ask && passphraseShort(passphrase));

  const takeOver = async () => {
    if (!ready) {
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      await api.takeOverManagement(passphrase);
      onDone();
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };

  return (
    <Dialog
      title="Take over management"
      onClose={onClose}
      onSubmit={() => {
        void takeOver();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="danger" disabled={!ready}>
            Take over
          </button>
        </>
      }
    >
      <p>
        The cluster is at apply {stale.cluster} and this state at apply {stale.local}. The next apply undoes the newer
        changes.
      </p>
      {(stale.localRelease ?? "") !== "" && (stale.clusterRelease ?? "") !== "" && (
        <p>
          This appliance runs Kubehenge {stale.localRelease}. The cluster was last applied by {stale.clusterRelease}.
        </p>
      )}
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
      <Field label="Type overwrite to confirm">
        {(id) => <input id={id} autoComplete="off" value={typed} onChange={(e) => setTyped(e.target.value)} />}
      </Field>
      <ErrorBox message={error} />
    </Dialog>
  );
}
