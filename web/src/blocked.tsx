import type { JSX, ReactNode } from "react";

import { Link } from "./router";
import type { Block, Blocked } from "./types";

export const blockOf = (blocked: Blocked | undefined, action: string): Block | undefined => blocked?.[action];

export const reasonOf = (blocked: Blocked | undefined, action: string): string | undefined =>
  blockOf(blocked, action)?.why;

export const anyBlocked = (blocked: Blocked | undefined): boolean =>
  blocked !== undefined && Object.keys(blocked).length > 0;

const tipWidth = 352;
const tipHeight = 96;
const tipGap = 4;
const tipMargin = 8;
export function placeReason(e: { currentTarget: HTMLElement }): void {
  const r = e.currentTarget.getBoundingClientRect();
  const wide = Math.min(tipWidth, window.innerWidth - 2 * tipMargin);
  const right = Math.min(Math.max(r.right, wide + tipMargin), window.innerWidth - tipMargin);
  const above = r.bottom + tipGap + tipHeight > window.innerHeight && r.top - tipGap - tipHeight >= 0;
  const s = e.currentTarget.style;
  s.setProperty("--tip-end", `${window.innerWidth - right}px`);
  s.setProperty("--tip-top", above ? "auto" : `${r.bottom + tipGap}px`);
  s.setProperty("--tip-bottom", above ? `${window.innerHeight - r.top + tipGap}px` : "auto");
}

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

export function Submit({
  busy = false,
  unchanged = false,
  problem,
  className = "primary",
  children,
  onClick,
  type = "submit",
}: {
  busy?: boolean;
  unchanged?: boolean;
  problem?: string | boolean | undefined;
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
      <Reason block={reason === undefined ? undefined : { why: reason }} />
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
