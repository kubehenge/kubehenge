import { createContext, use } from "react";

import type { ChangeRequest, Cluster, Plan } from "./types";

/** The changes a cluster's page has staged, as the server planned them, and how to apply or drop them. */
export interface Staging {
  /** generation is the cluster's the first change was staged against, which the rest are made against too. */
  staged: { req: ChangeRequest; plan: Plan; generation: number } | undefined;
  /** dropped says why staged changes were dropped, until the next is staged. */
  dropped: string | undefined;
  /** stage adds a change to those staged and plans them all. It throws what the server refuses. */
  stage: (req: ChangeRequest) => Promise<void>;
  /** remove takes one setting out of the plan and plans the rest. It throws what the server refuses. */
  remove: (setting: string) => Promise<void>;
  discard: () => void;
  apply: () => Promise<void>;
}

/** stageLabel is the confirm button of every dialog that only adds its change to the page's plan. */
export const stageLabel = "Add to plan";

export const StagingContext = createContext<Staging | null>(null);

/** useStaging is the page's staged changes, or null where a change is made at once. */
export function useStaging(): Staging | null {
  return use(StagingContext);
}

// The plan of a cluster stays in the tab, so that leaving the page or a reload does not lose it.
const keptKey = (c: Cluster): string => `kubehenge-plan-${c.namespace}/${c.name}`;

function isKept(v: unknown): v is NonNullable<Staging["staged"]> {
  return typeof v === "object" && v !== null && "req" in v && "plan" in v && "generation" in v;
}

export function readKept(c: Cluster): Staging["staged"] {
  try {
    const text = sessionStorage.getItem(keptKey(c));
    const parsed: unknown = text === null ? undefined : JSON.parse(text);
    return isKept(parsed) ? parsed : undefined;
  } catch {
    return undefined;
  }
}

/** hasKeptPlan is whether this browser tab holds a plan for the cluster that was not applied. */
export const hasKeptPlan = (c: Cluster): boolean => readKept(c) !== undefined;

export function keep(c: Cluster, staged: Staging["staged"]): void {
  try {
    if (staged === undefined) {
      sessionStorage.removeItem(keptKey(c));
    } else {
      sessionStorage.setItem(keptKey(c), JSON.stringify(staged));
    }
  } catch {
    // A refused storage only loses the plan when the page is left.
  }
}
