import type { JSX, ReactNode } from "react";

import { Link } from "./router";
import type { Block, Blocked, Cluster } from "./types";

/**
 * The server says which actions cannot start now and why (a management cluster upgrading, a run under
 * way), from the checks its own handlers refuse with. A page asks it before an action opens a form,
 * and the action's button shows off with the reason beside it. The next poll that finds the action
 * free brings the button back.
 */

/** createNeeds is why a user may not create clusters. */
export const createNeeds = "Creating clusters needs VM.Allocate on the workload pool.";

/** blockOf is what keeps an action from starting now, or undefined when it can. */
export const blockOf = (blocked: Blocked | undefined, action: string): Block | undefined => blocked?.[action];

/** reasonOf is why an action cannot start now, or undefined when it can. */
export const reasonOf = (blocked: Blocked | undefined, action: string): string | undefined =>
  blockOf(blocked, action)?.why;

// headerActions are the cluster actions a page header offers.
export const headerActions = ["scale", "upgrade", "pause", "resume", "delete"];

/**
 * ownBlock is why one header button alone is off, a reason that stands with that button. A reason that
 * holds other actions back too is told once for them all.
 */
export function ownBlock(c: Cluster, action: "upgrade" | "scale"): Block | undefined {
  const block = c.blocked?.[action];
  if (block === undefined || c.deleting || (action === "upgrade" && c.paused === true)) {
    return undefined;
  }
  return headerActions.some((a) => a !== action && c.blocked?.[a]?.why === block.why) ? undefined : block;
}

/** anyBlocked tells whether some action waits, for a page to look again soon. */
export const anyBlocked = (blocked: Blocked | undefined): boolean =>
  blocked !== undefined && Object.keys(blocked).length > 0;

// Where the reason shows: fixed to the window, right edges in line with the button, kept inside the
// window and above the button when there is no room below.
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

// Capture, so that Escape closes the reason alone and not the dialog or page under it.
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

/**
 * GateButton is a button that is off for a reason, which shows as its dashed look and as a tip on hover
 * and on focus. The button stays in the keyboard's reach so that the reason can be read, and a click
 * does nothing. A button with no reason that is off keeps the quiet look.
 */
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
  /** write marks a button that changes something, which the demo turns off. */
  write?: boolean;
  /** A switch says so, with whether it is on. */
  /** Makes the button a switch, on or off. */
  switchOn?: boolean;
  /** The reason is already written beside the button, so it adds no tip. */
  quiet?: boolean;
  /** The id of the text beside the button that says why. */
  describedBy?: string | undefined;
  onClick?: (() => void) | undefined;
  children: ReactNode;
}): JSX.Element {
  const off = reason !== undefined;
  return (
    <button
      type={off ? "button" : type}
      className={className}
      disabled={disabled === true}
      aria-disabled={off ? true : undefined}
      data-reason={quiet ? undefined : reason}
      title={quiet ? title : (reason ?? title)}
      aria-label={ariaLabel}
      aria-describedby={describedBy}
      role={switchOn === undefined ? undefined : "switch"}
      aria-checked={switchOn}
      data-write={write === true ? "" : undefined}
      onClick={off ? undefined : onClick}
      onMouseEnter={off && !quiet ? placeReason : undefined}
      onFocus={off && !quiet ? placeReason : undefined}
    >
      {children}
    </button>
  );
}

/**
 * Submit is the button that sends a dialog's or a form's entries. While it is off it says why, as a tip
 * and as one line beside it: a problem's own text, else that nothing has changed. Busy is a send under
 * way, which needs no reason.
 */
export function Submit({
  busy = false,
  unchanged = false,
  problem,
  told = false,
  className = "primary",
  children,
  onClick,
  type = "submit",
}: {
  busy?: boolean;
  unchanged?: boolean;
  problem?: string | boolean | undefined;
  /** The form already says why, so the line beside the button is left out. */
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
      <GateButton type={type} className={className} disabled={busy} reason={reason} onClick={onClick}>
        {children}
      </GateButton>
      <Reason block={reason === undefined || told ? undefined : { why: reason }} />
    </>
  );
}

/**
 * Reason is the state that stands once beside a group of buttons that are off, naming what is in the
 * way and leading to it when it has a page.
 */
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
