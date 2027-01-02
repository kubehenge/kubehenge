import { useState, type JSX } from "react";

import { api } from "./api";
import { GateButton } from "./blocked";
import type { Plugin, PluginAction, PluginList } from "./types";
import { age, ErrorBox, errorMessage, filled, pollIdle, pollRunning, ReadError, Skeleton, Status, usePoll } from "./ui";

const states = { ok: "ok", running: "progress", warn: "warning", error: "error" } as const;

const actionWords: Record<PluginAction, string> = {
  update: "Update",
  retry: "Retry",
  rollback: "Roll back",
  hold: "Hold",
  unhold: "Stop holding",
};

const pollOf = (list: PluginList | undefined): number =>
  list?.plugins.some((p) => p.tone === "running") === true ? pollRunning : pollIdle;

const versionsOf = (p: Plugin): string => {
  const runs = [...new Set(p.clusters.map((c) => c.version ?? "Not installed yet"))];
  if (runs.length > 0) {
    return runs.join(", ");
  }
  const own = p.version ?? "None yet";
  return (p.unseen ?? 0) > 0 ? own : `${own}, no cluster uses it`;
};

const toVersion = (p: Plugin, action: PluginAction): string | undefined => {
  const to = { update: p.available, rollback: p.rollBack, hold: p.version, retry: undefined, unhold: undefined }[
    action
  ];
  return filled(to) ? `To ${to}` : undefined;
};

export function Plugins(): JSX.Element {
  const read = usePoll(api.plugins, pollOf);
  const { data, reload } = read;
  return (
    <>
      <ReadError read={read} />
      {data === undefined && read.error === undefined && <Skeleton />}
      {data?.plugins.length === 0 && <p>No plugins yet</p>}
      {data?.plugins.map((p) => (
        <PluginBox key={p.name} plugin={p} blocked={data.blocked} reload={reload} />
      ))}
    </>
  );
}

function PluginBox({
  plugin: p,
  blocked,
  reload,
}: {
  plugin: Plugin;
  blocked: string | undefined;
  reload: () => Promise<void>;
}): JSX.Element {
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState("");
  const moving = p.tone === "running" && p.clusters.length > 0;

  async function change(action: PluginAction): Promise<void> {
    setBusy(true);
    setProblem("");
    try {
      await api.changePlugin(p.name, action);
      await reload();
    } catch (err) {
      setProblem(errorMessage(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="box">
      <div className="plugin-head">
        <h3>{p.title}</h3>
        <Status state={states[p.tone]} text={p.state} />
      </div>
      {filled(p.description) && <p className="muted plugin-text">{p.description}</p>}
      <dl className="summary plugin-summary">
        <dt>Version</dt>
        <dd>{versionsOf(p)}</dd>
      </dl>
      {p.tone === "error" &&
        p.stopped?.map((h) => (
          <div className="plugin-stop" key={`${h.version} ${h.cluster}`}>
            <strong>
              {h.version} on {h.cluster}, release {h.release}
            </strong>
            {filled(h.reason) && <p className="plugin-text">{h.reason}</p>}
          </div>
        ))}
      {moving && (
        <p className="plugin-text">
          Clusters update in their maintenance windows. Changing one yourself updates it at once.
        </p>
      )}
      {p.actions.length > 0 && (
        <div className="actions plugin-actions">
          {p.actions.map((action) => (
            <GateButton
              key={action}
              className={action === "update" || action === "retry" ? "primary" : ""}
              disabled={busy}
              reason={blocked}
              title={toVersion(p, action)}
              ariaLabel={`${actionWords[action]} ${p.title}`}
              onClick={() => {
                void change(action);
              }}
            >
              {actionWords[action]}
            </GateButton>
          ))}
          {filled(blocked) && <span className="action-reason">{blocked}</span>}
        </div>
      )}
      <ErrorBox message={problem} />
      <PluginDetails plugin={p} />
      <p className="muted plugin-checked">
        {filled(p.checked) ? `Index checked ${age(p.checked)} ago` : "Index not checked yet"}
      </p>
    </div>
  );
}

function PluginDetails({ plugin: p }: { plugin: Plugin }): JSX.Element {
  const facts = [
    ["Proven version", p.version],
    ["Previous version", p.previous],
    ["Held at", p.heldAt],
    ["Available", p.available],
    ["Note", p.message],
    ["Index", p.look],
  ] as const;
  return (
    <details className="detail">
      <summary>Details</summary>
      {p.clusters.length > 0 && (
        <table className="grid stack">
          <thead>
            <tr>
              <th>Cluster</th>
              <th>Version</th>
            </tr>
          </thead>
          <tbody>
            {p.clusters.map((c) => (
              <tr key={c.cluster}>
                <td>{c.cluster}</td>
                <td data-label="Version">{c.version ?? "Not installed yet"}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <dl className="summary">
        {facts
          .filter(([, value]) => filled(value))
          .map(([term, value]) => (
            <div className="plugin-fact" key={term}>
              <dt>{term}</dt>
              <dd>{value}</dd>
            </div>
          ))}
      </dl>
    </details>
  );
}
