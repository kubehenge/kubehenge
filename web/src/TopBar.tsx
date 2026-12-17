import { useEffect, useRef, type JSX } from "react";

import { adminPath } from "./admin-views";
import { headlampURL } from "./cluster-paths";
import logo from "./logo.svg";
import { ManagementMark } from "./ManagementHealth";
import { Link } from "./router";
import { worstRun, type Run } from "./Runs";
import { setShortcuts, useShortcutsOn } from "./shortcut-setting";
import { setTheme, themes, useTheme, type Theme } from "./theme";
import { Elapsed } from "./ui";

// Below this width the account controls move into a menu (styles.css, the 1100px media query).
const narrowBar = 1100;

/** TopBar is the bar across the top: the brand, the pages, the management cluster's state, the palette, the runs toggle and the account. */
// runsChip is the runs button's word and dot, which say the same thing: work under way leads, then
// a failure, then a stall. What else is wrong follows a run under way.
function runsChip(runs: Run[]): {
  running: number;
  chip: { word: string; count: string; dot: string };
  also: string[];
  managing: Run | undefined;
} {
  const count = (group: Run["group"]): number => runs.filter((r) => r.group === group).length;
  const running = count("running");
  const failed = count("failed");
  const stalled = count("stalled");
  let chip = { word: "Runs", count: "", dot: worstRun(runs) };
  if (running > 0) {
    chip = { word: "Running", count: String(running), dot: "progress" };
  } else if (failed > 0) {
    chip = { word: "Failed", count: String(failed), dot: "error" };
  } else if (stalled > 0) {
    chip = { word: "Stalled", count: String(stalled), dot: "warning" };
  }
  const also =
    running > 0
      ? [failed > 0 && `${failed} failed`, stalled > 0 && `${stalled} stalled`].filter((s) => s !== false)
      : [];
  const managing = runs.find((r) => r.group === "running" && r.kind === "management-cluster");
  return { running, chip, also, managing };
}

// Administration shows the management cluster's state in its own tab, so the bar's mark joins in only for a run.
const markShown = (canManage: boolean, path: string, managing: Run | undefined): boolean =>
  canManage && (!path.startsWith("/administration") || managing !== undefined);

// An administrator has the tokens in Administration, so the account area links them only for others.
const tokensLinked = (settingUp: boolean, canManage: boolean): boolean => !settingUp && !canManage;

export function TopBar({
  user,
  version,
  newer,
  headlamp,
  canManage,
  settingUp,
  path,
  demo,
  runs,
  anyRuns,
  runsShown,
  railOpen,
  onRail,
  onPalette,
  onRuns,
  onSignOut,
}: {
  user: string;
  version: string | undefined;
  newer: string | undefined;
  headlamp: number | undefined;
  canManage: boolean;
  settingUp: boolean;
  path: string;
  demo: boolean;
  runs: Run[];
  anyRuns: boolean;
  runsShown: boolean;
  railOpen: boolean;
  onRail: () => void;
  onPalette: () => void;
  onRuns: () => void;
  onSignOut: () => void;
}): JSX.Element {
  const account = useRef<HTMLDivElement>(null);
  // An account menu left open while the window widens would float over the bar it now sits in.
  useEffect(() => {
    const close = (): void => {
      const menu = account.current;
      if (window.innerWidth >= narrowBar && menu !== null && "hidePopover" in menu) {
        menu.hidePopover();
      }
    };
    window.addEventListener("resize", close);
    return () => {
      window.removeEventListener("resize", close);
    };
  }, []);
  const { running, chip, also, managing } = runsChip(runs);
  // The run named beside the count is the first one under way: what it is, how far, how long.
  const under = runs.filter((r) => r.group === "running");
  const current = under.find((r) => r.started !== undefined) ?? under[0];
  return (
    <header className="topbar">
      {!settingUp && (
        <button
          type="button"
          className="rail-toggle icon"
          aria-expanded={railOpen}
          aria-label="Fleet"
          onClick={() => onRail()}
        >
          <svg viewBox="0 0 16 16" aria-hidden="true">
            <path d="M2 3v10M6 4h8M6 8h8M6 12h8" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
          </svg>
        </button>
      )}
      <Link to="/" className="brand">
        <img src={logo} alt="" />
        <span className="brand-name">Kubehenge</span>
        {demo && <span className="demo-mark">Demo</span>}
      </Link>
      {!settingUp && (
        <>
          <nav className="nav" aria-label="Pages">
            <Link to="/" current={path === "/" || path === "/clusters" || path.startsWith("/clusters/")}>
              Clusters
            </Link>
            {canManage && (
              <Link to="/administration" current={path === "/administration" || path.startsWith("/administration/")}>
                Administration
              </Link>
            )}
          </nav>
          {markShown(canManage, path, managing) && <ManagementMark run={managing} />}
          <button type="button" className="go" onClick={() => onPalette()}>
            <svg className="go-icon" viewBox="0 0 16 16" aria-hidden="true">
              <path
                d="M7 12.5a5.5 5.5 0 1 1 0-11 5.5 5.5 0 0 1 0 11zM11 11l3.5 3.5"
                fill="none"
                stroke="currentColor"
                strokeWidth="1.5"
                strokeLinecap="round"
              />
            </svg>
            <span>Go to or run…</span>
            <kbd aria-hidden="true">Ctrl K</kbd>
          </button>
        </>
      )}
      <span className="spacer" />
      {!settingUp && anyRuns && (
        <button type="button" className="runs-toggle" aria-pressed={runsShown} onClick={() => onRuns()}>
          <span className={`dot dot-${chip.dot}`} aria-hidden="true" /> <span className="runs-word">{chip.word}</span>{" "}
          {chip.count}
          {also.length > 0 && <span className="runs-also"> · {also.join(", ")}</span>}
          {running > 0 && current !== undefined && (
            <span className="runs-now" title={`${current.title}: ${current.what}`}>
              <span className="runs-now-text">{current.title}</span>
              {current.started !== undefined && (
                <span className="runs-now-clock">
                  {" · "}
                  <Elapsed since={current.started} />
                </span>
              )}
            </span>
          )}
        </button>
      )}
      <button type="button" className="account-toggle icon" popoverTarget="account" aria-label="Account">
        <svg viewBox="0 0 16 16" aria-hidden="true">
          <path d="M2 4h12M2 8h12M2 12h12" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
        </svg>
      </button>
      {/* One set of controls: in the bar on wide screens, in a popover behind the button above on narrow ones. */}
      <div id="account" ref={account} className="account" popover="auto">
        {headlamp !== undefined && (
          <a href={headlampURL(headlamp)} target="_blank" rel="noopener noreferrer">
            Headlamp
          </a>
        )}
        {tokensLinked(settingUp, canManage) && <Link to="/tokens">API tokens</Link>}
        <ThemeButton />
        <ShortcutsToggle />
        {version !== undefined && (
          <span className="version" title="Kubehenge version">
            Version {version}
          </span>
        )}
        {newer !== undefined && (
          <Link to={adminPath("")} className="version-new">
            {newer} available
          </Link>
        )}
        <span className="user">{user}</span>
        <button type="button" onClick={onSignOut}>
          Sign out
        </button>
      </div>
    </header>
  );
}

const themeIcons: Record<Theme, JSX.Element> = {
  system: (
    <svg viewBox="0 0 16 16" aria-hidden="true">
      <circle cx="8" cy="8" r="6" fill="none" stroke="currentColor" strokeWidth="1.5" />
      <path d="M8 2a6 6 0 0 1 0 12z" fill="currentColor" />
    </svg>
  ),
  light: (
    <svg viewBox="0 0 16 16" aria-hidden="true">
      <circle cx="8" cy="8" r="3" fill="currentColor" />
      <path
        d="M8 1v2M8 13v2M1 8h2M13 8h2M3 3l1.4 1.4M11.6 11.6 13 13M3 13l1.4-1.4M11.6 4.4 13 3"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
      />
    </svg>
  ),
  dark: (
    <svg viewBox="0 0 16 16" aria-hidden="true">
      <path d="M13.5 10.2A6 6 0 0 1 5.8 2.5a6 6 0 1 0 7.7 7.7z" fill="currentColor" />
    </svg>
  ),
};

function ShortcutsToggle(): JSX.Element {
  const on = useShortcutsOn();
  return (
    <label className="shortcuts-toggle" title="Keyboard shortcuts">
      <input type="checkbox" checked={on} onChange={(e) => setShortcuts(e.target.checked)} />
      <span className="shortcuts-label">Keyboard shortcuts</span>
    </label>
  );
}

// ThemeButton goes round the themes: the system's, light, dark.
function ThemeButton(): JSX.Element {
  const theme = useTheme();
  const at = themes.findIndex((t) => t.theme === theme);
  const next = themes[(at + 1) % themes.length] ?? themes[0];
  const label = `Theme: ${themes[at]?.label ?? "System"}`;
  return (
    <button
      type="button"
      className="theme-toggle"
      aria-label={label}
      title={label}
      onClick={() => next && setTheme(next.theme)}
    >
      {themeIcons[theme]}
      <span className="theme-label" aria-hidden="true">
        {themes[at]?.label ?? "System"}
      </span>
    </button>
  );
}
