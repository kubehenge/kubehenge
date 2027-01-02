import { useState, type JSX } from "react";

import { gibText } from "./create-form";
import { sentence } from "./pem";
import {
  applyServices,
  connectServices,
  serviceNames,
  serviceOrder,
  servicesPlan,
  type PlanRow,
  type PlanTick,
  type ServiceName,
} from "./services-plan-api";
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

const tickOf = (r: PlanRow, service: ServiceName): PlanTick | undefined => r.ticks?.find((t) => t.service === service);

const locked = (t: PlanTick, ticked: boolean): boolean =>
  t.on ? t.unset === undefined : t.why !== undefined && !ticked;

function TickCell({
  row,
  tick,
  ticked,
  busy,
  onTick,
}: {
  row: PlanRow;
  tick: PlanTick;
  ticked: boolean;
  busy: boolean;
  onTick: (on: boolean) => void;
}): JSX.Element {
  const needs = !tick.on && (tick.memoryMiB ?? 0) > 0 ? `+${gibText(tick.memoryMiB ?? 0)}` : undefined;
  const note = tick.why ?? needs;
  return (
    <>
      <input
        type="checkbox"
        aria-label={`${serviceNames[tick.service]} for ${row.name}`}
        checked={ticked}
        disabled={busy || locked(tick, ticked)}
        onChange={(e) => onTick(e.target.checked)}
      />
      {note !== undefined && <div className="muted">{note}</div>}
    </>
  );
}

export function ServicesPlan(): JSX.Element {
  const plan = usePoll(servicesPlan, pollIdle);
  const [ticks, setTicks] = useState<Record<string, boolean>>({});
  const [busy, setBusy] = useState(false);
  const [results, setResults] = useState<Record<string, string>>({});
  const rows = plan.data ?? [];
  const ticked = (r: PlanRow, t: PlanTick): boolean => ticks[`${idOf(r)} ${t.service}`] ?? t.start;
  const changesOf = (r: PlanRow): { tick: PlanTick; on: boolean }[] =>
    (r.ticks ?? []).map((tick) => ({ tick, on: ticked(r, tick) })).filter((c) => c.on !== c.tick.on);
  const changed = rows.filter((r) => changesOf(r).length > 0);
  const columns = serviceOrder.filter((service) => rows.some((r) => tickOf(r, service) !== undefined));

  const run = async (work: PlanRow[], one: (r: PlanRow) => Promise<unknown>): Promise<void> => {
    setBusy(true);
    const answers = await Promise.all(
      work.map(async (r) => {
        try {
          await one(r);
          return { id: idOf(r), said: "Applied", applied: true };
        } catch (err) {
          return { id: idOf(r), said: errorMessage(err), applied: false };
        }
      }),
    );
    setResults(Object.fromEntries(answers.map((a) => [a.id, a.said])));
    await plan.reload();
    const applied = new Set(answers.filter((a) => a.applied).map((a) => a.id));
    setTicks((kept) =>
      Object.fromEntries(Object.entries(kept).filter(([key]) => !applied.has(key.split(" ")[0] ?? ""))),
    );
    setBusy(false);
  };

  const statusOf = (r: PlanRow): string => {
    const now = [stateNames[r.state ?? ""], sentence(r.message ?? ""), r.own].filter(Boolean).join(". ");
    const idle = r.ticks?.some((t) => t.on) === true ? "Services on" : "Not connected";
    return [results[idOf(r)], now || idle].filter(Boolean).join(". ");
  };

  return (
    <section className="box" aria-label="Connect clusters">
      <h3>Connect clusters</h3>
      <ErrorBox message={plan.error} />
      {plan.data !== undefined && rows.length === 0 && <p className="muted">No other clusters</p>}
      {rows.length > 0 && (
        <div className="scroll">
          <table className="grid connect">
            <thead>
              <tr>
                <th>Cluster</th>
                {columns.map((service) => (
                  <th key={service}>{serviceNames[service]}</th>
                ))}
                <th>Nodes</th>
                <th>Status</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((r) => (
                <tr key={idOf(r)}>
                  <td>{idOf(r)}</td>
                  {columns.map((service) => {
                    const tick = tickOf(r, service);
                    return (
                      <td key={service} className="tick">
                        {tick !== undefined && (
                          <TickCell
                            row={r}
                            tick={tick}
                            ticked={ticked(r, tick)}
                            busy={busy}
                            onTick={(on) => setTicks({ ...ticks, [`${idOf(r)} ${service}`]: on })}
                          />
                        )}
                      </td>
                    );
                  })}
                  <td className="nowrap">{r.live ? "Kept running" : "Replaced later"}</td>
                  <td>
                    <output>{statusOf(r)}</output>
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
        </div>
      )}
      <button
        type="button"
        className="primary"
        disabled={busy || changed.length === 0}
        onClick={() => {
          void run(changed, (r) => connectServices(r, changesOf(r)));
        }}
      >
        Apply
      </button>
    </section>
  );
}
