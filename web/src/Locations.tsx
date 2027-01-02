import { useState, type JSX } from "react";

import { api, firstLocation } from "./api";
import { GateButton, Submit } from "./blocked";
import { RunStages } from "./RunStages";
import type {
  Job,
  LocationCertificate,
  LocationCondition,
  LocationForm,
  LocationItem,
  LocationRequest,
  LocationSignIn,
  Locations,
} from "./types";
import {
  Dialog,
  ErrorBox,
  Field,
  ReadSection,
  Status,
  dateTime,
  errorMessage,
  filled,
  passphraseMissing,
  pollIdle,
  pollRunning,
  usePoll,
  useStatePassphrase,
} from "./ui";

type Task = { kind: "add"; found?: LocationItem } | { kind: "change" | "remove" | "forget"; found: LocationItem };

const uncheckedWarning = "Anyone between the two can read the sign-in and change what is sent";

const failed = (l: LocationItem, type: string): LocationCondition | undefined =>
  (l.conditions ?? []).find((c) => c.type === type && c.status === "False");

function stateOf(l: LocationItem): { state: "ok" | "error" | "warning" | "idle"; text: string } {
  if (l.unfinished === true) {
    return { state: "warning", text: "Not finished" };
  }
  const away = failed(l, "Reachable");
  if (away !== undefined) {
    return { state: "error", text: `Not reachable since ${dateTime(away.lastTransitionTime)}` };
  }
  const wrong = failed(l, "Ready");
  if (wrong !== undefined) {
    return { state: "error", text: wrong.message ?? "Not ready" };
  }
  if (l.needsSignIn === true) {
    return { state: "warning", text: "Needs a sign-in" };
  }
  return l.conditions === undefined ? { state: "idle", text: "Checking" } : { state: "ok", text: "Ready" };
}

const answers = (l: LocationItem): boolean =>
  (l.conditions ?? []).some((c) => c.type === "Reachable" && c.status === "True");

const inUse = (l: LocationItem): string | undefined =>
  (l.clusters ?? []).length === 0 ? undefined : `Clusters are on it: ${(l.clusters ?? []).join(", ")}`;

export function LocationSection(): JSX.Element {
  const read = usePoll(api.locations, (d: Locations | undefined) =>
    d?.job?.state === "running" ? pollRunning : pollIdle,
  );
  const [task, setTask] = useState<Task>();
  const done = (): void => {
    setTask(undefined);
    void read.reload();
  };
  const close = (): void => setTask(undefined);
  return (
    <div className="box">
      <h3>Further Proxmox VE</h3>
      <ReadSection read={read}>
        {(data) => (
          <>
            {data.locations.length > 0 && <LocationTable items={data.locations} job={data.job} onTask={setTask} />}
            {data.job !== null && data.job !== undefined && <LocationRun job={data.job} />}
            <div className="actions">
              <GateButton
                reason={data.job?.state === "running" ? "A change is under way." : undefined}
                onClick={() => setTask({ kind: "add" })}
              >
                Add Proxmox VE…
              </GateButton>
            </div>
          </>
        )}
      </ReadSection>
      {task?.kind === "add" && <AddDialog found={task.found} onClose={close} onStarted={done} />}
      {task?.kind === "change" && <ChangeDialog found={task.found} onClose={close} onStarted={done} />}
      {task?.kind === "remove" && <RemoveDialog found={task.found} onClose={close} onStarted={done} />}
      {task?.kind === "forget" && <ForgetDialog found={task.found} onClose={close} onStarted={done} />}
    </div>
  );
}

function LocationTable({
  items,
  job,
  onTask,
}: {
  items: LocationItem[];
  job: Job | null | undefined;
  onTask: (t: Task) => void;
}): JSX.Element {
  const busy = job?.state === "running" ? "A change is under way." : undefined;
  return (
    <div className="scroll">
      <table className="grid stack-wide">
        <thead>
          <tr>
            <th>Name</th>
            <th>Address</th>
            <th>State</th>
            <th>Clusters</th>
            <th>
              <span className="visually-hidden">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {items
            .filter((l) => l.id !== firstLocation)
            .map((l) => {
              const { state, text } = stateOf(l);
              const name = filled(l.displayName) ? l.displayName : l.id;
              return (
                <tr key={l.id}>
                  <td>{name}</td>
                  <td data-label="Address">{l.url}</td>
                  <td data-label="State">
                    <Status state={state} text={text} />
                  </td>
                  <td data-label="Clusters">{(l.clusters ?? []).join(", ")}</td>
                  <td className="row-action">
                    {l.unfinished === true ? (
                      <GateButton
                        reason={busy}
                        ariaLabel={`Finish ${name}`}
                        onClick={() => onTask({ kind: "add", found: l })}
                      >
                        Finish…
                      </GateButton>
                    ) : (
                      <GateButton
                        reason={busy}
                        ariaLabel={`Change ${name}`}
                        onClick={() => onTask({ kind: "change", found: l })}
                      >
                        Change…
                      </GateButton>
                    )}
                    <GateButton
                      reason={busy ?? inUse(l)}
                      ariaLabel={`Remove ${name}`}
                      onClick={() => onTask({ kind: "remove", found: l })}
                    >
                      Remove…
                    </GateButton>
                    <GateButton
                      reason={busy ?? (answers(l) ? "It still answers: remove it instead." : undefined)}
                      ariaLabel={`Forget ${name}`}
                      onClick={() => onTask({ kind: "forget", found: l })}
                    >
                      Forget…
                    </GateButton>
                  </td>
                </tr>
              );
            })}
        </tbody>
      </table>
    </div>
  );
}

function LocationRun({ job }: { job: Job }): JSX.Element | null {
  const left = job.leftBehind ?? [];
  if (job.state === "succeeded" && left.length === 0) {
    return null;
  }
  return (
    <>
      {job.state !== "succeeded" && <RunStages label="Proxmox VE steps" stages={job.stages ?? []} />}
      <ErrorBox message={job.error} />
      {left.length > 0 && (
        <div className="warning">
          Left on that Proxmox VE:
          <ul>
            {left.map((what) => (
              <li key={what}>{what}</li>
            ))}
          </ul>
        </div>
      )}
    </>
  );
}

interface Run {
  busy: boolean;
  error: string | undefined;
  run: (action: () => Promise<void>) => void;
}

function useRun(): Run {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const run = (action: () => Promise<void>): void => {
    async function go(): Promise<void> {
      setBusy(true);
      setError(undefined);
      try {
        await action();
      } catch (err) {
        setError(errorMessage(err));
      }
      setBusy(false);
    }
    if (!busy) {
      void go();
    }
  };
  return { busy, error, run };
}

const signedIn = (s: LocationSignIn): boolean => filled(s.token) || (filled(s.username) && filled(s.password));

function SignInFields({
  value,
  optional = false,
  onChange,
}: {
  value: LocationSignIn;
  optional?: boolean;
  onChange: (v: LocationSignIn) => void;
}): JSX.Element {
  const [token, setToken] = useState(false);
  const field = (
    key: keyof LocationSignIn,
    { label, type = "text", hint }: { label: string; type?: string; hint?: string },
  ): JSX.Element => (
    <Field label={label} hint={hint}>
      {(id) => (
        <input
          id={id}
          type={type}
          autoComplete="off"
          value={value[key] ?? ""}
          onChange={(e) => onChange({ ...value, [key]: e.target.value })}
        />
      )}
    </Field>
  );
  return (
    <>
      <Field
        label="Sign in with"
        hint={optional ? "Needed only to make its accounts again" : "Used for this run, not kept"}
      >
        {(id) => (
          <select
            id={id}
            value={token ? "token" : "password"}
            onChange={(e) => {
              setToken(e.target.value === "token");
              onChange({});
            }}
          >
            <option value="password">Administrator sign-in</option>
            <option value="token">API token</option>
          </select>
        )}
      </Field>
      {token ? (
        field("token", { label: "API token", type: "password" })
      ) : (
        <>
          {field("username", { label: "User", hint: "Such as root@pam" })}
          {field("password", { label: "Password", type: "password" })}
          {field("code", { label: "One-time code", hint: "If the user has two factors" })}
        </>
      )}
    </>
  );
}

interface Trust {
  found: LocationCertificate | undefined;
  confirmed: boolean;
  unchecked: boolean;
}

const noTrust: Trust = { found: undefined, confirmed: false, unchecked: false };

const trustOf = (t: Trust): Pick<LocationRequest, "caCertificate" | "insecure"> => {
  if (t.unchecked) {
    return { insecure: true };
  }
  return t.confirmed && t.found?.ca !== undefined ? { caCertificate: t.found.ca } : {};
};

const untrusted = (t: Trust): boolean => t.found !== undefined && !t.found.trusted;

function TrustFields({ trust, onChange }: { trust: Trust; onChange: (t: Trust) => void }): JSX.Element | null {
  if (!untrusted(trust)) {
    return null;
  }
  return (
    <>
      <div className="warning">
        <p>
          This computer does not know who signed its certificate. Compare the fingerprint with the one on that server.
        </p>
        <p>{trust.found?.subject}</p>
        <p className="key fingerprint">{trust.found?.fingerprint}</p>
      </div>
      <label className="check">
        <input
          type="checkbox"
          checked={trust.confirmed}
          onChange={(e) => onChange({ ...trust, confirmed: e.target.checked, unchecked: false })}
        />
        The fingerprint matches
      </label>
      <label className="check">
        <input
          type="checkbox"
          checked={trust.unchecked}
          onChange={(e) => onChange({ ...trust, unchecked: e.target.checked, confirmed: false })}
        />
        Skip certificate check
      </label>
      {trust.unchecked && <div className="warning">{uncheckedWarning}</div>}
    </>
  );
}

const trustProblem = (t: Trust): string | undefined =>
  untrusted(t) && !t.confirmed && !t.unchecked ? "Confirm the fingerprint." : undefined;

function PassphraseField({ value, onChange }: { value: string; onChange: (v: string) => void }): JSX.Element | null {
  if (!useStatePassphrase()) {
    return null;
  }
  return (
    <Field label="State passphrase">
      {(id) => (
        <input
          id={id}
          type="password"
          autoComplete="current-password"
          value={value}
          onChange={(e) => onChange(e.target.value)}
        />
      )}
    </Field>
  );
}

interface DialogProps {
  onClose: () => void;
  onStarted: () => void;
}

function AddDialog({ found, onClose, onStarted }: DialogProps & { found: LocationItem | undefined }): JSX.Element {
  const [url, setURL] = useState(found?.url ?? "");
  const [signIn, setSignIn] = useState<LocationSignIn>({});
  const [trust, setTrust] = useState(noTrust);
  const [form, setForm] = useState<LocationForm>();
  const [edited, setEdited] = useState<LocationRequest>({});
  const [passphrase, setPassphrase] = useState("");
  const ask = useStatePassphrase();
  const { busy, error, run } = useRun();
  const where: LocationRequest = { url, signIn, ...trustOf(trust), ...(found === undefined ? {} : { id: found.id }) };
  const next = (): void =>
    run(async () => {
      if (trust.found === undefined) {
        const certificate = await api.locationCertificate(url);
        setTrust({ ...noTrust, found: certificate });
        if (!certificate.trusted) {
          return;
        }
      }
      const read = await api.locationForm(where);
      setForm(read);
      setEdited(read.answers);
    });
  const add = (): void =>
    run(async () => {
      await api.addLocation({ ...edited, ...where, id: edited.id ?? "", handle: form?.handle ?? "", passphrase });
      onStarted();
    });
  let problem = !filled(url) || !signedIn(signIn) ? "Enter the address and the sign-in." : trustProblem(trust);
  if (form !== undefined) {
    problem = passphraseMissing(ask, passphrase) ? "Enter the state passphrase." : undefined;
  }
  return (
    <Dialog
      title={found === undefined ? "Add Proxmox VE" : `Finish ${found.displayName}`}
      onClose={onClose}
      onSubmit={() => {
        if (problem === undefined) {
          (form === undefined ? next : add)();
        }
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} problem={problem}>
            {form === undefined ? "Next" : "Add"}
          </Submit>
        </>
      }
    >
      {form === undefined ? (
        <>
          <Field label="Address" hint="Such as https://pve2.example.com:8006">
            {(id) => (
              <input
                id={id}
                type="url"
                value={url}
                onChange={(e) => {
                  setURL(e.target.value);
                  setTrust(noTrust);
                }}
              />
            )}
          </Field>
          <SignInFields value={signIn} onChange={setSignIn} />
          <TrustFields trust={trust} onChange={setTrust} />
          <p className="hint">Unmanaged while the first Proxmox VE is down</p>
          <p className="hint">Keep etcd backups off the first Proxmox VE</p>
        </>
      ) : (
        <>
          <AnswerFields form={form} value={edited} onChange={setEdited} />
          <PassphraseField value={passphrase} onChange={setPassphrase} />
        </>
      )}
      <ErrorBox message={error} />
    </Dialog>
  );
}

function PickList({
  label,
  offered,
  chosen,
  onChange,
}: {
  label: string;
  offered: string[];
  chosen: string[];
  onChange: (v: string[]) => void;
}): JSX.Element {
  return (
    <fieldset className="choices">
      <legend>{label}</legend>
      {offered.map((name) => (
        <label className="check" key={name}>
          <input
            type="checkbox"
            checked={chosen.includes(name)}
            onChange={(e) => onChange(offered.filter((o) => (o === name ? e.target.checked : chosen.includes(o))))}
          />
          {name}
        </label>
      ))}
    </fieldset>
  );
}

function AnswerFields({
  form,
  value,
  onChange,
}: {
  form: LocationForm;
  value: LocationRequest;
  onChange: (v: LocationRequest) => void;
}): JSX.Element {
  const [dns, setDNS] = useState((value.dnsServers ?? []).join(", "));
  const text = (key: "id" | "displayName" | "gateway", label: string, hint?: string): JSX.Element => (
    <Field label={label} hint={hint}>
      {(id) => (
        <input id={id} value={value[key] ?? ""} onChange={(e) => onChange({ ...value, [key]: e.target.value })} />
      )}
    </Field>
  );
  const range = value.vmidRange ?? { start: 0, end: 0 };
  const bound = (key: "start" | "end", label: string): JSX.Element => (
    <Field label={label}>
      {(id) => (
        <input
          id={id}
          type="number"
          value={range[key]}
          onChange={(e) => onChange({ ...value, vmidRange: { ...range, [key]: Number(e.target.value) } })}
        />
      )}
    </Field>
  );
  return (
    <>
      {text("displayName", "Name")}
      {text("id", "ID", "2 to 32 of a-z, 0-9 and -, fixed once added")}
      <PickList
        label="Storages for VM disks"
        offered={form.storages ?? []}
        chosen={value.storages ?? []}
        onChange={(storages) => onChange({ ...value, storages })}
      />
      <Field label="Storage for cloud-init images">
        {(id) => (
          <select
            id={id}
            value={value.bootstrapStorage ?? ""}
            onChange={(e) => onChange({ ...value, bootstrapStorage: e.target.value })}
          >
            <option value="" disabled>
              Choose…
            </option>
            {(form.bootstrapStorages ?? []).map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
          </select>
        )}
      </Field>
      <PickList
        label="Bridges"
        offered={form.bridges ?? []}
        chosen={value.bridges ?? []}
        onChange={(bridges) => onChange({ ...value, bridges })}
      />
      {text("gateway", "Gateway")}
      <Field label="DNS servers">
        {(id) => (
          <input
            id={id}
            value={dns}
            onChange={(e) => {
              setDNS(e.target.value);
              onChange({ ...value, dnsServers: e.target.value.split(/[\s,]+/u).filter(Boolean) });
            }}
          />
        )}
      </Field>
      {bound("start", "First VM ID")}
      {bound("end", "Last VM ID")}
      {(form.makes ?? []).length > 0 && (
        <details className="detail">
          <summary>What it makes there</summary>
          <ul className="detail-text">
            {(form.makes ?? []).map((what) => (
              <li key={what}>{what}</li>
            ))}
          </ul>
        </details>
      )}
      {filled(form.note) && <p className="hint">{form.note}</p>}
    </>
  );
}

function ChangeDialog({ found, onClose, onStarted }: DialogProps & { found: LocationItem }): JSX.Element {
  const [displayName, setDisplayName] = useState(found.displayName);
  const [url, setURL] = useState(found.url);
  const [signIn, setSignIn] = useState<LocationSignIn>({});
  const [trust, setTrust] = useState(noTrust);
  const [passphrase, setPassphrase] = useState("");
  const ask = useStatePassphrase();
  const { busy, error, run } = useRun();
  const moved = url !== found.url;
  const change = (): void =>
    run(async () => {
      if (moved && trust.found === undefined) {
        const certificate = await api.locationCertificate(url);
        setTrust({ ...noTrust, found: certificate });
        if (!certificate.trusted) {
          return;
        }
      }
      await api.changeLocation(found.id, { displayName, url, ...trustOf(trust), signIn, passphrase });
      onStarted();
    });
  let problem = trustProblem(trust);
  if (signedIn(signIn) && passphraseMissing(ask, passphrase)) {
    problem = "Enter the state passphrase.";
  }
  if (!moved && displayName === found.displayName && !signedIn(signIn)) {
    problem = "Nothing has changed yet.";
  }
  return (
    <Dialog
      title={`Change ${found.displayName}`}
      onClose={onClose}
      onSubmit={() => {
        if (problem === undefined) {
          change();
        }
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit busy={busy} problem={problem}>
            Change
          </Submit>
        </>
      }
    >
      <Field label="Name">
        {(id) => <input id={id} value={displayName} onChange={(e) => setDisplayName(e.target.value)} />}
      </Field>
      <Field label="Address">
        {(id) => (
          <input
            id={id}
            type="url"
            value={url}
            onChange={(e) => {
              setURL(e.target.value);
              setTrust(noTrust);
            }}
          />
        )}
      </Field>
      <TrustFields trust={trust} onChange={setTrust} />
      <SignInFields value={signIn} optional onChange={setSignIn} />
      {signedIn(signIn) && <PassphraseField value={passphrase} onChange={setPassphrase} />}
      <ErrorBox message={error} />
    </Dialog>
  );
}

function RemoveDialog({ found, onClose, onStarted }: DialogProps & { found: LocationItem }): JSX.Element {
  const [signIn, setSignIn] = useState<LocationSignIn>({});
  const [templates, setTemplates] = useState(false);
  const [passphrase, setPassphrase] = useState("");
  const { busy, error, run } = useRun();
  const remove = (): void =>
    run(async () => {
      await api.removeLocation(found.id, { signIn, templates, passphrase });
      onStarted();
    });
  return (
    <Dialog
      title={`Remove ${found.displayName}`}
      onClose={onClose}
      onSubmit={remove}
      consequence="Kubehenge's users, roles and pools there are removed"
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="danger" disabled={busy}>
            Remove
          </button>
        </>
      }
    >
      <SignInFields value={signIn} onChange={setSignIn} />
      <label className="check">
        <input type="checkbox" checked={templates} onChange={(e) => setTemplates(e.target.checked)} />
        Delete the templates too
      </label>
      <PassphraseField value={passphrase} onChange={setPassphrase} />
      <ErrorBox message={error} />
    </Dialog>
  );
}

function ForgetDialog({ found, onClose, onStarted }: DialogProps & { found: LocationItem }): JSX.Element {
  const { busy, error, run } = useRun();
  const forget = (): void =>
    run(async () => {
      await api.forgetLocation(found.id, {});
      onStarted();
    });
  return (
    <Dialog
      title={`Forget ${found.displayName}`}
      onClose={onClose}
      onSubmit={forget}
      consequence="Nothing there is removed. What is left is listed afterwards"
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="danger" disabled={busy}>
            Forget
          </button>
        </>
      }
    >
      <p>For a Proxmox VE that is gone for good.</p>
      <ErrorBox message={error} />
    </Dialog>
  );
}
