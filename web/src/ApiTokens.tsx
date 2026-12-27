import { Fragment, useState, type JSX, type ReactNode } from "react";

import { api } from "./api";
import { docsHome } from "./cluster-paths";
import type { ApiToken, CreatedApiToken } from "./types";
import {
  Copy,
  Dialog,
  ErrorBox,
  Field,
  ReadSection,
  dateOnly,
  errorMessage,
  filled,
  pollIdle,
  typedNumber,
  usePoll,
} from "./ui";

// What Proxmox VE accepts of a token's name, and the longest expiry the interface sets.
const namePattern = /^[A-Za-z][A-Za-z0-9._-]+$/u;
const maxDays = 3650;
const dayMs = 86_400_000;

/** The line that signs the kubehenge command in with a token. */
export const loginLine = (token: CreatedApiToken): string =>
  `KUBEHENGE_PROXMOX_TOKEN='${token.id}=${token.secret}' kubehenge login ${window.location.origin}`;

/** ApiTokens lists the signed-in user's own Proxmox VE API tokens, makes new ones and revokes them. */
export function ApiTokens({ embedded = false }: { embedded?: boolean }): JSX.Element {
  const read = usePoll(api.apiTokens, pollIdle);
  const [creating, setCreating] = useState<number>();
  const [made, setMade] = useState<CreatedApiToken>();
  const [revoking, setRevoking] = useState<ApiToken>();
  const Frame = embedded ? Fragment : PageFrame;
  return (
    <Frame>
      <section className="panel">
        <div className="box">
          <ReadSection read={read}>
            {(data) => (
              <>
                {data.tokens.length > 0 && (
                  <div className="scroll">
                    <table className="grid stack-wide">
                      <thead>
                        <tr>
                          <th>Name</th>
                          <th>Comment</th>
                          <th>Expires</th>
                          <th>Privileges</th>
                          <th>
                            <span className="visually-hidden">Actions</span>
                          </th>
                        </tr>
                      </thead>
                      <tbody>
                        {data.tokens.map((t) => (
                          <tr key={t.name}>
                            <td>{t.name}</td>
                            <td data-label="Comment">{t.comment ?? ""}</td>
                            <td data-label="Expires">{filled(t.expires) ? dateOnly(t.expires) : "Never"}</td>
                            <td data-label="Privileges">{t.privsep ? "Own" : "Same as user"}</td>
                            <td className="row-action">
                              <button
                                type="button"
                                aria-label={`Revoke ${t.name}`}
                                disabled={filled(data.readOnly)}
                                onClick={() => setRevoking(t)}
                              >
                                Revoke
                              </button>
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )}
                <div className={data.tokens.length === 0 ? "state-row" : "actions"}>
                  {data.tokens.length === 0 && (
                    <>
                      <span>No tokens yet</span>
                      <span className="muted">For scripts and CI</span>
                    </>
                  )}
                  <button
                    type="button"
                    className="primary"
                    disabled={filled(data.readOnly)}
                    onClick={() => setCreating(Date.now())}
                  >
                    Create token…
                  </button>
                  {filled(data.readOnly) && <span className="action-reason">{data.readOnly}</span>}
                </div>
              </>
            )}
          </ReadSection>
        </div>
      </section>
      {creating !== undefined && (
        <CreateDialog
          opened={creating}
          onClose={() => setCreating(undefined)}
          onMade={(t) => {
            setCreating(undefined);
            setMade(t);
            void read.reload();
          }}
        />
      )}
      {made !== undefined && <SecretDialog token={made} onClose={() => setMade(undefined)} />}
      {revoking !== undefined && (
        <RevokeDialog
          token={revoking}
          onClose={() => setRevoking(undefined)}
          onRevoked={() => {
            setRevoking(undefined);
            void read.reload();
          }}
        />
      )}
    </Frame>
  );
}

/** PageFrame is the page of API tokens for a user who has no Administration. */
function PageFrame({ children }: { children: ReactNode }): JSX.Element {
  return (
    <section className="page">
      <div className="page-head">
        <div className="page-title">
          <h2>API tokens</h2>
        </div>
      </div>
      {children}
    </section>
  );
}

function CreateDialog({
  opened,
  onClose,
  onMade,
}: {
  opened: number;
  onClose: () => void;
  onMade: (t: CreatedApiToken) => void;
}): JSX.Element {
  const [name, setName] = useState("");
  const [days, setDays] = useState("365");
  const [comment, setComment] = useState("");
  const [never, setNever] = useState(false);
  const [separate, setSeparate] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const expire = never || days.trim() === "" ? 0 : typedNumber(days);
  const problems = {
    name: name !== "" && (name.length < 2 || !namePattern.test(name)) ? "Letters, digits, dots, dashes" : undefined,
    days: Number.isInteger(expire) && expire >= 0 && expire <= maxDays ? undefined : `0 to ${maxDays}`,
  };
  const make = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      onMade(await api.createApiToken({ name, comment: comment.trim(), expireDays: expire, privsep: separate }));
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <Dialog
      title="Create API token"
      onClose={onClose}
      onSubmit={() => {
        void make();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button
            type="submit"
            className="primary"
            disabled={busy || name === "" || problems.name !== undefined || problems.days !== undefined}
          >
            Create
          </button>
        </>
      }
    >
      <Field label="Name" error={problems.name}>
        {(id) => <input id={id} value={name} autoComplete="off" onChange={(e) => setName(e.target.value)} />}
      </Field>
      <Field
        label="Expires in days"
        hint={expire > 0 && problems.days === undefined ? `Until ${dateOnly(opened + expire * dayMs)}` : undefined}
        error={problems.days}
      >
        {(id) => (
          <input id={id} inputMode="numeric" value={days} disabled={never} onChange={(e) => setDays(e.target.value)} />
        )}
      </Field>
      <label className="check">
        <input type="checkbox" checked={never} onChange={(e) => setNever(e.target.checked)} /> Never expires
      </label>
      <Field label="Comment">
        {(id) => <input id={id} value={comment} onChange={(e) => setComment(e.target.value)} />}
      </Field>
      <fieldset className="choices">
        <legend>Rights</legend>
        <label className="check">
          <input type="radio" name="rights" checked={!separate} onChange={() => setSeparate(false)} /> Same rights as me
        </label>
        <label className="check">
          <input type="radio" name="rights" checked={separate} onChange={() => setSeparate(true)} /> Own rights
        </label>
      </fieldset>
      {separate && (
        <p className="muted">
          Starts with no rights. Grant{" "}
          <a href={`${docsHome}/clusters#who-may-do-what`} target="_blank" rel="noreferrer">
            the privileges needed
          </a>{" "}
          under Datacenter, Permissions.
        </p>
      )}
      <ErrorBox message={error} />
    </Dialog>
  );
}

// SecretDialog shows the secret once, with what uses it.
function SecretDialog({ token, onClose }: { token: CreatedApiToken; onClose: () => void }): JSX.Element {
  const line = loginLine(token);
  return (
    <Dialog
      title={`Token ${token.id}`}
      onClose={onClose}
      actions={
        <button type="button" className="primary" onClick={onClose}>
          Done
        </button>
      }
    >
      <p>The secret shows once.</p>
      <code className="command">{token.secret}</code>
      <div className="fault-actions">
        <Copy text={token.secret} label="Copy secret" />
      </div>
      <p>Sign in the command line with</p>
      <code className="command">{line}</code>
      <div className="fault-actions">
        <Copy text={line} label="Copy command" />
      </div>
      {token.privsep && (
        <p>
          Grant it roles under Datacenter, Permissions, API Token Permissions in Proxmox VE. Grant only what you hold.
        </p>
      )}
    </Dialog>
  );
}

function RevokeDialog({
  token,
  onClose,
  onRevoked,
}: {
  token: ApiToken;
  onClose: () => void;
  onRevoked: () => void;
}): JSX.Element {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const revoke = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await api.revokeApiToken(token.name);
      onRevoked();
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <Dialog
      title={`Revoke token ${token.name}`}
      onClose={onClose}
      onSubmit={() => {
        void revoke();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="danger" disabled={busy}>
            Revoke
          </button>
        </>
      }
    >
      <p>Whatever signs in with it stops working.</p>
      <ErrorBox message={error} />
    </Dialog>
  );
}
