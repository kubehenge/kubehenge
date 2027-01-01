import { useMemo, useSyncExternalStore } from "react";

let inFlight: ReadonlySet<symbol> = new Set();
const listeners = new Set<() => void>();

function change(next: ReadonlySet<symbol>): void {
  inFlight = next;
  for (const listener of listeners) {
    listener();
  }
}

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

export function useWriteSinceMount(): boolean {
  const before = useMemo(() => inFlight, []);
  const now = useSyncExternalStore(subscribe, () => inFlight);
  return [...now].some((id) => !before.has(id));
}
