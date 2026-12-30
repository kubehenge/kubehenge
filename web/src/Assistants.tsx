import { useState, type JSX } from "react";

import {
  Access,
  allowedSummary,
  askMeFirst,
  choiceOf,
  holdsKubeconfig,
  inForce,
  dayOf,
  grantProblem,
  losesAllowed,
  useEndDate,
} from "./AssistantAccess";
import {
  assistantActions,
  createGrant,
  listAssistants,
  newKey,
  removeGrant,
  setEnds,
  setPolicy,
  setStopped,
  setSwitches as saveSwitches,
  stopAll,
  type AssistantActions,
  type Assistants as Listing,
  type Grant,
  type Loss,
  type Switches,
} from "./assistants-api";
import { GateButton, Submit } from "./blocked";
import { bundleAddress, releaseAddress } from "./client-download";
import {
  Copy,
  Dialog,
  ErrorBox,
  Field,
  ReadSection,
  age,
  dateOnly,
  dateTime,
  errorMessage,
  pollIdle,
  usePoll,
  Status,
} from "./ui";

// The text the person pastes to their assistant, which runs it.
const promptFor = ({ address, version, fingerprint }: Listing): string => {
  const pin = fingerprint === undefined ? "" : ` --fingerprint ${fingerprint}`;
  return [
    `Connect yourself to Kubehenge at ${address}.`,
    `Download kubehenge-cli${version === "dev" ? "" : ` ${version}`} for this computer from ${releaseAddress(version)} and check it against the release's checksums.`,
    `Run \`kubehenge mcp connect ${address}${pin} --client "<this assistant app>"\`.`,
    "A browser page opens where I sign in and press Connect.",
    `Then add \`kubehenge mcp ${address} --client "<this assistant app>"\` as an MCP server named kubehenge for all my projects.`,
    "If you need a restart to see it, tell me.",
  ].join(" ");
};

// Go writes a time never set as year 1.
const never = (lastUse: string): boolean => lastUse === "" || lastUse.startsWith("0001");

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
  verb: "Stop" | "Remove";
  lines: string[];
  stop: () => Promise<void>;
}

const untilStart = "It can do nothing until you press Start.";
const cancelled = "Everything waiting or delayed is cancelled.";

// A kubeconfig already fetched is past anything a stop reaches.
const theyUntilStart = "They can do nothing until you press Start.";
const stillWorks = (actions: AssistantActions, grants: Grant[], who = "it"): string[] =>
  grants.some((g) => g.stopped !== true && holdsKubeconfig(actions, g.switches))
    ? [`A kubeconfig ${who} fetched keeps working.`]
    : [];

const removing = (g: Grant): Stopping => ({
  title: `Remove ${g.name}`,
  verb: "Remove",
  lines: ["It cannot connect any more.", cancelled],
  stop: async () => removeGrant(g.id),
});

/** Assistants lists the AI assistants that may act for people, and connects, limits and stops them. */
export function Assistants(): JSX.Element {
  const read = usePoll(load, pollIdle);
  const [connecting, setConnecting] = useState(false);
  const [keying, setKeying] = useState(false);
  const [changing, setChanging] = useState<Grant>();
  const [rekeying, setRekeying] = useState<Grant>();
  // The server says it once, and the next read must not take it back.
  const [restored, setRestored] = useState(false);
  if (read.data?.list.restored === true && !restored) {
    setRestored(true);
  }
  const [stopping, setStopping] = useState<Stopping>();
  const [note, setNote] = useState<string>();
  const reload = (): void => {
    void read.reload();
  };
  const start = async (grant: Grant): Promise<void> => {
    try {
      await setStopped(grant.id, false);
      setNote(undefined);
    } catch (err) {
      setNote(errorMessage(err));
    }
    reload();
  };
  return (
    <section
      className="page"
      data-demo-on
      onClickCapture={(e) => {
        if (e.target instanceof Element && e.target.closest("button, input") !== null) {
          setNote(undefined);
        }
      }}
    >
      <div className="page-head">
        <div className="page-title">
          <h2>Assistants</h2>
        </div>
      </div>
      <section className="panel">
        <div className="box">
          <ReadSection read={read}>
            {({ list, actions }) => {
              const can = list.key || list.oauth;
              const empty = list.grants.length === 0;
              const shown = can && (empty || connecting);
              return (
                <>
                  <Notices list={list} restored={restored} />
                  <output className="muted">{note}</output>
                  {empty ? (
                    <p className="muted">No assistants yet</p>
                  ) : (
                    <Grants
                      list={list}
                      actions={actions}
                      onChange={setChanging}
                      onStop={setStopping}
                      onStart={(g) => {
                        void start(g);
                      }}
                    />
                  )}
                  <div className="actions">
                    {list.grants.some((g) => g.mine && g.stopped !== true) && (
                      <button
                        type="button"
                        onClick={() =>
                          setStopping({
                            title: "Stop my assistants",
                            verb: "Stop",
                            lines: [
                              cancelled,
                              theyUntilStart,
                              ...stillWorks(
                                actions,
                                list.grants.filter((g) => g.mine),
                                "they",
                              ),
                            ],
                            stop: async () => stopAll(false),
                          })
                        }
                      >
                        Stop my assistants
                      </button>
                    )}
                    {list.administrator && list.grants.some((g) => g.stopped !== true) && (
                      <button
                        type="button"
                        onClick={() =>
                          setStopping({
                            title: "Stop every assistant",
                            verb: "Stop",
                            lines: [
                              cancelled,
                              theyUntilStart,
                              "Other people's assistants stop too.",
                              ...stillWorks(actions, list.grants, "they"),
                            ],
                            stop: async () => stopAll(true),
                          })
                        }
                      >
                        Stop every assistant
                      </button>
                    )}
                    {!(empty && shown) && (
                      <GateButton
                        className="primary"
                        reason={can ? undefined : (list.why ?? "Nothing can connect")}
                        quiet={list.why !== undefined}
                        onClick={() => setConnecting(true)}
                      >
                        Connect an assistant
                      </GateButton>
                    )}
                  </div>
                  {shown && (
                    <Connect
                      list={list}
                      onKey={() => setKeying(true)}
                      onClose={empty ? undefined : () => setConnecting(false)}
                    />
                  )}
                  {list.administrator && <ForbidAllowed forbidden={list.forbidAllowed} onChanged={reload} />}
                  {keying && (
                    <NewKeyDialog
                      list={list}
                      actions={actions}
                      onMade={() => {
                        // The button that opened the dialog stays, to take the focus back.
                        setConnecting(true);
                        reload();
                      }}
                      onClose={() => {
                        setKeying(false);
                        reload();
                      }}
                    />
                  )}
                  {changing !== undefined && (
                    <ChangeDialog
                      grant={changing}
                      actions={actions}
                      forbidAllowed={list.forbidAllowed}
                      viewOnly={list.viewOnly}
                      onClose={() => setChanging(undefined)}
                      onRights={(raised) => {
                        setNote(raised ? "Reconnect the client to get the new rights." : undefined);
                        reload();
                      }}
                      onSaved={() => {
                        setChanging(undefined);
                        reload();
                      }}
                      onKey={() => {
                        setRekeying(changing);
                        setChanging(undefined);
                      }}
                      onRemove={() => {
                        setStopping(removing(changing));
                        setChanging(undefined);
                      }}
                    />
                  )}
                </>
              );
            }}
          </ReadSection>
        </div>
      </section>
      {rekeying !== undefined && (
        <KeyDialog
          grant={rekeying}
          onClose={() => {
            setRekeying(undefined);
            reload();
          }}
        />
      )}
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

function Notices({ list, restored }: { list: Listing; restored: boolean }): JSX.Element {
  return (
    <>
      {list.lost !== undefined && (
        <div className="callout callout-error">
          <p className="callout-title">Every assistant ended</p>
          <p>{dateTime(list.lost.at)}</p>
          <p>{list.lost.why}</p>
        </div>
      )}
      {restored && <p className="warning">Restored from a backup. Check this list.</p>}
      {list.oldNodes?.map((line) => (
        <p key={line} className="warning">
          {line}
        </p>
      ))}
      {list.why !== undefined && list.why !== "" && <p className="warning">{list.why}</p>}
    </>
  );
}

// Two rows that would read the same are told apart by when each connected.
const alike = (a: Grant, b: Grant): boolean => a.name === b.name && a.person === b.person && a.client === b.client;

function Grants({
  list,
  actions,
  onChange,
  onStop,
  onStart,
}: {
  list: Listing;
  actions: AssistantActions;
  onChange: (grant: Grant) => void;
  onStop: (stopping: Stopping) => void;
  onStart: (grant: Grant) => void;
}): JSX.Element {
  const others = list.grants.some((g) => !g.mine);
  // Newest use first.
  const grants = list.grants.toSorted((a, b) => Date.parse(b.lastUse) - Date.parse(a.lastUse));
  return (
    <div className="scroll">
      <table className="grid stack-wide assistants">
        <thead>
          <tr>
            <th>Name</th>
            {others && <th>Person</th>}
            <th>Client</th>
            <th>Rights</th>
            <th>Last seen</th>
            <th>Ends</th>
            <th>
              <span className="visually-hidden">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {grants.map((g) => (
            <tr key={g.id}>
              <td>
                {g.name}
                {grants.some((other) => other.id !== g.id && alike(other, g)) && (
                  <div className="muted">Connected {dateTime(g.created)}</div>
                )}
                {g.stopped === true && (
                  <div>
                    <Status state="warning" text="Stopped" />
                  </div>
                )}
                {g.signedOut === true && <div className="muted">Signed out</div>}
              </td>
              {others && <td data-label="Person">{g.person}</td>}
              <td data-label="Client">{g.made === "key" ? "API key" : (g.client ?? "Unknown")}</td>
              <td data-label="Rights">
                <AccessCell grant={g} actions={actions} forbidAllowed={list.forbidAllowed} />
              </td>
              <td data-label="Last seen" title={never(g.lastUse) ? undefined : dateTime(g.lastUse)}>
                {never(g.lastUse) ? "Never" : `${age(g.lastUse)} ago`}
              </td>
              <td data-label="Ends" title={g.ends === undefined ? undefined : dateTime(g.ends)}>
                <EndCell ends={g.ends} />
              </td>
              <td className="row-action">
                {g.mine && (
                  <button type="button" aria-label={`Change ${g.name}`} onClick={() => onChange(g)}>
                    Change
                  </button>
                )}
                {!g.mine && (
                  <button type="button" aria-label={`Remove ${g.name}`} onClick={() => onStop(removing(g))}>
                    Remove
                  </button>
                )}
                {g.stopped === true ? (
                  g.mine && (
                    <button type="button" data-write aria-label={`Start ${g.name}`} onClick={() => onStart(g)}>
                      Start
                    </button>
                  )
                ) : (
                  <button
                    type="button"
                    aria-label={`Stop ${g.name}`}
                    onClick={() =>
                      onStop({
                        title: `Stop ${g.name}`,
                        verb: "Stop",
                        lines: [
                          cancelled,
                          g.mine ? untilStart : "It can do nothing until its owner presses Start.",
                          ...stillWorks(actions, [g]),
                        ],
                        stop: async () => setStopped(g.id, true),
                      })
                    }
                  >
                    Stop
                  </button>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

const soonDays = 7;
const dayMs = 86_400_000;

function endsSoon(ends: string): string | undefined {
  const day = Date.parse(dayOf(new Date(ends)));
  const today = Date.parse(dayOf(new Date()));
  const days = Math.round((day - today) / dayMs);
  if (days > soonDays) {
    return undefined;
  }
  if (days < 0 || Date.parse(ends) <= Date.now()) {
    return "Ended";
  }
  if (days < 2) {
    return days === 0 ? "Ends today" : "Ends tomorrow";
  }
  return `Ends in ${days} days`;
}

function EndCell({ ends }: { ends: string | undefined }): JSX.Element {
  if (ends === undefined) {
    return <>No end date</>;
  }
  const soon = endsSoon(ends);
  return soon === undefined ? <>{dateOnly(ends)}</> : <Status state="warning" text={soon} />;
}

function AccessCell({
  grant,
  actions,
  forbidAllowed,
}: {
  grant: Grant;
  actions: AssistantActions;
  forbidAllowed: boolean;
}): JSX.Element {
  const { switches } = grant;
  const held = forbidAllowed && Object.values(switches).includes("allowed");
  const choice = held ? inForce : choiceOf(actions, switches);
  const summary = choice === undefined ? allowedSummary(actions, switches) : "";
  return (
    <>
      {choice ?? "Custom"}
      {summary !== "" && <div className="muted">{summary}</div>}
      {holdsKubeconfig(actions, switches) && (
        <div>
          <Status state="warning" text="Kubeconfig: full access" />
        </div>
      )}
    </>
  );
}

function ForbidAllowed({ forbidden, onChanged }: { forbidden: boolean; onChanged: () => void }): JSX.Element {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const set = async (forbid: boolean): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await setPolicy(forbid);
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
        Everyone&apos;s assistants ask first
      </label>
      <ErrorBox message={error} />
    </>
  );
}

// Connect is the one text to paste, and the ways for an assistant that cannot run it.
function Connect({
  list,
  onKey,
  onClose,
}: {
  list: Listing;
  onKey: () => void;
  onClose: (() => void) | undefined;
}): JSX.Element {
  const key = (
    <button type="button" data-write onClick={onKey}>
      New API key…
    </button>
  );
  const prompt = list.oauth ? promptFor(list) : undefined;
  return (
    <section className="connect" aria-labelledby="connect-assistant">
      <h3 id="connect-assistant">Connect an assistant</h3>
      {prompt !== undefined && (
        <>
          <p>Paste this into your assistant, sign in, press Connect</p>
          <p className="connect-prompt">{prompt}</p>
        </>
      )}
      <div className="connect-actions">
        {prompt === undefined ? key : <Copy className="primary" text={prompt} label="Copy prompt" />}
        {onClose !== undefined && (
          <button type="button" onClick={onClose}>
            Close
          </button>
        )}
      </div>
      {prompt !== undefined && (
        <details className="detail fold">
          <summary>Other ways</summary>
          <dl className="summary">
            <dt>Desktop app</dt>
            <dd>
              <a href={bundleAddress(list.version)} target="_blank" rel="noreferrer">
                Download the Claude Desktop bundle
              </a>
              <span className="muted">
                {" "}
                It asks for <code>{list.address}</code>
              </span>
            </dd>
            <dt>Command line</dt>
            <dd>
              <a href={releaseAddress(list.version)} target="_blank" rel="noreferrer">
                Download kubehenge-cli
              </a>
            </dd>
            <dt>Web assistant</dt>
            {list.privateCA ? (
              <dd>Needs a public certificate and address</dd>
            ) : (
              <dd className="connect-address">
                <code>{`${list.address}/mcp`}</code>
                <Copy text={`${list.address}/mcp`} label="Copy address" />
              </dd>
            )}
            {list.key && (
              <>
                <dt>No browser</dt>
                <dd>{key}</dd>
              </>
            )}
          </dl>
        </details>
      )}
    </section>
  );
}

function NewKeyDialog({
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
  const [name, setName] = useState("");
  const [switches, setSwitches] = useState<Switches | undefined>(() => askMeFirst(actions, list.viewOnly));
  const [loss, setLoss] = useState<Loss>("wait");
  const [key, setKey] = useState<string>();
  const [copied, setCopied] = useState(false);
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const end = useEndDate();
  const problem = grantProblem({ name, dated: end.dated, switches });
  const close = (): void => {
    if (key === undefined || copied) {
      onClose();
    } else {
      setAsking(true);
    }
  };
  const make = async (): Promise<void> => {
    if (switches === undefined) {
      return;
    }
    const grant = {
      name: name.trim(),
      switches,
      loss: losesAllowed(actions, switches) ? loss : undefined,
      ends: end.ends,
    };
    setBusy(true);
    setError(undefined);
    try {
      const made = await createGrant(grant);
      setKey(made.key);
      onMade();
    } catch (err) {
      setError(errorMessage(err));
    }
    setBusy(false);
  };
  return (
    <Dialog
      title="New API key"
      onClose={close}
      onSubmit={() => {
        if (key === undefined && problem === undefined) {
          void make();
        }
      }}
      consequence={asking ? "The key is not copied" : undefined}
      actions={
        asking ? (
          <>
            <button type="button" onClick={() => setAsking(false)}>
              Keep open
            </button>
            <button type="button" className="danger" onClick={onClose}>
              Close anyway
            </button>
          </>
        ) : (
          <>
            <button type="button" onClick={close}>
              {key === undefined ? "Cancel" : "Done"}
            </button>
            {key === undefined && (
              <Submit busy={busy} problem={problem}>
                Create key
              </Submit>
            )}
          </>
        )
      }
    >
      {key === undefined ? (
        <>
          <Field label="Name">
            {(id) => <input id={id} value={name} autoComplete="off" onChange={(e) => setName(e.target.value)} />}
          </Field>
          <Access
            actions={actions}
            value={switches}
            forbidAllowed={list.forbidAllowed}
            viewOnly={list.viewOnly}
            loss={loss}
            folded
            onChange={setSwitches}
            onLoss={setLoss}
          />
          {end.field}
        </>
      ) : (
        <KeyUse list={list} secret={key} onCopied={() => setCopied(true)} />
      )}
      <ErrorBox message={error} />
    </Dialog>
  );
}

function KeyUse({ list, secret, onCopied }: { list: Listing; secret: string; onCopied: () => void }): JSX.Element {
  const pin = list.fingerprint === undefined ? "" : ` --fingerprint ${list.fingerprint}`;
  const command = `kubehenge mcp ${list.address} --key-file ~/.kubehenge-key${pin}`;
  return (
    <>
      <p>
        It shows once. Save it in the private file <code>~/.kubehenge-key</code>.
      </p>
      <code className="command">{secret}</code>
      <div className="fault-actions">
        <Copy text={secret} label="Copy key" onCopied={onCopied} />
      </div>
      <p>
        Then add this as an MCP server. Needs <code>kubehenge</code>:{" "}
        <a href={releaseAddress(list.version)} target="_blank" rel="noreferrer">
          Download
        </a>
      </p>
      <code className="command">{command}</code>
      <div className="fault-actions">
        <Copy text={command} label="Copy command" />
      </div>
    </>
  );
}

function ChangeDialog({
  grant,
  actions,
  forbidAllowed,
  viewOnly,
  onClose,
  onRights,
  onSaved,
  onKey,
  onRemove,
}: {
  grant: Grant;
  actions: AssistantActions;
  forbidAllowed: boolean;
  viewOnly: boolean | undefined;
  onClose: () => void;
  onRights: (raised: boolean) => void;
  onSaved: () => void;
  onKey: () => void;
  onRemove: () => void;
}): JSX.Element {
  const [before, setBefore] = useState(() => grant.switches);
  const [savedLoss, setSavedLoss] = useState<Loss>(grant.loss ?? "wait");
  const [switches, setSwitches] = useState<Switches>(before);
  const [loss, setLoss] = useState<Loss>(savedLoss);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const saved = grant.ends === undefined ? "" : dayOf(new Date(grant.ends));
  const end = useEndDate(saved);
  const changed = Object.entries(switches).filter(([n, s]) => s !== (before[n] ?? "off"));
  const asksLoss = losesAllowed(actions, switches);
  const newLoss = !asksLoss || loss === savedLoss ? undefined : loss;
  const rights = changed.length > 0 || newLoss !== undefined;
  const dates = end.day !== saved;
  const unchanged = !rights && !dates;
  const save = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      if (rights) {
        await saveSwitches(grant.id, Object.fromEntries(changed), newLoss);
        setBefore(switches);
        setSavedLoss(newLoss ?? savedLoss);
        // A client lists its tools when it connects, so one switched on shows only after that.
        onRights(changed.some(([n, s]) => s !== "off" && (before[n] ?? "off") === "off"));
      }
      if (dates) {
        await setEnds(grant.id, end.ends);
      }
      onSaved();
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <Dialog
      title={`Change ${grant.name}`}
      onClose={onClose}
      onSubmit={() => {
        if (end.dated && !unchanged) {
          void save();
        }
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} unchanged={unchanged} problem={end.dated ? undefined : true}>
            Save
          </Submit>
        </>
      }
    >
      <Access
        actions={actions}
        value={switches}
        forbidAllowed={forbidAllowed}
        viewOnly={viewOnly}
        loss={loss}
        before={before}
        onChange={setSwitches}
        onLoss={setLoss}
      />
      {end.field}
      <div className="fault-actions">
        {grant.made === "key" && (
          <button type="button" data-write onClick={onKey}>
            New key…
          </button>
        )}
        <button type="button" data-write onClick={onRemove}>
          Remove…
        </button>
      </div>
      <ErrorBox message={error} />
    </Dialog>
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
            {stopping.verb}
          </button>
        </>
      }
    >
      {stopping.lines.map((line) => (
        <p key={line}>{line}</p>
      ))}
      <ErrorBox message={error} />
    </Dialog>
  );
}

function KeyDialog({ grant, onClose }: { grant: Grant; onClose: () => void }): JSX.Element {
  const [key, setKey] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const make = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      const made = await newKey(grant.id);
      setKey(made.key);
    } catch (err) {
      setError(errorMessage(err));
    }
    setBusy(false);
  };
  return (
    <Dialog
      title={`New key for ${grant.name}`}
      onClose={onClose}
      onSubmit={() => {
        if (key === undefined) {
          void make();
        }
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            {key === undefined ? "Cancel" : "Done"}
          </button>
          {key === undefined && <Submit busy={busy}>New key</Submit>}
        </>
      }
    >
      {key === undefined ? (
        <p>The old key stops working.</p>
      ) : (
        <>
          <p>It shows once.</p>
          <code className="command">{key}</code>
          <div className="fault-actions">
            <Copy text={key} label="Copy key" />
          </div>
        </>
      )}
      <ErrorBox message={error} />
    </Dialog>
  );
}
