import { useSyncExternalStore } from "react";

import { keptDraft } from "./kept-state";
import { emptyPlan, settle, withoutSecrets, type Plan, type SettingKey } from "./plan";
import type { SetupStatus } from "./types";

const kept = keptDraft<Plan>("plan", withoutSecrets);
const listeners = new Set<() => void>();
const slot = "management";

const read = (): Plan => kept.get(slot) ?? emptyPlan;

const subscribe = (listener: () => void): (() => void) => {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
};

export function writePlan(change: (plan: Plan) => Plan): void {
  const before = read();
  const after = change(before);
  if (after === before) {
    return;
  }
  kept.set(slot, after);
  for (const listener of listeners) {
    listener();
  }
}

export const usePlanStore = (): Plan => useSyncExternalStore(subscribe, read);

export function settlePlan(status: SetupStatus): SettingKey[] {
  const { plan, clashes } = settle(read(), status);
  writePlan(() => plan);
  return clashes;
}

export const readPlan = read;

export const discardPlan = (): void => writePlan((p) => ({ ...emptyPlan, rev: (p.rev ?? 0) + 1 }));
