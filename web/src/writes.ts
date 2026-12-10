import { useMemo, useSyncExternalStore } from "react";

// The writes in flight, each in the set until it settles, so that a failure ends it too.
let inFlight: ReadonlySet<symbol> = new Set();
const listeners = new Set<() => void>();

function change(next: ReadonlySet<symbol>): void {
  inFlight = next;
  for (const listener of listeners) {
    listener();
  }
}

/** tracked runs a write and counts it as in flight until it settles. */
export async function tracked<T>(run: () => Promise<T>): Promise<T> {
  const id = Symbol("write");
  change(new Set(inFlight).add(id));
  try {
    return await run();
  } finally {
    const next = new Set(inFlight);
    next.delete(id);
    change(next);
  }
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** useWriteSinceMount tells whether a write began after this component mounted and has not settled. */
export function useWriteSinceMount(): boolean {
  // Taken once, at the first render.
  const before = useMemo(() => inFlight, []);
  const now = useSyncExternalStore(subscribe, () => inFlight);
  return [...now].some((id) => !before.has(id));
}
