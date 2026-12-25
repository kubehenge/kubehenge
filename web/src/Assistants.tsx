import { useId, useState, type JSX, type ReactNode } from "react";

import { Access, choiceOf, useEndDate, useFreshProof, useFullControl } from "./AssistantAccess";
import { assistantClients, keyVariable, type AssistantClient, type Way } from "./assistant-clients";
import {
  assistantActions,
  createGrant,
  listAssistants,
  setPolicy,
  setSwitches,
  stopAll,
  stopGrant,
  type AssistantActions,
  type Assistants as Listing,
  type Grant,
  type Switches,
} from "./assistants-api";
import { Copy, Dialog, ErrorBox, Field, ReadSection, dateOnly, dateTime, errorMessage, pollIdle, usePoll } from "./ui";

const trustGuide = "https://kubehenge.dev/docs/upgrading#trusting-a-ca";
const wayNames: Record<Way, string> = { browser: "Browser", key: "API key" };

// Go writes a time never set as year 1.
const used = (lastUse: string): string => (lastUse === "" || lastUse.startsWith("0001") ? "Never" : dateTime(lastUse));

const serverURL = (address: string): string =>
  `${(address === "" ? window.location.origin : address).replace(/\/(?:mcp)?$/u, "")}/mcp`;

interface Loaded {
  list: Listing;
  actions: AssistantActions;
}

const load = async (): Promise<Loaded> => {
  const [list, actions] = await Promise.all([listAssistants(), assistantActions()]);
  return { list, actions };
};

interface Stopping {
  title: string;
  stop: () => Promise<void>;
}

/** Assistants lists the AI assistants that may act for people, and connects, limits and stops them. */
export function Assistants(): JSX.Element {
  const read = usePoll(load, pollIdle);
  const [connecting, setConnecting] = useState(false);
  const [changing, setChanging] = useState<Grant>();
  const [stopping, setStopping] = useState<Stopping>();
  const [note, setNote] = useState<string>();
  const reload = (): void => {
    void read.reload();
  };
  return (
    <section className="page">
      <div className="page-head">
        <div className="page-title">
          <h2>Assistants</h2>
        </div>
      </div>
      <section className="panel">
        <div className="box">
          <ReadSection read={read}>
            {({ list, actions }) => (
              <>
                {list.lost !== undefined && (
                  <div className="callout callout-error">
                    <p className="callout-title">Every assistant ended</p>
                    <p>{dateTime(list.lost.at)}</p>
                    <p>{list.lost.why}</p>
                  </div>
                )}
                {list.why !== undefined && list.why !== "" && <p className="warning">{list.why}</p>}
                {note !== undefined && <output className="muted">{note}</output>}
                <Grants list={list} actions={actions} onChange={setChanging} onStop={setStopping} />
                <div className={list.grants.length === 0 ? "state-row" : "actions"}>
                  {list.grants.length === 0 && <span>No assistants yet</span>}
                  {list.grants.some((g) => g.mine) && (
                    <button
                      type="button"
                      onClick={() => setStopping({ title: "Stop my assistants", stop: async () => stopAll(false) })}
                    >
                      Stop my assistants
                    </button>
                  )}
                  {list.administrator && list.grants.length > 0 && (
                    <button
                      type="button"
                      onClick={() => setStopping({ title: "Stop every assistant", stop: async () => stopAll(true) })}
                    >
                      Stop every assistant
                    </button>
                  )}
                  <button
                    type="button"
                    className="primary"
                    disabled={!list.key && !list.oauth}
                    onClick={() => setConnecting(true)}
                  >
                    Connect an assistant…
                  </button>
                </div>
                <p className="muted">
                  An assistant holding your password, token, admin kubeconfig or browser acts as you
                </p>
                {list.administrator && <ForbidAllowed forbidden={list.forbidAllowed} onChanged={reload} />}
                {list.leftTokens.length > 0 && <LeftTokens tokens={list.leftTokens} />}
                {connecting && (
                  <ConnectDialog
                    list={list}
                    actions={actions}
                    onMade={reload}
                    onClose={() => {
                      setConnecting(false);
                      reload();
                    }}
                  />
                )}
                {changing !== undefined && (
                  <ChangeDialog
                    grant={changing}
                    actions={actions}
                    forbidAllowed={list.forbidAllowed}
                    onClose={() => setChanging(undefined)}
                    onSaved={(raised) => {
                      setChanging(undefined);
                      setNote(raised ? "Reconnect the client" : undefined);
                      reload();
                    }}
                  />
                )}
              </>
            )}
          </ReadSection>
        </div>
      </section>
      {stopping !== undefined && (
        <StopDialog
          stopping={stopping}
          onClose={() => setStopping(undefined)}
          onStopped={() => {
            setStopping(undefined);
            reload();
          }}
        />
      )}
    </section>
  );
}

function Grants({
  list,
  actions,
  onChange,
  onStop,
}: {
  list: Listing;
  actions: AssistantActions;
  onChange: (grant: Grant) => void;
  onStop: (stopping: Stopping) => void;
}): JSX.Element | null {
  if (list.grants.length === 0) {
    return null;
  }
  const others = list.grants.some((g) => !g.mine);
  return (
    <div className="scroll">
      <table className="grid stack-wide">
        <thead>
          <tr>
            <th>Name</th>
            {others && <th>Person</th>}
            <th>Client</th>
            <th>Access</th>
            <th>Last used</th>
            <th>Ends</th>
            <th>
              <span className="visually-hidden">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {list.grants.map((g) => (
            <tr key={g.id}>
              <td>{g.name}</td>
              {others && <td data-label="Person">{g.person}</td>}
              <td data-label="Client">{g.client ?? (g.made === "key" ? "API key" : "Browser")}</td>
              <td data-label="Access">{choiceOf(actions, g.switches) ?? "Custom"}</td>
              <td data-label="Last used">{used(g.lastUse)}</td>
              <td data-label="Ends">{dateOnly(g.ends)}</td>
              <td className="row-action">
                {g.mine && (
                  <button type="button" aria-label={`Change ${g.name}`} onClick={() => onChange(g)}>
                    Change
                  </button>
                )}
                <button
                  type="button"
                  aria-label={`Stop ${g.name}`}
                  onClick={() => onStop({ title: `Stop ${g.name}`, stop: async () => stopGrant(g.id) })}
                >
                  Stop
                </button>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function ForbidAllowed({ forbidden, onChanged }: { forbidden: boolean; onChanged: () => void }): JSX.Element {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const proof = useFreshProof();
  const set = async (forbid: boolean): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await proof.proven(async () => setPolicy(forbid));
      onChanged();
    } catch (err) {
      setError(errorMessage(err));
    }
    setBusy(false);
  };
  return (
    <>
      <label className="check">
        <input
          type="checkbox"
          data-write
          checked={forbidden}
          disabled={busy}
          onChange={(e) => {
            void set(e.target.checked);
          }}
        />
        Forbid allowed for everyone
      </label>
      <ErrorBox message={error} />
      {proof.prompt}
    </>
  );
}

function LeftTokens({ tokens }: { tokens: Listing["leftTokens"] }): JSX.Element {
  return (
    <>
      <h3>Left-over tokens</h3>
      <p className="muted">Delete them in Proxmox VE</p>
      <ul>
        {tokens.map((t) => (
          <li key={`${t.person} ${t.id}`}>
            <code>{`${t.person} ${t.id}`}</code>
          </li>
        ))}
      </ul>
    </>
  );
}

function ConnectDialog({
  list,
  actions,
  onMade,
  onClose,
}: {
  list: Listing;
  actions: AssistantActions;
  onMade: () => void;
  onClose: () => void;
}): JSX.Element {
  const group = useId();
  const [client, setClient] = useState<AssistantClient>();
  const [way, setWay] = useState<Way>();
  const [name, setName] = useState("");
  const [switches, setSwitchesTo] = useState<Switches>();
  const [key, setKey] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const end = useEndDate();
  const full = useFullControl(actions, switches);
  const proof = useFreshProof();
  const offered: Record<Way, boolean> = { browser: list.oauth, key: list.key };
  const keyForm = way === "key" && key === undefined;
  const ready = name.trim() !== "" && switches !== undefined && end.ends !== undefined && full.confirmed;
  const make = async (): Promise<void> => {
    if (switches === undefined || end.ends === undefined) {
      return;
    }
    const grant = { name: name.trim(), switches, ends: end.ends };
    setBusy(true);
    setError(undefined);
    try {
      const made = await proof.proven(async () => createGrant(grant));
      setKey(made.key);
      onMade();
    } catch (err) {
      setError(errorMessage(err));
    }
    setBusy(false);
  };
  return (
    <>
      <Dialog
        title="Connect an assistant"
        onClose={onClose}
        onSubmit={() => {
          if (keyForm && ready) {
            void make();
          }
        }}
        actions={
          keyForm ? (
            <>
              <button type="button" onClick={onClose}>
                Cancel
              </button>
              <button type="submit" className="primary" disabled={busy || !ready}>
                Create key
              </button>
            </>
          ) : (
            <button type="button" onClick={onClose}>
              Done
            </button>
          )
        }
      >
        {key === undefined && (
          <>
            <fieldset className="choices">
              <legend>Client</legend>
              {assistantClients.map((c) => (
                <label key={c.name} className="check inline">
                  <input
                    type="radio"
                    name={`${group}-client`}
                    checked={client === c}
                    onChange={() => {
                      setClient(c);
                      setWay(undefined);
                    }}
                  />
                  {c.name}
                </label>
              ))}
            </fieldset>
            {client !== undefined && (
              <fieldset className="choices">
                <legend>Sign in with</legend>
                {client.ways.map((w) => (
                  <label key={w} className="check inline">
                    <input
                      type="radio"
                      name={`${group}-way`}
                      checked={way === w}
                      disabled={!offered[w]}
                      onChange={() => setWay(w)}
                    />
                    {wayNames[w]}
                  </label>
                ))}
              </fieldset>
            )}
          </>
        )}
        {keyForm && (
          <>
            <Field label="Name">
              {(id) => <input id={id} value={name} autoComplete="off" onChange={(e) => setName(e.target.value)} />}
            </Field>
            <Access actions={actions} value={switches} forbidAllowed={list.forbidAllowed} onChange={setSwitchesTo} />
            {full.field}
            {end.field}
          </>
        )}
        {key !== undefined && (
          <>
            <p>The key shows once.</p>
            <code className="command">{key}</code>
            <div className="fault-actions">
              <Copy text={key} label="Copy key" />
            </div>
          </>
        )}
        {client !== undefined && way !== undefined && !keyForm && <Setup client={client} way={way} list={list} />}
        <ErrorBox message={error} />
      </Dialog>
      {proof.prompt}
    </>
  );
}

function Setup({ client, way, list }: { client: AssistantClient; way: Way; list: Listing }): JSX.Element {
  const trust: ReactNode = list.privateCA && (
    <li>
      {client.trust}
      <div>
        <a href={trustGuide} target="_blank" rel="noreferrer">
          How to trust a CA
        </a>
      </div>
    </li>
  );
  return (
    <ol className="setup-steps">
      {trust}
      {way === "key" && <li>{`Set ${keyVariable} to the key`}</li>}
      {client.steps(serverURL(list.address), way).map((s) => (
        <li key={s.say}>
          {s.say}
          {s.code !== undefined && (
            <>
              <code className="command">{s.code}</code>
              <div className="fault-actions">
                <Copy text={s.code} label="Copy" />
              </div>
            </>
          )}
        </li>
      ))}
    </ol>
  );
}

function ChangeDialog({
  grant,
  actions,
  forbidAllowed,
  onClose,
  onSaved,
}: {
  grant: Grant;
  actions: AssistantActions;
  forbidAllowed: boolean;
  onClose: () => void;
  onSaved: (raised: boolean) => void;
}): JSX.Element {
  const [switches, setSwitchesTo] = useState<Switches>(grant.switches);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const full = useFullControl(actions, switches, grant.switches);
  const proof = useFreshProof();
  const save = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await proof.proven(async () => setSwitches(grant.id, switches));
      // A client lists its tools when it connects, so one switched on shows only after that.
      onSaved(Object.entries(switches).some(([n, s]) => s !== "off" && (grant.switches[n] ?? "off") === "off"));
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <>
      <Dialog
        title={`Change ${grant.name}`}
        onClose={onClose}
        onSubmit={() => {
          if (full.confirmed) {
            void save();
          }
        }}
        actions={
          <>
            <button type="button" onClick={onClose}>
              Cancel
            </button>
            <button type="submit" className="primary" disabled={busy || !full.confirmed}>
              Save
            </button>
          </>
        }
      >
        <Access actions={actions} value={switches} forbidAllowed={forbidAllowed} onChange={setSwitchesTo} />
        {full.field}
        <ErrorBox message={error} />
      </Dialog>
      {proof.prompt}
    </>
  );
}

function StopDialog({
  stopping,
  onClose,
  onStopped,
}: {
  stopping: Stopping;
  onClose: () => void;
  onStopped: () => void;
}): JSX.Element {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const stop = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await stopping.stop();
      onStopped();
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <Dialog
      title={stopping.title}
      onClose={onClose}
      onSubmit={() => {
        void stop();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="danger" disabled={busy}>
            Stop
          </button>
        </>
      }
    >
      <p>Everything waiting or delayed is cancelled.</p>
      <ErrorBox message={error} />
    </Dialog>
  );
}
