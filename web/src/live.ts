import { useEffect, useEffectEvent } from "react";

type Listener = () => void;

const listeners = new Set<Listener>();
let source: EventSource | undefined;

function told(): void {
  if (document.hidden) {
    return;
  }
  for (const l of listeners) {
    l();
  }
}

function listen(l: Listener): () => void {
  listeners.add(l);
  if (typeof EventSource !== "undefined" && (source === undefined || source.readyState === EventSource.CLOSED)) {
    source = new EventSource("/api/events");
    source.addEventListener("clusters", told);
  }
  return () => {
    listeners.delete(l);
    if (listeners.size === 0) {
      source?.close();
      source = undefined;
    }
  };
}

export function useClusterChanges(changed: () => void, on = true): void {
  const onChange = useEffectEvent(changed);
  useEffect(() => (on ? listen(() => onChange()) : undefined), [on]);
}
