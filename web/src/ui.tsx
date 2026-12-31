import {
  Component,
  Fragment,
  cloneElement,
  createContext,
  isValidElement,
  useCallback,
  useContext,
  useEffect,
  useEffectEvent,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type JSX,
  type ReactNode,
  type RefObject,
} from "react";

import { ApiError, httpUnauthorised, api, referenceMark } from "./api";
import { docsLink } from "./docs";
import { giveFocusBack } from "./focus";
import { keepCache, timesEmptied } from "./poll-cache";
import { useStaging } from "./staging-context";
import type { ChangeRequest, Cluster, ClusterClass, Silence, Usage } from "./types";
import { useWriteSinceMount } from "./writes";

// minPassphrase is the fewest characters the appliance takes for the state passphrase.
export const minPassphrase = 16;

// passphraseShort tells whether a passphrase has fewer than minPassphrase characters, counted as
// code points, as the appliance counts them.
// StatePassphrase tells whether the actions that open the management cluster's state ask for its
// passphrase. The appliance keeps the state's key unless an administrator requires one. Outside a
// provider they ask.
export const StatePassphrase = createContext(true);

export const useStatePassphrase = (): boolean => useContext(StatePassphrase);

// passphraseMissing tells whether a passphrase is asked for and too short to be one.
export const passphraseMissing = (ask: boolean, passphrase: string): boolean => ask && passphraseShort(passphrase);

export function passphraseShort(passphrase: string): boolean {
  // oxlint-disable-next-line typescript/no-misused-spread -- code points are what is counted
  return [...passphrase].length < minPassphrase;
}

// A refusal of what the user sent (4xx) is theirs to fix, so only the appliance's own faults carry
// a reference to quote.
const firstServerError = 500;

// errorMessage is what a caught value says, for showing it, with the id of the request that failed,
// which ErrorBox shows as its reference.
export function errorMessage(err: unknown): string {
  if (err instanceof ApiError && err.requestId !== "" && err.status >= firstServerError) {
    return `${err.message}${referenceMark}${err.requestId}`;
  }
  return err instanceof Error ? err.message : String(err);
}

/** filled tells whether an optional text has anything in it. */
export function filled(s: string | null | undefined): s is string {
  return s !== undefined && s !== null && s !== "";
}

const distributionNames: Record<string, string> = { rke2: "RKE2", k3s: "k3s", kubeadm: "kubeadm", talos: "Talos" };

/** distributionName is how a distribution is written for people: RKE2, k3s, kubeadm, Talos. */
export const distributionName = (d: string): string => distributionNames[d] ?? d;

/** shortVersion is a Kubernetes version without its distribution's build, so every distribution reads alike: v1.37.1. */
export const shortVersion = (v: string): string => v.replace(/\+.*$/u, "");

const cniNames: Record<string, string> = { cilium: "Cilium", calico: "Calico", canal: "Canal", flannel: "Flannel" };

/** cniName is how a pod network is written for people: Cilium, Calico, Canal, Flannel. */
export const cniName = (n: string): string => cniNames[n] ?? n;

// The classes' own default pod network, for a Cluster that leaves its cni variable to the class.
// kubeadm has none, so its clusters always name one.
const classCNI: Record<string, string> = { rke2: "canal", k3s: "flannel", talos: "flannel" };

/** clusterCNI names the pod network a cluster runs, its own choice or its class's default. */
export const clusterCNI = (chosen: string | undefined, distribution: string): string =>
  cniName(chosen ?? classCNI[distribution] ?? "");

// The controller registers a cluster with the Rancher another of its clusters runs, as soon as
// one does.
export const registerHint = "Joins the Rancher that another Kubehenge cluster runs";
export const registeredWithRancher = "Registered with Rancher";

export const headlampHint = "A cluster web interface, signed in as each user";
export const headlampViewLabel = "Read-only without sign-in";
/** headlampViewHint says what Headlamp's view access shows, and to whom. */
export const headlampViewHint = "Anyone who reaches it reads all but Secrets";

/** headlampText sums up the in-cluster Headlamp: off, or on with its host name and access. */
export function headlampText(enabled: boolean, hostname: string | undefined, view: boolean): string {
  if (!enabled) {
    return "Off";
  }
  return `On${filled(hostname) ? `, at ${hostname}` : ""}${view ? ", read-only for everyone" : ""}`;
}

/** istioHint says what Istio does in a cluster and how workloads join it. */
export const istioHint = "Sidecar-free mesh, joined by labelling a namespace istio.io/dataplane-mode=ambient";
export const istioText = (on: boolean): string => (on ? "On, ambient mode" : "Off");

/** snapshotsText describes whether a cluster takes volume snapshots. */
export const snapshotsText = (on: boolean): string => (on ? "On, with the cluster's token" : "Off");

/** haGroupsText describes whether a cluster's nodes are labelled with their Proxmox VE HA groups. */
export const haGroupsText = (on: boolean): string => (on ? "On, Sys.Audit on / for the token" : "Off");

/** maxWorkers is the most workers a cluster is given, at creation and when scaled. */
export const maxWorkers = 100;

/** sole is the one name of a list that has only one: a choice a form can make for the user. */
export const sole = (names: string[]): string | undefined => (names.length === 1 ? names[0] : undefined);

// ErrorBoundary shows a failed page as a message with a way out, instead of leaving the whole
// interface blank.
export class ErrorBoundary extends Component<{ children: ReactNode }, { error?: Error }> {
  override state: { error?: Error } = {};

  static getDerivedStateFromError(error: Error): { error: Error } {
    return { error };
  }

  override render(): ReactNode {
    if (!this.state.error) {
      return this.props.children;
    }
    return (
      <section className="panel">
        <div className="toolbar">
          <h2>Page failed</h2>
        </div>
        <div className="pad">
          <ErrorBox message={this.state.error.message} />
          <p className="muted">Reload it. If it fails again, the appliance log has the cause.</p>
          <button type="button" className="primary" onClick={() => window.location.reload()}>
            Reload
          </button>
        </div>
      </section>
    );
  }
}

// How often a page asks again about a job: often while it runs, to follow it, and seldom otherwise,
// only to notice one another administrator starts.
export const pollRunning = 3000;
export const pollIdle = 30_000;

// usePoll loads data now and then every `every` milliseconds, which may follow the data, such as
// often while a job runs and seldom otherwise. It keeps the last good result through errors. A
// hidden tab is not polled and catches up when shown again. An answer older than one already shown
// is dropped, so a slow request cannot bring back what a faster, later one replaced. An answer
// equal to the one shown changes nothing, so the page is not drawn again.
export interface Poll<T> {
  data: T | undefined;
  error: string | undefined;
  errorStatus: number | undefined;
  reload: () => Promise<void>;
  /** When the next read is due, in milliseconds since the epoch. Read without drawing the page again. */
  next: () => number;
  /**
   * put shows what is known without reading, such as the cluster a request just created, made from
   * what is shown. A read asked before it is older and dropped, so it cannot take the change back.
   */
  put: (change: (shown: T | undefined) => T | undefined) => void;
  /**
   * stale tells that what is shown may no longer hold: a later read failed, or none has answered
   * for two of its intervals, as when a request hangs.
   */
  stale: boolean;
}

/**
 * Kept is where a poll keeps its last answer for the next view that reads the same thing, which
 * shows it at once while asking again: the cache of one kind of answer, the key of this one, and
 * what to show before anything is kept, such as the cluster as the fleet list read it.
 */
export interface Kept<T> {
  cache: Map<string, T>;
  key: string;
  seed?: T | undefined;
}

/** pollCache is a cache of one kind of answer, for usePoll's kept. */
export const pollCache = <T,>(): Map<string, T> => keepCache(new Map<string, T>());

const classesCache = pollCache<ClusterClass[]>();

/** useClasses reads the clusters' classes, one answer for every view that needs them. */
export function useClasses(): Poll<ClusterClass[]> {
  return usePoll(api.classes, pollIdle, { cache: classesCache, key: "" });
}

export function usePoll<T>(
  load: () => Promise<T>,
  every: number | ((data: T | undefined) => number),
  kept?: Kept<T>,
): Poll<T> {
  const [data, setData] = useState<T | undefined>(() => (kept ? (kept.cache.get(kept.key) ?? kept.seed) : undefined));
  const [error, setError] = useState<string>();
  // The HTTP status of the last failure, 0 when the server did not answer.
  const [errorStatus, setErrorStatus] = useState<number>();
  const loadRef = useRef(load);
  const keptRef = useRef(kept);
  useLayoutEffect(() => {
    loadRef.current = load;
    keptRef.current = kept;
  });
  const asked = useRef(0);
  const shown = useRef(0);
  const pending = useRef(0);
  // No answer's JSON is empty, so the first one is always shown.
  const shownText = useRef(data === undefined ? "" : JSON.stringify(data));
  const latest = useRef(data);
  // When the last read answered. The cache's answer counts as one just read.
  const answered = useRef(0);
  const [late, setLate] = useState(false);

  // take takes an answer as the one shown and keeps it, and tells whether it differs from before.
  const take = useCallback((d: T | undefined, keep = true): boolean => {
    const into = keep ? keptRef.current : undefined;
    if (d !== undefined) {
      into?.cache.set(into.key, d);
    }
    const text = d === undefined ? "" : JSON.stringify(d);
    if (text === shownText.current) {
      return false;
    }
    shownText.current = text;
    latest.current = d;
    return true;
  }, []);

  const put = useCallback(
    (change: (shown: T | undefined) => T | undefined) => {
      shown.current = asked.current;
      const d = change(latest.current);
      if (take(d)) {
        setData(d);
      }
    },
    [take],
  );

  const reload = useCallback(async () => {
    const n = ++asked.current;
    pending.current++;
    const emptied = timesEmptied();
    try {
      const d = await loadRef.current();
      if (n > shown.current) {
        shown.current = n;
        if (take(d, emptied === timesEmptied())) {
          setData(d);
        }
        setError(undefined);
        setErrorStatus(undefined);
        answered.current = Date.now();
        setLate(false);
      }
    } catch (err) {
      // An ended session is the sign-in dialog's to say: the page behind it stays as it was.
      if (err instanceof ApiError && err.status === httpUnauthorised) {
        answered.current = Date.now();
      } else if (n > shown.current) {
        shown.current = n;
        setError(errorMessage(err));
        setErrorStatus(err instanceof ApiError ? err.status : undefined);
      }
    } finally {
      pending.current--;
    }
  }, [take]);

  // When the tab was hidden. A hidden tab reads nothing, so the time it spends hidden does not make
  // an answer late.
  const hiddenAt = useRef<number | undefined>(undefined);
  useEffect(() => {
    answered.current = Date.now();
    hiddenAt.current = document.hidden ? Date.now() : undefined;
    void reload();
    const shownAgain = () => {
      if (document.hidden) {
        hiddenAt.current ??= Date.now();
        return;
      }
      if (hiddenAt.current !== undefined) {
        answered.current += Date.now() - hiddenAt.current;
        hiddenAt.current = undefined;
      }
      void reload();
    };
    document.addEventListener("visibilitychange", shownAgain);
    return () => document.removeEventListener("visibilitychange", shownAgain);
  }, [reload]);

  const intervalMs = typeof every === "function" ? every(data) : every;
  const ticked = useRef(0);
  const interval = useRef(intervalMs);
  useEffect(() => {
    ticked.current = Date.now();
    interval.current = intervalMs;
    const t = window.setInterval(() => {
      ticked.current = Date.now();
      // A hidden tab reads nothing until it is shown, and is read at once then. Marking it late
      // meanwhile would only flash "Stale" at whoever comes back to it.
      if (document.hidden) {
        return;
      }
      setLate(ticked.current - answered.current > 2 * intervalMs);
      if (pending.current === 0) {
        void reload();
      }
    }, intervalMs);
    return () => window.clearInterval(t);
  }, [reload, intervalMs]);
  const next = useCallback(() => ticked.current + interval.current, []);

  const stale = data !== undefined && (filled(error) || late);
  return { data, error, errorStatus, reload, next, put, stale };
}

export type Health = "ok" | "progress" | "error" | "deleting";

function steady(r: Cluster["workers"]): boolean {
  return r.ready === r.desired && r.available === r.desired && r.upToDate === r.desired;
}

// settled tells whether nothing is changing in a cluster: available, every machine ready and up to
// date. Its page then asks again seldom. While anything moves, often.
export function settled(c: Cluster): boolean {
  return (
    health(c).state === "ok" && steady(c.controlPlane) && steady(c.workers) && (c.machines ?? []).every((m) => m.ready)
  );
}

export function health(c: Cluster): { state: Health; text: string } {
  if (c.deleting) {
    return { state: "deleting", text: "Deleting" };
  }
  if (c.available) {
    const upgrading = c.conditions.find((x) => x.type === "TopologyReconciled" && x.status !== "True");
    if (upgrading) {
      return { state: "progress", text: upgrading.reason === "ClusterUpgrading" ? "Upgrading" : "Reconciling" };
    }
    return { state: "ok", text: "Available" };
  }
  if (c.phase === "Failed") {
    return { state: "error", text: "Failed" };
  }
  // A distribution's controllers start with its first cluster, which Cluster API holds until they
  // serve and the class is ready again.
  if (c.conditions.some((x) => x.type === "TopologyReconciled" && x.reason === "ClusterClassNotReconciled")) {
    return { state: "progress", text: "Waiting for ClusterClass" };
  }
  // Cluster API's phase reads Provisioned once the infrastructure is up, long before the cluster is.
  return { state: "progress", text: "Provisioning" };
}

// Conditions that are normal when False: Cluster API's, then those Kubehenge's controller sets.
const negativePolarity = new Set([
  "Paused",
  "Deleting",
  "RollingOut",
  "Remediating",
  "ScalingUp",
  "ScalingDown",
  "UpgradeHeld",
  "AddonConflict",
  "AddonsWaiting",
  "ControlPlaneRollStalled",
  "ControlPlaneQuorumLost",
  "DeletionStalled",
  "MachinesStalled",
  "CertificatesExpiring",
  "VMsNotRunning",
  "VMsMissing",
  "VMLeftPool",
  "TemplateDuplicate",
  "StorageNearlyFull",
  "TemplateNodeDown",
  "TemplateMissing",
  "NodeImageHeld",
  "NodesSkipped",
  "NodesLackMemory",
  "StorageLacksSpace",
  "VMIDRangeFull",
  "FirewallInactive",
  "HARulesPending",
  "StorageUnavailable",
  "RemediationHeld",
]);

// abnormal tells whether a condition is worth a look.
export function abnormal(type: string, status: string): boolean {
  return negativePolarity.has(type) ? status === "True" : status !== "True";
}

/**
 * BreakableText is a label, taint or version that may wrap after each `=`, `:`, `/` and `+` and nowhere else, so a
 * narrow cell breaks "dedicated:PreferNoSchedule" at the colon and not in the middle of a word.
 */
export function BreakableText({ text }: { text: string }): JSX.Element {
  const parts = text.split(/(?<=[=:/+])/u);
  return (
    <>
      {parts.map((part, i) => (
        // The parts of a fixed string never reorder.
        // oxlint-disable-next-line react/no-array-index-key
        <Fragment key={i}>
          {part}
          {i < parts.length - 1 && <wbr />}
        </Fragment>
      ))}
    </>
  );
}

/** Status shows a state as Proxmox VE does: an icon, then the text. */
export function Status({ state, text }: { state: Health | "idle" | "warning"; text: string }): JSX.Element {
  return <span className={`status status-${state}`}>{text}</span>;
}

export const onlyChanging = (nodes: { ready: boolean; silenced?: Silence }[]): boolean =>
  nodes.every((n) => n.ready || n.silenced?.change === true);

const clockOf = (d: Date): string => d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });

/** silenceText says how long a silence lasts: "Silenced until 10:30", with the day when it is not today. */
export function silenceText(s: Silence, now: Date = new Date()): string {
  if (s.change === true || s.until === undefined) {
    return "Silenced for the change";
  }
  const end = new Date(s.until);
  const day = end.toDateString() === now.toDateString() ? "" : `${end.toLocaleDateString([], { weekday: "short" })} `;
  return `Silenced until ${day}${clockOf(end)}`;
}

/**
 * Problem is one thing wrong: how bad, what, a short cause and the steps to take. A command goes on
 * a line of its own, to copy. Actions are the buttons and links that go with the steps.
 */
export interface Problem {
  key: string;
  severity: "error" | "warning" | "progress";
  title: string;
  /** What a Fix button names, so that several Fix buttons differ. */
  subject?: string;
  detail?: string | undefined;
  remedy?: string | undefined;
  command?: string | undefined;
  actions?: ReactNode;
  /** Whether the steps hold a button or a link that does the fix. A command always does. */
  acts?: boolean;
  /** What the fault touches, in its line: the clusters on a host that fails. */
  scope?: ReactNode;
  /** When it began, as a time. */
  since?: string | undefined;
  /** What its silence says, for an item that counts for nothing. */
  silenced?: string | undefined;
  direct?: ReactNode;
  /** The line is the button alone, where what it stands in already names the fault. */
  bare?: boolean;
}

// plain drops the backticks that mark a command in the server's text, for a line that cannot show code.
const plain = (text: string | undefined): string => (text ?? "").replaceAll("`", "");

// firstSentence is a cause up to its first full stop or line break, so a line never ends mid-sentence. The rest
// stays in the steps.
const firstSentence = (text: string): string => /^.*?(?:[.!?](?=\s+[A-Z0-9]|$)|(?=\n))/su.exec(text)?.[0] ?? text;

/** revealed is a ref for a form that opens low on a page: it scrolls so that the form shows whole. */
export const revealed = (el: HTMLElement | null): void => {
  el?.scrollIntoView?.({ block: "nearest" });
};

/** PassphraseDialog asks for the state passphrase for one action. */
export function PassphraseDialog({
  title,
  hint,
  action,
  run,
  onClose,
}: {
  title: string;
  hint?: string;
  action: string;
  run: (passphrase: string) => Promise<void>;
  onClose: () => void;
}): JSX.Element {
  const [passphrase, setPassphrase] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const invalid = passphraseShort(passphrase);
  const submit = async (): Promise<void> => {
    if (busy || invalid) {
      return;
    }
    setBusy(true);
    setError(undefined);
    try {
      await run(passphrase);
      onClose();
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };
  return (
    <Dialog
      title={title}
      onClose={onClose}
      onSubmit={() => {
        void submit();
      }}
      actions={
        <>
          <button type="button" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" className="primary" disabled={busy || invalid}>
            {action}
          </button>
        </>
      }
    >
      {hint !== undefined && <p className="hint">{hint}</p>}
      <Field label="State passphrase">
        {(id) => (
          <input
            id={id}
            type="password"
            autoComplete="current-password"
            value={passphrase}
            onChange={(e) => setPassphrase(e.target.value)}
          />
        )}
      </Field>
      <ErrorBox message={error} />
    </Dialog>
  );
}

/** Copy puts text on the clipboard. */
export function Copy({
  text,
  label,
  className,
  onCopied,
}: {
  text: string;
  label: string;
  className?: string;
  onCopied?: () => void;
}): JSX.Element {
  const [copied, setCopied] = useState(false);
  const copy = async (): Promise<void> => {
    await navigator.clipboard.writeText(text);
    setCopied(true);
    onCopied?.();
  };
  return (
    <button
      type="button"
      className={className}
      onClick={() => {
        void copy();
      }}
    >
      {copied ? "Copied" : label}
    </button>
  );
}

const hasSteps = (p: Problem): boolean =>
  filled(p.detail) || filled(p.remedy) || p.command !== undefined || p.actions !== undefined;

// faultWords is the Fix or Details button's text, and its name where the text alone does not say which.
const faultWords = (p: Problem, fix: boolean): { text: string; name: string | undefined } => {
  const verb = fix ? "Fix" : "Details";
  return p.subject === undefined
    ? { text: verb, name: `${verb} ${p.title}` }
    : { text: fix ? `Fix ${p.subject}` : verb, name: undefined };
};

const lineDetail = (p: Problem): [string, string] => {
  const detail = p.detail ?? "";
  if (p.bare === true) {
    return ["", detail];
  }
  const cause = p.direct === undefined ? firstSentence(detail) : detail;
  return [cause, detail.slice(cause.length).trim()];
};

// FaultName is the line's state, left out where what the line stands in already names the fault.
function FaultName({ p }: { p: Problem }): JSX.Element | null {
  return p.bare === true ? null : <Status state={p.silenced === undefined ? p.severity : "idle"} text={p.title} />;
}

function Fault({ p }: { p: Problem }): JSX.Element {
  const [open, setOpen] = useState(false);
  const id = useId();
  // A step to carry out is a Fix. Only a cause to read is Details.
  const fix = p.command !== undefined || p.acts === true;
  const steps = hasSteps(p);
  const words = faultWords(p, fix);
  const [cause, rest] = lineDetail(p);
  return (
    <li className={`problem problem-${p.severity}${p.silenced === undefined ? "" : " silenced"}`}>
      <div className="fault-line">
        <div className="fault-what">
          <FaultName p={p} />
          {p.silenced !== undefined && <span className="muted">{p.silenced}</span>}
          {p.scope}
          {filled(cause) && <span className="fault-cause muted">{open ? <Said text={cause} /> : plain(cause)}</span>}
        </div>
        {filled(p.since) && (
          <span className="fault-since muted" title={dateTime(p.since)}>
            {age(p.since)}
          </span>
        )}
        {p.direct}
        {p.direct === undefined && steps && (
          <button
            type="button"
            className={fix ? "fault-fix" : "fault-button"}
            aria-expanded={open}
            aria-controls={id}
            aria-label={open ? `Close ${p.title}` : words.name}
            onClick={() => setOpen(!open)}
          >
            {open ? "Close" : words.text}
          </button>
        )}
      </div>
      {open && (
        <div id={id} className="fault-steps">
          {filled(rest) && (
            <div className="problem-detail muted">
              <Said text={rest} />
            </div>
          )}
          {filled(p.remedy) && <div className="problem-remedy">{p.remedy}</div>}
          {p.command !== undefined && (
            <>
              <code className="command">{p.command}</code>
              <div className="fault-actions">
                <Copy text={p.command} label="Copy command" />
              </div>
            </>
          )}
          {p.actions !== undefined && <div className="fault-actions">{p.actions}</div>}
        </div>
      )}
    </li>
  );
}

/**
 * Faults lists what is wrong, a line each: the state, what, a short cause and a Details button that
 * opens the steps in place.
 */
export function Faults({ problems, label = "Problems" }: { problems: Problem[]; label?: string }): JSX.Element | null {
  if (problems.length === 0) {
    return null;
  }
  return (
    <ul className="problems" aria-label={label}>
      {problems.map((p) => (
        <Fault key={p.key} p={p} />
      ))}
    </ul>
  );
}

const msPerSecond = 1000;
const secondsPerMinute = 60;
const secondsPerHour = 3600;
const secondsPerDay = 86_400;

/**
 * Folded is what a narrow table drops from its columns, as a line under the row's first cell. Each
 * value stays whole, and the line shows only where the columns are dropped.
 */
export function Folded({ items }: { items: ReactNode[] }): JSX.Element | null {
  const shown = items.filter((s) => s !== null && s !== undefined && s !== false && s !== "");
  if (shown.length === 0) {
    return null;
  }
  return (
    <div className="hint lesser-fold">
      {shown.map((s, i) => (
        // oxlint-disable-next-line react/no-array-index-key -- the items have no identity of their own
        <span key={i}>{s}</span>
      ))}
    </div>
  );
}

/** RetryIn counts down to the next read of something that failed to answer, and reads it now on request. */
export function RetryIn({ next, onRetry }: { next: () => number; onRetry: () => void }): JSX.Element {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), msPerSecond);
    return () => window.clearInterval(t);
  }, []);
  const seconds = Math.ceil((next() - now) / msPerSecond);
  return (
    <span className="retry-in">
      <span className="muted">{seconds > 0 ? `Trying again in ${seconds} s` : "Trying again"}</span>
      <button type="button" onClick={onRetry}>
        Try now
      </button>
    </span>
  );
}

const minutesPerHour = 60;
const hoursPerDay = 24;

/** duration writes a span of milliseconds the way a person reads a clock: "45 s", "2 min 5 s", "3 h 4 min", "2 d 5 h". */
export function duration(ms: number): string {
  const total = Math.max(0, Math.floor(ms / msPerSecond));
  const minutes = Math.floor(total / secondsPerMinute);
  const seconds = total % secondsPerMinute;
  const hours = Math.floor(minutes / minutesPerHour);
  const days = Math.floor(hours / hoursPerDay);
  if (days > 0) {
    return pair([days, "d"], [hours % hoursPerDay, "h"]);
  }
  if (hours > 0) {
    return pair([hours, "h"], [minutes % minutesPerHour, "min"]);
  }
  if (minutes > 0) {
    return pair([minutes, "min"], [seconds, "s"]);
  }
  return `${seconds} s`;
}

// pair writes the larger unit, and the smaller only when it is not zero.
const pair = ([big, bigUnit]: [number, string], [small, smallUnit]: [number, string]): string =>
  small === 0 ? `${big} ${bigUnit}` : `${big} ${bigUnit} ${small} ${smallUnit}`;

/** Elapsed counts up from when something began, every second. */
export function Elapsed({ since }: { since: string }): JSX.Element {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), msPerSecond);
    return () => window.clearInterval(t);
  }, []);
  return <span className="elapsed">{duration(now - new Date(since).getTime())}</span>;
}

// A Go duration such as 1m0s in a server's message, which no one reads as it is.
const goDuration = /\b(?:(?<h>\d+)h)?(?:(?<m>\d+)m)?(?<s>\d+(?:\.\d+)?)s\b/u;
const goDurations = new RegExp(goDuration.source, "gu");

/** readableDurations rewrites the Go durations in a server's text ("1m0s") as "1 min". */
export function readableDurations(text: string): string {
  return text.replaceAll(goDurations, (found) => {
    const g = goDuration.exec(found)?.groups ?? {};
    const seconds =
      (Number(g["h"] ?? 0) * secondsPerMinute + Number(g["m"] ?? 0)) * secondsPerMinute + Number(g["s"] ?? 0);
    return duration(seconds * msPerSecond);
  });
}

const isoDate = /\d{4}-\d{2}-\d{2}/gu;

/**
 * localDates writes the dates in text from the server, which keeps them as 2026-10-13 (UTC days),
 * as the rest of the interface writes a date.
 */
export function localDates(text: string): string {
  return localTimes(text).replaceAll(isoDate, (day) => dateOnly(`${day}T12:00:00`));
}

const isoStamp = /\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z/gu;

/** localTimes writes the UTC timestamps in text from the server as the rest of the interface writes a time. */
export const localTimes = (text: string): string => text.replaceAll(isoStamp, (stamp) => dateTime(stamp));

// shortDate writes a moment in the browser's zone as day, month and, when asked, the time of day. The
// year comes only when it is not this year. Seconds are never shown.
function shortDate(at: string | number | Date, time: boolean, timeZone?: string): string {
  const d = new Date(at);
  if (Number.isNaN(d.getTime())) {
    return String(at);
  }
  return d.toLocaleString(undefined, {
    ...(timeZone === undefined ? {} : { timeZone }),
    day: "numeric",
    month: "short",
    ...(d.getFullYear() === new Date().getFullYear() ? {} : { year: "numeric" }),
    ...(time ? { hour: "2-digit", minute: "2-digit", hourCycle: "h23" as const } : {}),
  });
}

/** dateTime is a moment as "29 Nov, 02:39", in the browser's zone, or in the zone given where a schedule on the same card names it. */
export const dateTime = (at: string | number | Date, timeZone?: string): string => shortDate(at, true, timeZone);

/** dateOnly is a day as "29 Nov", with the year when it is not this year. */
export const dateOnly = (at: string | number | Date): string => shortDate(at, false);

/** timeOnly is the time of day as "02:39", in the browser's zone. */
export const timeOnly = (at: string | number | Date): string =>
  new Date(at).toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });

export function age(iso: string): string {
  const s = Math.max(0, Math.floor((Date.now() - new Date(iso).getTime()) / msPerSecond));
  if (s < secondsPerMinute) {
    return `${s}s`;
  }
  if (s < secondsPerHour) {
    return `${Math.floor(s / secondsPerMinute)}m`;
  }
  if (s < secondsPerDay) {
    return `${Math.floor(s / secondsPerHour)}h`;
  }
  return `${Math.floor(s / secondsPerDay)}d`;
}

const byteUnits = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"];
const bytesPerUnit = 1024;

export function bytes(n: number): string {
  let value = n;
  let i = 0;
  while (value >= bytesPerUnit && i < byteUnits.length - 1) {
    value /= bytesPerUnit;
    i++;
  }
  return `${value.toFixed(i === 0 ? 0 : 1)} ${byteUnits[i] ?? ""}`;
}

/** cpuText and memoryText say what VMs use of what they have, a dash where that is unknown. */
export const cpuText = (u: Usage | undefined): string =>
  u === undefined ? unknownCount : `${String(Number(u.cpu.toFixed(1)))} of ${String(u.cores)} cores`;

export const memoryText = (u: Usage | undefined): string =>
  u === undefined ? unknownCount : `${bytes(u.memory)} of ${bytes(u.maxMemory)}`;

// Number fields keep an empty or unfinished entry as NaN, which the checks refuse, rather than
// turning it into 0 under the cursor.
export const shownNumber = (n: number): string => (Number.isNaN(n) ? "" : String(n));
export const typedNumber = (s: string): number => (s.trim() === "" ? Number.NaN : Number(s));

/** sentence turns an API message, written lowercase and unpunctuated like a Go error, into one. */
export function sentence(message: string): string {
  const s = message.trim();
  if (!s) {
    return s;
  }
  const capital = s.charAt(0).toUpperCase() + s.slice(1);
  return /[.!?…:]$/u.test(capital) ? capital : `${capital}.`;
}

const codeSpan = /`(?<code>[^`\n]+)`/gu;

/**
 * Said shows text the server wrote, which marks a command or a name in backticks for kubectl and the
 * CLI. Each pair becomes code, and a backtick without a partner stays as it is.
 */
export function Said({ text }: { text: string }): JSX.Element {
  // Splitting on a pattern with one group alternates plain text (even) and the span's text (odd).
  const parts = text.split(codeSpan);
  return (
    <>
      {parts.map((part, i) => {
        const key = `${i}/${part}`;
        return i % 2 === 1 ? (
          <code key={key} className="said">
            {part}
          </code>
        ) : (
          <Fragment key={key}>{localTimes(part)}</Fragment>
        );
      })}
    </>
  );
}

const skeletonBars = ["a", "b", "c", "d", "e", "f", "g", "h"];

/**
 * Skeleton stands where something is being read, in about its shape: rows of a table or list, or
 * the tiles of a glance. It shows only once a read takes long enough to notice, so a quick one
 * never flashes.
 */
export function Skeleton({ rows = 3, shape = "rows" }: { rows?: number; shape?: "rows" | "tiles" }): JSX.Element {
  return (
    <output className={`skeleton skeleton-${shape}`}>
      <span className="visually-hidden">Loading…</span>
      {skeletonBars.slice(0, rows).map((k) => (
        <span key={k} className="skeleton-bar" aria-hidden="true" />
      ))}
    </output>
  );
}

/** HealthSkeleton stands where a cluster's health page will: its verdict's box, then its nodes. */
export function HealthSkeleton(): JSX.Element {
  return (
    <>
      <div className="box">
        <Skeleton rows={2} />
      </div>
      <div className="box">
        <Skeleton rows={8} />
      </div>
    </>
  );
}

/**
 * ErrorBox shows an error, with the reference errorMessage adds under it, which a user quotes to
 * find the request in the appliance's journal.
 */
export function ErrorBox({
  message,
  focus = false,
}: {
  message?: string | undefined;
  focus?: boolean;
}): JSX.Element | null {
  const ref = useRef<HTMLDivElement>(null);
  const shown = message !== undefined && message !== "";
  // A refusal of the form's own submit comes into view and takes the focus, so it is not left at the
  // far end of a long page while the cursor sits on a button that no longer does anything.
  useEffect(() => {
    if (focus && message !== undefined && message !== "") {
      ref.current?.scrollIntoView({ block: "center" });
      ref.current?.focus();
    }
  }, [focus, message]);
  if (!shown) {
    return null;
  }
  return (
    <div className="error" role="alert" ref={ref} tabIndex={focus ? -1 : undefined}>
      <CountedError key={message} message={message} />
    </div>
  );
}

const waitPattern = /in (?<seconds>\d+) s\b/u;

/** waitMillis is how long a refusal asks to wait before the next try. */
export const waitMillis = (message: string): number =>
  Number(waitPattern.exec(message)?.groups?.["seconds"] ?? 0) * msPerSecond;

// CountedError is ErrorText that counts down the seconds a refusal asks to wait.
function CountedError({ message }: { message: string }): JSX.Element {
  const [passed, setPassed] = useState(0);
  useEffect(() => {
    const timer = waitPattern.test(message)
      ? window.setInterval(() => setPassed((p) => p + 1), msPerSecond)
      : undefined;
    return () => window.clearInterval(timer);
  }, [message]);
  const counted = message.replace(waitPattern, (_, s: string) =>
    Number(s) > passed ? `in ${Number(s) - passed} s` : "now",
  );
  return <ErrorText message={counted} />;
}

/**
 * Toast shows a refusal of an action that has no dialog open. It stands in the page's flow, sticky
 * under the bar, so it covers nothing. An open dialog shows its own refusal and the page stays quiet.
 */
export function Toast({
  message,
  what,
  onDismiss,
}: {
  message: string | undefined;
  what?: string | undefined;
  onDismiss?: () => void;
}): JSX.Element | null {
  const ref = useRef<HTMLDivElement>(null);
  const shown = message !== undefined && message !== "";
  // The message takes the focus when it appears, so a keyboard user hears it and is not left on the
  // control that has just been refused.
  useEffect(() => {
    if (message !== undefined && message !== "") {
      ref.current?.focus();
    }
  }, [message]);
  if (!shown) {
    return null;
  }
  return (
    <div className="toast" ref={ref} tabIndex={-1}>
      {what !== undefined && <strong className="toast-what">{what}</strong>}
      <ErrorBox message={message} />
      {onDismiss !== undefined && (
        <button type="button" className="toast-dismiss" onClick={onDismiss}>
          Dismiss
        </button>
      )}
    </div>
  );
}

// The en dash's code point, which stands for a count a failed read leaves unknown.
const enDash = 0x20_13;

/** unknownCount stands for a count that a failed read leaves unknown. */
export const unknownCount = String.fromCodePoint(enDash);

/**
 * ReadError is a failed read's error with when it is tried again and a way to try now. Given when
 * the values still shown were read, it marks them stale.
 */
export function ReadError({
  read,
  readAt,
}: {
  /** next is when a poll reads again by itself. A read made once has none, so only Try now is offered. */
  read: { error: string | undefined; next?: () => number; reload: () => Promise<void> };
  readAt?: string | undefined;
}): JSX.Element | null {
  if (read.error === undefined) {
    return null;
  }
  return (
    <div className="read-error">
      <ErrorBox message={read.error} />
      <div className="read-error-retry">
        {readAt !== undefined && (
          <span className="hint-warning" title={dateTime(readAt)}>
            Stale, read {age(readAt)} ago
          </span>
        )}
        {read.next === undefined ? (
          <button
            type="button"
            onClick={() => {
              void read.reload();
            }}
          >
            Try now
          </button>
        ) : (
          <RetryIn
            next={read.next}
            onRetry={() => {
              void read.reload();
            }}
          />
        )}
      </div>
    </div>
  );
}

/** Once is a read made once, and again on request, for what a form needs one answer of rather than a poll. */
export interface Once<T> {
  data: T | undefined;
  error: string | undefined;
  reload: () => Promise<void>;
}

/**
 * useOnce reads once, and again when reload is called. An answer to an earlier ask is dropped, so a
 * slow one cannot replace a later one.
 */
export function useOnce<T>(load: () => Promise<T>): Once<T> {
  const [data, setData] = useState<T>();
  const [error, setError] = useState<string>();
  const loadRef = useRef(load);
  useLayoutEffect(() => {
    loadRef.current = load;
  });
  const asked = useRef(0);
  const reload = useCallback(async () => {
    const n = ++asked.current;
    try {
      const d = await loadRef.current();
      if (n === asked.current) {
        setData(d);
        setError(undefined);
      }
    } catch (err) {
      if (n === asked.current) {
        setError(errorMessage(err));
      }
    }
  }, []);
  useEffect(() => {
    void reload();
  }, [reload]);
  return { data, error, reload };
}

/**
 * ReadDialog is a dialog whose form is made from what a read answered. Until it answers, the
 * dialog shows the read's loading look, or its error with a retry, and offers no save, so that no
 * form starts from a value it had to guess.
 */
export function ReadDialog<T>({
  title,
  read,
  onClose,
  children,
}: {
  title: string;
  read: Pick<Poll<T>, "data" | "error" | "reload"> & { next?: () => number };
  onClose: () => void;
  children: (data: T) => JSX.Element;
}): JSX.Element {
  if (read.data !== undefined) {
    return children(read.data);
  }
  return (
    <Dialog
      title={title}
      onClose={onClose}
      actions={
        <button type="button" onClick={onClose}>
          Cancel
        </button>
      }
    >
      {read.error === undefined ? <Skeleton rows={3} /> : <ReadError read={read} />}
    </Dialog>
  );
}

/**
 * ReadSection is a part of a page made from what a read answered: the read's loading look until it
 * answers, its error with a retry when it fails, and what it shows once it has.
 */
export function ReadSection<T>({
  read,
  children,
}: {
  read: Pick<Poll<T>, "data" | "error" | "reload" | "next">;
  children: (data: T) => ReactNode;
}): JSX.Element {
  return (
    <>
      <ReadError read={read} />
      {read.data === undefined ? read.error === undefined && <Skeleton rows={4} /> : children(read.data)}
    </>
  );
}

// Errors of the cluster's own components that are known, with what to say instead of their raw text.
const knownErrors: [RegExp, string][] = [
  [/^etcdserver: request timed out/iu, "The cluster's database is slow to answer. Try again in a moment."],
  [/^namespace: \S+ not made: /iu, "Namespace not made. Try again."],
];

/** ErrorText is an error's message as a sentence, with its reference set apart under it. A known error says it in our words, the raw text behind it. */
export function ErrorText({ message }: { message: string }): JSX.Element {
  const at = message.lastIndexOf(referenceMark);
  const text = at === -1 ? message : message.slice(0, at);
  const reference = at === -1 ? "" : message.slice(at + referenceMark.length);
  const known = knownErrors.find(([pattern]) => pattern.test(text.trim()))?.[1];
  return (
    <>
      <Said text={known ?? sentence(text)} />
      {known !== undefined && (
        <small className="reference">
          Detail: <span className="id">{text.trim()}</span>
        </small>
      )}
      {reference !== "" && (
        <small className="reference">
          Reference: <span className="id">{reference}</span>
        </small>
      )}
    </>
  );
}

// Some browsers read a download's URL only after click returns. Revoking it at once can cancel it.
const revokeDownloadAfterMs = 60_000;

/** bundleName is what a cluster's support bundle is saved as, the time in UTC as the command line names it. */
export const bundleName = (ns: string, name: string, at = new Date()): string =>
  `${ns}-${name}-${at
    .toISOString()
    .replaceAll(/[-:]/gu, "")
    .replace(/\.\d+Z$/u, "Z")}.tar.gz`;

/** saveFile hands a downloaded file to the browser to save under name. */
export function saveFile(blob: Blob, name: string): void {
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  document.body.append(a);
  a.click();
  a.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), revokeDownloadAfterMs);
}

/** browserZone is the browser's IANA time zone, UTC when it names none. */
export const browserZone = (): string => new Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";

/** scheduleTime is when a schedule runs, in its own zone and naming it where the browser is in another. */
export const scheduleTime = (at: string, zone: string | undefined): string =>
  zone === undefined || zone === browserZone() ? dateTime(at) : `${dateTime(at, zone)} ${zone}`;

/** siteZoneOf is the time zone the site set for schedules, which every class carries. Empty when it set none. */
export const siteZoneOf = (classes: { annotations?: Record<string, string> | undefined }[]): string =>
  classes.map((c) => c.annotations?.["kubehenge.dev/time-zone"] ?? "").find((zone) => zone !== "") ?? "";

/** SiteZone is where a cluster's schedules start and run when they name no zone. */
export interface SiteZone {
  /** start is the zone a new schedule starts in: the site's, else the browser's. */
  start: string;
  /** inEffect is the zone a schedule naming none runs in: the site's, else UTC. */
  inEffect: string;
}

/** siteZone is the site time zone the classes carry, for schedules. */
export function siteZone(classes: ClusterClass[]): SiteZone {
  const zone = siteZoneOf(classes);
  return { start: zone || browserZone(), inEffect: zone || "UTC" };
}

export const zoneInEffect = ({ data, error }: Poll<ClusterClass[]>): string => {
  if (data !== undefined) {
    return siteZone(data).inEffect;
  }
  return error === undefined ? "" : "zone not read";
};

/** timeZones lists the IANA time zones, with UTC and the current one, which the browser may not list. */
export function timeZones(current: string): string[] {
  return [...new Set(["UTC", current, ...Intl.supportedValuesOf("timeZone")])];
}

/** zoneProblem is what is wrong with a time zone typed in, which only a name from the list is. */
export const zoneProblem = (zone: string): string | undefined =>
  timeZones("").includes(zone.trim()) ? undefined : "Choose a time zone from the list";

/** ZoneField is the one time zone control: type to search the list, and only a name from it is accepted. */
export function ZoneField({
  value,
  onChange,
  error,
}: {
  value: string;
  onChange: (zone: string) => void;
  error?: string | undefined;
}): JSX.Element {
  const listId = useId();
  return (
    <>
      <Field label="Time zone" error={error ?? zoneProblem(value)}>
        {(id) => (
          <input
            id={id}
            list={listId}
            autoComplete="off"
            spellCheck={false}
            value={value}
            onChange={(e) => onChange(e.target.value)}
          />
        )}
      </Field>
      <datalist id={listId}>
        {timeZones(value).map((z) => (
          <option key={z} value={z}>
            {z}
          </option>
        ))}
      </datalist>
    </>
  );
}

const weekdayNames: Record<string, string> = {
  Mon: "Monday",
  Tue: "Tuesday",
  Wed: "Wednesday",
  Thu: "Thursday",
  Fri: "Friday",
  Sat: "Saturday",
  Sun: "Sunday",
};

/** The days of a schedule, by the three letters schedules name them with. */
export const weekdays = Object.keys(weekdayNames);

/** The weekday's full name, as the schedule's three letters stand for it. */
export const weekdayName = (d: string): string => weekdayNames[d] ?? d;

// FieldAria ties a control to its field's message.
export interface FieldAria {
  "aria-invalid"?: boolean;
  "aria-describedby"?: string;
}

// withAria gives a native control the attributes that tie it to its hint and message. The render
// prop may pass them on itself for anything else.
function withAria(control: ReactNode, aria: FieldAria): ReactNode {
  if (isValidElement<FieldAria>(control) && typeof control.type === "string") {
    return cloneElement(control, aria);
  }
  return control;
}

// shows tells whether React renders anything for a node.
function shows(node: ReactNode): boolean {
  return node !== undefined && node !== null && typeof node !== "boolean" && node !== "";
}

// InfoToggle is the small "?" that shows or hides an explanation kept out of the way. It stays
// outside any label, so the control's accessible name is the label alone.
function InfoToggle({
  about,
  open,
  target,
  onToggle,
}: {
  about: string;
  open: boolean;
  target: string;
  onToggle: () => void;
}): JSX.Element {
  const toggle = useRef<HTMLButtonElement>(null);
  const close = useEffectEvent(onToggle);
  useLayoutEffect(() => {
    const tip = document.querySelector<HTMLElement>(`[id="${target}"]`);
    if (!open || tip === null) {
      return noCleanup;
    }
    // Above its toggle where it would cover the buttons under the form. A margin from before would
    // be measured with it.
    tip.style.marginBlockStart = "";
    const under = tip.getBoundingClientRect();
    const actions = tip.closest(".wizard, dialog")?.querySelector(".actions, .dialog-actions");
    const limit = actions?.getBoundingClientRect().top ?? window.innerHeight;
    const above = toggle.current?.getBoundingClientRect().top ?? 0;
    const lifted = under.bottom > limit && above - tipGap >= under.height;
    tip.style.marginBlockStart = lifted ? `${above - tipGap - under.bottom}px` : "";
    // Capture, so that Escape closes the explanation alone and not the dialog or page under it.
    const onKey = (e: KeyboardEvent): void => {
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        close();
      }
    };
    document.addEventListener("keydown", onKey, true);
    return () => document.removeEventListener("keydown", onKey, true);
  }, [open, target]);
  return (
    <button
      ref={toggle}
      type="button"
      className="info-toggle"
      aria-label={`About ${about}`}
      aria-expanded={open}
      aria-controls={target}
      onClick={onToggle}
    >
      i
    </button>
  );
}

/**
 * Info holds the rare explanation a choice needs, shown only on request. Fields take theirs as
 * Field's info. Info serves a checkbox, a radio or a heading.
 */
export function Info({ about, children }: { about: string; children: ReactNode }): JSX.Element {
  const [open, setOpen] = useState(false);
  const id = useId();
  return (
    <>
      <InfoToggle about={about} open={open} target={id} onToggle={() => setOpen(!open)} />
      <span id={id} className="info-text" hidden={!open}>
        {children}
      </span>
    </>
  );
}

/** Detail keeps a long text, such as a failure's full message, one click behind a short state. */
export function Detail({ children }: { children: ReactNode }): JSX.Element {
  return (
    <details className="detail">
      <summary>Details</summary>
      <div className="detail-text">{children}</div>
    </details>
  );
}

const tipGap = 4;
const rowMenuGap = 4;
const rowMenuEdge = 16;

/**
 * RowMenu keeps a table row's actions behind one small button, so the row stays as wide as its data.
 * Its items are buttons. Choosing one closes the menu.
 */
export function RowMenu({
  label,
  note,
  text,
  children,
}: {
  label: string;
  /** Says what the items do: act at once or go to the plan. */
  note?: string;
  /** A word on the button in place of the dots: the page's own menu. */
  text?: string;
  children: ReactNode;
}): JSX.Element {
  const id = useId();
  const toggle = useRef<HTMLButtonElement>(null);
  const menu = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const m = menu.current;
    const hide = (): void => {
      if (m !== null && "hidePopover" in m && m.matches(":popover-open")) {
        m.hidePopover();
      }
    };
    // Under its button, right edges in line. It is fixed to the window, so scrolling would leave it behind.
    const place = (e: Event): void => {
      const r = toggle.current?.getBoundingClientRect();
      if (m !== null && "newState" in e && e.newState === "open" && r !== undefined) {
        m.style.top = `${r.bottom + rowMenuGap}px`;
        m.style.right = `${window.innerWidth - r.right}px`;
      }
    };
    // Once shown it has a height: above its button when the window lacks room below and has it above.
    const flip = (e: Event): void => {
      const r = toggle.current?.getBoundingClientRect();
      if (m === null || r === undefined || !("newState" in e) || e.newState !== "open") {
        return;
      }
      const box = m.getBoundingClientRect();
      const high = box.height;
      // It keeps a margin to the window's foot, so its last item is never at the very edge.
      if (r.bottom + rowMenuGap + high + rowMenuEdge > window.innerHeight && r.top - rowMenuGap - high >= rowMenuEdge) {
        m.style.top = `${r.top - rowMenuGap - high}px`;
      } else if (r.bottom + rowMenuGap + high + rowMenuEdge > window.innerHeight) {
        m.style.top = `${Math.max(rowMenuGap, window.innerHeight - high - rowMenuEdge)}px`;
      }
      // Right edges in line unless that pushes it past the left edge or the right one.
      const right = Math.min(window.innerWidth - r.right, window.innerWidth - box.width - rowMenuGap);
      m.style.right = `${Math.max(rowMenuGap, right)}px`;
    };
    const away = (e: Event): void => {
      if (!(e.target instanceof Node && m?.contains(e.target) === true)) {
        hide();
      }
    };
    const chosen = (e: Event): void => {
      if (e.target instanceof Element && e.target.closest("button, a") !== null) {
        hide();
      }
    };
    // Arrow keys walk the items, Home and End go to the ends. On the button, Down and Up open the
    // menu at its first or last item. A menu closes when focus moves on, so it never stays open over the page.
    const walk = (e: KeyboardEvent): void => {
      const items = [...(m?.querySelectorAll<HTMLElement>("button:not(:disabled), a[href]") ?? [])];
      const fromButton = e.currentTarget === toggle.current;
      const at = fromButton ? -1 : items.findIndex((i) => i.matches(":focus"));
      const to = {
        ArrowDown: at + 1,
        ArrowUp: fromButton ? items.length - 1 : at - 1,
        Home: 0,
        End: items.length - 1,
      }[e.key];
      if (to === undefined || items.length === 0 || (fromButton && e.key !== "ArrowDown" && e.key !== "ArrowUp")) {
        return;
      }
      e.preventDefault();
      if (fromButton && m !== null && !m.matches(":popover-open")) {
        m.showPopover();
      }
      items[(to + items.length) % items.length]?.focus();
    };
    const left = (e: FocusEvent): void => {
      if (
        e.relatedTarget instanceof Node &&
        m?.contains(e.relatedTarget) === false &&
        e.relatedTarget !== toggle.current
      ) {
        hide();
      }
    };
    const button = toggle.current;
    m?.addEventListener("keydown", walk);
    button?.addEventListener("keydown", walk);
    m?.addEventListener("focusout", left);
    m?.addEventListener("beforetoggle", place);
    m?.addEventListener("toggle", flip);
    m?.addEventListener("click", chosen);
    window.addEventListener("scroll", away, true);
    window.addEventListener("resize", hide);
    return () => {
      m?.removeEventListener("keydown", walk);
      button?.removeEventListener("keydown", walk);
      m?.removeEventListener("focusout", left);
      m?.removeEventListener("beforetoggle", place);
      m?.removeEventListener("toggle", flip);
      m?.removeEventListener("click", chosen);
      window.removeEventListener("scroll", away, true);
      window.removeEventListener("resize", hide);
    };
  }, []);
  return (
    <>
      <button
        ref={toggle}
        type="button"
        className={text === undefined ? "icon row-menu-toggle" : "row-menu-toggle row-menu-text"}
        popoverTarget={id}
        aria-label={label}
      >
        {text === undefined ? (
          <svg viewBox="0 0 16 16" aria-hidden="true">
            <circle cx="3" cy="8" r="1.4" fill="currentColor" />
            <circle cx="8" cy="8" r="1.4" fill="currentColor" />
            <circle cx="13" cy="8" r="1.4" fill="currentColor" />
          </svg>
        ) : (
          <>
            {text}
            <svg viewBox="0 0 16 16" aria-hidden="true">
              <path d="M4 6l4 4 4-4" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
            </svg>
          </>
        )}
      </button>
      <div ref={menu} id={id} className="row-menu" popover="auto">
        {note !== undefined && <div className="row-menu-note">{note}</div>}
        {children}
      </div>
    </>
  );
}

/** MenuGroup sets a heading over some of a menu's items, with a rule above it unless it comes first. */
export function MenuGroup({ heading, children }: { heading: string; children: ReactNode }): JSX.Element {
  return (
    <fieldset className="menu-group">
      <legend className="menu-heading">{heading}</legend>
      {children}
    </fieldset>
  );
}

/** Views is a page's row of view links. On a phone the row scrolls sideways, so the open view is scrolled into sight. */
export function Views({ label, open, children }: { label: string; open: string; children: ReactNode }): JSX.Element {
  const row = useRef<HTMLElement>(null);
  // Once per view opened, so a polled re-render never undoes the reader's own scrolling.
  const shownFor = useRef<string>(undefined);
  useEffect(() => {
    const nav = row.current;
    const shown = nav?.querySelector('[aria-current="page"]');
    if (shownFor.current === open || !nav || !shown) {
      return;
    }
    shownFor.current = open;
    const past = shown.getBoundingClientRect().right - nav.getBoundingClientRect().right;
    if (past > 0) {
      nav.scrollLeft += past;
    }
  });
  return (
    <nav ref={row} className="views" aria-label={label}>
      {children}
    </nav>
  );
}

// Field labels one control. The control is the single child and gets the generated id, and with an
// error the attributes that tie it to the message shown under it. A hint is a few words that stay
// in view. info is the rare longer explanation, shown on request.
/**
 * CopiedFrom names the cluster a form started from and the labels of the fields whose values it
 * copied, so that each such field says so. A label also matches the same label with a family after it.
 */
export const CopiedFrom = createContext<{ from: string; labels: readonly string[] } | undefined>(undefined);

export function Field({
  label,
  hint,
  info,
  error,
  children,
}: {
  label: string;
  hint?: ReactNode;
  info?: ReactNode;
  error?: string | undefined;
  children: (id: string, aria: FieldAria) => ReactNode;
}): JSX.Element {
  const id = useId();
  const [open, setOpen] = useState(false);
  const copied = useContext(CopiedFrom);
  const marked = copied?.labels.some((l) => label === l || label.startsWith(`${l} `)) === true;
  const message = error ?? "";
  const hinted = shows(hint);
  const informed = shows(info);
  const describedBy = [
    message === "" ? "" : `${id}-error`,
    hinted ? `${id}-hint` : "",
    informed && open ? `${id}-info` : "",
  ]
    .filter(Boolean)
    .join(" ");
  const aria: FieldAria = {};
  if (message !== "") {
    aria["aria-invalid"] = true;
  }
  if (describedBy !== "") {
    aria["aria-describedby"] = describedBy;
  }
  return (
    <div className={message === "" ? "field" : "field invalid"}>
      <div className="field-label">
        <label htmlFor={id}>{label}</label>
        {informed && <InfoToggle about={label} open={open} target={`${id}-info`} onToggle={() => setOpen(!open)} />}
      </div>
      <div className="field-control">
        {withAria(children(id, aria), aria)}
        {message !== "" && (
          <div className="field-error" id={`${id}-error`}>
            {message}
          </div>
        )}
        {marked && <div className="hint">Copied from {copied?.from}</div>}
        {hinted && (
          <div className="hint" id={`${id}-hint`}>
            {hint}
          </div>
        )}
        {informed && (
          <div className="info-text" id={`${id}-info`} hidden={!open}>
            {info}
          </div>
        )}
      </div>
    </div>
  );
}

/** Choice picks one of a list. It starts at none. An optional one can be left to the default. */
export function Choice({
  id,
  value,
  options,
  labels,
  optional,
  onChoose,
}: {
  id: string;
  value: string;
  options: string[];
  // What an option reads as, where that differs from its value.
  labels?: Record<string, string>;
  // What leaving it unchosen means, for a choice that may be left.
  optional?: string;
  onChoose: (v: string) => void;
}): JSX.Element {
  return (
    <select id={id} value={value} onChange={(e) => onChoose(e.target.value)}>
      <option value="" disabled={optional === undefined}>
        {optional ?? "Choose…"}
      </option>
      {/* A value kept from before that is no longer offered shows as it is, for its own error. */}
      {value !== "" && !options.includes(value) && <option value={value}>{labels?.[value] ?? value}</option>}
      {options.map((o) => (
        <option key={o} value={o}>
          {labels?.[o] ?? o}
        </option>
      ))}
    </select>
  );
}

/** How many of a log's last lines show: about a screen of them. */
export const logLines = 60;

// firstField is the dialog body's first control that takes the focus. Of a radio group, the chosen
// radio, where the arrow keys move from.
function firstField(d: HTMLElement): HTMLElement | null {
  const first = d.querySelector<HTMLElement>(
    ".dialog-body :is(input, select, textarea, button):not(:disabled, [type='hidden'])",
  );
  if (first instanceof HTMLInputElement && first.type === "radio") {
    const group = [...d.querySelectorAll<HTMLInputElement>("input[type='radio']")].filter((r) => r.name === first.name);
    return group.find((r) => r.checked) ?? first;
  }
  return first;
}

// showFirstError takes the dialog's first error into view once one shows, since the body scrolls and
// a submit that finds a fault further down would otherwise seem to do nothing. It looks for a moment
// after the submit, as the fault may come from the server.
const errorWait = 4000;
function showFirstError(d: HTMLDialogElement | null): void {
  if (d === null) {
    return;
  }
  const find = (): boolean => {
    const bad = d.querySelector<HTMLElement>("[aria-invalid='true']");
    const box = bad ?? d.querySelector<HTMLElement>(".dialog-body .error[role='alert'], .dialog-body .status-error");
    if (box === null) {
      return false;
    }
    box.scrollIntoView({ block: "center" });
    if (bad !== null) {
      bad.focus({ preventScroll: true });
    }
    return true;
  };
  if (find()) {
    return;
  }
  const watch = new MutationObserver(() => {
    if (find()) {
      watch.disconnect();
    }
  });
  watch.observe(d, { childList: true, subtree: true, attributes: true, attributeFilter: ["aria-invalid"] });
  setTimeout(() => watch.disconnect(), errorWait);
}

/** Set where a row's switch opens its dialog: on is what the switch was set to, so the dialog asks no on or off of its own. */
const SwitchedContext = createContext<{ on: boolean } | null>(null);
export const SwitchedTo = SwitchedContext.Provider;
export const useSwitched = (): { on: boolean } | null => useContext(SwitchedContext);

const noCleanup = (): void => undefined;

// Dialog is a modal window. Its body and actions are a form: Enter submits it through onSubmit,
// which the primary action triggers as the form's submit button. Closing it, by Cancel, Escape or
// the close button, gives the focus back to what had it before it opened. While a write made from it
// runs, none of those closes it.
export function Dialog({
  title,
  onClose,
  onSubmit,
  children,
  consequence,
  actions,
}: {
  title: string;
  onClose: () => void;
  onSubmit?: () => void;
  children: ReactNode;
  /** What the change does to the nodes, in one bar directly above the buttons. */
  consequence?: ReactNode;
  actions: ReactNode;
}): JSX.Element {
  const ref = useRef<HTMLDialogElement>(null);
  const titleId = useId();
  const docs = docsLink(title);
  const busy = useWriteSinceMount();
  useEffect(() => {
    if (!busy) {
      return noCleanup;
    }
    const held = [
      ...(ref.current?.querySelectorAll<HTMLButtonElement>(".dialog-actions button[type=button]") ?? []),
    ].filter((b) => !b.disabled);
    for (const b of held) {
      b.disabled = true;
    }
    return () => {
      for (const b of held) {
        b.disabled = false;
      }
    };
  }, [busy]);
  useLayoutEffect(() => {
    const opener = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const d = ref.current;
    if (d && !d.open) {
      d.showModal();
      // showModal focuses the header's close button, the first control. The work starts at the body's.
      firstField(d)?.focus();
    }
    return () => giveFocusBack(opener, d);
  }, []);
  return (
    <dialog
      ref={ref}
      className="dialog"
      aria-labelledby={titleId}
      onCancel={(e) => {
        e.preventDefault();
        if (!busy) {
          onClose();
        }
      }}
    >
      <div className="dialog-title">
        <h2 id={titleId}>{title}</h2>
        {docs !== undefined && (
          <a className="dialog-docs" href={docs} target="_blank" rel="noreferrer">
            Docs
          </a>
        )}
        <button type="button" className="dialog-close" aria-label="Close" disabled={busy} onClick={onClose}>
          ×
        </button>
      </div>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          onSubmit?.();
          showFirstError(ref.current);
        }}
      >
        <div className="dialog-body">{children}</div>
        {consequence !== undefined && <output className="warning consequence">{consequence}</output>}
        <div className="dialog-actions">{actions}</div>
      </form>
    </dialog>
  );
}

export { stageLabel } from "./staging-context";

// useChange stages one change on a page that stages them, or else makes it, and closes the dialog
// once the server accepts it.
export function useChange(
  c: Cluster,
  onClose: () => void,
): { busy: boolean; error: string | undefined; send: (req: ChangeRequest) => Promise<void> } {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const staging = useStaging();
  const send = async (req: ChangeRequest): Promise<void> => {
    setBusy(true);
    setError(undefined);
    try {
      await (staging === null ? api.change(c, req) : staging.stage(req));
      onClose();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  return { busy, error, send };
}

/**
 * useOpenAtTop scrolls to the top of the card holding the step tabs when another step shows, so its
 * heading and the tabs stay in view, and focuses the step's heading. A field with a problem takes the focus after it.
 */
export function useOpenAtTop(
  step: string,
  tabs: RefObject<HTMLElement | null>,
  heading: RefObject<HTMLElement | null>,
): void {
  const shown = useRef(step);
  useEffect(() => {
    if (shown.current !== step) {
      shown.current = step;
      const scroller = tabs.current?.closest(".content");
      if (scroller) {
        scroller.scrollTop = 0;
      } else {
        (tabs.current?.closest(".panel, .box") ?? tabs.current)?.scrollIntoView({ block: "start" });
      }
      heading.current?.focus({ preventScroll: true });
    }
  }, [step, tabs, heading]);
}

/** The demo's strip and its writes turned off, where the pages that use ui reach them. */
export { DemoNotice } from "./demo";
