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
import { Submit } from "./blocked";
import { docsLink } from "./docs";
import { giveFocusBack } from "./focus";
import { keepCache, timesEmptied } from "./poll-cache";
import { useStaging } from "./staging-context";
import type { ActivityEntry, ChangeRequest, Cluster, ClusterClass, Silence, Usage, ManagementSettings } from "./types";
import { useWriteSinceMount } from "./writes";

export const minPassphrase = 16;

export const StatePassphrase = createContext(true);

export const useStatePassphrase = (): boolean => useContext(StatePassphrase);

export function passphraseWhy(passphrase: string): string | undefined {
  if (passphrase === "") {
    return "Enter the state passphrase";
  }
  return passphraseShort(passphrase) ? `Use at least ${minPassphrase} characters` : undefined;
}

export const passphraseMissing = (ask: boolean, passphrase: string): boolean => ask && passphraseShort(passphrase);

export function passphraseShort(passphrase: string): boolean {
  // oxlint-disable-next-line typescript/no-misused-spread -- code points are what is counted
  return [...passphrase].length < minPassphrase;
}

const firstServerError = 500;

export function errorMessage(err: unknown): string {
  if (err instanceof ApiError && err.requestId !== "" && err.status >= firstServerError) {
    return `${err.message}${referenceMark}${err.requestId}`;
  }
  return err instanceof Error ? err.message : String(err);
}

export function filled(s: string | null | undefined): s is string {
  return s !== undefined && s !== null && s !== "";
}

const distributionNames: Record<string, string> = { rke2: "RKE2", k3s: "k3s", kubeadm: "kubeadm", talos: "Talos" };

export const distributionName = (d: string): string => distributionNames[d] ?? d;

export const shortVersion = (v: string): string => v.replace(/\+.*$/u, "");

const cniNames: Record<string, string> = { cilium: "Cilium", calico: "Calico", canal: "Canal", flannel: "Flannel" };

export const cniName = (n: string): string => cniNames[n] ?? n;

const classCNI: Record<string, string> = { rke2: "canal", k3s: "flannel", talos: "flannel" };

export const clusterCNI = (chosen: string | undefined, distribution: string): string =>
  cniName(chosen ?? classCNI[distribution] ?? "");

export const registerHint = "Joins the Rancher that another Kubehenge cluster runs";
export const registeredWithRancher = "Registered with Rancher";

export const headlampHint = "A cluster web interface, signed in as each user";
export const headlampViewLabel = "Read-only without sign-in";
export const headlampViewHint = "Anyone who reaches it reads all but Secrets";

export function headlampText(enabled: boolean, hostname: string | undefined, view: boolean): string {
  if (!enabled) {
    return "Off";
  }
  return `On${filled(hostname) ? `, at ${hostname}` : ""}${view ? ", read-only for everyone" : ""}`;
}

export const istioHint = "Sidecar-free mesh, joined by labelling a namespace istio.io/dataplane-mode=ambient";
export const istioText = (on: boolean): string => (on ? "On, ambient mode" : "Off");

export const snapshotsText = (on: boolean): string => (on ? "On, with the cluster's token" : "Off");

export const haGroupsText = (on: boolean): string => (on ? "On, Sys.Audit on / for the token" : "Off");

export const maxWorkers = 100;

export const sole = (names: string[]): string | undefined => (names.length === 1 ? names[0] : undefined);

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

export const pollRunning = 3000;
export const pollIdle = 30_000;

export interface Poll<T> {
  data: T | undefined;
  error: string | undefined;
  errorStatus: number | undefined;
  reload: () => Promise<void>;
  next: () => number;
  put: (change: (shown: T | undefined) => T | undefined) => void;
  stale: boolean;
}

export interface Kept<T> {
  cache: Map<string, T>;
  key: string;
  seed?: T | undefined;
}

export const pollCache = <T,>(): Map<string, T> => keepCache(new Map<string, T>());

const classesCache = pollCache<ClusterClass[]>();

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
  const shownText = useRef(data === undefined ? "" : JSON.stringify(data));
  const latest = useRef(data);
  const answered = useRef(0);
  const [late, setLate] = useState(false);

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
  if (c.conditions.some((x) => x.type === "TopologyReconciled" && x.reason === "ClusterClassNotReconciled")) {
    return { state: "progress", text: "Waiting for ClusterClass" };
  }
  return { state: "progress", text: "Provisioning" };
}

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

export function abnormal(type: string, status: string): boolean {
  return negativePolarity.has(type) ? status === "True" : status !== "True";
}

export function BreakableText({ text }: { text: string }): JSX.Element {
  const parts = text.split(/(?<=[=:/+])/u);
  return (
    <>
      {parts.map((part, i) => (
        // oxlint-disable-next-line react/no-array-index-key
        <Fragment key={i}>
          {part}
          {i < parts.length - 1 && <wbr />}
        </Fragment>
      ))}
    </>
  );
}

export function Status({ state, text }: { state: Health | "idle" | "warning" | "changed"; text: string }): JSX.Element {
  return <span className={`status status-${state}`}>{text}</span>;
}

export const onlyChanging = (nodes: { ready: boolean; silenced?: Silence }[]): boolean =>
  nodes.every((n) => n.ready || n.silenced?.change === true);

const clockOf = (d: Date): string => d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });

export function silenceText(s: Silence, now: Date = new Date()): string {
  if (s.change === true || s.until === undefined) {
    return "Silenced for the change";
  }
  const end = new Date(s.until);
  const day = end.toDateString() === now.toDateString() ? "" : `${end.toLocaleDateString([], { weekday: "short" })} `;
  return `Silenced until ${day}${clockOf(end)}`;
}

export interface Problem {
  key: string;
  severity: "error" | "warning" | "progress";
  title: string;
  subject?: string;
  detail?: string | undefined;
  remedy?: string | undefined;
  command?: string | undefined;
  actions?: ReactNode;
  acts?: boolean;
  scope?: ReactNode;
  since?: string | undefined;
  silenced?: string | undefined;
  direct?: ReactNode;
  bare?: boolean;
}

const plain = (text: string | undefined): string => (text ?? "").replaceAll("`", "");

const firstSentence = (text: string): string => /^.*?(?:[.!?](?=\s+[A-Z0-9]|$)|(?=\n))/su.exec(text)?.[0] ?? text;

export const revealed = (el: HTMLElement | null): void => {
  el?.scrollIntoView?.({ block: "nearest" });
};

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
          <Submit busy={busy} problem={passphraseWhy(passphrase)}>
            {action}
          </Submit>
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

export function Copy({
  text,
  label,
  className,
  ariaLabel,
  onCopied,
}: {
  text: string;
  label: string;
  className?: string;
  ariaLabel?: string;
  onCopied?: () => void;
}): JSX.Element {
  const { copied, refused, copy } = useCopy();
  return (
    <>
      <button
        type="button"
        className={className}
        aria-label={ariaLabel}
        onClick={() => {
          void copy(text, onCopied);
        }}
      >
        {copied ? "Copied" : label}
      </button>
      <CopyRefused refused={refused} />
    </>
  );
}

export function useCopy(): {
  copied: boolean;
  refused: boolean;
  copy: (text: string, then?: () => void) => Promise<void>;
  reset: () => void;
} {
  const [state, setState] = useState<"copied" | "refused">();
  return {
    copied: state === "copied",
    refused: state === "refused",
    copy: async (text, then) => {
      try {
        await navigator.clipboard.writeText(text);
        setState("copied");
        then?.();
      } catch {
        setState("refused");
      }
    },
    reset: () => setState(undefined),
  };
}

export function CopyRefused({ refused }: { refused: boolean }): JSX.Element | null {
  return refused ? (
    <div className="error" role="alert">
      The browser refused to copy.
    </div>
  ) : null;
}

const hasSteps = (p: Problem): boolean =>
  filled(p.detail) || filled(p.remedy) || p.command !== undefined || p.actions !== undefined;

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

function FaultName({ p }: { p: Problem }): JSX.Element | null {
  return p.bare === true ? null : <Status state={p.silenced === undefined ? p.severity : "idle"} text={p.title} />;
}

function Fault({ p }: { p: Problem }): JSX.Element {
  const [open, setOpen] = useState(false);
  const id = useId();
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

const pair = ([big, bigUnit]: [number, string], [small, smallUnit]: [number, string]): string =>
  small === 0 ? `${big} ${bigUnit}` : `${big} ${bigUnit} ${small} ${smallUnit}`;

export function Elapsed({ since }: { since: string }): JSX.Element {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), msPerSecond);
    return () => window.clearInterval(t);
  }, []);
  return <span className="elapsed">{duration(now - new Date(since).getTime())}</span>;
}

const goDuration = /\b(?:(?<h>\d+)h)?(?:(?<m>\d+)m)?(?<s>\d+(?:\.\d+)?)s\b/u;
const goDurations = new RegExp(goDuration.source, "gu");

export function readableDurations(text: string): string {
  return text.replaceAll(goDurations, (found) => {
    const g = goDuration.exec(found)?.groups ?? {};
    const seconds =
      (Number(g["h"] ?? 0) * secondsPerMinute + Number(g["m"] ?? 0)) * secondsPerMinute + Number(g["s"] ?? 0);
    return duration(seconds * msPerSecond);
  });
}

const isoDate = /\d{4}-\d{2}-\d{2}/gu;

export function localDates(text: string): string {
  return localTimes(text).replaceAll(isoDate, (day) => dateOnly(`${day}T12:00:00`));
}

const isoStamp = /\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z/gu;

export const localTimes = (text: string): string => text.replaceAll(isoStamp, (stamp) => dateTime(stamp));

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

export const dateTime = (at: string | number | Date, timeZone?: string): string => shortDate(at, true, timeZone);

export const dateOnly = (at: string | number | Date): string => shortDate(at, false);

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

export const cpuText = (u: Usage | undefined): string =>
  u === undefined ? unknownCount : `${String(Number(u.cpu.toFixed(1)))} of ${String(u.cores)} cores`;

export const memoryText = (u: Usage | undefined): string =>
  u === undefined ? unknownCount : `${bytes(u.memory)} of ${bytes(u.maxMemory)}`;

export const shownNumber = (n: number): string => (Number.isNaN(n) ? "" : String(n));
export const typedNumber = (s: string): number => (s.trim() === "" ? Number.NaN : Number(s));

export function sentence(message: string): string {
  const s = message.trim();
  if (!s) {
    return s;
  }
  const capital = s.charAt(0).toUpperCase() + s.slice(1);
  return /[.!?…:]$/u.test(capital) ? capital : `${capital}.`;
}

const codeSpan = /`(?<code>[^`\n]+)`/gu;

export function Said({ text }: { text: string }): JSX.Element {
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

export function ErrorBox({
  message,
  focus = false,
}: {
  message?: string | undefined;
  focus?: boolean;
}): JSX.Element | null {
  const ref = useRef<HTMLDivElement>(null);
  const shown = message !== undefined && message !== "";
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

export const waitMillis = (message: string): number =>
  Number(waitPattern.exec(message)?.groups?.["seconds"] ?? 0) * msPerSecond;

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

const enDash = 0x20_13;

export const unknownCount = String.fromCodePoint(enDash);

export function ReadError({
  read,
  readAt,
}: {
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

export interface Once<T> {
  data: T | undefined;
  error: string | undefined;
  reload: () => Promise<void>;
}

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

const knownErrors: [RegExp, string][] = [
  [/^etcdserver: request timed out/iu, "The cluster's database is slow to answer. Try again in a moment."],
  [/^namespace: \S+ not made: /iu, "Namespace not made. Try again."],
];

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

// Some browsers read a download's URL only after click returns, and revoking at once cancels it.
const revokeDownloadAfterMs = 60_000;

export const bundleName = (ns: string, name: string, at = new Date()): string =>
  `${ns}-${name}-${at
    .toISOString()
    .replaceAll(/[-:]/gu, "")
    .replace(/\.\d+Z$/u, "Z")}.tar.gz`;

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

export const browserZone = (): string => new Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";

export const scheduleTime = (at: string, zone: string | undefined): string =>
  zone === undefined || zone === browserZone() ? dateTime(at) : `${dateTime(at, zone)} ${zone}`;

export const siteZoneOf = (classes: { annotations?: Record<string, string> | undefined }[]): string =>
  classes.map((c) => c.annotations?.["kubehenge.dev/time-zone"] ?? "").find((zone) => zone !== "") ?? "";

export interface SiteZone {
  start: string;
  inEffect: string;
}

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

export function timeZones(current: string): string[] {
  return [...new Set(["UTC", current, ...Intl.supportedValuesOf("timeZone")])];
}

export const zoneProblem = (zone: string): string | undefined =>
  timeZones("").includes(zone.trim()) ? undefined : "Choose a time zone from the list";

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

export const weekdays = Object.keys(weekdayNames);

export const weekdayName = (d: string): string => weekdayNames[d] ?? d;

export interface FieldAria {
  "aria-invalid"?: boolean;
  "aria-describedby"?: string;
}

function withAria(control: ReactNode, aria: FieldAria): ReactNode {
  if (isValidElement<FieldAria>(control) && typeof control.type === "string") {
    return cloneElement(control, aria);
  }
  return control;
}

function shows(node: ReactNode): boolean {
  return node !== undefined && node !== null && typeof node !== "boolean" && node !== "";
}

function ownMargin(element: HTMLElement): number {
  return Number(getComputedStyle(element).marginBlockStart.replace("px", "")) || 0;
}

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
    tip.style.marginBlockStart = "";
    tip.style.translate = "";
    const button = toggle.current?.getBoundingClientRect();
    const start = tip.getBoundingClientRect();
    if (button !== undefined && start.top < button.bottom && start.bottom > button.top) {
      const own = ownMargin(tip);
      tip.style.marginBlockStart = `${own + button.bottom + tipGap - start.top}px`;
    }
    const under = tip.getBoundingClientRect();
    const actions = tip.closest(".wizard, dialog")?.querySelector(".actions, .dialog-actions");
    const limit = actions?.getBoundingClientRect().top ?? window.innerHeight;
    const above = button?.top ?? 0;
    if (under.bottom > limit && above - tipGap >= under.height) {
      const own = ownMargin(tip);
      tip.style.marginBlockStart = `${own + above - tipGap - under.bottom}px`;
    }
    const scroller = tip.closest(".scroll")?.getBoundingClientRect();
    const edge = document.documentElement.clientWidth - tipMargin;
    const beyond = Math.min(0, Math.min(edge, scroller?.right ?? edge) - under.right);
    const shift = Math.max(Math.max(tipMargin, scroller?.left ?? 0) - under.left, beyond);
    tip.style.translate = shift === 0 ? "" : `${shift}px`;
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

export function Detail({ children }: { children: ReactNode }): JSX.Element {
  return (
    <details className="detail">
      <summary>Details</summary>
      <div className="detail-text">{children}</div>
    </details>
  );
}

const tipGap = 4;
const tipMargin = 8;
const rowMenuGap = 4;
const rowMenuEdge = 16;

export function RowMenu({
  label,
  note,
  text,
  children,
}: {
  label: string;
  note?: string;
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
    const place = (e: Event): void => {
      const r = toggle.current?.getBoundingClientRect();
      if (m !== null && "newState" in e && e.newState === "open" && r !== undefined) {
        m.style.top = `${r.bottom + rowMenuGap}px`;
        m.style.right = `${window.innerWidth - r.right}px`;
      }
    };
    const flip = (e: Event): void => {
      const r = toggle.current?.getBoundingClientRect();
      if (m === null || r === undefined || !("newState" in e) || e.newState !== "open") {
        return;
      }
      const box = m.getBoundingClientRect();
      const high = box.height;
      if (r.bottom + rowMenuGap + high + rowMenuEdge > window.innerHeight && r.top - rowMenuGap - high >= rowMenuEdge) {
        m.style.top = `${r.top - rowMenuGap - high}px`;
      } else if (r.bottom + rowMenuGap + high + rowMenuEdge > window.innerHeight) {
        m.style.top = `${Math.max(rowMenuGap, window.innerHeight - high - rowMenuEdge)}px`;
      }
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

export function MenuGroup({ heading, children }: { heading: string; children: ReactNode }): JSX.Element {
  return (
    <fieldset className="menu-group">
      <legend className="menu-heading">{heading}</legend>
      {children}
    </fieldset>
  );
}

export function Views({ label, open, children }: { label: string; open: string; children: ReactNode }): JSX.Element {
  const row = useRef<HTMLElement>(null);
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
  labels?: Record<string, string>;
  optional?: string;
  onChoose: (v: string) => void;
}): JSX.Element {
  return (
    <select id={id} value={value} onChange={(e) => onChoose(e.target.value)}>
      <option value="" disabled={optional === undefined}>
        {optional ?? "Choose…"}
      </option>
      {value !== "" && !options.includes(value) && <option value={value}>{labels?.[value] ?? value}</option>}
      {options.map((o) => (
        <option key={o} value={o}>
          {labels?.[o] ?? o}
        </option>
      ))}
    </select>
  );
}

export const logLines = 60;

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

const SwitchedContext = createContext<{ on: boolean } | null>(null);
export const SwitchedTo = SwitchedContext.Provider;
export const useSwitched = (): { on: boolean } | null => useContext(SwitchedContext);

const noCleanup = (): void => undefined;

const untyped = new Set(["checkbox", "radio", "file", "search"]);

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
  consequence?: ReactNode;
  actions: ReactNode;
}): JSX.Element {
  const ref = useRef<HTMLDialogElement>(null);
  const titleId = useId();
  const docs = docsLink(title);
  const busy = useWriteSinceMount();
  const [asking, setAsking] = useState(false);
  const typed = (): HTMLElement | null => ref.current?.querySelector<HTMLElement>("[data-typed]") ?? null;
  const keep = (): void => {
    setAsking(false);
    typed()?.focus();
  };
  const close = (): void => {
    if (busy) {
      return;
    }
    if (asking) {
      keep();
    } else if (typed() === null) {
      onClose();
    } else {
      setAsking(true);
    }
  };
  useEffect(() => {
    if (asking) {
      ref.current?.querySelector<HTMLButtonElement>(".dialog-actions button")?.focus();
    }
  }, [asking]);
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
      firstField(d)?.focus();
    }
    return () => giveFocusBack(opener, d);
  }, []);
  return (
    // oxlint-disable-next-line jsx-a11y/no-noninteractive-element-interactions -- a dialog takes Escape and backdrop clicks itself
    <dialog
      ref={ref}
      className="dialog"
      aria-labelledby={titleId}
      onCancel={(e) => {
        e.preventDefault();
        close();
      }}
      onKeyDown={(e) => {
        if (e.key === "Escape" && !e.defaultPrevented && typed() !== null) {
          e.preventDefault();
          close();
        }
      }}
      onClick={(e) => {
        if (e.target === e.currentTarget && typed() !== null) {
          close();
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
        <button type="button" className="dialog-close" aria-label="Close" disabled={busy} onClick={close}>
          ×
        </button>
      </div>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          if (!asking) {
            onSubmit?.();
            showFirstError(ref.current);
          }
        }}
        onInput={(e) => {
          const t = e.target;
          if (t instanceof HTMLTextAreaElement || (t instanceof HTMLInputElement && !untyped.has(t.type))) {
            t.dataset["typed"] = "";
          }
        }}
      >
        <div className="dialog-body">{children}</div>
        {consequence !== undefined && <output className="warning consequence">{consequence}</output>}
        <div className="dialog-actions">
          {asking ? (
            <>
              <span className="action-reason">Discard changes?</span>
              <button type="button" onClick={keep}>
                Keep editing
              </button>
              <button type="button" className="danger" onClick={onClose}>
                Discard
              </button>
            </>
          ) : (
            actions
          )}
        </div>
      </form>
    </dialog>
  );
}

export { stageLabel } from "./staging-context";
export { Submit } from "./blocked";

const pageLoaded = Date.now();
const clockSlack = 60_000;

function useWho(what: string, cluster?: Cluster): ActivityEntry | undefined {
  const [found, setFound] = useState<ActivityEntry>();
  const ns = cluster?.namespace;
  const name = cluster?.name;
  useEffect(() => {
    const read = async (): Promise<void> => {
      try {
        const { entries } =
          ns === undefined || name === undefined ? await api.activity(1) : await api.clusterActivity(ns, name, 1);
        const since = pageLoaded - clockSlack;
        setFound(entries.find((e) => e.what === what && e.failed !== true && Date.parse(e.at) >= since));
      } catch {
        setFound(undefined);
      }
    };
    void read();
  }, [what, ns, name]);
  return found;
}

const shortWords = 2;

function Clash({ text, use, onUse }: { text: string; use: string; onUse: () => void }): JSX.Element {
  const said = useId();
  return (
    <p className="theirs">
      <span id={said} role="alert">
        {text}
      </span>
      <button type="button" aria-describedby={said} onClick={onUse}>
        {use}
      </button>
    </p>
  );
}

export const Clashing = createContext<ReadonlyMap<keyof ManagementSettings, JSX.Element>>(new Map());

export function Clashed({ of, name }: { of: keyof ManagementSettings; name?: string }): JSX.Element | null {
  const clash = useContext(Clashing).get(of);
  if (clash === undefined || name === undefined) {
    return clash ?? null;
  }
  return (
    <div>
      <strong>{name}</strong>
      {clash}
    </div>
  );
}

function ChangedTo({ value, what, onUse }: { value: string; what: string; onUse: () => void }): JSX.Element {
  const by = useWho(what);
  const shown = value === "" ? "none" : value;
  return (
    <Clash
      text={by === undefined ? `Changed to ${shown} meanwhile` : `${by.user} set ${shown} ${age(by.at)} ago`}
      use={shown.split(" ").length > shortWords ? "Use theirs" : `Use ${shown}`}
      onUse={onUse}
    />
  );
}

export function Theirs({
  value,
  what,
  onUse,
}: {
  value: string | undefined;
  what: string;
  onUse: () => void;
}): JSX.Element | null {
  return value === undefined ? null : <ChangedTo value={value} what={what} onUse={onUse} />;
}

export function EntryTheirs({
  name,
  change,
  what,
  onUse,
}: {
  name: string;
  change: "added" | "changed" | "removed";
  what: string;
  onUse: () => void;
}): JSX.Element {
  const by = useWho(what);
  return (
    <Clash
      text={by === undefined ? `${name} was ${change} meanwhile` : `${by.user} ${change} ${name} ${age(by.at)} ago`}
      use="Use theirs"
      onUse={onUse}
    />
  );
}

export function PlanTheirs({ cluster, onUse }: { cluster: Cluster; onUse: () => void }): JSX.Element {
  const by = useWho("changed cluster", cluster);
  return (
    <Clash
      text={by === undefined ? "Changed meanwhile" : `Changed by ${by.user} ${age(by.at)} ago`}
      use="Use theirs"
      onUse={onUse}
    />
  );
}

export const settingsWrites = {
  apply: "management cluster apply started",
  backups: "management cluster backups set up",
  upgrades: "appliance upgrade policy set",
};

export function replacedBy(c: Cluster, req: ChangeRequest): string {
  const pools = new Set([req.pools, req.workerPools, req.autoscaling].flatMap((p) => Object.keys(p ?? {})));
  return JSON.stringify([
    req.version === undefined ? null : c.version,
    req.controlPlaneReplicas === undefined ? null : c.controlPlane.desired,
    req.controlPlaneTimeouts === undefined ? null : c.controlPlaneTimeouts,
    c.workerPools.filter((p) => pools.has(p.name)).map(({ replicas, ...p }) => [p, p.autoscaling ? null : replicas]),
    Object.keys(req.variables ?? {}).map((k) => c.variables[k]),
  ]);
}

export function useChange(
  c: Cluster,
  onClose: () => void,
): { busy: boolean; error: string | undefined; send: (req: ChangeRequest, from?: Cluster) => Promise<void> } {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const staging = useStaging();
  const opened = useRef(c);
  const send = async (req: ChangeRequest, from = opened.current): Promise<void> => {
    if (staging?.staged === undefined && replacedBy(from, req) !== replacedBy(c, req)) {
      opened.current = c;
      setError("The cluster changed meanwhile. Press again to use yours.");
      return;
    }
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

export { DemoNotice } from "./demo";

const other = "__other__";

export function OtherChoice({
  id,
  label,
  value,
  options,
  optional,
  onChange,
}: {
  id: string;
  label: string;
  value: string;
  options: string[];
  optional?: string;
  onChange: (v: string) => void;
}): JSX.Element {
  const [typing, setTyping] = useState(false);
  const [kept, setKept] = useState(false);
  const typed = typing || (value !== "" && !options.includes(value));
  if (options.length === 0 || kept) {
    return (
      <input
        id={id}
        autoComplete="off"
        value={value}
        onFocus={() => setKept(true)}
        onBlur={() => setKept(value !== "")}
        onChange={(e) => onChange(e.target.value.trim())}
      />
    );
  }
  return (
    <>
      <select
        id={id}
        value={typed ? other : value}
        onChange={(e) => {
          const choice = e.target.value;
          setTyping(choice === other);
          onChange(choice === other ? "" : choice);
        }}
      >
        <option value="" disabled={optional === undefined}>
          {optional ?? "Choose…"}
        </option>
        {options.map((o) => (
          <option key={o} value={o}>
            {o}
          </option>
        ))}
        <option value={other}>Other…</option>
      </select>
      {typed && (
        <input
          aria-label={`${label}, other`}
          autoComplete="off"
          value={value}
          onChange={(e) => onChange(e.target.value.trim())}
        />
      )}
    </>
  );
}
