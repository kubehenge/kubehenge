import { Suspense, useCallback, useEffect, useEffectEvent, useLayoutEffect, useRef, useState, type JSX } from "react";

import { ApiError, api, isDemo, setSignedOutHandler, setUpgradedHandler } from "./api";
import { runsOutSoon } from "./certificate-expiry";
import { Console } from "./Console";
import { FleetProvider } from "./fleet";
import { RoutePage, routeAt } from "./Pages";
import { Link, navigate, usePath } from "./router";
import { Booting, SignIn, SignInDialog } from "./SignIn";
import type { Session, SetupStatus } from "./types";
import { dateOnly, DemoNotice, ErrorBoundary, PassphraseDialog, Skeleton, StatePassphrase, errorMessage } from "./ui";

const mibPerGiB = 1024;

// A setup status that could not be read is asked for again after this long.
const setupRetry = 5000;

// A sign-out the server did not take is sent again after this long.
const signOutAgain = 2000;

const httpUnauthorised = 401;

// The server ended the session but could not save that yet, and saves it again itself.
const signOutUnsaved = "Signed out. A restart could undo it until the appliance's disk has space.";

// Answers from this status on are the server's own failures, which pass.
const firstServerError = 500;

// What shows while the setup status is not read: the clusters, without the administrators' pages.
const unreadSetup: SetupStatus = {
  appliance: false,
  ready: true,
  allowed: false,
};

export function App(): JSX.Element {
  // undefined while the session is being looked up, null when signed out.
  const [session, setSession] = useState<Session | null>();
  // Set when the session ended while the page was open: the page stays and the sign-in shows over it.
  const [ended, setEnded] = useState(false);
  const [signedOutNotice, setSignedOutNotice] = useState<string>();
  // Why the session is not read, while the server does not answer, and when it is asked again.
  const [unanswered, setUnanswered] = useState<string>();
  const nextLookup = useRef(0);
  const lookupTimer = useRef<number>(undefined);

  // lookUp reads the session. A server that does not answer is asked again, so a page opened while
  // it was down recovers by itself. Any other refusal means no session.
  const lookUp = useCallback(async function look(): Promise<void> {
    window.clearTimeout(lookupTimer.current);
    try {
      setSession(await api.session());
      setUnanswered(undefined);
    } catch (err) {
      if (err instanceof ApiError && err.status !== 0 && err.status < firstServerError) {
        setUnanswered(undefined);
        setSession(null);
        return;
      }
      setUnanswered(errorMessage(err));
      nextLookup.current = Date.now() + setupRetry;
      lookupTimer.current = window.setTimeout(() => {
        void look();
      }, setupRetry);
    }
  }, []);

  const reloadLook = useCallback(() => {
    void lookUp();
  }, [lookUp]);
  const lookFirst = useEffectEvent(reloadLook);
  useEffect(() => {
    setSignedOutHandler(() => {
      setEnded(true);
      setSession((was) => was ?? null);
    });
    // oxlint-disable-next-line react/set-state-in-effect -- the read sets state once the server answers
    lookFirst();
    return () => window.clearTimeout(lookupTimer.current);
  }, []);

  useEffect(() => {
    if (session === null) {
      document.title = "Sign in · Kubehenge";
    }
  }, [session]);

  if (session === undefined) {
    return (
      <Booting
        read={
          unanswered === undefined
            ? undefined
            : {
                error: unanswered,
                next: () => nextLookup.current,
                reload: lookUp,
              }
        }
      />
    );
  }
  if (session === null) {
    return (
      <SignIn
        over={false}
        notice={signedOutNotice}
        onSignedIn={(s) => {
          setEnded(false);
          setSession(s);
        }}
      />
    );
  }
  return (
    <>
      <Shell
        key={session.user}
        user={session.user}
        headlamp={session.headlamp}
        version={session.version}
        canCreate={session.canCreate}
        canTrust={session.canTrust}
        namespaces={session.namespaces ?? (session.namespace === undefined ? [] : [session.namespace])}
        onSignOut={(notice) => {
          setEnded(false);
          setSignedOutNotice(notice);
          setSession(null);
        }}
      />
      {ended && (
        <SignInDialog
          notice="Session ended. Sign in again."
          onSignedIn={(s) => {
            setEnded(false);
            setSession(s);
          }}
        />
      )}
    </>
  );
}

// useNewerRelease is the newest release the appliance could upgrade to, once its updater knows of one.
function useNewerRelease(on: boolean): string | undefined {
  const [newer, setNewer] = useState<string>();
  useEffect(() => {
    if (!on) {
      return;
    }
    void (async () => {
      try {
        const { available } = await api.upgrades();
        setNewer(available.at(-1));
      } catch {
        // Without the appliance's updater there is no newer release to show.
      }
    })();
  }, [on]);
  return newer;
}

function Shell({
  user,
  headlamp,
  version,
  canCreate,
  canTrust,
  namespaces,
  onSignOut,
}: {
  user: string;
  headlamp?: number | undefined;
  version?: string | undefined;
  canCreate?: boolean | undefined;
  canTrust?: boolean | undefined;
  namespaces: string[];
  onSignOut: (notice?: string) => void;
}): JSX.Element {
  const path = usePath();
  const [setup, setSetup] = useState<SetupStatus>();
  const [setupError, setSetupError] = useState<string>();
  // When the setup status is read again after it failed.
  const setupNext = useRef(0);
  const [certificate, setCertificate] = useState<Expiry>();
  const [credentials, setCredentials] = useState<Expiry>();
  const [upgradedTo, setUpgradedTo] = useState<string>();
  const retry = useRef<number>(undefined);
  // Counts the reads, so only the newest one's answer shows, and none after sign-out.
  const reading = useRef(0);

  // loadSetup reads the setup status: at the start, on readiness, after a removal, and again after
  // a passing failure.
  const loadSetup = useCallback(async function load(): Promise<void> {
    window.clearTimeout(retry.current);
    reading.current += 1;
    const read = reading.current;
    let s: SetupStatus;
    try {
      s = await api.setupStatus();
    } catch (err) {
      if (read !== reading.current) {
        return;
      }
      // The clusters show meanwhile, and the administrators' link and warnings come back once it
      // answers.
      setSetup((was) => was ?? unreadSetup);
      setSetupError(errorMessage(err));
      setupNext.current = Date.now();
      if (!(err instanceof ApiError) || err.status === 0 || err.status >= firstServerError) {
        setupNext.current += setupRetry;
        retry.current = window.setTimeout(() => {
          void load();
        }, setupRetry);
      }
      return;
    }
    if (read === reading.current) {
      setSetup(s);
      setSetupError(undefined);
      setCertificate(certificateWarning(s.certificateExpires));
      setCredentials(certificateWarning(s.credentialsExpire));
    }
  }, []);
  const reloadSetup = useCallback(() => {
    void loadSetup();
  }, [loadSetup]);
  const loadFirst = useEffectEvent(reloadSetup);

  useEffect(() => {
    setUpgradedHandler(setUpgradedTo);
    loadFirst();
    return () => {
      reading.current += 1;
      window.clearTimeout(retry.current);
    };
  }, []);

  // undefined until known. The appliance's first run sets up the management cluster.
  const needsSetup = setup === undefined ? undefined : setup.appliance && !setup.ready;
  // Administrators of an appliance look after it and the management cluster from their own page.
  const canManage = setup?.appliance === true && setup.allowed;
  // The demo has no updater, so it asks none.
  const newer = useNewerRelease(canManage && needsSetup === false && !isDemo());
  const settingUp = needsSetup === true;

  const [signOutFailed, setSignOutFailed] = useState(false);
  const signOutRetry = useRef<number>(undefined);
  // The retry outlives this page, so that a sign-out asked for is not dropped with it.
  const signOut = async (): Promise<void> => {
    window.clearTimeout(signOutRetry.current);
    try {
      await api.signOut();
    } catch (err) {
      if (err instanceof ApiError && err.code === "sign-out-unsaved") {
        onSignOut(signOutUnsaved);
        return;
      }
      if (!(err instanceof ApiError && err.status === httpUnauthorised)) {
        setSignOutFailed(true);
        signOutRetry.current = window.setTimeout(() => {
          void signOut();
        }, signOutAgain);
        return;
      }
    }
    onSignOut();
  };

  // Whether this user administers the appliance is not known until the setup status is read.
  const unread = setup === unreadSetup;
  const setupRead = {
    error: unread ? setupError : undefined,
    next: () => setupNext.current,
    reload: loadSetup,
  };
  const { route, title, key: pageKey } = routeAt(path, needsSetup, unread ? undefined : canManage);

  // An administrator's tokens are a tab of Administration, so their other address leads there.
  useEffect(() => {
    if (canManage && path === "/tokens") {
      navigate("/administration/tokens", true);
    }
  }, [canManage, path]);

  useEffect(() => {
    document.title = title === "Kubehenge" ? title : `${title} · Kubehenge`;
  }, [title]);

  // After moving to another page the focus moves to its content, so a screen reader starts there
  // instead of staying on the link that was followed.
  const main = useRef<HTMLElement>(null);
  const shownPath = useRef(path);
  useLayoutEffect(() => {
    if (shownPath.current === path) {
      return;
    }
    shownPath.current = path;
    main.current?.focus();
  }, [path]);

  const page = (
    <>
      {upgradedTo !== undefined && (
        <output className="notice callout">
          Kubehenge upgraded to {upgradedTo}.{" "}
          <button type="button" onClick={() => window.location.reload()}>
            Reload
          </button>
        </output>
      )}
      {signOutFailed && (
        <p className="warning" role="alert">
          Sign-out did not go through. Trying again.
        </p>
      )}
      {setup && (
        <ApplianceWarnings
          setup={setup}
          settingUp={settingUp}
          certificate={certificate}
          credentials={credentials}
          onBackupAdded={reloadSetup}
        />
      )}
      {/* Keyed by path: a page that failed recovers by navigating away, the top bar stays. */}
      <ErrorBoundary key={pageKey}>
        <Suspense fallback={<Skeleton rows={6} />}>
          <RoutePage
            route={route}
            canCreate={canCreate}
            canManage={canManage}
            canTrust={canTrust}
            namespaces={namespaces}
            headlamp={headlamp}
            onSetupChanged={reloadSetup}
            setupRead={setupRead}
          />
        </Suspense>
      </ErrorBoundary>
    </>
  );
  const frame = (
    <Console
      user={user}
      headlamp={headlamp}
      version={version}
      newer={newer}
      canCreate={canCreate}
      canManage={canManage}
      settingUp={needsSetup !== false}
      path={path}
      here={route.page === "cluster" ? route : undefined}
      demo={isDemo()}
      banner={<DemoNotice demo={isDemo()} />}
      main={main}
      onSignOut={() => {
        void signOut();
      }}
    >
      {page}
    </Console>
  );
  // The fleet is read once the appliance is set up, for every page alike.
  return (
    <StatePassphrase value={setup?.passphrase === true}>
      <FleetProvider reads={needsSetup === false}>{frame}</FleetProvider>
    </StatePassphrase>
  );
}

interface Expiry {
  expires: Date;
  expired: boolean;
}

// ApplianceWarnings are what administrators of the appliance have to act on: its backup, its
// address, its disk and the credentials running out. The server sends each only to them.
function ApplianceWarnings({
  setup,
  settingUp,
  certificate,
  credentials,
  onBackupAdded,
}: {
  setup: SetupStatus;
  settingUp: boolean;
  certificate: Expiry | undefined;
  credentials: Expiry | undefined;
  onBackupAdded: () => void;
}): JSX.Element {
  const ctid = setup.applianceVMID ?? "<container ID>";
  return (
    <>
      {setup.tokenRefused === true && <TokenWarning onReconnected={onBackupAdded} />}
      {setup.backup === false && !settingUp && <BackupWarning ctid={ctid} onAdded={onBackupAdded} />}
      {setup.settingWarnings?.map((warning) => (
        <p key={warning} className="warning" role="alert">
          {warning}
        </p>
      ))}
      {setup.addressMoved && (
        <p className="warning" role="alert">
          Appliance address moved from {setup.addressMoved.from.join(", ")} to{" "}
          {setup.addressMoved.to.join(", ") || "none"}. Renew the certificate under{" "}
          <Link to="/administration">Appliance</Link>.
        </p>
      )}
      {setup.diskFull && (
        <p className="warning" role="alert">
          Appliance disk {setup.diskFull.usedPercent} % full, {(setup.diskFull.freeMiB / mibPerGiB).toFixed(1)} GiB
          free.
          {setup.diskFull.backupCopy &&
            ` Backup copy ${setup.diskFull.backupCopy.mib} of ${setup.diskFull.backupCopy.capMiB} MiB.`}{" "}
          Grow it on the Proxmox VE node: <code>pct resize {ctid} rootfs +4G</code>
        </p>
      )}
      {certificate && (
        <p className="warning" role="alert">
          {certificate.expired ? "The interface's certificate expired on " : "The interface's certificate expires on "}
          {dateOnly(certificate.expires)}. Replace it under <Link to="/administration">Appliance</Link>.
        </p>
      )}
      {credentials && (
        <p className="warning" role="alert">
          Management cluster credentials {credentials.expired ? "expired" : "expire"} on {dateOnly(credentials.expires)}
          . Apply the settings in <a href="/administration/management">Administration</a> to renew them.
        </p>
      )}
    </>
  );
}

// TokenWarning says that the management cluster refuses the interface's token, and gets a new one
// with the state passphrase.
function TokenWarning({ onReconnected }: { onReconnected: () => void }): JSX.Element {
  const [open, setOpen] = useState(false);
  const reread = useEffectEvent(onReconnected);
  useEffect(() => {
    const timer = window.setInterval(reread, setupRetry);
    return () => window.clearInterval(timer);
  }, []);
  const reconnect = async (passphrase: string): Promise<void> => {
    await api.reconnectManagement(passphrase);
    onReconnected();
  };
  return (
    <>
      <p className="warning" role="alert">
        The management cluster refuses the appliance's access.{" "}
        <button type="button" onClick={() => setOpen(true)}>
          Reconnect…
        </button>
      </p>
      {open && (
        <PassphraseDialog
          title="Reconnect"
          hint="Gets the appliance new access to the management cluster."
          action="Reconnect"
          run={reconnect}
          onClose={() => setOpen(false)}
        />
      )}
    </>
  );
}

// BackupWarning says that no Proxmox VE backup job includes the appliance, which holds the only copy
// of the management cluster's state, and adds the job the installer adds with the user's rights.
function BackupWarning({ ctid, onAdded }: { ctid: number | string; onAdded: () => void }): JSX.Element {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const add = async (): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await api.addApplianceBackupJob();
      onAdded();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <p className="warning" role="alert">
      No Proxmox VE backup job includes the appliance, container {ctid}.{" "}
      <button
        type="button"
        disabled={busy}
        onClick={() => {
          void add();
        }}
      >
        Create backup job
      </button>
      {error !== undefined && <span className="error"> {error}</span>}
    </p>
  );
}

// certificateWarning is the warning about a certificate or credentials running out within
// certificateWarningDays, or having.
function certificateWarning(expiry: string | undefined): { expires: Date; expired: boolean } | undefined {
  if (expiry === undefined || expiry === "") {
    return undefined;
  }
  const expires = new Date(expiry);
  return runsOutSoon(expires) ? { expires, expired: expires.getTime() < Date.now() } : undefined;
}
