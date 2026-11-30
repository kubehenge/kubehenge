import { useEffect, useRef, useState, type JSX, type ReactNode } from "react";

import { api, setUpgradingHandler } from "./api";
import logo from "./logo.svg";
import type { UpgradeState } from "./types";

// The screen asks the server this often, and leaves this long after it has the answer.
const pollEvery = 3000;
const leaveAfter = 3000;
const msPerSecond = 1000;

const reloadPage = (): void => {
  window.location.reload();
};

const secondsPerMinute = 60;

// The updater's steps, as the screen names them.
const stages: Record<string, string> = {
  "Read the release index": "Verifying",
  "Download the release": "Downloading",
  Install: "Installing",
  "Restart the interface": "Restarting",
  "Check that it serves": "Checking",
};

type Outcome = "upgraded" | "failed" | "stopped";

const outcomes: Record<Outcome, string> = {
  upgraded: "Upgraded",
  failed: "Upgrade failed",
  stopped: "Not upgraded",
};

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
  const [stage, setStage] = useState<string>();
  const [target, setTarget] = useState(to);
  const [outcome, setOutcome] = useState<Outcome>();
  // The release before the upgrade, learnt from the first answer when the page was not told.
  const before = useRef(from);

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
    const ask = async (): Promise<void> => {
      try {
        const s = await api.upgradeState();
        if (!live) {
          return;
        }
        if (s.state === "updating") {
          before.current ??= s.version;
          setStage(s.step === undefined ? undefined : stages[s.step]);
          setTarget((was) => s.to ?? was);
        }
        const done = outcomeOf(s, before.current);
        if (done !== undefined) {
          setOutcome(done);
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
  }, []);

  useEffect(() => {
    const t = outcome === undefined ? undefined : window.setTimeout(onLeave, leaveAfter);
    return () => window.clearTimeout(t);
  }, [outcome, onLeave]);

  useEffect(() => {
    document.title = "Upgrading · Kubehenge";
  }, []);

  return (
    <main className="upgrading">
      <div className="upgrading-panel">
        <img src={logo} alt="" />
        <h1>{target === undefined ? "Upgrading Kubehenge" : `Upgrading Kubehenge to ${target}`}</h1>
        <output className={`upgrading-state${outcome === undefined ? "" : ` ${outcome}`}`}>
          {outcome === undefined ? (stage ?? "Starting") : outcomes[outcome]}
        </output>
        <p className="upgrading-time">{outcome === undefined ? elapsedText(seconds) : "Opening sign-in"}</p>
      </div>
    </main>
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
