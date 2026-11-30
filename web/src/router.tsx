import { useEffect, useId, useSyncExternalStore, type JSX, type MouseEvent, type ReactNode } from "react";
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

/** useLeaveGuard has ask called, with the way on, before a page that holds entries is left. */
export function useLeaveGuard(held: boolean, ask: (go: () => void) => void): void {
  useEffect(() => {
    const here = window.location.href;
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
    const back = (e: PopStateEvent): void => {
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
    announce();
    return;
  }
  window.history.pushState(null, "", path);
  if (typeof document.startViewTransition === "function") {
    document.startViewTransition(() => {
      flushSync(announce);
    });
  } else {
    announce();
  }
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
}: {
  to: string;
  children: ReactNode;
  className?: string;
  current?: boolean;
  /** The link's name, where its content alone does not say it. */
  label?: string;
  /** Said after the name, such as a tab's badge, without becoming part of it. */
  description?: string | undefined;
}): JSX.Element {
  const describedBy = useId();
  const onClick = (e: MouseEvent<HTMLAnchorElement>) => {
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) {
      return;
    }
    e.preventDefault();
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
