import { useRef, useState, type JSX } from "react";

import { ApiError, api } from "./api";
import type { ClusterRef, Condition } from "./types";
import { Detail, Dialog, ErrorBox, Field, errorMessage } from "./ui";

const goneConditions = new Set(["BackupKeysGone", "EncryptionKeyGone", "IngressCAGone"]);

const httpEarlierCluster = 412;

function restoredNote({ restored, skipped }: { restored: string[]; skipped: string[] }): string {
  if (restored.length > 0) {
    return `Restored ${restored.join(", ")}`;
  }
  return skipped.length === 0 ? "No Secret was missing" : "No Secret restored";
}

/** RestoreSecrets shows which Secrets a cluster lost, and puts back from its spec those that are gone. */
export function RestoreSecrets({
  cluster,
  conditions,
}: {
  cluster: ClusterRef;
  conditions: Condition[];
}): JSX.Element | null {
  const [open, setOpen] = useState(false);
  const gone = conditions.filter((c) => goneConditions.has(c.type) && c.status === "True");
  if (gone.length === 0 && !open) {
    return null;
  }
  return (
    <>
      {gone.map((c) => (
        <Detail key={c.type}>{c.message}</Detail>
      ))}
      {gone.length > 0 && (
        <button type="button" data-write="" onClick={() => setOpen(true)}>
          Restore Secrets…
        </button>
      )}
      {open && <RestoreDialog cluster={cluster} onClose={() => setOpen(false)} />}
    </>
  );
}

export function RestoreDialog({ cluster, onClose }: { cluster: ClusterRef; onClose: () => void }): JSX.Element {
  const picker = useRef<HTMLInputElement>(null);
  const [file, setFile] = useState<File>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [answer, setAnswer] = useState<{ restored: string[]; skipped: string[] }>();
  const [earlier, setEarlier] = useState("");
  const keyPicker = useRef<HTMLInputElement>(null);
  const [identity, setIdentity] = useState("");
  const submit = async (spec: File): Promise<void> => {
    setBusy(true);
    setError("");
    try {
      setAnswer(
        await api.restoreSecrets(cluster.namespace, cluster.name, {
          spec: await spec.text(),
          earlier: earlier !== "",
          identity,
        }),
      );
    } catch (err) {
      if (err instanceof ApiError && err.status === httpEarlierCluster) {
        setEarlier(err.message);
      } else {
        setError(errorMessage(err));
      }
    } finally {
      setBusy(false);
    }
  };
  const takeKey = async (picked: File) => setIdentity(await picked.text());
  return (
    <Dialog
      title="Restore Secrets"
      onClose={onClose}
      onSubmit={() => {
        if (answer !== undefined) {
          onClose();
        } else if (file !== undefined) {
          void submit(file);
        }
      }}
      actions={
        answer === undefined ? (
          <>
            <button type="button" onClick={onClose}>
              Cancel
            </button>
            <button type="submit" className="primary" data-write="" disabled={busy || file === undefined}>
              {earlier === "" ? "Restore" : "Restore anyway"}
            </button>
          </>
        ) : (
          <button type="submit" className="primary">
            Done
          </button>
        )
      }
    >
      {answer === undefined ? (
        <>
          <Field label="Cluster spec">
            {(id) => (
              <div>
                <input
                  id={id}
                  ref={picker}
                  className="visually-hidden"
                  // The button opens the picker, so the input is no stop of its own.
                  tabIndex={-1}
                  type="file"
                  accept=".yaml,.yml"
                  onChange={(e) => {
                    setFile(e.target.files?.[0]);
                    setEarlier("");
                  }}
                />
                <button type="button" onClick={() => picker.current?.click()}>
                  {file === undefined ? "Choose file" : "Change file"}
                </button>{" "}
                {file !== undefined && <span className="file-name">{file.name}</span>}
              </div>
            )}
          </Field>
          <Field label="Offline key">
            {(id) => (
              <div>
                <textarea
                  id={id}
                  rows={3}
                  value={identity}
                  placeholder="Optional"
                  autoComplete="off"
                  spellCheck={false}
                  onChange={(e) => setIdentity(e.target.value)}
                />
                <input
                  ref={keyPicker}
                  className="visually-hidden"
                  aria-label="Offline key file"
                  tabIndex={-1}
                  type="file"
                  onChange={(e) => {
                    const picked = e.target.files?.[0];
                    if (picked !== undefined) {
                      void takeKey(picked);
                    }
                  }}
                />
                <button type="button" onClick={() => keyPicker.current?.click()}>
                  Choose key file
                </button>
              </div>
            )}
          </Field>
          {earlier !== "" && <output>{earlier}</output>}
          <ErrorBox message={error} />
        </>
      ) : (
        <>
          <output>{restoredNote(answer)}</output>
          {answer.skipped.map((name) => (
            <Detail key={name}>Not restored: {name}</Detail>
          ))}
        </>
      )}
    </Dialog>
  );
}
