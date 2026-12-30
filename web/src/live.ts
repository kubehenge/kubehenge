import { useEffect, useEffectEvent } from "react";

type Listener = () => void;

const listeners = new Set<Listener>();
let source: EventSource | undefined;

export function told(): void {
  if (document.hidden) {
    return;
  }
  for (const l of listeners) {
    l();
  }
}

function open(): void {
  if (typeof EventSource !== "undefined" && (source === undefined || source.readyState === EventSource.CLOSED)) {
    source = new EventSource("/api/events");
    source.addEventListener("clusters", told);
  }
}

export function reopen(): void {
  if (listeners.size > 0) {
    open();
  }
}

function listen(l: Listener): () => void {
  listeners.add(l);
  open();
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
