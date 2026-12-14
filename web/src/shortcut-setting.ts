import { useSyncExternalStore } from "react";

const key = "kubehenge-shortcuts";
const listeners = new Set<() => void>();

/** shortcutsOn is whether the single-key shortcuts work. They default to on. */
export function shortcutsOn(): boolean {
  try {
    return localStorage.getItem(key) !== "off";
  } catch {
    return true;
  }
}

export function setShortcuts(on: boolean): void {
  try {
    if (on) {
      localStorage.removeItem(key);
    } else {
      localStorage.setItem(key, "off");
    }
  } catch {
    // A browser that keeps nothing still switches them for this page.
  }
  for (const l of listeners) {
    l();
  }
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function useShortcutsOn(): boolean {
  return useSyncExternalStore(subscribe, shortcutsOn);
}
