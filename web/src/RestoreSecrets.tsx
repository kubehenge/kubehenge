import { useRef, useState, type JSX } from "react";

import { ApiError, api } from "./api";
import type { ClusterRef, Condition } from "./types";
import { Dialog, ErrorBox, Field, errorMessage, useOnce } from "./ui";

const goneConditions = new Map([
  ["BackupKeysGone", "keys to its backups"],
  ["EncryptionKeyGone", "etcd encryption key"],
  ["IngressCAGone", "the cluster's CA"],
]);

const httpEarlierCluster = 412;

/** lostSecrets are the Secrets a cluster's conditions say are gone or unreadable. */
export function lostSecrets(conditions: Condition[]): { name: string; what: string; unreadable: boolean }[] {
  return conditions
    .filter((c) => goneConditions.has(c.type) && c.status === "True")
    .map((c) => ({
      name: /^Secret (?<name>\S+) /u.exec(c.message ?? "")?.groups?.["name"] ?? c.type,
      what: goneConditions.get(c.type) ?? "",
      unreadable: c.reason === "SecretUnreadable",
    }));
}

export const lostText = (n: number): string => `${n} ${n === 1 ? "Secret" : "Secrets"} lost`;

function restoredNote({ restored, skipped }: { restored: string[]; skipped: string[] }): string {
  if (restored.length > 0) {
    return `Restored ${restored.join(", ")}`;
  }
  return skipped.length === 0 ? "No Secret was missing" : "No Secret restored";
}

// notRestored says why a Secret the server skipped was not restored, and what to do about it.
function notRestored(entry: string): string {
  const found = /^Secret (?:[^/ ]+\/)?(?<name>\S+) \((?<why>.*)\)$/su.exec(entry)?.groups;
  const name = found?.["name"];
  const why = found?.["why"];
  if (name === undefined || why === undefined) {
    return entry;
  }
  if (/another recovery key|no recovery key/u.test(why)) {
    return `${name} is sealed to a key this appliance does not hold. Add the offline key and restore again.`;
  }
  if (/damaged too|no values/u.test(why)) {
    return `The file holds no usable copy of ${name}. Choose another spec file.`;
  }
  return `${name}: ${why}`;
}

// otherCluster words the refusal of a file that is another cluster's spec.
function otherCluster(message: string, cluster: ClusterRef): string {
  const of = /^the file is the spec of cluster (?<ns>[^/ ]+)\/(?<name>[^, ]+), not of /u.exec(message)?.groups;
  if (of === undefined) {
    return message;
  }
  const same = of["name"] === cluster.name;
  const it = same ? `${of["ns"]}/${of["name"]}` : of["name"];
  const wanted = same ? `${cluster.namespace}/${cluster.name}` : cluster.name;
  return `This file is the spec of cluster ${it}. Choose the one for ${wanted}.`;
}

function madeOn(spec: string): string {
  const at = /kubehenge\.dev\/cluster-made: "?(?<at>[\dTZ:+.-]+)/u.exec(spec)?.groups?.["at"];
  if (at === undefined) {
    return "";
  }
  const day = new Date(at).toLocaleDateString("en-GB", { day: "numeric", month: "long", year: "numeric" });
  return `, made ${day}`;
}

// holds tells whether a spec has sealed values for each of the Secrets named.
function holds(spec: string, names: string[]): boolean {
  const docs = spec.split(/^---$/mu).filter((d) => /^kind: Secret$/mu.test(d));
  return (
    spec.startsWith("# Secrets: sealed") &&
    names.every((name) => docs.some((d) => d.split("\n").includes(`  name: ${name}`)))
  );
}

/** RestoreSecrets says which Secrets a cluster lost, and puts back from its spec those that are gone. */
export function RestoreSecrets({
  cluster,
  conditions,
}: {
  cluster: ClusterRef;
  conditions: Condition[];
}): JSX.Element | null {
  const [open, setOpen] = useState(false);
  const lost = lostSecrets(conditions);
  if (lost.length === 0 && !open) {
    return null;
  }
  return (
    <>
      {lost.length > 0 && (
        <div className="warning lost-secrets">
          <strong>{lostText(lost.length)}</strong>
          <ul>
            {lost.map((s) => (
              <li key={s.what}>
                <span className="id">{s.name}</span>: {s.what}
              </li>
            ))}
          </ul>
          <button type="button" data-write="" onClick={() => setOpen(true)}>
            Restore Secrets…
          </button>
        </div>
      )}
      {open && <RestoreDialog cluster={{ ...cluster, conditions }} onClose={() => setOpen(false)} />}
    </>
  );
}

export function RestoreDialog({
  cluster,
  onClose,
}: {
  cluster: ClusterRef & { conditions?: Condition[] | undefined };
  onClose: () => void;
}): JSX.Element {
  const picker = useRef<HTMLInputElement>(null);
  const [file, setFile] = useState<File>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [answer, setAnswer] = useState<{ restored: string[]; skipped: string[] }>();
  const [earlier, setEarlier] = useState("");
  const keyPicker = useRef<HTMLInputElement>(null);
  const [identity, setIdentity] = useState("");
  // The spec the appliance keeps of this cluster, offered when it can bring back all that is lost.
  // An unreadable Secret is still there, so that spec holds the damaged copy.
  const lost = lostSecrets(cluster.conditions ?? []);
  const kept = useOnce(async () => {
    if (lost.length === 0 || lost.some((s) => s.unreadable)) {
      return "";
    }
    const answered = await api.clusterSpec(cluster.namespace, cluster.name);
    return answered.text();
  });
  const names = lost.map((s) => s.name);
  const stored = kept.data !== undefined && holds(kept.data, names) ? kept.data : undefined;
  const ready = file !== undefined || stored !== undefined;
  const submit = async (): Promise<void> => {
    setBusy(true);
    setError("");
    let spec = "";
    try {
      spec = (await file?.text()) ?? stored ?? "";
      setAnswer(await api.restoreSecrets(cluster.namespace, cluster.name, { spec, earlier: earlier !== "", identity }));
    } catch (err) {
      if (err instanceof ApiError && err.status === httpEarlierCluster) {
        setEarlier(
          `This file is from an earlier cluster named ${cluster.name}${madeOn(spec)}. Restoring puts back: ${err.names.join(", ")}.`,
        );
      } else {
        setError(otherCluster(errorMessage(err), cluster));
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
        } else if (ready) {
          void submit();
        }
      }}
      actions={
        answer === undefined ? (
          <>
            <button type="button" onClick={onClose}>
              Cancel
            </button>
            <button type="submit" className="primary" data-write="" disabled={busy || !ready}>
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
          <Field label="Cluster spec" hint={`${cluster.name}.cluster.yaml, saved by Download spec`}>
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
                  {ready ? "Change file" : "Choose file"}
                </button>{" "}
                {ready && <span className="file-name">{file?.name ?? "Stored by this appliance"}</span>}
              </div>
            )}
          </Field>
          <Field label="Offline key" hint="Private key of one of the Extra age keys">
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
          {earlier !== "" && <output className="warning notice">{earlier}</output>}
          <ErrorBox message={error} />
        </>
      ) : (
        <>
          <output>{restoredNote(answer)}</output>
          {answer.skipped.length > 0 && (
            <div className="warning lost-secrets">
              <strong>Not restored</strong>
              <ul>
                {answer.skipped.map((entry) => (
                  <li key={entry}>{notRestored(entry)}</li>
                ))}
              </ul>
            </div>
          )}
        </>
      )}
    </Dialog>
  );
}
