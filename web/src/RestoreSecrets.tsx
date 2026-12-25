import { useRef, useState, type JSX } from "react";

import { api } from "./api";
import type { ClusterRef, Condition } from "./types";
import { Detail, Dialog, ErrorBox, Field, errorMessage } from "./ui";

const goneConditions = new Set(["BackupKeysGone", "EncryptionKeyGone", "IngressCAGone"]);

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
      {gone.some((c) => c.reason === "SecretGone") && (
        <button type="button" data-write="" onClick={() => setOpen(true)}>
          Restore Secrets…
        </button>
      )}
      {open && <RestoreDialog cluster={cluster} onClose={() => setOpen(false)} />}
    </>
  );
}

function RestoreDialog({ cluster, onClose }: { cluster: ClusterRef; onClose: () => void }): JSX.Element {
  const picker = useRef<HTMLInputElement>(null);
  const [file, setFile] = useState<File>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [restored, setRestored] = useState<string[]>();
  const submit = async (spec: File): Promise<void> => {
    setBusy(true);
    setError("");
    try {
      const answer = await api.restoreSecrets(cluster.namespace, cluster.name, await spec.text());
      setRestored(answer.restored);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Dialog
      title="Restore Secrets"
      onClose={onClose}
      onSubmit={() => {
        if (restored !== undefined) {
          onClose();
        } else if (file !== undefined) {
          void submit(file);
        }
      }}
      actions={
        restored === undefined ? (
          <>
            <button type="button" onClick={onClose}>
              Cancel
            </button>
            <button type="submit" className="primary" data-write="" disabled={busy || file === undefined}>
              Restore
            </button>
          </>
        ) : (
          <button type="submit" className="primary">
            Done
          </button>
        )
      }
    >
      {restored === undefined ? (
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
                  onChange={(e) => setFile(e.target.files?.[0])}
                />
                <button type="button" onClick={() => picker.current?.click()}>
                  {file === undefined ? "Choose file" : "Change file"}
                </button>{" "}
                {file !== undefined && <span className="file-name">{file.name}</span>}
              </div>
            )}
          </Field>
          <ErrorBox message={error} />
        </>
      ) : (
        <output>{restored.length === 0 ? "No Secret was missing" : `Restored ${restored.join(", ")}`}</output>
      )}
    </Dialog>
  );
}
