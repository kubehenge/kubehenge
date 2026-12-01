import type { JSX, ReactNode } from "react";

import { Link } from "./router";
import type { Block, Blocked } from "./types";

/**
 * The server says which actions cannot start now and why (a management cluster upgrading, a run under
 * way), from the checks its own handlers refuse with. A page asks it before an action opens a form,
 * and the action's button shows off with the reason beside it. The next poll that finds the action
 * free brings the button back.
 */

/** blockOf is what keeps an action from starting now, or undefined when it can. */
export const blockOf = (blocked: Blocked | undefined, action: string): Block | undefined => blocked?.[action];

/** reasonOf is why an action cannot start now, or undefined when it can. */
export const reasonOf = (blocked: Blocked | undefined, action: string): string | undefined =>
  blockOf(blocked, action)?.why;

/** anyBlocked tells whether some action waits, for a page to look again soon. */
export const anyBlocked = (blocked: Blocked | undefined): boolean =>
  blocked !== undefined && Object.keys(blocked).length > 0;

// Where the reason shows: fixed to the window, right edges in line with the button, kept inside the
// window and above the button when there is no room below.
const tipWidth = 352;
const tipHeight = 96;
const tipGap = 4;
const tipMargin = 8;
function placeReason(e: { currentTarget: HTMLElement }): void {
  const r = e.currentTarget.getBoundingClientRect();
  const wide = Math.min(tipWidth, window.innerWidth - 2 * tipMargin);
  const right = Math.min(Math.max(r.right, wide + tipMargin), window.innerWidth - tipMargin);
  const above = r.bottom + tipGap + tipHeight > window.innerHeight && r.top - tipGap - tipHeight >= 0;
  const s = e.currentTarget.style;
  s.setProperty("--tip-end", `${window.innerWidth - right}px`);
  s.setProperty("--tip-top", above ? "auto" : `${r.bottom + tipGap}px`);
  s.setProperty("--tip-bottom", above ? `${window.innerHeight - r.top + tipGap}px` : "auto");
}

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
  onClick,
  children,
}: {
  reason?: string | undefined;
  type?: "button" | "submit";
  className?: string;
  disabled?: boolean;
  title?: string | undefined;
  ariaLabel?: string;
  onClick?: () => void;
  children: ReactNode;
}): JSX.Element {
  const off = reason !== undefined;
  return (
    <button
      type={off ? "button" : type}
      className={className}
      disabled={disabled === true}
      aria-disabled={off ? true : undefined}
      data-reason={reason}
      title={reason ?? title}
      aria-label={ariaLabel}
      onClick={off ? undefined : onClick}
      onMouseEnter={off ? placeReason : undefined}
      onFocus={off ? placeReason : undefined}
    >
      {children}
    </button>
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
