import {
  useCallback,
  useEffect,
  useEffectEvent,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type JSX,
  type SubmitEvent,
} from "react";

import { api, isDemo } from "./api";
import { reopen } from "./live";
import logo from "./logo.svg";
import type { Realm, SecondFactor, Session } from "./types";
import { ErrorBox, Field, ReadError, Skeleton, errorMessage, filled, waitMillis } from "./ui";

// The realm last signed in with is the next sign-in's choice, as in Proxmox VE's own dialog: on a
// host whose people sign in with pve, the realm marked default (or else pam) would otherwise have to
// be changed every time, and a password manager fills in only the user name and password.
const realmKey = "kubehenge-realm";

function rememberRealm(realm: string): void {
  try {
    localStorage.setItem(realmKey, realm);
  } catch {
    // Storage the browser refuses only costs the choice next time.
  }
}

function rememberedRealm(): string | null {
  try {
    return localStorage.getItem(realmKey);
  } catch {
    return null;
  }
}

// The page's address without a failed sign-in's reason.
function here(): string {
  const query = new URLSearchParams(window.location.search);
  query.delete("signin-error");
  return window.location.pathname + (query.size > 0 ? `?${query.toString()}` : "");
}

// focusInvalid moves the focus to the form's first empty field once its messages have rendered, so a
// screen reader hears the message and a submit never seems dead.
function focusInvalid(form: HTMLFormElement): void {
  requestAnimationFrame(() => form.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus());
}

// emptyMessage is what a field says once a sign-in was tried with it empty.
const emptyMessage = (tried: boolean, value: string, what: string): string | undefined =>
  tried && value === "" ? `Enter a ${what}` : undefined;

// A realms read that failed is made again after this long.
const realmsRetry = 5000;

const ready = (username: string, password: string): boolean => username.trim() !== "" && password !== "";

// useHold holds for as long as a refusal asks to wait before the next try.
function useHold(): [boolean, (message: string) => void] {
  const [held, setHeld] = useState(false);
  const holdFor = useCallback((message: string) => {
    const wait = waitMillis(message);
    if (wait > 0) {
      setHeld(true);
      window.setTimeout(() => setHeld(false), wait);
    }
  }, []);
  return [held, holdFor];
}

function SubmitButton({ primary, busy, off }: { primary: boolean; busy: boolean; off: boolean }): JSX.Element {
  return (
    <button type="submit" className={primary ? "primary" : undefined} disabled={busy || off}>
      {busy ? "Signing in…" : "Sign in"}
    </button>
  );
}

// The fields follow Proxmox VE's own sign-in dialog: user name, password, then realm.
export function SignIn({
  onSignedIn,
  notice,
  over,
}: {
  onSignedIn: (s: Session) => void;
  notice?: string | undefined;
  /** Shown inside SignInDialog, so without the page and the brand. */
  over: boolean;
}): JSX.Element {
  const [realms, setRealms] = useState<Realm[]>([]);
  const [username, setUsername] = useState("");
  const [realm, setRealm] = useState("");
  const [password, setPassword] = useState("");
  const [factor, setFactor] = useState<SecondFactor>();
  // A Proxmox VE API token is the way in for a user whose second factor is a security key, which
  // answers only on Proxmox VE's own page.
  const [byToken, setByToken] = useState(false);
  const [busy, setBusy] = useState(false);
  // Set by a submit with a field empty, so its message shows from then on.
  const [tried, setTried] = useState(false);
  // An OpenID sign-in that failed comes back with its reason.
  const [error, setError] = useState<string | undefined>(
    () => new URLSearchParams(window.location.search).get("signin-error") ?? undefined,
  );
  const [held, holdFor] = useHold();
  const last = useMemo(() => rememberedRealm(), []);
  // An identity provider signs in with one click. The others take a user name and password.
  const sso = realms.filter((r) => r.type === "openid");
  const withPassword = realms.filter((r) => r.type !== "openid");
  // Shown while the realms load too, so the user name has its focus from the first paint.
  const passwordForm = realms.length === 0 || withPassword.length > 0;
  const lastWasSSO = sso.some((r) => r.realm === last);
  const first = useRef<HTMLInputElement>(null);
  // The identity provider last signed in with takes the focus as its button appears, once.
  const focusLast = useCallback((a: HTMLAnchorElement | null) => {
    a?.focus();
  }, []);

  // Before the browser paints, so the form never shows without its focus.
  useLayoutEffect(() => {
    first.current?.focus();
  }, []);

  // The realms are read again while the server does not answer, so the form recovers by itself.
  const [realmsError, setRealmsError] = useState<string>();
  const realmsNext = useRef(0);
  const realmsTimer = useRef<number>(undefined);
  const loadRealms = useCallback(
    async function load(): Promise<void> {
      window.clearTimeout(realmsTimer.current);
      try {
        const r = await api.realms();
        setRealms(r);
        setRealmsError(undefined);
        const passwords = r.filter((x) => x.type !== "openid");
        const initial =
          passwords.find((x) => x.realm === last) ?? passwords.find((x) => x.default === true) ?? passwords[0];
        setRealm((current) => (current === "" ? (initial?.realm ?? "") : current));
      } catch (err) {
        setRealmsError(errorMessage(err));
        realmsNext.current = Date.now() + realmsRetry;
        realmsTimer.current = window.setTimeout(() => {
          void load();
        }, realmsRetry);
      }
    },
    [last],
  );

  const reloadRealms = useCallback(() => {
    void loadRealms();
  }, [loadRealms]);
  const loadFirst = useEffectEvent(reloadRealms);
  useEffect(() => {
    if (window.location.search.includes("signin-error")) {
      window.history.replaceState(null, "", here());
    }
    // oxlint-disable-next-line react/set-state-in-effect -- the read sets state once the server answers
    loadFirst();
    return () => window.clearTimeout(realmsTimer.current);
  }, []);

  const submit = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      const s = await api.signIn(username, realm, password);
      setPassword("");
      rememberRealm(s.user.slice(s.user.lastIndexOf("@") + 1));
      if (s.secondFactor) {
        setFactor(s.secondFactor);
      } else {
        onSignedIn(s);
      }
    } catch (err) {
      const message = errorMessage(err);
      setError(message);
      holdFor(message);
    } finally {
      setBusy(false);
    }
  };

  const body = (
    <>
      {!over && <Brand />}
      {filled(notice) && <output className="warning notice">{notice}</output>}
      {factor && <SecondFactorForm factor={factor} onSignedIn={onSignedIn} onCancel={() => setFactor(undefined)} />}
      {!factor && byToken && <TokenForm onSignedIn={onSignedIn} onCancel={() => setByToken(false)} />}
      {!factor && !byToken && (
        <form
          noValidate
          onSubmit={(ev: SubmitEvent<HTMLFormElement>) => {
            ev.preventDefault();
            setTried(true);
            if (ready(username, password)) {
              void submit();
            } else {
              focusInvalid(ev.currentTarget);
            }
          }}
        >
          <p className="muted">Sign in with Proxmox VE</p>
          {sso.length > 0 && (
            <div className="sso">
              {sso.map((r) => (
                <a
                  key={r.realm}
                  ref={r.realm === last ? focusLast : undefined}
                  className={`button${r.realm === last ? " primary" : ""}`}
                  href={`/api/openid/start?realm=${encodeURIComponent(r.realm)}&return=${encodeURIComponent(here())}`}
                  onClick={() => rememberRealm(r.realm)}
                >
                  Continue with {filled(r.comment) ? r.comment : r.realm}
                </a>
              ))}
            </div>
          )}
          {sso.length > 0 && withPassword.length > 0 && (
            <p className="or" aria-hidden="true">
              or
            </p>
          )}
          {passwordForm && (
            <>
              <Field
                label="User name"
                hint={isDemo() ? "Any user name and password work" : undefined}
                error={emptyMessage(tried, username.trim(), "user name")}
              >
                {(id) => (
                  <input
                    id={id}
                    ref={first}
                    autoComplete="username"
                    value={username}
                    onChange={(e) => setUsername(e.target.value)}
                    required
                  />
                )}
              </Field>
              <Field label="Password" error={emptyMessage(tried, password, "password")}>
                {(id) => (
                  <input
                    id={id}
                    type="password"
                    autoComplete="current-password"
                    value={password}
                    onChange={(e) => setPassword(e.target.value)}
                    required
                  />
                )}
              </Field>
              <Field label="Realm" hint={username.includes("@") ? "Used unless the name ends in a realm" : undefined}>
                {(id) => (
                  <select id={id} value={realm} onChange={(e) => setRealm(e.target.value)}>
                    {withPassword.map((r) => (
                      <option key={r.realm} value={r.realm}>
                        {filled(r.comment) ? `${r.comment} (${r.realm})` : r.realm}
                      </option>
                    ))}
                  </select>
                )}
              </Field>
            </>
          )}
          <ErrorBox message={error} />
          <ReadError
            read={{
              error: realmsError,
              next: () => realmsNext.current,
              reload: loadRealms,
            }}
          />
          <div className="actions">
            <button type="button" onClick={() => setByToken(true)}>
              Use API token
            </button>
            {passwordForm && <SubmitButton primary={!lastWasSSO} busy={busy} off={held || realms.length === 0} />}
          </div>
        </form>
      )}
    </>
  );
  if (over) {
    return <div className="signin-over">{body}</div>;
  }
  return (
    <div className="signin">
      <div className="signin-panel">{body}</div>
    </div>
  );
}

function Brand(): JSX.Element {
  return (
    <h1 className="brand">
      <img src={logo} alt="" />
      Kubehenge
      {isDemo() && <span className="demo-mark">Demo</span>}
    </h1>
  );
}

// SignInDialog is the sign-in over a page whose session ended. The page stays mounted behind it, so
// what was typed there survives. It closes only where the session still stands and onCancel is given.
export function SignInDialog({
  onSignedIn,
  onCancel,
  notice,
}: {
  onSignedIn: (s: Session) => void;
  onCancel?: () => void;
  notice: string;
}): JSX.Element {
  const ref = useRef<HTMLDialogElement>(null);
  useLayoutEffect(() => {
    const d = ref.current;
    if (d && !d.open) {
      d.showModal();
      d.querySelector("input")?.focus();
    }
  }, []);
  return (
    <dialog
      ref={ref}
      className="dialog"
      aria-labelledby="signin-dialog-title"
      onCancel={(e) => {
        e.preventDefault();
        onCancel?.();
      }}
    >
      <div className="dialog-title">
        <h2 id="signin-dialog-title">Sign in</h2>
        {onCancel !== undefined && (
          <button type="button" className="dialog-close" aria-label="Close" onClick={onCancel}>
            ×
          </button>
        )}
      </div>
      <SignIn
        over
        notice={notice}
        onSignedIn={(s) => {
          reopen();
          onSignedIn(s);
        }}
      />
    </dialog>
  );
}

function TokenForm({ onSignedIn, onCancel }: { onSignedIn: (s: Session) => void; onCancel: () => void }): JSX.Element {
  const [tokenId, setTokenId] = useState("");
  const [secret, setSecret] = useState("");
  const [tried, setTried] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const input = useRef<HTMLInputElement>(null);

  useLayoutEffect(() => {
    input.current?.focus();
  }, []);

  const submit = async (): Promise<void> => {
    setTried(true);
    if (!ready(tokenId, secret.trim())) {
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      onSignedIn(await api.signInWithToken(tokenId.trim(), secret.trim()));
    } catch (err) {
      setError(errorMessage(err));
      setSecret("");
    } finally {
      setBusy(false);
    }
  };

  return (
    <form
      noValidate
      onSubmit={(ev: SubmitEvent<HTMLFormElement>) => {
        ev.preventDefault();
        void submit();
        focusInvalid(ev.currentTarget);
      }}
    >
      <p className="muted">Sign in with an API token</p>
      <Field
        label="Token ID"
        hint="user@realm!name, made in Proxmox VE under API Tokens"
        error={emptyMessage(tried, tokenId.trim(), "token ID")}
      >
        {(id) => (
          <input
            id={id}
            ref={input}
            autoComplete="off"
            spellCheck={false}
            value={tokenId}
            onChange={(e) => setTokenId(e.target.value)}
          />
        )}
      </Field>
      <Field label="Secret" error={emptyMessage(tried, secret.trim(), "secret")}>
        {(id) => (
          <input
            id={id}
            type="password"
            autoComplete="off"
            value={secret}
            onChange={(e) => setSecret(e.target.value)}
          />
        )}
      </Field>
      <ErrorBox message={error} />
      <div className="actions">
        <button type="button" onClick={onCancel}>
          Use password
        </button>
        <button type="submit" className="primary" disabled={busy}>
          {busy ? "Signing in…" : "Sign in"}
        </button>
      </div>
    </form>
  );
}

const factorKinds = [
  { kind: "totp", choice: "Authenticator app", label: "TOTP code" },
  { kind: "yubico", choice: "YubiKey", label: "Yubico OTP" },
  { kind: "recovery", choice: "Recovery key", label: "Recovery key" },
] as const;

function SecondFactorForm({
  factor,
  onSignedIn,
  onCancel,
}: {
  factor: SecondFactor;
  onSignedIn: (s: Session) => void;
  onCancel: () => void;
}): JSX.Element {
  const kinds = factorKinds.filter(
    (k) =>
      (k.kind === "totp" && factor.totp) ||
      (k.kind === "yubico" && factor.yubico) ||
      (k.kind === "recovery" && (factor.recovery?.length ?? 0) > 0),
  );
  const [kind, setKind] = useState<string>(kinds[0]?.kind ?? "totp");
  const [code, setCode] = useState("");
  const [tried, setTried] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const input = useRef<HTMLInputElement>(null);

  useLayoutEffect(() => {
    input.current?.focus();
  }, []);

  const submit = async (): Promise<void> => {
    setTried(true);
    if (code.trim() === "") {
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      onSignedIn(await api.secondFactor(kind, code));
    } catch (err) {
      setError(errorMessage(err));
      setCode("");
      input.current?.focus();
    } finally {
      setBusy(false);
    }
  };

  return (
    <form
      noValidate
      onSubmit={(ev: SubmitEvent<HTMLFormElement>) => {
        ev.preventDefault();
        void submit();
        focusInvalid(ev.currentTarget);
      }}
    >
      <p className="muted">Second factor</p>
      {kinds.length > 1 && (
        <fieldset className="choices">
          <legend>Method</legend>
          {kinds.map((k) => (
            <label key={k.kind} className="check">
              <input
                type="radio"
                name="factor"
                value={k.kind}
                checked={k.kind === kind}
                onChange={() => setKind(k.kind)}
              />
              {k.choice}
            </label>
          ))}
        </fieldset>
      )}
      <Field
        label={kinds.find((k) => k.kind === kind)?.label ?? "Code"}
        error={emptyMessage(tried, code.trim(), "code")}
        hint={
          kind === "recovery" && factor.recovery
            ? `Unused keys: ${factor.recovery.map((i) => i + 1).join(", ")}`
            : undefined
        }
      >
        {(id) => (
          <input
            id={id}
            ref={input}
            autoComplete="one-time-code"
            inputMode={kind === "totp" ? "numeric" : "text"}
            value={code}
            onChange={(e) => setCode(e.target.value)}
          />
        )}
      </Field>
      <ErrorBox message={error} />
      <div className="actions">
        <button type="button" onClick={onCancel}>
          Back
        </button>
        <button type="submit" className="primary" disabled={busy}>
          {busy ? "Checking…" : "Confirm"}
        </button>
      </div>
    </form>
  );
}

/**
 * Booting is the console's frame while the session is read: the bar and the rail's place, and the
 * page's skeleton, or the reason the server does not answer.
 */
export function Booting({
  read,
}: {
  read: { error: string; next: () => number; reload: () => Promise<void> } | undefined;
}): JSX.Element {
  return (
    <div className="shell">
      {/* Plain divs, so the page's landmarks appear once the console is there. */}
      <div className="topbar">
        <span className="brand">
          <img src={logo} alt="" />
          <span className="brand-name">Kubehenge</span>
        </span>
      </div>
      <div className="rail">
        <Skeleton rows={4} />
      </div>
      <div className="content">
        <div className="frame">{read === undefined ? <Skeleton rows={6} /> : <ReadError read={read} />}</div>
      </div>
    </div>
  );
}
