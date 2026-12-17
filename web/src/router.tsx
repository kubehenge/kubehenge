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

let blocker: ((go: () => void) => void) | undefined;

let lastHref = window.location.href;
window.addEventListener("popstate", () => {
  lastHref = window.location.href;
});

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

export function pushQuery(name: string, value: string): void {
  const params = new URLSearchParams(window.location.search);
  params.set(name, value);
  window.history.pushState(null, "", `${window.location.pathname}?${params.toString()}`);
  lastHref = window.location.href;
  announce();
}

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

export function useQuery(name: string): string | null {
  const search = useSyncExternalStore(subscribe, () => window.location.search);
  return new URLSearchParams(search).get(name);
}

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
  label?: string;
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

export const DockContext = createContext<HTMLElement | null>(null);
