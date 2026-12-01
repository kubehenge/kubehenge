import { useState, type JSX } from "react";

import { api } from "./api";
import { GateButton } from "./blocked";
import type { ReleasePin } from "./types";
import { dateOnly, Dialog, ErrorBox, Field, errorMessage, filled, pollIdle, usePoll, ReadError } from "./ui";

// ReleasePins lists the RKE2 and k3s releases an administrator pinned beside the ones this Kubehenge
// carries. A release is pinned only after its digests are shown.
export function ReleasePins(): JSX.Element {
  const read = usePoll(api.releasePins, () => pollIdle);
  const { data, reload } = read;
  const [version, setVersion] = useState("");
  const [shown, setShown] = useState<ReleasePin>();
  const [problem, setProblem] = useState("");
  const [busy, setBusy] = useState(false);
  const [unpinning, setUnpinning] = useState<string>();

  async function run(step: () => Promise<void>): Promise<void> {
    setBusy(true);
    setProblem("");
    try {
      await step();
    } catch (err) {
      setProblem(errorMessage(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="box">
      <h3>Release pins</h3>
      <ReadError read={read} />
      {data && data.pins.length === 0 && <p>No releases pinned</p>}
      {data && data.pins.length > 0 && (
        <table className="grid stack">
          <thead>
            <tr>
              <th>Release</th>
              <th>Pinned by</th>
              <th>
                <span className="visually-hidden">Actions</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {data.pins.map((p) => (
              <tr key={p.version}>
                <td>
                  {p.version}
                  {filled(p.inUse) && <div className="muted">In use by {p.inUse}</div>}
                </td>
                <td data-label="Pinned by">
                  {p.by ?? "Unknown"}
                  {filled(p.at) && <div className="muted">{dateOnly(p.at)}</div>}
                </td>
                <td className="row-action">
                  <button
                    type="button"
                    disabled={filled(p.inUse) || busy}
                    aria-label={`Unpin ${p.version}`}
                    title={filled(p.inUse) ? `In use by ${p.inUse}` : undefined}
                    onClick={() => setUnpinning(p.version)}
                  >
                    Unpin…
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {data?.checks === true && (
        <form
          onSubmit={(e) => {
            e.preventDefault();
            void run(async () => {
              setShown(await api.checkReleasePin(version.trim()));
            });
          }}
        >
          <Field
            label="Release"
            hint="Such as v1.36.6+rke2r1"
            info="Lets clusters run an RKE2 or k3s release this Kubehenge does not carry."
          >
            {(id) => (
              <input
                id={id}
                value={version}
                onChange={(e) => {
                  setVersion(e.target.value);
                  setShown(undefined);
                }}
              />
            )}
          </Field>
          <div className="actions">
            <GateButton
              type="submit"
              disabled={busy}
              reason={filled(version.trim()) ? undefined : "Enter a release first"}
            >
              Check release
            </GateButton>
            {!filled(version.trim()) && <span className="action-reason">Enter a release first</span>}
          </div>
        </form>
      )}
      {shown && (
        <>
          <dl className="summary" aria-label="Digests">
            <dt>Checksum file</dt>
            <dd>
              <code>{shown.file}</code>
            </dd>
            <dt>Install script</dt>
            <dd>
              <code>{shown.script}</code>
            </dd>
          </dl>
          <div className="actions">
            <button
              type="button"
              className="primary"
              disabled={busy}
              onClick={() => {
                void run(async () => {
                  await api.addReleasePin(shown);
                  setShown(undefined);
                  setVersion("");
                  await reload();
                });
              }}
            >
              Pin {shown.version}
            </button>
          </div>
        </>
      )}
      {filled(problem) && <ErrorBox message={problem} />}
      {unpinning !== undefined && (
        <Dialog
          title={`Unpin ${unpinning}`}
          onClose={() => setUnpinning(undefined)}
          onSubmit={() => {
            const pinned = unpinning;
            setUnpinning(undefined);
            void run(async () => {
              await api.removeReleasePin(pinned);
              await reload();
            });
          }}
          actions={
            <>
              <button type="button" onClick={() => setUnpinning(undefined)}>
                Cancel
              </button>
              <button type="submit" className="danger" disabled={busy}>
                Unpin
              </button>
            </>
          }
        >
          <p>Clusters can no longer use this release until it is pinned again.</p>
        </Dialog>
      )}
    </div>
  );
}
