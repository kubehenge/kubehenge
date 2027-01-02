import { useState, type JSX } from "react";

import { applyServices, connectRegistry, servicesPlan, type PlanRow } from "./services-plan-api";
import { pollIdle, ErrorBox, errorMessage, usePoll } from "./ui";

const stateNames: Record<string, string> = {
  Connected: "Connected",
  WaitingForNodes: "Waits for new nodes",
  SwitchedOff: "Off with new nodes",
  Unreachable: "Unreachable",
  NoRegistry: "No registry",
  NodesNotReached: "Nodes not reached",
  Building: "Being built",
};

const waiting = new Set(["WaitingForNodes", "SwitchedOff"]);

const idOf = (r: PlanRow): string => `${r.namespace}/${r.name}`;

const offered = (r: PlanRow): boolean => r.shared?.registry ?? r.why === undefined;

export function ServicesPlan(): JSX.Element {
  const plan = usePoll(servicesPlan, pollIdle);
  const [ticks, setTicks] = useState<Record<string, boolean>>({});
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const rows = plan.data ?? [];
  const ticked = (r: PlanRow): boolean => ticks[idOf(r)] ?? offered(r);
  const changed = rows.filter((r) => ticked(r) !== (r.shared?.registry ?? false));

  const run = async (work: PlanRow[], one: (r: PlanRow) => Promise<unknown>): Promise<void> => {
    setBusy(true);
    setError(undefined);
    const results = await Promise.allSettled(work.map((r) => one(r)));
    const failed = results.flatMap((result, i) => {
      const row = work[i];
      return result.status === "rejected" && row !== undefined ? [`${row.name}: ${errorMessage(result.reason)}`] : [];
    });
    setError(failed.length > 0 ? failed.join(". ") : undefined);
    await plan.reload();
    setBusy(false);
  };

  return (
    <section className="box" aria-label="Connect clusters">
      <h3>Connect clusters</h3>
      <ErrorBox message={error ?? plan.error} />
      {plan.data !== undefined && rows.length === 0 && <p className="muted">No other clusters</p>}
      {rows.length > 0 && (
        <table className="grid">
          <thead>
            <tr>
              <th>Cluster</th>
              <th>Registry</th>
              <th>Nodes</th>
              <th>Status</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((r) => (
              <tr key={idOf(r)}>
                <td>{idOf(r)}</td>
                <td>
                  <input
                    type="checkbox"
                    aria-label={`Registry for ${r.name}`}
                    checked={ticked(r)}
                    disabled={busy || (r.why !== undefined && !ticked(r))}
                    onChange={(e) => setTicks({ ...ticks, [idOf(r)]: e.target.checked })}
                  />
                </td>
                <td>{r.live ? "Kept running" : "Replaced later"}</td>
                <td>
                  {[stateNames[r.state ?? ""], r.why ?? r.message, r.own].filter(Boolean).join(". ")}
                  {waiting.has(r.state ?? "") && (
                    <button
                      type="button"
                      disabled={busy}
                      onClick={() => {
                        void run([r], applyServices);
                      }}
                    >
                      Apply now
                    </button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <button
        type="button"
        className="primary"
        disabled={busy || changed.length === 0}
        onClick={() => {
          void run(changed, (r) => connectRegistry(r, ticked(r)));
        }}
      >
        Apply
      </button>
    </section>
  );
}
