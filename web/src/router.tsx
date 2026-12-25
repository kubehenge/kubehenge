import {
  createContext,
  useEffect,
  useId,
  useSyncExternalStore,
  type JSX,
  type MouseEvent,
  type ReactNode,
} from "react";
import { flushSync } from "react-dom";

// A few routes need no router library: the path lives in the history API and every change is
// announced with one event.

const listeners = new Set<() => void>();

function subscribe(listener: () => void) {
  listeners.add(listener);
  window.addEventListener("popstate", listener);
  return () => {
    listeners.delete(listener);
    window.removeEventListener("popstate", listener);
  };
}

function announce(): void {
  for (const l of listeners) {
    l();
  }
}

// A page holding what its user entered asks before it is left by a link, the browser's Back or a
// reload. The blocker is given the way on, to take once the user says so.
let blocker: ((go: () => void) => void) | undefined;

// The address the page is at, which the guard puts back when Back is refused.
let lastHref = window.location.href;
window.addEventListener("popstate", () => {
  lastHref = window.location.href;
});

/** useLeaveGuard has ask called, with the way on, before a page that holds entries is left. */
export function useLeaveGuard(held: boolean, ask: (go: () => void) => void): void {
  useEffect(() => {
    const mine = (go: () => void): void => {
      ask(go);
    };
    if (held) {
      blocker = mine;
    }
    // The browser asks for itself before a reload or a closed tab.
    const unload = (e: BeforeUnloadEvent): void => {
      e.preventDefault();
    };
    // Back has left already: the page's address is put back, and the router never hears of it.
    // Back between a page's own steps, which differ in the query only, leaves nothing behind.
    const back = (e: PopStateEvent): void => {
      const here = lastHref;
      if (window.location.pathname === new URL(here).pathname) {
        return;
      }
      const target = window.location.pathname + window.location.search;
      e.stopImmediatePropagation();
      window.history.pushState(null, "", here);
      mine(() => {
        blocker = undefined;
        navigate(target);
      });
    };
    if (held) {
      window.addEventListener("beforeunload", unload);
      window.addEventListener("popstate", back, true);
    }
    return () => {
      if (blocker === mine) {
        blocker = undefined;
      }
      window.removeEventListener("beforeunload", unload);
      window.removeEventListener("popstate", back, true);
    };
  }, [held, ask]);
}

// Going to another page crossfades it in where the browser can. The page is drawn inside the
// transition, so the old one is what fades out. Only the address's query changing in place
// (replace) stays a plain update.
export function navigate(path: string, replace = false): void {
  if (!replace && blocker !== undefined) {
    const ask = blocker;
    ask(() => {
      blocker = undefined;
      navigate(path);
    });
    return;
  }
  if (replace) {
    window.history.replaceState(null, "", path);
    lastHref = window.location.href;
    announce();
    return;
  }
  window.history.pushState(null, "", path);
  lastHref = window.location.href;
  if (typeof document.startViewTransition === "function") {
    document.startViewTransition(() => {
      flushSync(announce);
    });
  } else {
    announce();
  }
}

/**
 * pushQuery puts one parameter of the address's query into the history as a step of its own, so
 * that the browser's Back goes back to what it was. A page leaves nothing behind by it, so the
 * guard does not ask.
 */
export function pushQuery(name: string, value: string): void {
  const params = new URLSearchParams(window.location.search);
  params.set(name, value);
  window.history.pushState(null, "", `${window.location.pathname}?${params.toString()}`);
  lastHref = window.location.href;
  announce();
}

/** replaceQuery sets one parameter of the address's query without a history step of its own. */
export function replaceQuery(name: string, value: string): void {
  const params = new URLSearchParams(window.location.search);
  params.set(name, value);
  window.history.replaceState(null, "", `${window.location.pathname}?${params.toString()}`);
  lastHref = window.location.href;
  announce();
}

export function usePath(): string {
  return useSyncExternalStore(subscribe, () => window.location.pathname);
}

/** useQuery is a parameter of the address's query, or null without it. */
export function useQuery(name: string): string | null {
  const search = useSyncExternalStore(subscribe, () => window.location.search);
  return new URLSearchParams(search).get(name);
}

// match returns the decoded path segments a pattern's :names stand for, or null, also for a
// segment that is no valid percent-encoding.
export function match(pattern: string, path: string): Record<string, string> | null {
  const want = pattern.split("/").filter(Boolean);
  const got = path.split("/").filter(Boolean);
  if (want.length !== got.length) {
    return null;
  }
  const params: Record<string, string> = {};
  for (const [i, w] of want.entries()) {
    const g = got[i] ?? "";
    if (w.startsWith(":")) {
      try {
        params[w.slice(1)] = decodeURIComponent(g);
      } catch {
        return null;
      }
    } else if (w !== g) {
      return null;
    }
  }
  return params;
}

export function Link({
  to,
  children,
  className,
  current,
  label,
  description,
  onClick: chosen,
}: {
  to: string;
  children: ReactNode;
  className?: string;
  current?: boolean;
  /** The link's name, where its content alone does not say it. */
  label?: string;
  /** Said after the name, such as a tab's badge, without becoming part of it. */
  description?: string | undefined;
  /** Runs as the link is followed, such as to close the menu it sits in. */
  onClick?: () => void;
}): JSX.Element {
  const describedBy = useId();
  const onClick = (e: MouseEvent<HTMLAnchorElement>) => {
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) {
      return;
    }
    e.preventDefault();
    chosen?.();
    navigate(to);
  };
  return (
    <a
      href={to}
      onClick={onClick}
      className={className}
      aria-current={current === true ? "page" : undefined}
      aria-label={label}
      aria-describedby={description === undefined ? undefined : describedBy}
      title={label}
    >
      {children}
      {description !== undefined && (
        <span id={describedBy} hidden>
          {description}
        </span>
      )}
    </a>
  );
}

/** DockContext is the element under the page that the plan bar is placed in, when the console has one. */
export const DockContext = createContext<HTMLElement | null>(null);
