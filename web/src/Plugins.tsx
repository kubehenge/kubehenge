import { useState, type JSX } from "react";

import { api } from "./api";
import { GateButton } from "./blocked";
import { clusterPath } from "./cluster-paths";
import { useClusterLabel } from "./fleet";
import { OutsidePlugins } from "./PluginsOutside";
import { Link } from "./router";
import type { Plugin, PluginAction, PluginList, PluginUpdates } from "./types";
import {
  age,
  ErrorBox,
  errorMessage,
  filled,
  pollIdle,
  pollRunning,
  ReadError,
  sentence,
  Skeleton,
  Status,
  usePoll,
} from "./ui";

const states = { ok: "ok", running: "progress", warn: "warning", error: "error" } as const;

const updateChoices: [PluginUpdates, string][] = [
  ["ask", "Patches, ask when rights or key change"],
  ["all", "All patches"],
  ["never", "Never by itself"],
];

const actionWord = (p: Plugin, action: PluginAction): string =>
  ({
    update: "Update",
    retry: "Retry",
    rollback: "Roll back",
    hold: `Stay on ${p.version ?? ""}`,
    unhold: "Take new versions",
  })[action];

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
  const to = { update: p.available, rollback: p.rollBack, hold: undefined, retry: undefined, unhold: undefined }[
    action
  ];
  return filled(to) ? `To ${to}` : undefined;
};

const indexLine = (index: PluginList["index"]): string => {
  if (index === undefined) {
    return "Index not read yet";
  }
  if (!index.failed) {
    return filled(index.read) ? `Index checked ${age(index.read)} ago` : "Index not read yet";
  }
  return filled(index.read)
    ? `The last index check failed. Last read ${age(index.read)} ago.`
    : "The last index check failed. Never read so far.";
};

function ClusterName({ id }: { id: string }): JSX.Element | string {
  const label = useClusterLabel();
  const [namespace = "", name] = id.split("/");
  return name === undefined ? id : <Link to={clusterPath(namespace, name)}>{label({ namespace, name })}</Link>;
}

export function Plugins(): JSX.Element {
  const read = usePoll(api.plugins, pollOf);
  const { data, reload } = read;
  return (
    <>
      <ReadError read={read} />
      {data === undefined && read.error === undefined && <Skeleton />}
      {data?.plugins.length === 0 && <p>No plugins yet</p>}
      {data !== undefined && data.plugins.length > 0 && <PluginRows list={data} reload={reload} />}
      {data !== undefined && <OutsidePlugins list={data} reload={reload} />}
    </>
  );
}

function PluginRows({ list, reload }: { list: PluginList; reload: () => Promise<void> }): JSX.Element {
  const { index, blocked } = list;
  return (
    <div className="box">
      <p className="plugin-index">
        {index?.failed === true ? <Status state="warning" text={indexLine(index)} /> : indexLine(index)}
        {filled(index?.error) && " "}
        {filled(index?.error) && (
          <details className="detail plugin-error">
            <summary>Details</summary>
            <p className="plugin-text">{index.error}</p>
          </details>
        )}
      </p>
      <p className="muted plugin-text">Versions update here. Fixes to Kubehenge's own part come with Kubehenge</p>
      {filled(blocked) && <p className="action-reason">{blocked}</p>}
      <ul className="plugin-list">
        {list.plugins.map((p) => (
          <PluginRow key={p.name} plugin={p} blocked={blocked} reload={reload} />
        ))}
      </ul>
    </div>
  );
}

function PluginRow({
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
  const [open, setOpen] = useState(false);
  const label = useClusterLabel();
  const [said, setSaid] = useState("");
  const [namespace = "", name] = p.on?.split("/") ?? [];
  const state = filled(p.on) && name !== undefined ? p.state.replace(p.on, label({ namespace, name })) : p.state;

  async function run(step: () => Promise<{ message?: string }>): Promise<void> {
    setBusy(true);
    setProblem("");
    setSaid("");
    try {
      const { message = "" } = await step();
      setSaid(sentence(message));
      await reload();
    } catch (err) {
      setProblem(errorMessage(err));
    } finally {
      setBusy(false);
    }
  }
  const change = async (action: PluginAction): Promise<void> => run(async () => api.changePlugin(p.name, action));
  const remove = async (): Promise<void> => run(async () => api.removePlugin(p.name));

  const setUpdates = async (updates: PluginUpdates): Promise<void> =>
    run(async () => api.setPluginUpdates(p.name, updates));

  return (
    <li className="plugin-row">
      <h3 className="plugin-name">{p.title}</h3>
      <span className="plugin-version">
        {versionsOf(p)}
        {filled(p.source) && <span className="muted plugin-source">{p.source}</span>}
      </span>
      <Status state={states[p.tone]} text={state} />
      <div className="actions plugin-actions">
        {p.actions.map((action) => (
          <GateButton
            key={action}
            className={action === "update" || action === "retry" ? "primary" : ""}
            disabled={busy}
            reason={blocked}
            title={toVersion(p, action)}
            ariaLabel={`${actionWord(p, action)}: ${p.title}`}
            onClick={() => {
              void change(action);
            }}
          >
            {actionWord(p, action)}
          </GateButton>
        ))}
        <button
          type="button"
          aria-expanded={open}
          aria-label={`Details: ${p.title}`}
          onClick={() => {
            setOpen(!open);
          }}
        >
          Details
        </button>
        {p.outside === true && (
          <GateButton
            disabled={busy}
            reason={blocked}
            ariaLabel={`Remove: ${p.title}`}
            onClick={() => {
              void remove();
            }}
          >
            Remove
          </GateButton>
        )}
      </div>
      <div className="plugin-more">
        {p.tone === "error" &&
          p.stopped?.map((h) => (
            <div className="plugin-stop" key={`${h.version} ${h.cluster}`}>
              <strong>
                {h.version} on <ClusterName id={h.cluster} />, release {h.release}
              </strong>
              {filled(h.reason) && <p className="plugin-text">{h.reason}</p>}
            </div>
          ))}
        {filled(p.note) && <p className="plugin-text">{p.note}</p>}
        {said !== "" && <output className="muted plugin-text">{said}</output>}
        <ErrorBox message={problem} />
        {open && <PluginDetails plugin={p} />}
        {open && p.updates !== undefined && (
          <label className="plugin-updates">
            Updates
            <select
              value={p.updates}
              disabled={busy || filled(blocked)}
              title={blocked}
              onChange={(e) => {
                const chosen = updateChoices.find(([value]) => value === e.target.value);
                if (chosen !== undefined) {
                  void setUpdates(chosen[0]);
                }
              }}
            >
              {updateChoices.map(([value, text]) => (
                <option key={value} value={value}>
                  {text}
                </option>
              ))}
            </select>
          </label>
        )}
      </div>
    </li>
  );
}

function PluginDetails({ plugin: p }: { plugin: Plugin }): JSX.Element {
  const shown = versionsOf(p);
  const facts = [
    ["New clusters get", p.version],
    ["Version before", p.previous],
    ["Note", p.message],
    ["Index", p.look],
  ] as const;
  return (
    <>
      {filled(p.description) && <p className="muted plugin-text">{p.description}</p>}
      {p.tone === "running" && p.clusters.length > 0 && (
        <p className="plugin-text">
          Clusters update in their maintenance windows. Changing one yourself updates it at once.
        </p>
      )}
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
                <td>
                  <ClusterName id={c.cluster} />
                </td>
                <td data-label="Version">{c.version ?? "Not installed yet"}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <dl className="summary plugin-summary">
        {facts
          .filter(([, value]) => filled(value) && value !== shown)
          .map(([term, value]) => (
            <div className="plugin-fact" key={term}>
              <dt>{term}</dt>
              <dd>{value}</dd>
            </div>
          ))}
      </dl>
    </>
  );
}
