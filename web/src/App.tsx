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

const setupRetry = 5000;

const signOutAgain = 2000;

const httpUnauthorised = 401;

const signOutUnsaved = "Signed out. A restart could undo it until the appliance's disk has space.";

const firstServerError = 500;

const unreadSetup: SetupStatus = {
  appliance: false,
  ready: true,
  allowed: false,
};

export function App(): JSX.Element {
  const [session, setSession] = useState<Session | null>();
  const [ended, setEnded] = useState(false);
  const [signedOutNotice, setSignedOutNotice] = useState<string>();
  const [unanswered, setUnanswered] = useState<string>();
  const nextLookup = useRef(0);
  const lookupTimer = useRef<number>(undefined);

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
      } catch {}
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
  const setupNext = useRef(0);
  const [certificate, setCertificate] = useState<Expiry>();
  const [credentials, setCredentials] = useState<Expiry>();
  const [upgradedTo, setUpgradedTo] = useState<string>();
  const retry = useRef<number>(undefined);
  const reading = useRef(0);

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

  const needsSetup = setup === undefined ? undefined : setup.appliance && !setup.ready;
  const canManage = setup?.appliance === true && setup.allowed;
  const newer = useNewerRelease(canManage && needsSetup === false && !isDemo());
  const settingUp = needsSetup === true;

  const [signOutFailed, setSignOutFailed] = useState(false);
  const signOutRetry = useRef<number>(undefined);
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

  const unread = setup === unreadSetup;
  const setupRead = {
    error: unread ? setupError : undefined,
    next: () => setupNext.current,
    reload: loadSetup,
  };
  const { route, title, key: pageKey } = routeAt(path, needsSetup, unread ? undefined : canManage);

  useEffect(() => {
    if (canManage && path === "/tokens") {
      navigate("/administration/tokens", true);
    }
  }, [canManage, path]);

  useEffect(() => {
    document.title = title === "Kubehenge" ? title : `${title} · Kubehenge`;
  }, [title]);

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
          <Link to="/administration/certificates">Certificates</Link>.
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
          {dateOnly(certificate.expires)}. Replace it under <Link to="/administration/certificates">Certificates</Link>.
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

function certificateWarning(expiry: string | undefined): { expires: Date; expired: boolean } | undefined {
  if (expiry === undefined || expiry === "") {
    return undefined;
  }
  const expires = new Date(expiry);
  return runsOutSoon(expires) ? { expires, expired: expires.getTime() < Date.now() } : undefined;
}
