import { createContext, useContext, type JSX, type ReactNode } from "react";

import { Link } from "./router";
import type { Block, Blocked, Cluster } from "./types";

export const createNeeds = "Creating clusters needs VM.Allocate on the workload pool.";

export const blockOf = (blocked: Blocked | undefined, action: string): Block | undefined => blocked?.[action];

export const reasonOf = (blocked: Blocked | undefined, action: string): string | undefined =>
  blockOf(blocked, action)?.why;

export const headerActions = ["scale", "upgrade", "pause", "resume", "delete"];

export function changeRefusal(c: Cluster): string | undefined {
  if (c.deleting) {
    return "Being deleted";
  }
  return c.allowed.change ? undefined : `Changes need VM.Allocate on pool ${c.pool.replace(/^\/pool\//u, "")}`;
}

export function ownBlock(c: Cluster, action: "upgrade" | "scale"): Block | undefined {
  const block = c.blocked?.[action];
  if (block === undefined || c.deleting || (action === "upgrade" && c.paused === true)) {
    return undefined;
  }
  return headerActions.some((a) => a !== action && c.blocked?.[a]?.why === block.why) ? undefined : block;
}

export const anyBlocked = (blocked: Blocked | undefined): boolean =>
  blocked !== undefined && Object.keys(blocked).length > 0;

const tipWidth = 352;
const tipHeight = 96;
const tipGap = 4;
const tipMargin = 8;
export function placeReason(e: { currentTarget: HTMLElement }): void {
  delete e.currentTarget.dataset["reasonClosed"];
  const r = e.currentTarget.getBoundingClientRect();
  const wide = Math.min(tipWidth, window.innerWidth - 2 * tipMargin);
  const right = Math.min(Math.max(r.right, wide + tipMargin), window.innerWidth - tipMargin);
  const above = r.bottom + tipGap + tipHeight > window.innerHeight && r.top - tipGap - tipHeight >= 0;
  const s = e.currentTarget.style;
  s.setProperty("--tip-end", `${window.innerWidth - right}px`);
  s.setProperty("--tip-top", above ? "auto" : `${r.bottom + tipGap}px`);
  s.setProperty("--tip-bottom", above ? `${window.innerHeight - r.top + tipGap}px` : "auto");
}

document.addEventListener(
  "keydown",
  (e) => {
    if (e.key !== "Escape") {
      return;
    }
    const open = document.querySelectorAll<HTMLElement>(
      "[data-reason]:not([data-reason-closed]):is(:hover, :focus-visible)",
    );
    if (open.length > 0) {
      e.preventDefault();
      e.stopPropagation();
    }
    for (const button of open) {
      button.dataset["reasonClosed"] = "";
    }
  },
  true,
);

export const Unable = createContext<string | undefined>(undefined);

export function GateButton({
  reason,
  type = "button",
  className,
  disabled,
  title,
  ariaLabel,
  write,
  switchOn,
  quiet = false,
  describedBy,
  onClick,
  children,
}: {
  reason?: string | undefined;
  type?: "button" | "submit";
  className?: string;
  disabled?: boolean;
  title?: string | undefined;
  ariaLabel?: string;
  write?: boolean;
  switchOn?: boolean;
  quiet?: boolean;
  describedBy?: string | undefined;
  onClick?: (() => void) | undefined;
  children: ReactNode;
}): JSX.Element {
  const unable = useContext(Unable);
  const why = reason ?? (disabled === true ? unable : undefined);
  const off = why !== undefined;
  return (
    <button
      type={type}
      className={className}
      disabled={disabled === true && !off}
      aria-disabled={off ? true : undefined}
      data-reason={quiet ? undefined : why}
      title={quiet ? title : (why ?? title)}
      aria-label={ariaLabel}
      aria-describedby={describedBy}
      role={switchOn === undefined ? undefined : "switch"}
      aria-checked={switchOn}
      data-write={write === true ? "" : undefined}
      onClick={off ? (e) => e.preventDefault() : onClick}
      onMouseEnter={off && !quiet ? placeReason : undefined}
      onFocus={off && !quiet ? placeReason : undefined}
    >
      {children}
    </button>
  );
}

export function Submit({
  busy = false,
  unchanged = false,
  problem,
  told = false,
  className = "primary",
  children,
  onClick,
  type = "submit",
  write,
}: {
  write?: boolean;
  busy?: boolean;
  unchanged?: boolean;
  problem?: string | boolean | undefined;
  told?: boolean;
  className?: string;
  children: ReactNode;
  onClick?: () => void;
  type?: "button" | "submit";
}): JSX.Element {
  let why: string | undefined;
  if (typeof problem === "string") {
    why = problem;
  } else if (problem === true) {
    why = "Fix what is marked above.";
  } else if (unchanged) {
    why = "Nothing has changed yet.";
  }
  const reason = busy ? undefined : why;
  return (
    <>
      <GateButton
        type={type}
        className={className}
        disabled={busy}
        reason={reason}
        onClick={onClick}
        write={write === true}
      >
        {children}
      </GateButton>
      <Reason block={reason === undefined || told ? undefined : { why: reason }} />
    </>
  );
}

export function Reason({ block }: { block: Block | undefined }): JSX.Element | null {
  if (block === undefined) {
    return null;
  }
  return (
    <span className="action-reason">
      {block.link === undefined ? block.why : <Link to={block.link}>{block.why}</Link>}
    </span>
  );
}
