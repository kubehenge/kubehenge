import { useState, type JSX } from "react";

import { api } from "./api";
import { Submit } from "./blocked";
import { CredentialField } from "./CredentialField";
import { told } from "./live";
import { oidcProviders } from "./OIDCProviders";
import type { Cluster } from "./types";
import {
  Dialog,
  ErrorBox,
  Field,
  Info,
  errorMessage,
  filled,
  pollIdle,
  stageLabel,
  useChange,
  useSwitched,
  usePoll,
} from "./ui";
import { flag, oneOf, record, text, texts } from "./values";

/** The engines a cluster chooses from, by their names in its gitops variable; "" is none. */
export const engines = ["", "argocd", "flux"] as const;
export type Engine = (typeof engines)[number];
export const repoAuths = ["none", "deployKey", "token", "existingSecret"] as const;
export type RepoAuth = (typeof repoAuths)[number];
export const clientSecrets = ["none", "stored", "existingSecret"] as const;
export type ClientSecret = (typeof clientSecrets)[number];

/** A cluster's gitops variable as the interface edits it. */
export interface GitOpsChoice {
  engine: Engine;
  url: string;
  revision: string;
  path: string;
  auth: RepoAuth;
  existingSecret: string;
  knownHosts: string;
  // PEM, for an https:// repository whose certificate the usual authorities do not sign.
  caBundle: string;
  hostname: string;
  admins: string;
  clientSecret: ClientSecret;
  clientSecretName: string;
  ui: boolean;
}

export const newGitOps = (): GitOpsChoice => ({
  engine: "",
  url: "",
  revision: "main",
  path: ".",
  auth: "none",
  existingSecret: "",
  knownHosts: "",
  caBundle: "",
  hostname: "",
  admins: "",
  clientSecret: "none",
  clientSecretName: "",
  ui: false,
});

// engineOf is the engine a switched-on variable names, Argo CD unless it is Flux, as the schema's default.
const engineOf = (e: string | undefined): Engine => (e === "flux" ? "flux" : "argocd");

export function gitOpsOf(v: unknown): GitOpsChoice {
  const r = record(v);
  const repo = record(r["repository"]);
  const signIn = record(r["signIn"]);
  const engine = text(r["engine"]);
  const auth = text(r["auth"]);
  const secret = text(signIn["clientSecret"]);
  return {
    engine: flag(r["enabled"]) === true ? engineOf(engine) : "",
    url: text(repo["url"]) ?? "",
    revision: text(repo["revision"]) ?? "main",
    path: text(repo["path"]) ?? ".",
    auth: oneOf(repoAuths, auth) ? auth : "none",
    existingSecret: text(r["existingSecret"]) ?? "",
    knownHosts: text(r["knownHosts"]) ?? "",
    caBundle: text(repo["caBundle"]) ?? "",
    hostname: text(r["hostname"]) ?? "",
    admins: (texts(r["admins"]) ?? []).join("\n"),
    clientSecret: oneOf(clientSecrets, secret) ? secret : "none",
    clientSecretName: text(signIn["existingSecret"]) ?? "",
    ui: flag(r["ui"]) === true,
  };
}

/**
 * gitOpsVariable is the variable a choice sets: undefined for none, or with held, what the cluster
 * had, switched off and kept for switching on again.
 */
export function gitOpsVariable(g: GitOpsChoice, held?: Record<string, unknown>): Record<string, unknown> | undefined {
  if (g.engine === "") {
    return held === undefined ? undefined : { ...held, enabled: false };
  }
  const repository: Record<string, unknown> = {
    url: g.url.trim(),
    revision: g.revision.trim() || "main",
    path: g.path.trim() || ".",
  };
  if (g.url.trim().startsWith("https://") && filled(g.caBundle.trim())) {
    repository["caBundle"] = `${g.caBundle.trim()}\n`;
  }
  const v: Record<string, unknown> = { enabled: true, engine: g.engine, repository, auth: g.auth };
  if (g.auth === "existingSecret") {
    v["existingSecret"] = g.existingSecret.trim();
  }
  if (g.url.startsWith("ssh://") && filled(g.knownHosts.trim())) {
    v["knownHosts"] = `${g.knownHosts.trim()}\n`;
  }
  if (filled(g.hostname)) {
    v["hostname"] = g.hostname;
  }
  const admins = g.admins
    .split("\n")
    .map((x) => x.trim())
    .filter(Boolean);
  if (g.engine === "argocd" && admins.length > 0) {
    v["admins"] = admins;
  }
  const signIn: Record<string, unknown> = { clientSecret: g.clientSecret };
  if (g.clientSecret === "existingSecret") {
    signIn["existingSecret"] = g.clientSecretName.trim();
  }
  v["signIn"] = signIn;
  if (g.engine === "flux" && g.ui) {
    v["ui"] = true;
  }
  return v;
}

const engineName = (e: Engine): string => (e === "flux" ? "Flux" : "Argo CD");

/** gitOpsText says in a line which engine syncs the cluster, from where. */
export function gitOpsText(g: GitOpsChoice): string {
  if (g.engine === "") {
    return "Off";
  }
  const at = g.path === "." || g.path === "" ? "" : `, ${g.path}`;
  const web = filled(g.hostname) && (g.engine === "argocd" || g.ui) ? `, served at ${g.hostname}` : "";
  return `${engineName(g.engine)} from ${g.url} (${g.revision}${at})${web}`;
}

/** The fields of a GitOps choice a problem belongs to. */
export const gitOpsFields = [
  "url",
  "revision",
  "path",
  "existingSecret",
  "knownHosts",
  "caBundle",
  "admins",
  "clientSecretName",
  "ui",
] as const;
export type GitOpsField = (typeof gitOpsFields)[number];

// The schema's limit on the repository's caBundle, in characters, with its closing newline.
const maxCABundle = 65_536;

// git check-ref-format's rules for a branch or tag name, as the chart holds the variable to them.
const revisionPattern = /^[^\p{Cc} ~^:?*[\\]+$/u;
const revisionRefused = /(?:^|\/)\.|\.lock(?:\/|$)|\.\.|\/\/|@\{|^\/|[/.]$|^@$/u;
const pathPattern = /^\P{Cc}+$/u;

// urlProblem says what is wrong with the repository's URL, for the way it is read.
function urlProblem(g: GitOpsChoice): string | undefined {
  const url = g.url.trim();
  if (!/^(?:https|ssh):\/\/\S+$/u.test(url)) {
    return "Enter an https:// or ssh:// URL";
  }
  if (/^https:\/\/[^/]*@/u.test(url)) {
    return "Take the token out of the URL and choose Token access";
  }
  if (g.auth === "deployKey" && !url.startsWith("ssh://")) {
    return "A deploy key needs an ssh:// URL";
  }
  if ((g.auth === "none" || g.auth === "token") && !url.startsWith("https://")) {
    return "This access needs an https:// URL";
  }
  return undefined;
}

// caBundleProblem says what is wrong with the certificate authority of an https:// repository.
function caBundleProblem(g: GitOpsChoice): string | undefined {
  const ca = g.caBundle.trim();
  if (!g.url.trim().startsWith("https://") || !filled(ca)) {
    return undefined;
  }
  if (ca.includes("PRIVATE KEY")) {
    return "Paste certificates only, no private key";
  }
  if (!ca.includes("-----BEGIN CERTIFICATE-----")) {
    return "Paste one or more PEM certificates";
  }
  if (ca.length >= maxCABundle) {
    return "At most 64 KiB";
  }
  return g.engine === "flux" && g.auth === "existingSecret"
    ? "Flux reads ca.crt from your Secret. Add the certificate there"
    : undefined;
}

const goodRevision = (s: string): boolean => revisionPattern.test(s) && !revisionRefused.test(s);
const goodPath = (s: string): boolean => pathPattern.test(s) && !/(?:^|\/)\.\.(?:\/|$)/u.test(s);

/** gitOpsProblems says, by field, what is wrong with a choice. The server checks the same. */
export function gitOpsProblems(g: GitOpsChoice): Partial<Record<GitOpsField, string>> {
  const p: Partial<Record<GitOpsField, string>> = {};
  if (g.engine === "") {
    return p;
  }
  const url = urlProblem(g);
  if (url !== undefined) {
    p.url = url;
  }
  if (!goodRevision(g.revision.trim() || "main")) {
    p.revision = "Enter a branch or ref, such as main";
  }
  if (!goodPath(g.path.trim() || ".")) {
    p.path = "Enter a directory in the repository, such as clusters/web";
  }
  if (g.auth === "existingSecret" && !filled(g.existingSecret.trim())) {
    p.existingSecret = "Enter the Secret's name";
  }
  const ca = caBundleProblem(g);
  if (ca !== undefined) {
    p.caBundle = ca;
  }
  if (g.clientSecret === "existingSecret" && !filled(g.clientSecretName.trim())) {
    p.clientSecretName = "Enter the Secret's name";
  }
  if (g.engine === "flux" && g.ui) {
    const missing = [
      ...(filled(g.hostname) ? [] : ["a host name"]),
      ...(g.clientSecret === "none" ? ["a client secret"] : []),
    ];
    if (missing.length > 0) {
      p.ui = `Flux's web interface needs ${missing.join(" and ")}`;
    }
  }
  return p;
}

const engineOptions: { value: Engine; label: string }[] = [
  { value: "", label: "Off" },
  { value: "argocd", label: "Argo CD (recommended)" },
  { value: "flux", label: "Flux" },
];

const authOptions: { value: RepoAuth; label: string }[] = [
  { value: "none", label: "Public over HTTPS" },
  { value: "deployKey", label: "Deploy key over SSH" },
  { value: "token", label: "Token over HTTPS" },
  { value: "existingSecret", label: "Existing Secret" },
];

const clientSecretOptions: { value: ClientSecret; label: string }[] = [
  { value: "none", label: "None, PKCE (recommended)" },
  { value: "stored", label: "Stored in Kubehenge" },
  { value: "existingSecret", label: "Existing Secret" },
];

const gitOpsInfo =
  "Syncs the cluster with a directory of a Git repository. Switching off leaves deployed workloads running.";

/** gitOpsTrustHint names the privilege that choosing a repository needs, and why. */
export const gitOpsTrustHint = "Choosing a repository needs Sys.Modify: its contents run cluster-wide";

const authInfo: Partial<Record<RepoAuth, string>> = {
  deployKey: "The cluster's options show the key to add to the repository, read-only.",
  token: "A read-only token, entered in the cluster's options. The cluster waits for it.",
};

const secretInfo = (engine: Engine): string =>
  engine === "flux"
    ? "A Secret in flux-system with identity and known_hosts, or username and password."
    : "A Secret in argocd labelled argocd.argoproj.io/secret-type=repository, for this URL.";

const noProblems: Partial<Record<GitOpsField, string>> = {};

/** GitOpsFields chooses the engine, the repository and how the web interface signs in. */
export function GitOpsFields({
  value: g,
  onChange,
  problems = noProblems,
  locked = false,
}: {
  value: GitOpsChoice;
  onChange: (g: GitOpsChoice) => void;
  problems?: Partial<Record<GitOpsField, string | undefined>>;
  /** Only switching off is open, without the right to choose a repository. */
  locked?: boolean;
}): JSX.Element {
  const set = <K extends keyof GitOpsChoice>(k: K, v: GitOpsChoice[K]): void => onChange({ ...g, [k]: v });
  const on = g.engine !== "";
  return (
    <>
      <Field label="GitOps" info={gitOpsInfo}>
        {(id) => (
          <select
            id={id}
            value={g.engine}
            onChange={(e) => {
              const v = e.target.value;
              if (oneOf(engines, v)) {
                set("engine", v);
              }
            }}
          >
            {engineOptions.map((o) => (
              <option key={o.value} value={o.value} disabled={locked && o.value !== "" && o.value !== g.engine}>
                {o.label}
              </option>
            ))}
          </select>
        )}
      </Field>
      {on && (
        <fieldset className="group" disabled={locked}>
          <legend>Repository</legend>
          <Field label="URL" hint="https://host/path or ssh://user@host/path" error={problems.url}>
            {(id) => (
              <input id={id} spellCheck={false} value={g.url} onChange={(e) => set("url", e.target.value.trim())} />
            )}
          </Field>
          <Field label="Branch or ref" hint="Such as main or refs/tags/v1" error={problems.revision}>
            {(id) => (
              <input
                id={id}
                spellCheck={false}
                value={g.revision}
                onChange={(e) => set("revision", e.target.value.trim())}
              />
            )}
          </Field>
          <Field label="Path" hint="Such as clusters/web" error={problems.path}>
            {(id) => (
              <input id={id} spellCheck={false} value={g.path} onChange={(e) => set("path", e.target.value.trim())} />
            )}
          </Field>
          <Field label="Access" info={authInfo[g.auth]}>
            {(id) => (
              <select
                id={id}
                value={g.auth}
                onChange={(e) => {
                  const v = e.target.value;
                  if (oneOf(repoAuths, v)) {
                    set("auth", v);
                  }
                }}
              >
                {authOptions.map((o) => (
                  <option key={o.value} value={o.value}>
                    {o.label}
                  </option>
                ))}
              </select>
            )}
          </Field>
          {g.auth === "existingSecret" && (
            <Field label="Secret" info={secretInfo(g.engine)} error={problems.existingSecret}>
              {(id) => (
                <input
                  id={id}
                  spellCheck={false}
                  value={g.existingSecret}
                  onChange={(e) => set("existingSecret", e.target.value.trim())}
                />
              )}
            </Field>
          )}
          {g.url.startsWith("https://") && (
            <Field
              label="Certificate authority"
              hint="PEM, for a Git server with its own authority"
              error={problems.caBundle}
            >
              {(id) => (
                <textarea
                  id={id}
                  rows={3}
                  spellCheck={false}
                  value={g.caBundle}
                  onChange={(e) => set("caBundle", e.target.value)}
                />
              )}
            </Field>
          )}
          {g.url.startsWith("ssh://") && (
            <Field
              label="SSH host keys"
              hint="Left empty, Kubehenge reads them from the server"
              error={problems.knownHosts}
            >
              {(id) => (
                <textarea
                  id={id}
                  rows={2}
                  spellCheck={false}
                  value={g.knownHosts}
                  onChange={(e) => set("knownHosts", e.target.value)}
                />
              )}
            </Field>
          )}
        </fieldset>
      )}
      {on && (
        <fieldset className="group" disabled={locked}>
          <legend>Web interface</legend>
          {g.engine === "flux" && (
            <>
              <label className="check">
                <input
                  type="checkbox"
                  checked={g.ui}
                  onChange={(e) => {
                    // Flux's web interface signs in only with a client secret, so a public client
                    // gives way to the stored one.
                    const ui = e.target.checked;
                    onChange({ ...g, ui, clientSecret: ui && g.clientSecret === "none" ? "stored" : g.clientSecret });
                  }}
                />{" "}
                Serve Flux&apos;s web interface
              </label>
              <Info about="Flux's web interface">
                Signed-in users see and manage Flux objects, within their rights. Needs a client secret.
              </Info>
              {filled(problems.ui) && <p className="field-error">{problems.ui}</p>}
            </>
          )}
          {(g.engine === "argocd" || g.ui) && (
            <>
              <Field
                label="Host name"
                info={
                  g.engine === "argocd" ? "Optional. Without one, reach Argo CD with kubectl port-forward." : undefined
                }
              >
                {(id) => <input id={id} value={g.hostname} onChange={(e) => set("hostname", e.target.value.trim())} />}
              </Field>
              {g.engine === "argocd" && (
                <Field
                  label="Admin groups"
                  hint="One per line"
                  info="Groups from the cluster's first identity provider. Its other users have no rights."
                  error={problems.admins}
                >
                  {(id) => (
                    <textarea id={id} rows={3} value={g.admins} onChange={(e) => set("admins", e.target.value)} />
                  )}
                </Field>
              )}
              <Field label="Client secret">
                {(id) => (
                  <select
                    id={id}
                    value={g.clientSecret}
                    onChange={(e) => {
                      const v = e.target.value;
                      if (oneOf(clientSecrets, v)) {
                        set("clientSecret", v);
                      }
                    }}
                  >
                    {clientSecretOptions.map((o) => (
                      <option key={o.value} value={o.value} disabled={o.value === "none" && g.engine === "flux"}>
                        {o.label}
                      </option>
                    ))}
                  </select>
                )}
              </Field>
              {g.clientSecret === "existingSecret" && (
                <Field
                  label="Client secret Secret"
                  info={`A Secret in ${g.engine === "flux" ? "flux-system" : "argocd"} with the key clientSecret${g.engine === "argocd" ? ", labelled app.kubernetes.io/part-of=argocd" : ""}.`}
                  error={problems.clientSecretName}
                >
                  {(id) => (
                    <input
                      id={id}
                      spellCheck={false}
                      value={g.clientSecretName}
                      onChange={(e) => set("clientSecretName", e.target.value.trim())}
                    />
                  )}
                </Field>
              )}
            </>
          )}
        </fieldset>
      )}
    </>
  );
}

/** DeployKey shows what the controller made for the cluster: the key to add and the host keys it trusts. */
function DeployKey({ cluster, auth, url }: { cluster: Cluster; auth: RepoAuth; url: string }): JSX.Element {
  const keys = cluster.gitops;
  const deployKey = keys?.deployKeyUrl === url ? keys.deployKey : undefined;
  return (
    <fieldset className="group">
      <legend>Keys</legend>
      {auth === "deployKey" &&
        (filled(deployKey) ? (
          <DeployKeyPanel cluster={cluster} />
        ) : (
          <p className="muted">{keys?.keyState ?? "Deploy key shown here once saved"}</p>
        ))}
      {url.startsWith("ssh://") &&
        ((keys?.hostKeys ?? []).length > 0 ? (
          <>
            <p className="hint">Trusted host keys</p>
            <ul className="key">
              {keys?.hostKeys?.map((k) => (
                <li key={k}>{k}</li>
              ))}
            </ul>
          </>
        ) : (
          <p className="muted">Host keys shown here once saved</p>
        ))}
    </fieldset>
  );
}

/** NewHostKeys shows the keys the repository's host presents in place of the trusted ones. */
function NewHostKeys({ cluster: c }: { cluster: Cluster }): JSX.Element | null {
  const [busy, setBusy] = useState(false);
  const [trusted, setTrusted] = useState<string>();
  const [error, setError] = useState<string>();
  const shown = c.gitops?.newHostKeys ?? [];
  const trust = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await api.trustHostKey(c.namespace, c.name, shown);
      setTrusted(shown.join("\n"));
    } catch (err) {
      setError(errorMessage(err));
      told();
    } finally {
      setBusy(false);
    }
  };
  if (trusted !== undefined && (shown.length === 0 || shown.join("\n") === trusted)) {
    return <p className="muted">New key trusted</p>;
  }
  if (shown.length === 0) {
    return error === undefined ? null : <ErrorBox message={error} />;
  }
  return (
    <div className="warning">
      <strong>Host key changed</strong>
      {[
        { label: "Old", keys: c.gitops?.hostKeys ?? [] },
        { label: "New", keys: shown },
      ].map(({ label, keys }) => (
        <div key={label}>
          <p className="hint">{label}</p>
          <ul className="key" aria-label={`${label} host keys`}>
            {keys.map((k) => (
              <li key={k}>{k}</li>
            ))}
          </ul>
        </div>
      ))}
      <ErrorBox message={error} />
      <div className="actions">
        <button
          type="button"
          disabled={busy || !c.allowed.kubeconfig}
          onClick={() => {
            void trust();
          }}
        >
          Trust new key
        </button>
      </div>
    </div>
  );
}

const keyStates = { accepted: "Accepted", waiting: "Waiting for the forge", unknown: "Unknown" } as const;
const keyWaitPoll = 5000;

/** DeployKeyPanel shows the deploy key with whether the repository takes it, and replaces it. */
function DeployKeyPanel({ cluster: c }: { cluster: Cluster }): JSX.Element {
  const read = usePoll(
    async () => api.deployKeyState(c.namespace, c.name),
    (d) => (d?.state === "waiting" ? keyWaitPoll : pollIdle),
  );
  const { put } = read;
  const [copied, setCopied] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const deployKey = read.data?.deployKey ?? c.gitops?.deployKey ?? "";
  const fingerprint = read.data?.deployKeyFingerprint ?? c.gitops?.deployKeyFingerprint;
  const copy = async (): Promise<void> => {
    await navigator.clipboard.writeText(deployKey);
    setCopied(true);
  };
  const replace = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      const made = await api.rotateDeployKey(c.namespace, c.name);
      put(() => made);
      setCopied(false);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setConfirming(false);
      setBusy(false);
    }
  };
  return (
    <>
      <p className="hint">Add this to the repository as a read-only deploy key.</p>
      <p className="key" aria-label="Deploy key">
        {deployKey}
      </p>
      <p className="hint">Fingerprint {fingerprint}</p>
      {read.data !== undefined && (
        <p className="muted">
          {keyStates[read.data.state]}
          {read.data.state === "unknown" && read.data.problem !== undefined ? `: ${read.data.problem}` : ""}
        </p>
      )}
      <ErrorBox message={error} />
      <div className="actions">
        <button
          type="button"
          onClick={() => {
            void copy();
          }}
        >
          {copied ? "Copied" : "Copy deploy key"}
        </button>
        {confirming ? (
          <>
            <button
              type="button"
              disabled={busy}
              onClick={() => {
                void replace();
              }}
            >
              Replace key
            </button>
            <button
              type="button"
              disabled={busy}
              onClick={() => {
                setConfirming(false);
              }}
            >
              Keep key
            </button>
          </>
        ) : (
          <button
            type="button"
            disabled={!c.allowed.kubeconfig}
            onClick={() => {
              setConfirming(true);
            }}
          >
            New key
          </button>
        )}
      </div>
    </>
  );
}

function AdminPassword({
  cluster: c,
  engine,
}: {
  cluster: Cluster;
  engine: GitOpsChoice["engine"];
}): JSX.Element | null {
  if (engine !== "argocd" || !c.allowed.kubeconfig || oidcProviders(c.variables["oidc"]).length > 0) {
    return null;
  }
  return (
    <p>
      Sign in as admin
      <Info about="Argo CD's password">Password: Secret argocd-initial-admin-secret in argocd.</Info>
    </p>
  );
}

export function GitOpsDialog({ cluster: c, onClose }: { cluster: Cluster; onClose: () => void }): JSX.Element {
  const held = record(c.variables["gitops"]);
  const current = gitOpsOf(held);
  const switched = useSwitched();
  const off = switched !== null && !switched.on;
  // Switched on, the form starts with a tool chosen, not with "Off".
  const start = switched?.on === true && current.engine === "" ? { ...current, engine: "argocd" as const } : current;
  const [value, setValue] = useState(off ? gitOpsOf(undefined) : start);
  // Fields are marked once the user has changed one. Until then the footer gives the first problem.
  const [edited, setEdited] = useState(false);
  const { busy, error, send } = useChange(c, onClose);
  const problems = gitOpsProblems(value);
  const [firstProblem] = Object.values(problems);
  const next = gitOpsVariable(value, held);
  const changed = JSON.stringify(next) !== JSON.stringify(gitOpsVariable(current, held));
  // Without the right to choose a repository, GitOps can still be switched off.
  const locked = !c.allowed.kubeconfig;
  const ref = { namespace: c.namespace, name: c.name };
  return (
    <Dialog
      title="Edit GitOps"
      onClose={onClose}
      onSubmit={() => {
        if (next !== undefined) {
          void send({ variables: { gitops: next } });
        }
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <Submit
            busy={busy}
            unchanged={!changed}
            problem={(next === undefined || firstProblem !== undefined) && (edited ? true : firstProblem)}
          >
            {stageLabel}
          </Submit>
        </>
      }
    >
      <NewHostKeys cluster={c} />
      {!off && (
        <GitOpsFields
          value={value}
          onChange={(v) => {
            setEdited(true);
            setValue(v);
          }}
          problems={edited ? problems : {}}
          locked={locked}
        />
      )}
      {locked && !off && <p className="hint">{gitOpsTrustHint}</p>}
      <AdminPassword cluster={c} engine={value.engine} />
      {value.engine !== "" && (value.auth === "deployKey" || value.url.startsWith("ssh://")) && (
        <DeployKey cluster={c} auth={value.auth} url={value.url} />
      )}
      {value.engine !== "" && value.auth === "token" && (
        <CredentialField
          label="Repository token"
          purpose="gitops"
          cluster={ref}
          keys={[
            { key: "username", label: "User name", plain: true },
            { key: "password", label: "Token" },
          ]}
        />
      )}
      {value.engine !== "" && value.clientSecret === "stored" && (
        <CredentialField
          label="Sign-in client secret"
          purpose="oidc-client"
          cluster={ref}
          keys={[{ key: "clientSecret", label: "Client secret" }]}
        />
      )}
      <ErrorBox message={error} />
    </Dialog>
  );
}
