import { useId, useState, type JSX } from "react";

import { assistantClients, type AssistantClient, type Way } from "./assistant-clients";
import {
  Access,
  LossChoice,
  allowanceOf,
  allowedSummary,
  allows,
  choiceOf,
  dayOf,
  grantProblem,
  useEndDate,
  useFreshProof,
  useFullControl,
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
  verb: "Stop" | "Remove";
  stop: () => Promise<void>;
}

/** Assistants lists the AI assistants that may act for people, and connects, limits and stops them. */
export function Assistants(): JSX.Element {
  const read = usePoll(load, pollIdle);
  const [connecting, setConnecting] = useState(false);
  const [changing, setChanging] = useState<Grant>();
  const [renewing, setRenewing] = useState<Grant>();
  const [dating, setDating] = useState<Grant>();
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
    <section className="page" data-demo-on>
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
                {restored && <p className="warning">Restored from a backup. Check this list.</p>}
                {list.oldNodes?.map((line) => (
                  <p key={line} className="warning">
                    {line}
                  </p>
                ))}
                {list.why !== undefined && list.why !== "" && <p className="warning">{list.why}</p>}
                {note !== undefined && <output className="muted">{note}</output>}
                <Grants
                  list={list}
                  actions={actions}
                  onChange={setChanging}
                  onRenew={setRenewing}
                  onStop={setStopping}
                  onStart={(g) => {
                    void start(g);
                  }}
                  onDate={setDating}
                  onKey={setRekeying}
                />
                <div className={list.grants.length === 0 ? "state-row" : "actions"}>
                  {list.grants.length === 0 && <span>No assistants yet</span>}
                  {list.grants.some((g) => g.mine && g.stopped !== true) && (
                    <button
                      type="button"
                      onClick={() =>
                        setStopping({
                          title: "Stop my assistants",
                          verb: "Stop",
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
                          stop: async () => stopAll(true),
                        })
                      }
                    >
                      Stop every assistant
                    </button>
                  )}
                  <GateButton
                    className="primary"
                    reason={list.key || list.oauth ? undefined : (list.why ?? "Nothing can connect")}
                    quiet={list.why !== undefined}
                    onClick={() => setConnecting(true)}
                  >
                    Connect an assistant…
                  </GateButton>
                </div>
                <p className="muted">
                  An assistant holding your password, token, admin kubeconfig or browser acts as you
                </p>
                {list.administrator && <ForbidAllowed forbidden={list.forbidAllowed} onChanged={reload} />}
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
                      setNote(raised ? "Reconnect the client to see new switches." : undefined);
                      reload();
                    }}
                  />
                )}
                {renewing !== undefined && (
                  <RenewDialog
                    grant={renewing}
                    actions={actions}
                    onClose={() => setRenewing(undefined)}
                    onRenewed={() => {
                      setRenewing(undefined);
                      reload();
                    }}
                  />
                )}
              </>
            )}
          </ReadSection>
        </div>
      </section>
      {dating !== undefined && (
        <EndDialog
          grant={dating}
          onClose={() => setDating(undefined)}
          onSaved={() => {
            setDating(undefined);
            reload();
          }}
        />
      )}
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

function Grants({
  list,
  actions,
  onChange,
  onRenew,
  onStop,
  onStart,
  onDate,
  onKey,
}: {
  list: Listing;
  actions: AssistantActions;
  onChange: (grant: Grant) => void;
  onRenew: (grant: Grant) => void;
  onStop: (stopping: Stopping) => void;
  onStart: (grant: Grant) => void;
  onDate: (grant: Grant) => void;
  onKey: (grant: Grant) => void;
}): JSX.Element | null {
  if (list.grants.length === 0) {
    return null;
  }
  const others = list.grants.some((g) => !g.mine);
  return (
    <div className="scroll">
      <table className="grid stack-wide assistants">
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
              <td>
                {g.name}
                {g.stopped === true && <div className="muted">Off</div>}
                {g.signedOut === true && <div className="muted">Signed out</div>}
              </td>
              {others && <td data-label="Person">{g.person}</td>}
              <td data-label="Client">{g.client ?? (g.made === "key" ? "API key" : "Browser")}</td>
              <td data-label="Access">
                <AccessCell grant={g} actions={actions} />
              </td>
              <td data-label="Last used">{used(g.lastUse)}</td>
              <td data-label="Ends">{g.ends === undefined ? "No end date" : dateOnly(g.ends)}</td>
              <td className="row-action">
                {g.mine && (
                  <button type="button" aria-label={`Change ${g.name}`} onClick={() => onChange(g)}>
                    Change
                  </button>
                )}
                {g.mine && !list.forbidAllowed && Object.keys(allowanceOf(actions, g).renewable).length > 0 && (
                  <button type="button" aria-label={`Renew ${g.name}`} onClick={() => onRenew(g)}>
                    Renew
                  </button>
                )}
                {g.mine && (
                  <button type="button" aria-label={`End date of ${g.name}`} onClick={() => onDate(g)}>
                    End date
                  </button>
                )}
                {g.mine && g.made === "key" && (
                  <button type="button" aria-label={`New key for ${g.name}`} onClick={() => onKey(g)}>
                    New key
                  </button>
                )}
                {g.stopped === true ? (
                  <>
                    {g.mine && (
                      <button type="button" data-write aria-label={`Start ${g.name}`} onClick={() => onStart(g)}>
                        Start
                      </button>
                    )}
                  </>
                ) : (
                  <button
                    type="button"
                    aria-label={`Stop ${g.name}`}
                    onClick={() =>
                      onStop({
                        title: `Stop ${g.name}`,
                        verb: "Stop",
                        stop: async () => setStopped(g.id, true),
                      })
                    }
                  >
                    Stop
                  </button>
                )}
                <button
                  type="button"
                  aria-label={`Remove ${g.name}`}
                  onClick={() =>
                    onStop({
                      title: `Remove ${g.name}`,
                      verb: "Remove",
                      stop: async () => removeGrant(g.id),
                    })
                  }
                >
                  Remove
                </button>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function AccessCell({ grant, actions }: { grant: Grant; actions: AssistantActions }): JSX.Element {
  const { switches, until } = allowanceOf(actions, grant);
  const choice = choiceOf(actions, switches);
  const summary = choice === undefined ? allowedSummary(actions, switches) : "";
  return (
    <>
      {choice ?? "Custom"}
      {summary !== "" && <div className="muted">{summary}</div>}
      {until !== undefined && <div className="muted">{`Allowed until ${dateTime(until)}`}</div>}
    </>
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
  const [client, setClient] = useState<AssistantClient>();
  const [picked, setPicked] = useState<Way>();
  const [name, setName] = useState("");
  const [switches, setSwitches] = useState<Switches>();
  const [loss, setLoss] = useState<Loss>("wait");
  const [key, setKey] = useState<string>();
  const [copied, setCopied] = useState(false);
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const end = useEndDate();
  const full = useFullControl(actions, switches);
  const proof = useFreshProof();
  const offered: Record<Way, boolean> = { browser: list.oauth, key: list.key };
  const methods = client?.ways.filter((w) => offered[w]) ?? [];
  const way = methods.length === 1 ? methods[0] : picked;
  const keyForm = way === "key" && key === undefined;
  const problem = grantProblem({
    name,
    dated: end.dated,
    switches,
    confirmed: full.confirmed,
  });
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
      loss: allows(switches) ? loss : undefined,
      ends: end.ends,
    };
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
        onClose={close}
        onSubmit={() => {
          if (keyForm && problem === undefined) {
            void make();
          }
        }}
        consequence={asking ? "The key is not copied" : undefined}
        actions={
          <ConnectActions
            asking={asking}
            keyForm={keyForm}
            shown={way !== undefined && !keyForm}
            busy={busy}
            problem={problem}
            onClose={close}
            onKeep={() => setAsking(false)}
            onLeave={onClose}
          />
        }
      >
        {key === undefined && (
          <ClientChoices
            client={client}
            methods={methods}
            way={way}
            why={list.why}
            onClient={(c) => {
              if (name === "" || name === client?.name) {
                setName(c.name);
              }
              setClient(c);
              setPicked(undefined);
            }}
            onWay={setPicked}
          />
        )}
        {keyForm && (
          <>
            <Field label="Name">
              {(id) => <input id={id} value={name} autoComplete="off" onChange={(e) => setName(e.target.value)} />}
            </Field>
            <Access actions={actions} value={switches} forbidAllowed={list.forbidAllowed} onChange={setSwitches} />
            {allows(switches) && <LossChoice value={loss} onChange={setLoss} />}
            {full.field}
            {end.field}
          </>
        )}
        {client !== undefined && way !== undefined && !keyForm && (
          <Setup client={client} way={way} list={list} secret={key} onCopied={() => setCopied(true)} />
        )}
        <ErrorBox message={error} />
      </Dialog>
      {proof.prompt}
    </>
  );
}

function ConnectActions({
  asking,
  keyForm,
  shown,
  busy,
  problem,
  onClose,
  onKeep,
  onLeave,
}: {
  asking: boolean;
  keyForm: boolean;
  shown: boolean;
  busy: boolean;
  problem: string | boolean | undefined;
  onClose: () => void;
  onKeep: () => void;
  onLeave: () => void;
}): JSX.Element {
  if (asking) {
    return (
      <>
        <button type="button" onClick={onKeep}>
          Keep open
        </button>
        <button type="button" className="danger" onClick={onLeave}>
          Close anyway
        </button>
      </>
    );
  }
  return (
    <>
      <button type="button" onClick={onClose}>
        {shown ? "Done" : "Cancel"}
      </button>
      {keyForm && (
        <Submit busy={busy} problem={problem}>
          Create key
        </Submit>
      )}
    </>
  );
}

function ClientChoices({
  client,
  methods,
  way,
  why,
  onClient,
  onWay,
}: {
  client: AssistantClient | undefined;
  methods: readonly Way[];
  way: Way | undefined;
  why: string | undefined;
  onClient: (client: AssistantClient) => void;
  onWay: (way: Way) => void;
}): JSX.Element {
  const group = useId();
  return (
    <>
      <fieldset className="choices">
        <legend>Client</legend>
        {assistantClients.map((c) => (
          <label key={c.name} className="check inline">
            <input type="radio" name={`${group}-client`} checked={client === c} onChange={() => onClient(c)} />
            {c.name}
          </label>
        ))}
      </fieldset>
      {methods.length > 0 && (
        <fieldset className="choices">
          <legend>Sign in with</legend>
          {methods.map((w) => (
            <label key={w} className="check inline">
              <input type="radio" name={`${group}-way`} checked={way === w} onChange={() => onWay(w)} />
              {wayNames[w]}
            </label>
          ))}
        </fieldset>
      )}
      {client !== undefined && methods.length < client.ways.length && <p className="muted">{why}</p>}
    </>
  );
}

function Setup({
  client,
  way,
  list,
  secret,
  onCopied,
}: {
  client: AssistantClient;
  way: Way;
  list: Listing;
  secret: string | undefined;
  onCopied: () => void;
}): JSX.Element {
  return (
    <ol className="setup-steps">
      {list.privateCA && (
        <li>
          {client.trust}
          <div>
            <a href={trustGuide} target="_blank" rel="noreferrer">
              How to trust a CA
            </a>
          </div>
        </li>
      )}
      {secret !== undefined && (
        <li>
          {client.keep}
          <code className="command">{secret}</code>
          <div className="fault-actions">
            <Copy text={secret} label="Copy key" onCopied={onCopied} />
          </div>
        </li>
      )}
      {client.steps(serverURL(list.address), way, list.privateCA).map((s) => (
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
  // oxlint-disable-next-line react/hook-use-state -- read once as the dialog opens, and never set
  const [before] = useState(() => allowanceOf(actions, grant).switches);
  const [switches, setSwitches] = useState<Switches>(before);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const full = useFullControl(actions, switches, before);
  const proof = useFreshProof();
  const changed = Object.entries(switches).filter(([n, s]) => s !== (before[n] ?? "off"));
  const send = async (part: typeof changed): Promise<void> => {
    if (part.length > 0) {
      await proof.proven(async () => saveSwitches(grant.id, Object.fromEntries(part)));
    }
  };
  const save = async (): Promise<void> => {
    // The server renews an ended "allowed" only in a call that lowers nothing.
    const renewed = changed.filter(([n, s]) => s === "allowed" && grant.switches[n] === "allowed");
    setBusy(true);
    setError(undefined);
    try {
      await send(changed.filter((c) => !renewed.includes(c)));
      await send(renewed);
      // A client lists its tools when it connects, so one switched on shows only after that.
      onSaved(changed.some(([n, s]) => s !== "off" && (before[n] ?? "off") === "off"));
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
          if (full.confirmed && changed.length > 0) {
            void save();
          }
        }}
        actions={
          <>
            <button type="button" onClick={onClose}>
              Cancel
            </button>
            <Submit
              busy={busy}
              unchanged={changed.length === 0}
              problem={full.confirmed ? undefined : 'Type "full control" to confirm'}
            >
              Save
            </Submit>
          </>
        }
      >
        <Access actions={actions} value={switches} forbidAllowed={forbidAllowed} onChange={setSwitches} />
        {full.field}
        <ErrorBox message={error} />
      </Dialog>
      {proof.prompt}
    </>
  );
}

function RenewDialog({
  grant,
  actions,
  onClose,
  onRenewed,
}: {
  grant: Grant;
  actions: AssistantActions;
  onClose: () => void;
  onRenewed: () => void;
}): JSX.Element {
  // oxlint-disable-next-line react/hook-use-state -- read once as the dialog opens, and never set
  const [{ renewable }] = useState(() => allowanceOf(actions, grant));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const full = useFullControl(actions, renewable);
  const proof = useFreshProof();
  const renew = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await proof.proven(async () => saveSwitches(grant.id, renewable));
      onRenewed();
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <>
      <Dialog
        title={`Renew ${grant.name}`}
        onClose={onClose}
        onSubmit={() => {
          if (full.confirmed) {
            void renew();
          }
        }}
        actions={
          <>
            <button type="button" onClick={onClose}>
              Cancel
            </button>
            <Submit busy={busy} problem={full.confirmed ? undefined : 'Type "full control" to confirm'}>
              Renew
            </Submit>
          </>
        }
      >
        <ul>
          {actions.categories
            .flatMap((c) => c.actions)
            .filter((a) => a.name in renewable)
            .map((a) => (
              <li key={a.name}>{a.title}</li>
            ))}
        </ul>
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
            {stopping.verb}
          </button>
        </>
      }
    >
      <p>{stopping.verb === "Stop" ? "Everything waiting or delayed is cancelled." : "It cannot connect any more."}</p>
      <ErrorBox message={error} />
    </Dialog>
  );
}

function EndDialog({
  grant,
  onClose,
  onSaved,
}: {
  grant: Grant;
  onClose: () => void;
  onSaved: () => void;
}): JSX.Element {
  const end = useEndDate(grant.ends === undefined ? "" : dayOf(new Date(grant.ends)));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const save = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await setEnds(grant.id, end.ends);
      onSaved();
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <Dialog
      title={`End date of ${grant.name}`}
      onClose={onClose}
      onSubmit={() => {
        if (end.dated) {
          void save();
        }
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} problem={end.dated ? undefined : true}>
            Save
          </Submit>
        </>
      }
    >
      {end.field}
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
