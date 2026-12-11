import { useEffect, useState, type JSX, type ReactNode } from "react";

import { api, setUpgradingHandler } from "./api";
import logo from "./logo.svg";
import { RunStages, type Stage } from "./RunStages";
import type { UpgradeState } from "./types";
import { Detail, sentence } from "./ui";

// The screen asks the server this often, and leaves this long after a success.
const pollEvery = 3000;
const leaveAfter = 3000;
const msPerSecond = 1000;

const reloadPage = (): void => {
  window.location.reload();
};

const secondsPerMinute = 60;

// The updater's steps, in the order it takes them.
const steps = [
  "Read the release index",
  "Download the release",
  "Install",
  "Restart the interface",
  "Check that it serves",
];

type Outcome = "upgraded" | "failed" | "stopped";

// outcomeOf tells how an upgrade ended from the server's answer, or undefined while it goes on. The
// release before it is from, when known. An answer of another release is the upgrade done.
export function outcomeOf(s: UpgradeState, from: string | undefined): Outcome | undefined {
  if (s.state === "updating") {
    return undefined;
  }
  if (s.state === "failed") {
    return "failed";
  }
  return from === undefined || s.version !== from ? "upgraded" : "stopped";
}

const headings: Record<Outcome | "running", (to: string | undefined) => string> = {
  running: (to) => (to === undefined ? "Upgrading Kubehenge" : `Upgrading to ${to}`),
  upgraded: (to) => (to === undefined ? "Upgraded Kubehenge" : `Upgraded to ${to}`),
  failed: (to) => (to === undefined ? "Kubehenge upgrade failed" : `Upgrade to ${to} failed`),
  stopped: (to) => (to === undefined ? "Kubehenge upgrade failed" : `Upgrade to ${to} failed`),
};

// stagesOf marks each step done, current or next. The one an upgrade failed in is the failed one.
function stagesOf(outcome: Outcome | undefined, step: string | undefined): Stage[] {
  const at = outcome === "upgraded" ? steps.length : Math.max(0, steps.indexOf(step ?? ""));
  return steps.map((name, i) => {
    if (i < at) {
      return { name, state: "done" };
    }
    if (i === at) {
      return { name, state: outcome === "failed" ? "failed" : "running" };
    }
    return { name, state: "waiting" };
  });
}

// firstSentence is the part of the updater's error that tells why, without the detail after it.
function firstSentence(text: string): string {
  return sentence(text.trim().split(/(?<=[.!?])\s/u)[0] ?? "");
}

function elapsedText(seconds: number): string {
  return `${Math.floor(seconds / secondsPerMinute)}:${String(seconds % secondsPerMinute).padStart(2, "0")}`;
}

// UpgradeScreen replaces the app while the appliance upgrades. It needs no session: it asks the
// server how far the upgrade is and, once it is over, goes to the sign-in page by reloading.
export function UpgradeScreen({
  from,
  to,
  onLeave = reloadPage,
}: {
  /** The release that ran when the upgrade began, when known. */
  from?: string | undefined;
  to?: string | undefined;
  onLeave?: () => void;
}): JSX.Element {
  const [seconds, setSeconds] = useState(0);
  const [step, setStep] = useState<string>();
  const [now, setNow] = useState<UpgradeState>();
  const [target, setTarget] = useState(to);
  const [outcome, setOutcome] = useState<Outcome>();
  // The release before the upgrade, learnt from the first answer when the page was not told.
  const [before, setBefore] = useState(from);

  useEffect(() => {
    const started = Date.now();
    const tick =
      outcome === undefined
        ? window.setInterval(() => setSeconds(Math.floor((Date.now() - started) / msPerSecond)), msPerSecond)
        : undefined;
    return () => window.clearInterval(tick);
  }, [outcome]);

  useEffect(() => {
    let live = true;
    let seen = from;
    const ask = async (): Promise<void> => {
      try {
        const s = await api.upgradeState();
        if (!live) {
          return;
        }
        if (s.state === "updating") {
          seen ??= s.version;
          setBefore(seen);
          setStep(s.step);
          setTarget((was) => s.to ?? was);
        }
        const done = outcomeOf(s, seen);
        if (done !== undefined) {
          setOutcome(done);
          setNow(s);
          if (s.step !== undefined) {
            setStep(s.step);
          }
        }
      } catch {
        // The interface is down while it restarts.
      }
    };
    void ask();
    const poll = window.setInterval(() => {
      void ask();
    }, pollEvery);
    return () => {
      live = false;
      window.clearInterval(poll);
    };
  }, [from]);

  useEffect(() => {
    // A failure stays until the reader chooses to leave.
    const t = outcome === "upgraded" ? window.setTimeout(onLeave, leaveAfter) : undefined;
    return () => window.clearTimeout(t);
  }, [outcome, onLeave]);

  useEffect(() => {
    document.title = "Upgrading · Kubehenge";
  }, []);

  return (
    <main className="upgrading">
      <div className="upgrading-panel">
        <img src={logo} alt="" />
        <h1 aria-live="polite">{headings[outcome ?? "running"](target)}</h1>
        {before !== undefined && target !== undefined && (
          <p className="upgrading-versions">
            From {before} to {target}
          </p>
        )}
        {(outcome === "failed" || outcome === "stopped") && <Failure now={now} before={before} />}
        {outcome !== "stopped" && <RunStages label="Upgrade steps" stages={stagesOf(outcome, step)} />}
        {outcome === undefined && <p className="upgrading-time">{elapsedText(seconds)}</p>}
        {outcome === "upgraded" && <p className="upgrading-time">Opening sign-in</p>}
        {(outcome === "failed" || outcome === "stopped") && (
          <button type="button" className="primary" onClick={onLeave}>
            Sign in
          </button>
        )}
      </div>
    </main>
  );
}

// Failure says what runs now and why the upgrade did not happen.
function Failure({ now, before }: { now: UpgradeState | undefined; before: string | undefined }): JSX.Element {
  const error = now?.error;
  return (
    <>
      <output className="upgrading-now">
        {now?.rolledBack === true ? "Rolled back to" : "Still on"} {now?.version ?? before}
      </output>
      {error !== undefined && <p className="upgrading-reason">{firstSentence(error)}</p>}
      {error !== undefined && <Detail>{error}</Detail>}
    </>
  );
}

// UpgradeGate shows the upgrade screen in place of the app once an upgrade starts, from here or from
// anywhere the server says so.
export function UpgradeGate({ children }: { children: ReactNode }): ReactNode {
  const [upgrading, setUpgrading] = useState<{ to?: string | undefined; from?: string | undefined }>();
  useEffect(() => {
    setUpgradingHandler((to, from) => setUpgrading((was) => was ?? { to, from }));
  }, []);
  return upgrading === undefined ? children : <UpgradeScreen from={upgrading.from} to={upgrading.to} />;
}
