import { useState, type JSX } from "react";

import { api } from "./api";
import { GateButton } from "./blocked";
import type { ReleasePin } from "./types";
import {
  dateOnly,
  Dialog,
  ErrorBox,
  Field,
  errorMessage,
  filled,
  OtherChoice,
  pollIdle,
  useOnce,
  usePoll,
  ReadError,
} from "./ui";

export function ReleasePins(): JSX.Element {
  const read = usePoll(api.releasePins, () => pollIdle);
  const { data, reload } = read;
  const offered = useOnce(async () => {
    const lists = await Promise.all([api.versions("rke2"), api.versions("k3s")]);
    return lists.flatMap((v) => v.versions);
  });
  const taken = new Set(data?.pins.map((p) => p.version));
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
                  {p.differs === true && <div className="muted">Differs from the built-in pin</div>}
                </td>
                <td data-label="Pinned by">
                  {p.by ?? "Unknown"}
                  {filled(p.at) && <div className="muted">{dateOnly(p.at)}</div>}
                </td>
                <td className="row-action">
                  <GateButton
                    disabled={busy}
                    reason={filled(p.inUse) ? `In use by ${p.inUse}` : undefined}
                    ariaLabel={`Unpin ${p.version}`}
                    onClick={() => setUnpinning(p.version)}
                  >
                    Unpin
                  </GateButton>
                  {filled(p.inUse) && <div className="muted">In use by {p.inUse}</div>}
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
              const checked = await api.checkReleasePin(version.trim());
              await api.addReleasePin(checked);
              setShown(checked);
              setVersion("");
              await reload();
            });
          }}
        >
          <Field
            label="Pin release"
            hint="Such as v1.36.6+rke2r1"
            info="Pins an RKE2 or k3s release before its first use. Its digests are checked first."
          >
            {(id) => (
              <OtherChoice
                id={id}
                label="Pin release"
                value={version}
                options={(offered.data ?? []).filter((v) => !taken.has(v))}
                onChange={(v) => {
                  setVersion(v);
                  setShown(undefined);
                }}
              />
            )}
          </Field>
          <div className="actions">
            <GateButton
              type="submit"
              className="primary"
              disabled={busy}
              reason={filled(version.trim()) ? undefined : "Enter a release first"}
            >
              Pin
            </GateButton>
            {!filled(version.trim()) && <span className="action-reason">Enter a release first</span>}
          </div>
        </form>
      )}
      {shown && (
        <dl className="summary" aria-label="Digests">
          <dt>Pinned</dt>
          <dd>{shown.version}</dd>
          <dt>Checksum file</dt>
          <dd>
            <code>{shown.file}</code>
          </dd>
          <dt>Install script</dt>
          <dd>
            <code>{shown.script}</code>
          </dd>
        </dl>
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
          <p>The next cluster to use this release takes its checksums anew.</p>
        </Dialog>
      )}
    </div>
  );
}
