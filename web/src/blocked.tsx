import type { JSX, ReactNode } from "react";

import type { Blocked } from "./types";

/**
 * The server says which actions cannot start now and why (a management cluster upgrading, a run under
 * way), from the checks its own handlers refuse with. A page asks it before an action opens a form,
 * and the action's button shows off with the reason beside it. The next poll that finds the action
 * free brings the button back.
 */

/** reasonOf is why an action cannot start now, or undefined when it can. */
export const reasonOf = (blocked: Blocked | undefined, action: string): string | undefined => blocked?.[action];

/** anyBlocked tells whether some action waits, for a page to look again soon. */
export const anyBlocked = (blocked: Blocked | undefined): boolean =>
  blocked !== undefined && Object.keys(blocked).length > 0;

/** GateButton is a button that is off, with the reason as its title and description, where there is one. */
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
  return (
    <button
      type={type}
      className={className}
      disabled={disabled === true || reason !== undefined}
      title={reason ?? title}
      aria-label={ariaLabel}
      onClick={onClick}
    >
      {children}
    </button>
  );
}

/** Reason is the state word that stands beside a button that is off. */
export function Reason({ children }: { children: string | undefined }): JSX.Element | null {
  return children === undefined ? null : <span className="action-reason">{children}</span>;
}
